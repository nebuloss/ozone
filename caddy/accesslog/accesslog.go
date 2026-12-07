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
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// Capacity is how many entries the ring keeps.
const Capacity = 5000

// Entry is one HTTP request or DNS query.
type Entry struct {
	Seq        uint64    `json:"seq"`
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

// Add records e. It assigns e.Seq, stamps e.Time when zero and wakes the
// readers waiting in Since. It never blocks on readers.
func Add(e Entry) { ring.add(e) }

// Since returns the entries after Seq after, oldest first, at most limit
// (limit <= 0 means all). When after is older than the ring's oldest
// entry, it starts from the oldest one. When there is none and wait > 0,
// it waits for one until wait elapses or ctx is done.
func Since(ctx context.Context, after uint64, limit int, wait time.Duration) Page {
	return ring.since(ctx, after, limit, wait)
}

type buffer struct {
	mu      sync.Mutex
	entries []Entry
	last    uint64        // the newest Seq, 0 if none yet
	notify  chan struct{} // closed by the next add; nil when nobody waits
}

func newBuffer(n int) *buffer { return &buffer{entries: make([]Entry, n)} }

func (b *buffer) add(e Entry) {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	b.mu.Lock()
	b.last++
	e.Seq = b.last
	b.entries[(e.Seq-1)%uint64(len(b.entries))] = e
	ch := b.notify
	b.notify = nil
	b.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

// read returns the page after after, and when it is empty a channel
// closed by the next add.
func (b *buffer) read(after uint64, limit int) (Page, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p := Page{Boot: Boot, Entries: []Entry{}, Last: b.last}
	n := uint64(len(b.entries))
	oldest := uint64(1)
	if b.last > n {
		oldest = b.last - n + 1
	}
	start := max(after+1, oldest)
	if start > b.last {
		if b.notify == nil {
			b.notify = make(chan struct{})
		}
		return p, b.notify
	}
	end := b.last
	if limit > 0 && end-start+1 > uint64(limit) {
		end = start + uint64(limit) - 1
	}
	p.Entries = make([]Entry, 0, end-start+1)
	for s := start; s <= end; s++ {
		p.Entries = append(p.Entries, b.entries[(s-1)%n])
	}
	return p, nil
}

func (b *buffer) since(ctx context.Context, after uint64, limit int, wait time.Duration) Page {
	p, ch := b.read(after, limit)
	if ch == nil || wait <= 0 {
		return p
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	for {
		select {
		case <-ch:
		case <-ctx.Done():
			return p
		case <-t.C:
			return p
		}
		if p, ch = b.read(after, limit); ch == nil {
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
