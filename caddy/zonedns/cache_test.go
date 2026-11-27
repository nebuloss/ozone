package zonedns

import (
	"net"
	"net/netip"
	"testing"
	"time"

	"codeberg.org/miekg/dns"
	"codeberg.org/miekg/dns/dnsutil"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func answer(t *testing.T, rcode uint16, rrs ...string) *dns.Msg {
	t.Helper()
	m := dnsutil.SetQuestion(new(dns.Msg), "q.example.", dns.TypeA)
	m.Response = true
	m.Rcode = rcode
	for _, s := range rrs {
		rr := mustRR(t, s)
		if _, ok := rr.(*dns.SOA); ok {
			m.Ns = append(m.Ns, rr)
		} else {
			m.Answer = append(m.Answer, rr)
		}
	}
	return m
}

func TestCacheTTL(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	c := newCache(8)
	c.now = clk.now

	c.put("k", answer(t, dns.RcodeSuccess, "q.example. 100 IN A 10.0.0.1", "q.example. 50 IN A 10.0.0.2"))
	clk.advance(20 * time.Second)
	m := c.get("k")
	if m == nil {
		t.Fatal("entry missing")
	}
	if got := m.Answer[0].Header().TTL; got != 80 {
		t.Errorf("TTL after 20s = %d, want 80", got)
	}
	m.Answer[0].Header().TTL = 999
	if again := c.get("k"); again.Answer[0].Header().TTL != 80 {
		t.Error("get returned a shared message")
	}

	// The entry lives as long as the smallest TTL.
	clk.advance(30 * time.Second)
	if c.get("k") != nil {
		t.Error("entry outlived its smallest TTL")
	}
	if c.len() != 0 {
		t.Errorf("expired entry kept, len = %d", c.len())
	}
}

func TestCacheNegativeAndUncacheable(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	c := newCache(8)
	c.now = clk.now

	c.put("nx", answer(t, dns.RcodeNameError, "example. 3600 IN SOA ns.example. h.example. 1 2 3 4 30"))
	clk.advance(29 * time.Second)
	if c.get("nx") == nil {
		t.Error("NXDOMAIN not cached for the SOA minimum")
	}
	clk.advance(time.Second)
	if c.get("nx") != nil {
		t.Error("NXDOMAIN cached past the SOA minimum")
	}

	c.put("servfail", answer(t, dns.RcodeServerFailure))
	c.put("nosoa", answer(t, dns.RcodeSuccess))
	c.put("zero", answer(t, dns.RcodeSuccess, "q.example. 0 IN A 10.0.0.1"))
	tc := answer(t, dns.RcodeSuccess, "q.example. 60 IN A 10.0.0.1")
	tc.Truncated = true
	c.put("tc", tc)
	if c.len() != 0 {
		t.Errorf("uncacheable answers stored, len = %d", c.len())
	}
}

func TestCacheCapsTTL(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	c := newCache(8)
	c.now = clk.now
	c.put("k", answer(t, dns.RcodeSuccess, "q.example. 86400 IN A 10.0.0.1"))
	clk.advance(maxCacheTTL)
	if c.get("k") != nil {
		t.Error("entry outlived maxCacheTTL")
	}
}

func TestCacheLRU(t *testing.T) {
	c := newCache(2)
	msg := answer(t, dns.RcodeSuccess, "q.example. 60 IN A 10.0.0.1")
	c.put("a", msg)
	c.put("b", msg)
	c.get("a") // a is now the most recent
	c.put("c", msg)
	if c.get("b") != nil {
		t.Error("least recently used entry not evicted")
	}
	if c.get("a") == nil || c.get("c") == nil {
		t.Error("recent entries evicted")
	}
}

func TestCacheDisabled(t *testing.T) {
	var c *cache = newCache(-1)
	c.put("k", answer(t, dns.RcodeSuccess, "q.example. 60 IN A 10.0.0.1"))
	if c.get("k") != nil || c.len() != 0 {
		t.Error("disabled cache stored an answer")
	}
}

func TestCacheKey(t *testing.T) {
	q := &dns.AAAA{Hdr: dns.Header{Name: "Q.Example.", Class: dns.ClassINET}}
	if got := cacheKey(q, false); got != "q.example./AAAA/IN" {
		t.Errorf("cacheKey = %q", got)
	}
	if cacheKey(q, true) == cacheKey(q, false) {
		t.Error("DO bit not part of the key")
	}
}

func TestACL(t *testing.T) {
	a, err := newACL([]string{"10.0.10.0/24", " 192.168.1.5 ", "2001:db8::/32", "10.5.20.7/16"})
	if err != nil {
		t.Fatal(err)
	}
	for s, want := range map[string]bool{
		"10.0.10.0":        true,
		"10.0.10.255":      true,
		"10.0.11.1":        false,
		"192.168.1.5":      true,
		"192.168.1.6":      false,
		"10.5.99.1":        true, // 10.5.20.7/16 is masked to 10.5.0.0/16
		"10.1.0.0":         false,
		"2001:db8::53":     true,
		"2001:db9::1":      false,
		"::ffff:10.0.10.1": true, // v4-mapped is unmapped first
		"::ffff:8.8.8.8":   false,
		"127.0.0.1":        true,
		"::1":              true,
		"::ffff:127.0.0.1": true,
		"8.8.8.8":          false,
		"fe80::1":          false,
	} {
		if got := a.allowed(netip.MustParseAddr(s)); got != want {
			t.Errorf("allowed(%s) = %v, want %v", s, got, want)
		}
	}

	for _, bad := range []string{"10.0.0.0/33", "host.example", ""} {
		if _, err := newACL([]string{bad}); err == nil {
			t.Errorf("newACL(%q) accepted", bad)
		}
	}
}

func TestClientAddr(t *testing.T) {
	want := netip.MustParseAddr("10.0.0.5")
	for _, a := range []net.Addr{
		&net.UDPAddr{IP: net.ParseIP("10.0.0.5"), Port: 1234},
		&net.TCPAddr{IP: net.ParseIP("::ffff:10.0.0.5"), Port: 1234},
	} {
		if got := clientAddr(a); got != want {
			t.Errorf("clientAddr(%v) = %v", a, got)
		}
	}
	if got := clientAddr(fakeAddr("10.0.0.5:53")); got != want {
		t.Errorf("clientAddr from string = %v", got)
	}
	if got := clientAddr(fakeAddr("garbage")); got.IsValid() {
		t.Errorf("clientAddr(garbage) = %v", got)
	}
}

type fakeAddr string

func (fakeAddr) Network() string  { return "test" }
func (a fakeAddr) String() string { return string(a) }

func TestLimiter(t *testing.T) {
	clk := &fakeClock{t: time.Unix(1000, 0)}
	l := newLimiter(5) // burst 10
	l.now = clk.now
	a := netip.MustParseAddr("10.0.0.1")
	b := netip.MustParseAddr("10.0.0.2")

	for i := range 10 {
		if !l.allow(a) {
			t.Fatalf("query %d refused within the burst", i)
		}
	}
	if l.allow(a) {
		t.Error("query beyond the burst allowed")
	}
	if !l.allow(b) {
		t.Error("another client limited")
	}
	clk.advance(time.Second)
	if !l.allow(a) {
		t.Error("tokens not refilled")
	}

	clk.advance(2 * time.Minute)
	l.allow(b)
	if _, ok := l.clients[a]; ok {
		t.Error("idle client not swept")
	}

	var off *limiter = newLimiter(0)
	if off != nil || !off.allow(a) {
		t.Error("disabled limiter limits")
	}
}
