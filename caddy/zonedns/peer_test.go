package zonedns

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"io"
	"math/big"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"codeberg.org/miekg/dns"
)

// fakeUpstream is a DNS server over TCP, or TLS with a self-signed
// certificate for dns.test, on 127.0.0.1. It answers every A query with
// its address and counts connections, TLS resumptions and queries.
type fakeUpstream struct {
	ln    net.Listener
	addr  string
	roots *x509.CertPool // set for TLS
	ip    string

	closeAfterAnswer atomic.Bool // close each connection after one answer

	mu      sync.Mutex
	live    map[net.Conn]bool
	conns   int // accepted (and, for TLS, handshaken)
	resumed int // TLS handshakes that resumed a session
	queries int
}

func startFakeUpstream(t *testing.T, useTLS bool, ip string) *fakeUpstream {
	t.Helper()
	f := &fakeUpstream{ip: ip, live: map[net.Conn]bool{}}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if useTLS {
		cert, roots := selfSigned(t, "dns.test")
		f.roots = roots
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}})
	}
	f.ln, f.addr = ln, ln.Addr().String()
	go f.serve()
	t.Cleanup(f.stop)
	return f
}

func (f *fakeUpstream) stop() {
	_ = f.ln.Close()
	f.mu.Lock()
	defer f.mu.Unlock()
	for c := range f.live {
		_ = c.Close()
	}
}

func (f *fakeUpstream) serve() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		go f.handle(c)
	}
}

func (f *fakeUpstream) handle(c net.Conn) {
	defer c.Close()
	resumed := false
	if tc, ok := c.(*tls.Conn); ok {
		if err := tc.Handshake(); err != nil {
			return
		}
		resumed = tc.ConnectionState().DidResume
	}
	f.mu.Lock()
	f.live[c] = true
	f.conns++
	if resumed {
		f.resumed++
	}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.live, c)
		f.mu.Unlock()
	}()
	for {
		var l [2]byte
		if _, err := io.ReadFull(c, l[:]); err != nil {
			return
		}
		buf := make([]byte, binary.BigEndian.Uint16(l[:]))
		if _, err := io.ReadFull(c, buf); err != nil {
			return
		}
		req := &dns.Msg{Data: buf}
		if err := req.Unpack(); err != nil {
			return
		}
		f.mu.Lock()
		f.queries++
		f.mu.Unlock()
		resp, err := upstreamA(f.ip)(req)
		if err != nil {
			return
		}
		if err := resp.Pack(); err != nil {
			return
		}
		binary.BigEndian.PutUint16(l[:], uint16(len(resp.Data)))
		if _, err := c.Write(append(l[:], resp.Data...)); err != nil {
			return
		}
		if f.closeAfterAnswer.Load() {
			return
		}
	}
}

// counts returns connections accepted, resumed, queries and connections
// still open.
func (f *fakeUpstream) counts() (conns, resumed, queries, open int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.conns, f.resumed, f.queries, len(f.live)
}

// waitOpen waits for the server to see exactly n connections open.
func (f *fakeUpstream) waitOpen(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, _, _, open := f.counts()
		if open == n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d connections open at the upstream, want %d", open, n)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func selfSigned(t *testing.T, name string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		DNSNames:              []string{name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, roots
}

// peerFor builds u's peer, trusting f's certificate.
func peerFor(t *testing.T, f *fakeUpstream, u upstream) upstream {
	t.Helper()
	u.peer = newPeer(u)
	if u.peer.tlsConf != nil {
		u.peer.tlsConf.RootCAs = f.roots
	}
	t.Cleanup(func() { _ = u.peer.Destruct() })
	return u
}

func exchangeA(t *testing.T, ex exchanger, u upstream, name string) *dns.Msg {
	t.Helper()
	resp, err := ex.exchange(context.Background(), u, upstreamQuery(query(name, dns.TypeA)))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if len(resp.Answer) != 1 {
		t.Fatalf("%s: %v", name, resp.Answer)
	}
	return resp
}

// TestTLSConnectionReuse counts the handshakes of ten queries: one, where
// a new connection per query cost ten.
func TestTLSConnectionReuse(t *testing.T) {
	f := startFakeUpstream(t, true, "192.0.2.1")
	u := peerFor(t, f, upstream{proto: "tls", addr: f.addr, serverName: "dns.test"})
	ex := &netExchanger{timeout: 2 * time.Second}
	for range 10 {
		exchangeA(t, ex, u, "www.test.")
	}
	conns, _, queries, _ := f.counts()
	if conns != 1 || queries != 10 || u.peer.dials.Load() != 1 {
		t.Errorf("10 queries: %d handshakes, %d queries, %d dials; want 1, 10, 1", conns, queries, u.peer.dials.Load())
	}
	if n := u.peer.idleCount(); n != 1 {
		t.Errorf("%d idle connections, want 1", n)
	}

	// Without a peer (a fresh connection per query, as before), each
	// query is a handshake.
	for range 3 {
		once := upstream{proto: "tls", addr: f.addr, serverName: "dns.test"}
		once.peer = newPeer(once)
		once.peer.tlsConf.RootCAs = f.roots
		exchangeA(t, ex, once, "www.test.")
		_ = once.peer.Destruct()
	}
	if conns, _, _, _ := f.counts(); conns != 4 {
		t.Errorf("3 one-off queries: %d handshakes in all, want 4", conns)
	}

	// The kept connection expires; the next one resumes the TLS session.
	u.peer.mu.Lock()
	ic := u.peer.idle[0]
	u.peer.mu.Unlock()
	u.peer.expire(ic)
	f.waitOpen(t, 0)
	exchangeA(t, ex, u, "www.test.")
	conns, resumed, _, _ := f.counts()
	if conns != 5 || resumed != 1 {
		t.Errorf("after expiry: %d handshakes, %d resumed; want 5, 1", conns, resumed)
	}
}

// TestReusedConnectionClosedByServer: a kept connection the server closed
// fails, and the query is sent again on a new one, without an error.
func TestReusedConnectionClosedByServer(t *testing.T) {
	for _, useTLS := range []bool{false, true} {
		f := startFakeUpstream(t, useTLS, "192.0.2.2")
		f.closeAfterAnswer.Store(true)
		proto := "tcp"
		if useTLS {
			proto = "tls"
		}
		u := peerFor(t, f, upstream{proto: proto, addr: f.addr, serverName: "dns.test"})
		ex := &netExchanger{timeout: 2 * time.Second}
		exchangeA(t, ex, u, "a.test.")
		f.waitOpen(t, 0)
		exchangeA(t, ex, u, "b.test.")
		if conns, _, queries, _ := f.counts(); conns != 2 || queries != 2 || u.peer.dials.Load() != 2 {
			t.Errorf("%s: %d connections, %d queries, %d dials; want 2, 2, 2", proto, conns, queries, u.peer.dials.Load())
		}
	}
}

// TestConcurrentQueriesShareConnections runs queries in parallel: each
// connection carries one at a time, and only maxIdleConns are kept.
func TestConcurrentQueriesShareConnections(t *testing.T) {
	f := startFakeUpstream(t, true, "192.0.2.3")
	u := peerFor(t, f, upstream{proto: "tls", addr: f.addr, serverName: "dns.test"})
	ex := &netExchanger{timeout: 5 * time.Second}
	var wg sync.WaitGroup
	var failed atomic.Int32
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 25 {
				resp, err := ex.exchange(context.Background(), u, upstreamQuery(query("www.test.", dns.TypeA)))
				if err != nil || len(resp.Answer) != 1 {
					failed.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	conns, _, queries, _ := f.counts()
	if failed.Load() > 0 || queries != 400 {
		t.Fatalf("%d of 400 failed, %d answered", failed.Load(), queries)
	}
	// More than 16 is fine: a burst wider than maxIdleConns dials what
	// it needs and only maxIdleConns are kept. But far fewer than one per
	// query.
	if conns > 100 {
		t.Errorf("%d connections for 400 queries", conns)
	}
	if n := u.peer.idleCount(); n > maxIdleConns {
		t.Errorf("%d idle connections kept, want at most %d", n, maxIdleConns)
	}
	t.Logf("400 queries from 16 goroutines: %d TLS handshakes", conns)

	// Destruct closes them, and a connection handed back afterwards.
	_ = u.peer.Destruct()
	f.waitOpen(t, 0)
	c, err := net.Dial("tcp", f.addr)
	if err != nil {
		t.Fatal(err)
	}
	u.peer.put(c)
	if n := u.peer.idleCount(); n != 0 {
		t.Errorf("a closed peer kept %d connections", n)
	}
}

func TestPeerHealth(t *testing.T) {
	now := time.Now()
	p := &peer{}
	if !p.usable(now) {
		t.Fatal("a new upstream is down")
	}
	p.report(false, now)
	if p.usable(now) || p.usable(now.Add(downFor-time.Second)) {
		t.Fatal("a failed upstream is not down")
	}
	// After downFor, one query tries it; the others keep it last.
	later := now.Add(downFor)
	if !p.usable(later) {
		t.Fatal("not retried after downFor")
	}
	if p.usable(later) {
		t.Fatal("a second query tried it while the first one does")
	}
	// No word from that query: another one tries after probeWait.
	if !p.usable(later.Add(probeWait)) {
		t.Fatal("never retried after a probe without result")
	}
	p.report(true, later)
	if !p.usable(later) {
		t.Fatal("an answer didn't bring it back")
	}
	var none *peer
	if !none.usable(now) {
		t.Fatal("an upstream without state is down")
	}
	none.report(false, now)
}

func TestByHealth(t *testing.T) {
	now := time.Now()
	mk := func(addr string, down bool) upstream {
		u := upstream{proto: "udp", addr: addr, peer: &peer{}}
		if down {
			u.peer.report(false, now)
		}
		return u
	}
	addrs := func(ups []upstream) (out []string) {
		for _, u := range ups {
			out = append(out, u.addr)
		}
		return out
	}
	for _, tc := range []struct {
		down []bool
		want string
	}{
		{[]bool{false, false, false}, "a b c"},
		{[]bool{true, false, false}, "b c a"},
		{[]bool{false, true, false}, "a c b"},
		{[]bool{true, false, true}, "b a c"},
		{[]bool{true, true, true}, "a b c"},
	} {
		ups := []upstream{mk("a", tc.down[0]), mk("b", tc.down[1]), mk("c", tc.down[2])}
		got := addrs(byHealth(ups, now))
		if s := join(got); s != tc.want {
			t.Errorf("down %v: %s, want %s", tc.down, s, tc.want)
		}
		if s := join(addrs(ups)); s != "a b c" {
			t.Errorf("byHealth reordered its input: %s", s)
		}
	}
}

func join(ss []string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += " "
		}
		out += s
	}
	return out
}

// TestForwardSkipsDeadUpstream: a default server whose first upstream
// doesn't answer costs that upstream's timeout once, then asks the second
// first until downFor has passed.
func TestForwardSkipsDeadUpstream(t *testing.T) {
	var dead atomic.Bool
	dead.Store(true)
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){
		"9.9.9.9:53": func(req *dns.Msg) (*dns.Msg, error) {
			if dead.Load() {
				return nil, errors.New("i/o timeout")
			}
			return upstreamA("192.0.2.9")(req)
		},
		"1.1.1.1:53": upstreamA("192.0.2.1"),
	}}
	r := newTestResolver(t, ex)
	servers, err := buildServers([]Server{{Name: "public", Upstreams: []Upstream{{Addr: "9.9.9.9"}, {Addr: "1.1.1.1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	for i := range servers.defaults[0].upstreams {
		servers.defaults[0].upstreams[i].peer = &peer{}
	}
	r.servers, r.cache = servers, nil
	first := servers.defaults[0].upstreams[0].peer

	ask := func() string {
		t.Helper()
		ex.mu.Lock()
		ex.calls = nil
		ex.mu.Unlock()
		resp, result, _ := r.resolve(context.Background(), lan, query("www.test.", dns.TypeA))
		if result != resultForwarded {
			t.Fatalf("result %s", result)
		}
		ex.mu.Lock()
		defer ex.mu.Unlock()
		return join(ex.calls) + " -> " + answers(resp)[0]
	}
	for i, want := range []string{
		"9.9.9.9:53 1.1.1.1:53 -> www.test. A 192.0.2.1", // times out, marked down
		"1.1.1.1:53 -> www.test. A 192.0.2.1",            // skipped while down
		"1.1.1.1:53 -> www.test. A 192.0.2.1",
	} {
		if got := ask(); got != want {
			t.Errorf("query %d: %s, want %s", i, got, want)
		}
	}
	// downFor has passed and it is back: the next query finds out.
	first.mu.Lock()
	first.downUntil = time.Now().Add(-time.Second)
	first.mu.Unlock()
	dead.Store(false)
	for i, want := range []string{
		"9.9.9.9:53 -> www.test. A 192.0.2.9",
		"9.9.9.9:53 -> www.test. A 192.0.2.9",
	} {
		if got := ask(); got != want {
			t.Errorf("after recovery, query %d: %s, want %s", i, got, want)
		}
	}
	// The server only fails, and counts a failure, when every upstream
	// does: being down is not a failure.
	if n := countOf(r.stats.snapshot().UpstreamFailures, "public"); n != 0 {
		t.Errorf("%d server failures counted, want 0", n)
	}
}

// TestHealthIgnoresAnswersAndCancels: SERVFAIL is an answer (the upstream
// is up), and a query the client gave up on proves nothing.
func TestHealthIgnoresAnswersAndCancels(t *testing.T) {
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){
		"9.9.9.9:53": upstreamRcode(dns.RcodeServerFailure),
	}}
	servers, err := buildServers([]Server{{Name: "public", Upstreams: []Upstream{{Addr: "9.9.9.9"}, {Addr: "1.1.1.1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	s := servers.defaults[0]
	for i := range s.upstreams {
		s.upstreams[i].peer = &peer{}
	}
	if _, err := forward(context.Background(), ex, s, query("www.test.", dns.TypeA)); err == nil {
		t.Fatal("no upstream answered usefully, but no error")
	}
	if !s.upstreams[0].peer.usable(time.Now()) {
		t.Error("SERVFAIL marked the upstream down")
	}
	if s.upstreams[1].peer.usable(time.Now()) {
		t.Error("an unreachable upstream is not down")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ex.answers["9.9.9.9:53"] = func(*dns.Msg) (*dns.Msg, error) { return nil, context.Canceled }
	_, _ = forward(ctx, ex, s, query("www.test.", dns.TypeA))
	if !s.upstreams[0].peer.usable(time.Now()) {
		t.Error("a cancelled query marked the upstream down")
	}
}

// TestLookupServerKeepsOrder: asking a server from the UI goes through
// its upstreams in order, down or not.
func TestLookupServerKeepsOrder(t *testing.T) {
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){
		"9.9.9.9:53": upstreamA("192.0.2.9"),
		"1.1.1.1:53": upstreamA("192.0.2.1"),
	}}
	servers, err := buildServers([]Server{{Name: "public", Upstreams: []Upstream{{Addr: "9.9.9.9"}, {Addr: "1.1.1.1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	s := servers.defaults[0]
	s.upstreams[0].peer = &peer{}
	s.upstreams[0].peer.report(false, time.Now())
	resp, err := ask(context.Background(), ex, s, query("www.test.", dns.TypeA))
	if err != nil || answers(resp)[0] != "www.test. A 192.0.2.9" {
		t.Fatalf("%v %v", resp, err)
	}
	// And its answer brings the upstream back.
	if !s.upstreams[0].peer.usable(time.Now()) {
		t.Error("an answer didn't clear the failure")
	}
}

// TestSilentUpstreamTimesOut: an upstream that accepts and never answers
// costs the timeout, and its connection is not kept.
func TestSilentUpstreamTimesOut(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, c); _ = c.Close() }()
		}
	}()
	u := upstream{proto: "tcp", addr: ln.Addr().String()}
	u.peer = newPeer(u)
	t.Cleanup(func() { _ = u.peer.Destruct() })
	ex := &netExchanger{timeout: 200 * time.Millisecond}
	start := time.Now()
	if _, err := ex.exchange(context.Background(), u, upstreamQuery(query("www.test.", dns.TypeA))); err == nil {
		t.Fatal("a silent upstream answered")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("gave up after %s, want about 200ms", d)
	}
	if n := u.peer.idleCount(); n != 0 {
		t.Errorf("kept %d connections of a failed query", n)
	}

	// A cancelled client ends the wait early, timeout or not.
	ex.timeout = 10 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start = time.Now()
	if _, err := ex.exchange(ctx, u, upstreamQuery(query("www.test.", dns.TypeA))); err == nil {
		t.Fatal("a silent upstream answered")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("cancelled after 100ms, gave up after %s", d)
	}
}
