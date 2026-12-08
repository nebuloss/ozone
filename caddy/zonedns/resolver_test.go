package zonedns

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"

	"codeberg.org/miekg/dns"
	"codeberg.org/miekg/dns/dnsutil"
	"codeberg.org/miekg/dns/rdata"
	"go.uber.org/zap"

	"github.com/nebuloss/ozone/caddy/accesslog"
)

// fakeExchanger answers from a per-upstream function and records calls.
type fakeExchanger struct {
	mu      sync.Mutex
	answers map[string]func(req *dns.Msg) (*dns.Msg, error) // key: upstream addr
	calls   []string
}

func (f *fakeExchanger) exchange(_ context.Context, u upstream, req *dns.Msg) (*dns.Msg, error) {
	f.mu.Lock()
	f.calls = append(f.calls, u.addr)
	fn := f.answers[u.addr]
	f.mu.Unlock()
	if fn == nil {
		return nil, errors.New("unreachable")
	}
	return fn(req)
}

// upstreamReply starts an upstream's answer to req.
func upstreamReply(req *dns.Msg, rcode uint16) *dns.Msg {
	m := new(dns.Msg)
	m.ID = req.ID
	m.Response = true
	m.RecursionDesired = req.RecursionDesired
	m.RecursionAvailable = true
	m.Rcode = rcode
	m.Question = req.Question
	m.UDPSize = 1232
	return m
}

func upstreamA(ip string) func(*dns.Msg) (*dns.Msg, error) {
	return func(req *dns.Msg) (*dns.Msg, error) {
		m := upstreamReply(req, dns.RcodeSuccess)
		rr, err := dns.New(req.Question[0].Header().Name + " 300 IN A " + ip)
		if err != nil {
			return nil, err
		}
		m.Answer = []dns.RR{rr}
		return m, nil
	}
}

func upstreamRcode(rcode uint16) func(*dns.Msg) (*dns.Msg, error) {
	return func(req *dns.Msg) (*dns.Msg, error) {
		return upstreamReply(req, rcode), nil
	}
}

var (
	lan    = netip.MustParseAddr("10.0.10.5")
	public = netip.MustParseAddr("203.0.113.9")
)

// newTestResolver owns example. (authoritative) and pub.example.
// (explicit), forwards corp. to server "corp" and priv.corp. to "priv"
// (no fallback), and defaults to "quad9" (9.9.9.9).
func newTestResolver(t *testing.T, ex *fakeExchanger) *resolver {
	t.Helper()
	zones, err := buildZones([]Zone{{Name: "example."}, {Name: "pub.example.", Mode: ModeExplicit}})
	if err != nil {
		t.Fatal(err)
	}
	servers, err := buildServers([]Server{
		{Name: "quad9", Upstreams: []Upstream{{Addr: "9.9.9.9"}}},
		{Name: "corp", Names: []string{"corp."}, Upstreams: []Upstream{{Addr: "10.1.0.1"}, {Addr: "10.1.0.2"}}},
		{Name: "priv", Names: []string{"priv.corp."}, Upstreams: []Upstream{{Addr: "10.1.0.3"}}, NoFallback: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	acl, err := newACL([]string{"10.0.10.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	tb := newTable()
	for _, s := range []string{
		"vault.example. 60 IN A 10.0.10.1",
		"vault.example. 60 IN AAAA 2001:db8::1",
		"alias.example. 60 IN CNAME vault.example.",
		"*.dev.example. 60 IN A 10.0.10.2",
		"deep.svc.example. 60 IN A 10.0.10.3",
		"own.pub.example. 60 IN A 10.0.10.4",
	} {
		rr := mustRR(t, s)
		tb.add(rr.Header().Name, rr)
	}
	return &resolver{
		table:     tb,
		zones:     zones,
		servers:   servers,
		exchanger: ex,
		cache:     newCache(64),
		acl:       acl,
		limiter:   newLimiter(-1),
		stats:     newStats(),
		logger:    zap.NewNop(),
		serial:    42,
	}
}

func query(name string, qtype uint16) *dns.Msg {
	return dnsutil.SetQuestion(new(dns.Msg), name, qtype)
}

func answers(m *dns.Msg) []string {
	var out []string
	for _, rr := range m.Answer {
		f := strings.Fields(rr.String())
		out = append(out, f[0]+" "+f[3]+" "+strings.Join(f[4:], " "))
	}
	return out
}

func TestResolveOwned(t *testing.T) {
	r := newTestResolver(t, &fakeExchanger{})
	tests := []struct {
		name    string
		qtype   uint16
		rcode   uint16
		result  string
		answers string
		soa     bool
	}{
		{"vault.example.", dns.TypeA, dns.RcodeSuccess, resultLocal, "vault.example. A 10.0.10.1", false},
		{"VAULT.Example.", dns.TypeAAAA, dns.RcodeSuccess, resultLocal, "VAULT.Example. AAAA 2001:db8::1", false},
		{"alias.example.", dns.TypeA, dns.RcodeSuccess, resultLocal, "alias.example. CNAME vault.example.|vault.example. A 10.0.10.1", false},
		{"x.dev.example.", dns.TypeA, dns.RcodeSuccess, resultLocal, "x.dev.example. A 10.0.10.2", false},
		{"vault.example.", dns.TypeMX, dns.RcodeSuccess, resultNoData, "", true},
		{"svc.example.", dns.TypeA, dns.RcodeSuccess, resultNoData, "", true}, // empty non-terminal
		{"dev.example.", dns.TypeA, dns.RcodeSuccess, resultNoData, "", true},
		{"nope.example.", dns.TypeA, dns.RcodeNameError, resultNXDomain, "", true},
		{"a.b.dev.example.", dns.TypeA, dns.RcodeNameError, resultNXDomain, "", true},
		{"example.", dns.TypeSOA, dns.RcodeSuccess, resultLocal, "example. SOA ns.example. hostmaster.example. 42 3600 600 86400 60", false},
		{"example.", dns.TypeA, dns.RcodeSuccess, resultNoData, "", true},
		{"own.pub.example.", dns.TypeA, dns.RcodeSuccess, resultLocal, "own.pub.example. A 10.0.10.4", false},
	}
	for _, tt := range tests {
		resp, result, _ := r.resolve(context.Background(), lan, query(tt.name, tt.qtype))
		if resp.Rcode != tt.rcode || result != tt.result {
			t.Errorf("%s %s: rcode %s result %s, want %s %s", tt.name, dns.TypeToString[tt.qtype],
				dns.RcodeToString[resp.Rcode], result, dns.RcodeToString[tt.rcode], tt.result)
			continue
		}
		if got := strings.Join(answers(resp), "|"); got != tt.answers {
			t.Errorf("%s %s: answers %q, want %q", tt.name, dns.TypeToString[tt.qtype], got, tt.answers)
		}
		if !resp.Authoritative {
			t.Errorf("%s: owned answer not authoritative", tt.name)
		}
		if gotSOA := len(resp.Ns) == 1 && dns.RRToType(resp.Ns[0]) == dns.TypeSOA; gotSOA != tt.soa {
			t.Errorf("%s %s: authority %v, want SOA %v", tt.name, dns.TypeToString[tt.qtype], resp.Ns, tt.soa)
		}
	}
}

func TestResolveForwarding(t *testing.T) {
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){
		"10.1.0.2:53": upstreamA("10.1.9.9"),
		"9.9.9.9:53":  upstreamA("192.0.2.1"),
	}}
	r := newTestResolver(t, ex)

	// corp.: first upstream unreachable, second answers.
	resp, result, _ := r.resolve(context.Background(), lan, query("host.corp.", dns.TypeA))
	if result != resultForwarded || strings.Join(answers(resp), "|") != "host.corp. A 10.1.9.9" {
		t.Fatalf("corp.: %s %v", result, answers(resp))
	}
	if resp.Authoritative || !resp.RecursionAvailable {
		t.Error("forwarded answer flags wrong")
	}
	if got := strings.Join(ex.calls, ","); got != "10.1.0.1:53,10.1.0.2:53" {
		t.Errorf("calls %s", got)
	}

	// Forwarded names are never cached: asked again, asked again upstream.
	ex.calls = nil
	if _, result, _ = r.resolve(context.Background(), lan, query("host.corp.", dns.TypeA)); result != resultForwarded || len(ex.calls) == 0 {
		t.Errorf("forwarder answer served from the cache: %s %v", result, ex.calls)
	}

	// The explicit zone forwards names it does not own.
	resp, result, _ = r.resolve(context.Background(), lan, query("www.pub.example.", dns.TypeA))
	if result != resultForwarded || strings.Join(answers(resp), "|") != "www.pub.example. A 192.0.2.1" {
		t.Errorf("explicit zone: %s %v", result, answers(resp))
	}

	// Anything else goes to the defaults, and is cached.
	resp, result, _ = r.resolve(context.Background(), lan, query("example.org.", dns.TypeA))
	if result != resultForwarded || len(resp.Answer) != 1 {
		t.Errorf("default: %s %v", result, answers(resp))
	}
	ex.calls = nil
	q := query("EXAMPLE.org.", dns.TypeA)
	resp, result, _ = r.resolve(context.Background(), lan, q)
	if result != resultCache || len(ex.calls) != 0 || resp.ID != q.ID || resp.Question[0].Header().Name != "EXAMPLE.org." {
		t.Errorf("cache: result %s calls %v id %d/%d q %v", result, ex.calls, resp.ID, q.ID, resp.Question)
	}
	if resp.UDPSize != 0 {
		t.Errorf("EDNS added for a client without it: udp %d", resp.UDPSize)
	}
}

func TestResolveFallback(t *testing.T) {
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){
		"10.1.0.1:53": upstreamRcode(dns.RcodeServerFailure),
		"10.1.0.3:53": upstreamRcode(dns.RcodeRefused),
		"9.9.9.9:53":  upstreamA("192.0.2.1"),
	}}
	r := newTestResolver(t, ex)

	// corp. falls back to the defaults once both its upstreams fail.
	_, result, _ := r.resolve(context.Background(), lan, query("host.corp.", dns.TypeA))
	if result != resultForwarded {
		t.Errorf("corp. fallback: %s", result)
	}
	if got := strings.Join(ex.calls, ","); got != "10.1.0.1:53,10.1.0.2:53,9.9.9.9:53" {
		t.Errorf("calls %s", got)
	}

	// priv.corp. never reaches the defaults.
	ex.calls = nil
	resp, result, _ := r.resolve(context.Background(), lan, query("db.priv.corp.", dns.TypeA))
	if result != resultUpstream || resp.Rcode != dns.RcodeServerFailure {
		t.Errorf("priv.corp.: %s %s", result, dns.RcodeToString[resp.Rcode])
	}
	if got := strings.Join(ex.calls, ","); got != "10.1.0.3:53" {
		t.Errorf("priv.corp. leaked to %s", got)
	}

	snap := r.stats.snapshot()
	if got := countOf(snap.UpstreamFailures, "corp"); got != 1 {
		t.Errorf("corp. failures counted %d: %+v", got, snap.UpstreamFailures)
	}
	if got := countOf(snap.UpstreamFailures, "priv"); got != 1 {
		t.Errorf("priv.corp. failures counted %d: %+v", got, snap.UpstreamFailures)
	}
}

func TestResolveNXDomainIsFinal(t *testing.T) {
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){
		"10.1.0.1:53": upstreamRcode(dns.RcodeNameError),
		"9.9.9.9:53":  upstreamA("192.0.2.1"),
	}}
	r := newTestResolver(t, ex)
	resp, _, _ := r.resolve(context.Background(), lan, query("gone.corp.", dns.TypeA))
	if resp.Rcode != dns.RcodeNameError || len(ex.calls) != 1 {
		t.Errorf("NXDOMAIN not final: %s after %v", dns.RcodeToString[resp.Rcode], ex.calls)
	}
}

func TestResolveRefusals(t *testing.T) {
	r := newTestResolver(t, &fakeExchanger{})

	resp, result, _ := r.resolve(context.Background(), public, query("vault.example.", dns.TypeA))
	if resp.Rcode != dns.RcodeRefused || result != resultRefused {
		t.Errorf("outside client: %s %s", dns.RcodeToString[resp.Rcode], result)
	}

	r.servers.defaults = nil
	resp, result, _ = r.resolve(context.Background(), lan, query("example.org.", dns.TypeA))
	if resp.Rcode != dns.RcodeRefused || result != resultRefused {
		t.Errorf("nowhere to forward: %s %s", dns.RcodeToString[resp.Rcode], result)
	}

	chaos := query("version.bind.", dns.TypeTXT)
	chaos.Question[0].Header().Class = dns.ClassCHAOS
	if resp, _, _ := r.resolve(context.Background(), lan, chaos); resp.Rcode != dns.RcodeRefused {
		t.Errorf("CHAOS: %s", dns.RcodeToString[resp.Rcode])
	}

	notify := query("example.", dns.TypeSOA)
	notify.Opcode = dns.OpcodeNotify
	if resp, result, _ := r.resolve(context.Background(), lan, notify); resp.Rcode != dns.RcodeNotImplemented || result != resultBad {
		t.Errorf("NOTIFY: %s %s", dns.RcodeToString[resp.Rcode], result)
	}

	empty := new(dns.Msg)
	empty.ID = 7
	if resp, result, _ := r.resolve(context.Background(), lan, empty); resp.Rcode != dns.RcodeFormatError || result != resultBad {
		t.Errorf("no question: %s %s", dns.RcodeToString[resp.Rcode], result)
	}

	r.limiter = newLimiter(1) // burst 2
	for range 2 {
		r.resolve(context.Background(), lan, query("vault.example.", dns.TypeA))
	}
	if _, result, _ := r.resolve(context.Background(), lan, query("vault.example.", dns.TypeA)); result != resultLimited {
		t.Errorf("over the limit: %s", result)
	}
}

func TestResolveEDNS(t *testing.T) {
	r := newTestResolver(t, &fakeExchanger{})
	q := query("vault.example.", dns.TypeA)
	q.UDPSize, q.Security = 4096, true
	resp, _, _ := r.resolve(context.Background(), lan, q)
	if resp.UDPSize != ednsSize || !resp.Security {
		t.Errorf("EDNS answer: udp %d do %v", resp.UDPSize, resp.Security)
	}
	resp, _, _ = r.resolve(context.Background(), lan, query("vault.example.", dns.TypeA))
	if resp.UDPSize != 0 || resp.Security {
		t.Error("EDNS added for a client without it")
	}

	// The upstream query always advertises EDNS and keeps the DO bit.
	var sent *dns.Msg
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){
		"9.9.9.9:53": func(req *dns.Msg) (*dns.Msg, error) { sent = req; return upstreamA("192.0.2.1")(req) },
	}}
	r = newTestResolver(t, ex)
	q = query("example.org.", dns.TypeA)
	q.Security = true
	q.UDPSize = 4096
	r.resolve(context.Background(), lan, q)
	if sent == nil || sent.UDPSize != ednsSize || !sent.Security || sent.ID == q.ID {
		t.Errorf("upstream query: %+v", sent)
	}
}

// recorder is a dns.ResponseWriter that keeps the bytes written. Not
// being a UDP socket, it gets the TCP framing: a two-byte length first.
type recorder struct {
	local, remote net.Addr
	data          []byte
}

func (w *recorder) LocalAddr() net.Addr         { return w.local }
func (w *recorder) RemoteAddr() net.Addr        { return w.remote }
func (w *recorder) Conn() net.Conn              { return nil }
func (w *recorder) Session() *dns.Session       { return nil }
func (w *recorder) Write(b []byte) (int, error) { w.data = append(w.data, b...); return len(b), nil }
func (w *recorder) Close() error                { return nil }
func (w *recorder) Hijack()                     {}

func (w *recorder) msg(t *testing.T) *dns.Msg {
	t.Helper()
	if len(w.data) < 2 || int(w.data[0])<<8|int(w.data[1]) != len(w.data)-2 {
		t.Fatalf("bad framing: %d bytes", len(w.data))
	}
	m := &dns.Msg{Data: w.data[2:]}
	if err := m.Unpack(); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestServeDNSTruncatesUDP(t *testing.T) {
	big := func(req *dns.Msg) (*dns.Msg, error) {
		m := upstreamReply(req, dns.RcodeSuccess)
		for i := range 60 {
			rr, _ := dns.New(req.Question[0].Header().Name + " 300 IN A 192.0.2." + strconv.Itoa(i+1))
			m.Answer = append(m.Answer, rr)
		}
		return m, nil
	}
	r := newTestResolver(t, &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){"9.9.9.9:53": big}})
	client := &net.UDPAddr{IP: net.ParseIP("10.0.10.5"), Port: 5353}

	q := query("many.example.org.", dns.TypeA)
	udp := &recorder{local: &net.UDPAddr{IP: net.ParseIP("10.0.10.1"), Port: 53}, remote: client}
	r.ServeDNS(context.Background(), udp, q)
	got := udp.msg(t)
	if !got.Truncated || len(got.Answer) != 0 || len(udp.data)-2 > dns.MinMsgSize || got.ID != q.ID {
		t.Errorf("udp answer: truncated %v, %d records, %d bytes", got.Truncated, len(got.Answer), len(udp.data)-2)
	}

	tcp := &recorder{local: &net.TCPAddr{IP: net.ParseIP("10.0.10.1"), Port: 53}, remote: &net.TCPAddr{IP: client.IP, Port: 5353}}
	r.ServeDNS(context.Background(), tcp, query("many.example.org.", dns.TypeA))
	got = tcp.msg(t)
	if got.Truncated || len(got.Answer) != 60 {
		t.Errorf("tcp answer: truncated %v, %d records", got.Truncated, len(got.Answer))
	}

	snap := r.stats.snapshot()
	if countOf(snap.Results, resultForwarded) != 1 || countOf(snap.Results, resultCache) != 1 {
		t.Errorf("results counted: %+v", snap.Results)
	}
}

func countOf(cs []Count, key string) uint64 {
	for _, c := range cs {
		if c.Key == key {
			return c.Value
		}
	}
	return 0
}

func TestLookup(t *testing.T) {
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){"9.9.9.9:53": upstreamA("192.0.2.1")}}
	a := &App{resolver: newTestResolver(t, ex)}
	got, err := a.Lookup(context.Background(), "Vault.Example", dns.TypeA)
	if err != nil || got.Rcode != "NOERROR" || got.Result != resultLocal || len(got.Values) != 1 || got.Values[0] != "10.0.10.1" {
		t.Errorf("owned: %+v %v", got, err)
	}
	got, _ = a.Lookup(context.Background(), "nope.example", dns.TypeA)
	if got.Rcode != "NXDOMAIN" || len(got.Values) != 0 {
		t.Errorf("missing: %+v", got)
	}
	got, _ = a.Lookup(context.Background(), "example.org", dns.TypeA)
	if got.Result != resultForwarded || got.Values[0] != "192.0.2.1" {
		t.Errorf("forwarded: %+v", got)
	}
	if _, err := new(App).Lookup(context.Background(), "x", dns.TypeA); err == nil {
		t.Error("unprovisioned app answered")
	}
}

// Each upstream of a server is asked on its own, and every answer is
// reported as it is: a REFUSED is not taken for a working upstream.
func TestLookupUpstream(t *testing.T) {
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){
		"10.1.0.1:53": upstreamRcode(dns.RcodeRefused),
		"10.1.0.2:53": upstreamA("10.1.9.9"),
	}}
	a := &App{resolver: newTestResolver(t, ex)}
	ctx := context.Background()
	got, err := a.LookupUpstream(ctx, "corp", "udp://10.1.0.1:53", "corp", dns.TypeSOA)
	if err != nil || got.Rcode != "REFUSED" || got.Upstream != "udp://10.1.0.1:53" || got.Error != "" {
		t.Errorf("refusing upstream: %+v %v", got, err)
	}
	got, err = a.LookupUpstream(ctx, "corp", "udp://10.1.0.2:53", "x.corp", dns.TypeA)
	if err != nil || got.Rcode != "NOERROR" || got.Result != resultForwarded || len(got.Values) != 1 || got.Values[0] != "10.1.9.9" {
		t.Errorf("second upstream: %+v %v", got, err)
	}
	if len(ex.calls) != 2 || ex.calls[1] != "10.1.0.2:53" {
		t.Errorf("asked %v, want each upstream once", ex.calls)
	}
	got, err = a.LookupUpstream(ctx, "priv", "udp://10.1.0.3:53", "priv.corp", dns.TypeSOA)
	if err != nil || got.Rcode != "" || got.Error == "" || got.Result != resultUpstream {
		t.Errorf("dead upstream: %+v %v", got, err)
	}
	if _, err := a.LookupUpstream(ctx, "corp", "tcp://10.1.0.1:53", "corp", dns.TypeSOA); !errors.Is(err, ErrUnknownUpstream) {
		t.Errorf("another protocol is another upstream: %v", err)
	}
	if _, err := a.LookupUpstream(ctx, "nope", "udp://10.1.0.1:53", "corp", dns.TypeSOA); !errors.Is(err, ErrUnknownServer) {
		t.Errorf("unknown server: %v", err)
	}
}

// The answer a client gets is its own: changing it (as ServeDNS does when
// it packs or truncates it) leaves the cached answer intact.
func TestCachedAnswerIsTheClients(t *testing.T) {
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){"9.9.9.9:53": upstreamA("192.0.2.1")}}
	r := newTestResolver(t, ex)
	for i := range 3 {
		resp, result, _ := r.resolve(context.Background(), lan, query("example.org.", dns.TypeA))
		if want := []string{resultForwarded, resultCache, resultCache}[i]; result != want || strings.Join(answers(resp), "|") != "example.org. A 192.0.2.1" {
			t.Fatalf("answer %d: %s %v", i, result, answers(resp))
		}
		resp.Answer[0].Header().TTL = 1
		resp.Answer[0].(*dns.A).A = rdata.A{Addr: netip.MustParseAddr("192.0.2.66")}
		resp.Answer = nil
	}
	if m := r.cache.get(cacheKey(query("example.org.", dns.TypeA).Question[0], false)); m == nil || m.Answer[0].Header().TTL < 299 {
		t.Errorf("cached answer changed: %v", m)
	}
}

func TestServeDNSLive(t *testing.T) {
	r := newTestResolver(t, &fakeExchanger{})
	before := accesslog.Since(context.Background(), 0, 0, 0).Last
	w := &recorder{local: &net.TCPAddr{IP: net.ParseIP("10.0.10.1"), Port: 53}, remote: &net.TCPAddr{IP: net.ParseIP("10.0.10.5"), Port: 5353}}
	r.ServeDNS(context.Background(), w, query("Many.Example.ORG.", dns.TypeAAAA))
	var got []accesslog.Entry
	for _, e := range accesslog.Since(context.Background(), before, 0, 0).Entries {
		if e.Client == "10.0.10.5" {
			got = append(got, e)
		}
	}
	if len(got) != 1 {
		t.Fatalf("live entries: %+v", got)
	}
	e := got[0]
	if e.Kind != "dns" || e.Host != "many.example.org" || e.QType != "AAAA" || e.Result == "" || e.Rcode == "" || e.Time.IsZero() {
		t.Errorf("live entry: %+v", e)
	}
}

// liveEntry is the entry ServeDNS logged for client, with its detail.
func liveEntry(t *testing.T, before uint64, client string) accesslog.Entry {
	t.Helper()
	for _, e := range accesslog.Since(context.Background(), before, 0, 0).Entries {
		if e.Client == client {
			full, ok := accesslog.Get(e.ID)
			if !ok {
				t.Fatalf("entry %s not found by id", e.ID)
			}
			return full
		}
	}
	t.Fatalf("no live entry from %s", client)
	return accesslog.Entry{}
}

// The live log keeps the answer the client got: its records, capped,
// and whether it was truncated.
func TestServeDNSLiveAnswer(t *testing.T) {
	big := func(req *dns.Msg) (*dns.Msg, error) {
		m := upstreamReply(req, dns.RcodeSuccess)
		for i := range 30 {
			rr, _ := dns.New(req.Question[0].Header().Name + " 300 IN A 192.0.2." + strconv.Itoa(i+1))
			m.Answer = append(m.Answer, rr)
		}
		return m, nil
	}
	r := newTestResolver(t, &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){"9.9.9.9:53": big}})
	tcp := func(ip string) *recorder {
		return &recorder{local: &net.TCPAddr{IP: net.ParseIP("10.0.10.1"), Port: 53}, remote: &net.TCPAddr{IP: net.ParseIP(ip), Port: 5353}}
	}

	before := accesslog.Since(context.Background(), 0, 0, 0).Last
	r.ServeDNS(context.Background(), tcp("10.0.10.21"), query("alias.example.", dns.TypeA))
	e := liveEntry(t, before, "10.0.10.21")
	d := e.Detail
	if e.Rcode != "NOERROR" || d == nil || len(d.Answer) != 2 || d.AnswerOmitted != 0 || d.Truncated {
		t.Fatalf("owned answer: %+v %+v", e, d)
	}
	if got := d.Answer[0]; got != (accesslog.Record{Name: "alias.example.", Type: "CNAME", TTL: 60, Value: "vault.example."}) {
		t.Errorf("first record: %+v", got)
	}
	if got := d.Answer[1]; got.Type != "A" || got.Value != "10.0.10.1" || got.Name != "vault.example." {
		t.Errorf("second record: %+v", got)
	}

	before = accesslog.Since(context.Background(), 0, 0, 0).Last
	r.ServeDNS(context.Background(), tcp("10.0.10.22"), query("many.example.org.", dns.TypeA))
	d = liveEntry(t, before, "10.0.10.22").Detail
	if d == nil || len(d.Answer) != accesslog.MaxRecords || d.AnswerOmitted != 30-accesslog.MaxRecords || d.Answer[0].Value != "192.0.2.1" {
		t.Errorf("capped answer: %+v", d)
	}

	before = accesslog.Since(context.Background(), 0, 0, 0).Last
	udp := &recorder{local: &net.UDPAddr{IP: net.ParseIP("10.0.10.1"), Port: 53}, remote: &net.UDPAddr{IP: net.ParseIP("10.0.10.23"), Port: 5353}}
	r.ServeDNS(context.Background(), udp, query("many.example.org.", dns.TypeA))
	if d = liveEntry(t, before, "10.0.10.23").Detail; d == nil || !d.Truncated || len(d.Answer) != 0 {
		t.Errorf("truncated answer: %+v", d)
	}

	before = accesslog.Since(context.Background(), 0, 0, 0).Last
	r.ServeDNS(context.Background(), tcp("10.0.10.24"), query("nope.example.", dns.TypeA))
	if e := liveEntry(t, before, "10.0.10.24"); e.Rcode != "NXDOMAIN" || e.Detail != nil {
		t.Errorf("no answer: %+v %+v", e, e.Detail)
	}
}
