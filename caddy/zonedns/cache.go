package zonedns

import (
	"container/list"
	"strings"
	"sync"
	"time"

	"codeberg.org/miekg/dns"
	"codeberg.org/miekg/dns/dnsutil"
)

// cache keeps forwarded answers until their TTL runs out, evicting the
// least recently used entry when full.
type cache struct {
	mu    sync.Mutex
	size  int
	ll    *list.List
	items map[string]*list.Element
	now   func() time.Time
}

type cacheEntry struct {
	key     string
	msg     *dns.Msg
	server  string // the DNS server that answered
	stored  time.Time
	expires time.Time
}

// newCache returns nil (no caching) for a size of zero or less.
func newCache(size int) *cache {
	if size <= 0 {
		return nil
	}
	return &cache{size: size, ll: list.New(), items: map[string]*list.Element{}, now: time.Now}
}

func cacheKey(q dns.RR, do bool) string {
	var b strings.Builder
	b.WriteString(strings.ToLower(q.Header().Name))
	b.WriteByte('/')
	b.WriteString(dnsutil.TypeToString(dns.RRToType(q)))
	b.WriteByte('/')
	b.WriteString(dnsutil.ClassToString(q.Header().Class))
	if do {
		b.WriteString("/do")
	}
	return b.String()
}

// get returns a copy of the cached answer with TTLs reduced by the time
// spent in the cache.
func (c *cache) get(key string) *dns.Msg {
	m, _ := c.lookup(key)
	return m
}

// lookup is get, with the name of the server that gave the answer.
func (c *cache) lookup(key string) (*dns.Msg, string) {
	if c == nil {
		return nil, ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.items[key]
	if !ok {
		return nil, ""
	}
	e := el.Value.(*cacheEntry)
	now := c.now()
	if !now.Before(e.expires) {
		c.ll.Remove(el)
		delete(c.items, key)
		return nil, ""
	}
	c.ll.MoveToFront(el)
	m := cloneMsg(e.msg)
	elapsed := uint32(now.Sub(e.stored) / time.Second)
	for _, section := range [][]dns.RR{m.Answer, m.Ns, m.Extra} {
		for _, rr := range section {
			h := rr.Header()
			h.TTL -= min(h.TTL, elapsed)
		}
	}
	return m, e.server
}

// put stores an answer if it is cacheable: NOERROR or NXDOMAIN, not
// truncated, with a positive TTL (for negative answers, the SOA's minimum).
func (c *cache) put(key string, m *dns.Msg) { c.store(key, m, "") }

// store is put, remembering which server answered.
func (c *cache) store(key string, m *dns.Msg, server string) {
	if c == nil || m.Truncated {
		return
	}
	ttl, ok := msgTTL(m)
	if !ok || ttl == 0 {
		return
	}
	d := time.Duration(ttl) * time.Second
	if d > maxCacheTTL {
		d = maxCacheTTL
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.items[key]; ok {
		c.ll.Remove(el)
		delete(c.items, key)
	}
	el := c.ll.PushFront(&cacheEntry{key: key, msg: cloneMsg(m), server: server, stored: now, expires: now.Add(d)})
	c.items[key] = el
	for c.ll.Len() > c.size {
		last := c.ll.Back()
		c.ll.Remove(last)
		delete(c.items, last.Value.(*cacheEntry).key)
	}
}

func (c *cache) len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ll.Len()
}

// msgTTL is the smallest TTL of the answer section, or, for an empty answer,
// the negative TTL from the SOA in the authority section (RFC 2308).
func msgTTL(m *dns.Msg) (uint32, bool) {
	switch m.Rcode {
	case dns.RcodeSuccess, dns.RcodeNameError:
	default:
		return 0, false
	}
	if len(m.Answer) > 0 {
		minTTL := m.Answer[0].Header().TTL
		for _, rr := range m.Answer[1:] {
			minTTL = min(minTTL, rr.Header().TTL)
		}
		return minTTL, true
	}
	for _, rr := range m.Ns {
		if soa, ok := rr.(*dns.SOA); ok {
			return min(soa.Hdr.TTL, soa.Minttl), true
		}
	}
	return 0, false
}

// cloneMsg deep-copies m's header and sections, without its wire data and
// EDNS options. Msg.Copy shares the records, and cached records have their
// TTLs rewritten.
func cloneMsg(m *dns.Msg) *dns.Msg {
	c := m.Copy()
	c.Data = nil
	c.Pseudo = nil
	c.Question = cloneRRs(m.Question)
	c.Answer = cloneRRs(m.Answer)
	c.Ns = cloneRRs(m.Ns)
	c.Extra = cloneRRs(m.Extra)
	return c
}

func cloneRRs(rrs []dns.RR) []dns.RR {
	if rrs == nil {
		return nil
	}
	out := make([]dns.RR, len(rrs))
	for i, rr := range rrs {
		out[i] = rr.Clone()
	}
	return out
}
