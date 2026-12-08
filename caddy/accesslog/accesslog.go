// Package accesslog keeps the agent's recent HTTP requests and DNS queries
// in memory, for the web UI to show them live through the admin API
// (GET /ozone/logs, see caddy/agentapi).
//
// HTTP requests come from Caddy's access log, through the
// caddy.logging.writers.ozone log writer that internal/render configures;
// DNS queries are added by caddy/zonedns as it answers them. The ring is
// process-global: it survives config reloads and is lost on restart, which
// readers detect by Boot changing.
package accesslog

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"time"
)

// Capacity is how many entries the ring keeps.
const Capacity = 5000

// Entry is one HTTP request or DNS query.
type Entry struct {
	Seq uint64 `json:"seq"`
	// ID names the entry for its own page (Get): unguessable, unique, the
	// same for as long as the ring holds it. Seq orders and pages.
	ID         string    `json:"id"`
	Time       time.Time `json:"time"`
	Kind       string    `json:"kind"`   // "http" or "dns"
	Client     string    `json:"client"` // client IP (no port)
	Host       string    `json:"host"`   // HTTP Host (no port), or the DNS name asked (no trailing dot, lowercase)
	Method     string    `json:"method,omitempty"`
	URI        string    `json:"uri,omitempty"`
	Proto      string    `json:"proto,omitempty"`
	TLS        bool      `json:"tls,omitempty"`
	Status     int       `json:"status,omitempty"` // HTTP status
	Size       int64     `json:"size,omitempty"`   // response bytes
	DurationMs float64   `json:"duration_ms"`
	UserAgent  string    `json:"user_agent,omitempty"`
	Referer    string    `json:"referer,omitempty"`
	QType      string    `json:"qtype,omitempty"`  // DNS
	Result     string    `json:"result,omitempty"` // DNS: zonedns result label (local, nxdomain, nodata, cache, forwarded, servfail, refused, ratelimit, formerr)
	Rcode      string    `json:"rcode,omitempty"`  // DNS
	Server     string    `json:"server,omitempty"` // DNS: the DNS server that answered, when forwarded
	Error      string    `json:"error,omitempty"`
	// Detail is only in what Get returns; nil in lists.
	Detail *Detail `json:"detail,omitempty"`
}

// Page is what Since returns.
type Page struct {
	Boot    string  `json:"boot"`
	Entries []Entry `json:"entries"`
	Last    uint64  `json:"last"` // the newest Seq in the ring (0 if empty)
}

// Boot identifies this process: it changes when the agent restarts, and
// Seq starts over.
var Boot = newBoot()

func newBoot() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

var ring = newBuffer(Capacity)

// Add records e. It assigns e.Seq and e.ID, stamps e.Time when zero
// and wakes the readers waiting in Since. It never blocks on readers.
// e.Detail must not change once added: readers share it.
func Add(e Entry) { ring.add(e) }

// Since returns the entries after Seq after, oldest first, at most limit
// (limit <= 0 means all). When after is older than the ring's oldest
// entry, it starts from the oldest one. When there is none and wait > 0,
// it waits for one until wait elapses or ctx is done.
func Since(ctx context.Context, after uint64, limit int, wait time.Duration) Page {
	return Read(ctx, Query{After: after, Limit: limit, Wait: wait})
}

// Query says which entries Read returns.
type Query struct {
	After uint64 // only entries after this Seq
	Limit int    // at most this many (<= 0: all)
	// Host keeps only the entries for this name (case aside): a site's
	// requests, or the queries for a DNS name. Filtering here, before
	// Limit, finds a quiet site's few entries among a busy agent's many.
	Host string
	// Newest returns the newest Limit entries rather than the oldest:
	// the tail a reader shows first. Still oldest first.
	Newest bool
	// Wait is how long to wait for an entry when there is none yet.
	Wait time.Duration
}

// Read is Since with a filter: see Query.
func Read(ctx context.Context, q Query) Page { return ring.query(ctx, q) }

type buffer struct {
	ids     cipher.Block // makes IDs (detail.go)
	mu      sync.Mutex
	entries []Entry
	last    uint64        // the newest Seq, 0 if none yet
	notify  chan struct{} // closed by the next add; nil when nobody waits
}

func newBuffer(n int) *buffer { return &buffer{ids: newIDCipher(), entries: make([]Entry, n)} }

func (b *buffer) add(e Entry) {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	b.mu.Lock()
	b.last++
	e.Seq = b.last
	e.ID = idOf(b.ids, e.Seq)
	b.entries[(e.Seq-1)%uint64(len(b.entries))] = e
	ch := b.notify
	b.notify = nil
	b.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

// read returns the page q asks for, and when it is empty a channel
// closed by the next add.
func (b *buffer) read(q Query) (Page, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := Page{Boot: Boot, Entries: []Entry{}, Last: b.last}
	n := uint64(len(b.entries))
	oldest := uint64(1)
	if b.last > n {
		oldest = b.last - n + 1
	}
	start := max(q.After+1, oldest)
	if start <= b.last {
		full := func() bool { return q.Limit > 0 && len(p.Entries) >= q.Limit }
		keep := func(e *Entry) bool { return q.Host == "" || strings.EqualFold(e.Host, q.Host) }
		if q.Host == "" {
			size := b.last - start + 1
			if q.Limit > 0 {
				size = min(size, uint64(q.Limit))
			}
			p.Entries = make([]Entry, 0, size)
		}
		if q.Newest {
			for s := b.last; s >= start && !full(); s-- {
				if e := &b.entries[(s-1)%n]; keep(e) {
					p.Entries = append(p.Entries, e.light())
				}
			}
			slices.Reverse(p.Entries)
		} else {
			for s := start; s <= b.last && !full(); s++ {
				if e := &b.entries[(s-1)%n]; keep(e) {
					p.Entries = append(p.Entries, e.light())
				}
			}
		}
	}
	if len(p.Entries) > 0 {
		return p, nil
	}
	if b.notify == nil {
		b.notify = make(chan struct{})
	}
	return p, b.notify
}

// light is e as lists have it: without its detail.
func (e *Entry) light() Entry {
	c := *e
	c.Detail = nil
	return c
}

// Get returns the entry named id, detail included; false when the ring
// no longer holds it (5000 newer ones came, or the agent restarted) or
// never did.
func Get(id string) (Entry, bool) { return ring.get(id) }

func (b *buffer) get(id string) (Entry, bool) {
	seq, ok := seqOf(b.ids, id)
	if !ok {
		return Entry{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	n := uint64(len(b.entries))
	if seq == 0 || seq > b.last || (b.last > n && seq <= b.last-n) {
		return Entry{}, false
	}
	e := b.entries[(seq-1)%n]
	// base64 decoding is lenient with an id's last bits: only the id
	// itself, not another spelling of it, names the entry.
	if e.ID != id {
		return Entry{}, false
	}
	return e, true
}

func (b *buffer) since(ctx context.Context, after uint64, limit int, wait time.Duration) Page {
	return b.query(ctx, Query{After: after, Limit: limit, Wait: wait})
}

func (b *buffer) query(ctx context.Context, q Query) Page {
	p, ch := b.read(q)
	if ch == nil || q.Wait <= 0 {
		return p
	}
	t := time.NewTimer(q.Wait)
	defer t.Stop()
	for {
		select {
		case <-ch:
		case <-ctx.Done():
			return p
		case <-t.C:
			return p
		}
		if p, ch = b.read(q); ch == nil {
			return p
		}
	}
}

// Stats is what the log holds now.
type Stats struct {
	Held     int       `json:"held"`     // entries kept
	Capacity int       `json:"capacity"` // the most it keeps
	Total    uint64    `json:"total"`    // entries recorded since the agent started
	Oldest   time.Time `json:"oldest,omitzero"`
}

// Snapshot says how full the log is.
func Snapshot() Stats { return ring.stats() }

func (b *buffer) stats() Stats {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := uint64(len(b.entries))
	s := Stats{Held: int(min(b.last, n)), Capacity: len(b.entries), Total: b.last}
	if b.last > 0 {
		oldest := uint64(1)
		if b.last > n {
			oldest = b.last - n + 1
		}
		s.Oldest = b.entries[(oldest-1)%n].Time
	}
	return s
}
