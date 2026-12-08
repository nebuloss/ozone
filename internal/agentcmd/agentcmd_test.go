package agentcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nebuloss/ozone/caddy/accesslog"
	"github.com/nebuloss/ozone/caddy/zonedns"
	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/render"
	"github.com/nebuloss/ozone/internal/store"
)

var now = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

// fakeAgent is Caddy's local admin endpoint with ozone's checks, answering
// like a healthy agent unless told otherwise.
type fakeAgent struct {
	mu        sync.Mutex
	running   []byte
	loads     int
	rejectAll bool
	dnsWrong  bool
	deadDial  map[string]bool
	certNames []string
	expiry    time.Time
	logsQuery string
	// upstreams answers the check of each DNS upstream (proto://addr):
	// an rcode, or "error: ..." for no answer. Default NOERROR.
	upstreams map[string]string
	// certwatch is /ozone/certwatch's answer; nil is a 404 (no
	// certificates).
	certwatch map[string]any
}

func (f *fakeAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := r.URL.Query()
	write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch r.URL.Path {
	case "/config/":
		if f.running == nil {
			w.Write([]byte("null"))
			return
		}
		w.Write(f.running)
	case "/load":
		body, _ := io.ReadAll(r.Body)
		if f.rejectAll {
			w.WriteHeader(http.StatusBadRequest)
			write(map[string]string{"error": "loading new config: bad things"})
			return
		}
		f.running, f.loads = body, f.loads+1
	case "/ozone/lookup":
		if up := q.Get("upstream"); up != "" {
			ans := map[string]any{"result": "forwarded", "server": q.Get("server"), "upstream": up, "ms": 1, "values": []string{}}
			switch v := f.upstreams[up]; {
			case v == "":
				ans["rcode"] = "NOERROR"
			case strings.HasPrefix(v, "error: "):
				ans["result"], ans["error"] = "servfail", strings.TrimPrefix(v, "error: ")
			default:
				ans["rcode"] = v
			}
			if q.Get("name") != "." || q.Get("type") != "NS" {
				ans["rcode"] = "asked " + q.Get("name") + " " + q.Get("type")
			}
			write(ans)
			return
		}
		switch q.Get("server") {
		case "":
		case "nope":
			w.WriteHeader(http.StatusNotFound)
			write(map[string]string{"error": "no such DNS server"})
			return
		default:
			write(map[string]any{"rcode": "NOERROR", "result": "rejected", "server": q.Get("server"), "rejected": true, "values": []string{"192.168.1.1"}})
			return
		}
		v := []string{"10.0.10.1"}
		if f.dnsWrong {
			v = []string{}
		}
		write(map[string]any{"rcode": "NOERROR", "result": "local", "values": v})
	case "/ozone/certificate":
		covers := false
		for _, n := range f.certNames {
			if n == q.Get("sni") || (strings.HasPrefix(n, "*.") && strings.HasSuffix(q.Get("sni"), n[1:])) {
				covers = true
			}
		}
		if q.Get("addr") != "10.0.10.1:443" {
			write(map[string]any{"error": "dialed " + q.Get("addr")})
			return
		}
		write(map[string]any{"dns_names": f.certNames, "not_after": f.expiry, "covers": covers})
	case "/ozone/dial":
		if f.deadDial[q.Get("addr")] {
			write(map[string]any{"ok": false, "error": "connection refused"})
			return
		}
		write(map[string]any{"ok": true, "ms": 1})
	case "/ozone/logs":
		f.logsQuery = r.URL.RawQuery
		if q.Get("after") == "" {
			w.WriteHeader(http.StatusBadRequest)
			write(map[string]string{"error": "after is required"})
			return
		}
		write(map[string]any{"boot": "b00t", "last": 8, "entries": []map[string]any{
			{"seq": 7, "time": now, "kind": "http", "client": "10.0.10.5", "host": "wiki.patapouf.club", "method": "GET", "uri": "/", "tls": true, "status": 200, "size": 12, "duration_ms": 1.5},
			{"seq": 8, "time": now, "kind": "dns", "client": "10.0.10.5", "host": "wiki.patapouf.club", "qtype": "A", "result": "local", "rcode": "NOERROR", "duration_ms": 0.1},
		}})
	case "/ozone/certwatch":
		if f.certwatch == nil {
			w.WriteHeader(http.StatusNotFound)
			write(map[string]string{"error": "this agent watches no certificates"})
			return
		}
		write(f.certwatch)
	case "/ozone/stats":
		write(map[string]any{"results": []map[string]any{{"key": "local", "value": 3}}})
	default:
		http.NotFound(w, r)
	}
}

// example copies an example agent's file next to a database of its own,
// with extra lines, and imports it.
func example(t *testing.T, name, extra string) string {
	t.Helper()
	data, err := os.ReadFile("../../deploy/agents/" + name + ".yaml")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, []byte("database: ozone.db\n"+extra)...)
	dir := t.TempDir()
	// Certimate's files, real ones: a certificate that doesn't load is
	// left out of what apply loads.
	data = withCertPair(t, dir, data)
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Import(context.Background(), path, io.Discard); err != nil {
		t.Fatal(err)
	}
	return path
}

// setup imports the srv example, pointing at a fake agent, its web UI
// listening on a fake one (uiAddr, which answers 401 like a UI nobody is
// logged in to).
func setup(t *testing.T) (string, *fakeAgent) {
	t.Helper()
	f := &fakeAgent{deadDial: map[string]bool{}, certNames: []string{"*.patapouf.club"}, expiry: now.Add(60 * 24 * time.Hour), upstreams: map[string]string{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	ui := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/session" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"error":"not logged in"}`))
	}))
	t.Cleanup(ui.Close)
	path := example(t, "srv", "admin_listen: "+strings.TrimPrefix(srv.URL, "http://")+"\n")
	uiAddr := strings.TrimPrefix(ui.URL, "http://")
	editFile(t, path, "ui: {", `ui: {listen: "`+uiAddr+`", `)
	return path, f
}

// editFile replaces old with new in the file at path.
func editFile(t *testing.T, path, old, new string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), old) {
		t.Fatalf("%s has no %q", path, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(data), old, new, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// uiAddr is where setup's web UI listens.
func uiAddr(t *testing.T, path string) string {
	t.Helper()
	c, err := agentcfg.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return c.UIListen()
}

func TestCheck(t *testing.T) {
	var out bytes.Buffer
	if err := Check(example(t, "adm", ""), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "agent adm at 10.0.0.4") || !strings.Contains(out.String(), "DNS on 10.0.0.9, 6 DNS server(s), 1 record(s): valid") {
		t.Errorf("check output: %q", out.String())
	}
	bad := filepath.Join(t.TempDir(), "config.yaml")
	_ = os.WriteFile(bad, []byte("name: x\naddress: nope\ndatabase: ozone.db\n"), 0o644)
	if err := Check(bad, &out); err == nil || !strings.Contains(err.Error(), "not an IP address") || !strings.Contains(err.Error(), "no zones") {
		t.Errorf("invalid file: %v", err)
	}
	// The legacy example itself: to import first.
	if err := Check("../../deploy/agents/adm.yaml", &out); err == nil || !strings.Contains(err.Error(), "ozone import") {
		t.Errorf("legacy file: %v", err)
	}
}

func TestApply(t *testing.T) {
	path, f := setup(t)
	var out bytes.Buffer
	if err := Apply(context.Background(), path, &out); err != nil {
		t.Fatal(err)
	}
	c, _ := agentcfg.Load(path)
	want, _ := render.Agent(c)
	if f.loads != 1 || !bytes.Equal(f.running, want) {
		t.Fatalf("loads %d, running the rendered config: %v", f.loads, bytes.Equal(f.running, want))
	}
	// Unchanged: nothing loaded.
	out.Reset()
	if err := Apply(context.Background(), path, &out); err != nil || f.loads != 1 || !strings.Contains(out.String(), "already running") {
		t.Errorf("second apply: %v, loads %d, %q", err, f.loads, out.String())
	}
	// Refused by Caddy: the error carries its message.
	f.running, f.rejectAll = nil, true
	if err := Apply(context.Background(), path, &out); err == nil || !strings.Contains(err.Error(), "bad things") {
		t.Errorf("rejected apply: %v", err)
	}
}

func status(t *testing.T, path string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	n, err := Status(context.Background(), path, &out, now)
	if err != nil {
		t.Fatal(err)
	}
	return n, out.String()
}

func TestStatusHealthy(t *testing.T) {
	path, _ := setup(t)
	if err := Apply(context.Background(), path, io.Discard); err != nil {
		t.Fatal(err)
	}
	n, out := status(t, path)
	for _, want := range []string{
		"ok   agent srv: running its configuration",
		"ok   vault.patapouf.club: DNS answers 10.0.10.1",
		"ok   vault.patapouf.club: certificate home valid until 2027-01-26",
		"ok   vault.patapouf.club: upstream 10.0.10.7:8000 reachable",
		"ok   server cloudflare-dns.com tls://1.1.1.1:853 answers NOERROR for . NS (1 ms)",
		"ok   server dns.quad9.net tls://9.9.9.9:853 answers NOERROR for . NS (1 ms)",
		"ok   database: " + filepath.Join(filepath.Dir(path), "ozone.db") + ", schema " + strconv.Itoa(store.SchemaVersion()) + ", quick_check ok",
		"ok   web UI: answers on " + uiAddr(t, path) + " (",
		"DNS queries since start: local 3",
		"0 problem(s)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if n != 0 {
		t.Errorf("%d problems", n)
	}
}

func TestStatusProblems(t *testing.T) {
	path, f := setup(t) // not applied: the running config differs
	f.dnsWrong = true
	f.upstreams["tls://1.1.1.1:853"] = "REFUSED"
	f.upstreams["tls://9.9.9.9:853"] = "error: read tcp 9.9.9.9:853: i/o timeout"
	f.certwatch = map[string]any{"files": 2, "reloads": 0, "error": "loading new config: bad key", "error_at": now.Add(-time.Hour)}
	f.deadDial["10.0.10.7:8000"] = true
	f.expiry = now.Add(3 * 24 * time.Hour)
	n, out := status(t, path)
	for _, want := range []string{
		"FAIL agent srv:", "isn't applied (run ozone apply)",
		"FAIL vault.patapouf.club: DNS answers NOERROR [], want 10.0.10.1",
		"FAIL vault.patapouf.club: certificate expires on 2026-11-30",
		"FAIL vault.patapouf.club: upstream 10.0.10.7:8000 unreachable: connection refused",
		// The web UI's own site is checked like the others.
		"FAIL ozone.patapouf.club: DNS answers NOERROR [], want 10.0.10.1",
		"FAIL ozone.patapouf.club: certificate expires on 2026-11-30",
		"ok   ozone.patapouf.club: upstream " + uiAddr(t, path) + " reachable",
		// A server that refuses the agent, and one that doesn't answer.
		"FAIL server cloudflare-dns.com tls://1.1.1.1:853 answers REFUSED for . NS (1 ms)",
		"FAIL server dns.quad9.net tls://9.9.9.9:853 doesn't answer . NS: read tcp 9.9.9.9:853: i/o timeout",
		"FAIL certwatch: renewed certificates not served since 2026-11-27 11:00 UTC: loading new config: bad key (tried again every minute)",
		"9 problem(s)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if n != 9 {
		t.Errorf("%d problems, want 9", n)
	}
}

func TestStatusAgentDown(t *testing.T) {
	path, _ := setup(t)
	editFile(t, path, "admin_listen: 127.0.0.1", "admin_listen: 127.0.0.2")
	n, out := status(t, path)
	if n != 1 || !strings.Contains(out, "not running or admin endpoint unreachable") {
		t.Errorf("agent down: %d\n%s", n, out)
	}
	// What doesn't need the agent is still checked.
	if !strings.Contains(out, "ok   database: ") || !strings.Contains(out, "ok   web UI: ") {
		t.Errorf("database and UI not checked:\n%s", out)
	}
}

func TestUpstreamURL(t *testing.T) {
	for _, tt := range []struct {
		u    agentcfg.Upstream
		want string
	}{
		{agentcfg.Upstream{Addr: "10.0.10.1"}, "udp://10.0.10.1:53"},
		{agentcfg.Upstream{Addr: "10.0.10.1:5353"}, "udp://10.0.10.1:5353"},
		{agentcfg.Upstream{Proto: "TCP", Addr: "10.0.10.1"}, "tcp://10.0.10.1:53"},
		{agentcfg.Upstream{Proto: "tls", Addr: "1.1.1.1"}, "tls://1.1.1.1:853"},
		{agentcfg.Upstream{Addr: "[2001:db8::1]"}, "udp://[2001:db8::1]:53"},
	} {
		if got := upstreamURL(tt.u); got != tt.want {
			t.Errorf("upstreamURL(%+v) = %s, want %s", tt.u, got, tt.want)
		}
	}
}

// A server with names is asked the SOA of its first; a default, the
// root's NS.
func TestProbeQuestion(t *testing.T) {
	if n, q := probeQuestion(agentcfg.Server{Names: []string{"corp.example", "other.example"}}); n != "corp.example" || q != "SOA" {
		t.Errorf("named server: %s %s", n, q)
	}
	if n, q := probeQuestion(agentcfg.Server{}); n != "." || q != "NS" {
		t.Errorf("default server: %s %s", n, q)
	}
}

func TestUIProbeAddr(t *testing.T) {
	for listen, want := range map[string]string{
		"0.0.0.0:2080":   "127.0.0.1:2080",
		":2080":          "127.0.0.1:2080",
		"[::]:2080":      "[::1]:2080",
		"127.0.0.1:2080": "127.0.0.1:2080",
		"10.0.60.2:2080": "10.0.60.2:2080",
	} {
		if got := uiProbeAddr(listen); got != want {
			t.Errorf("uiProbeAddr(%s) = %s, want %s", listen, got, want)
		}
	}
}

// The web UI: unchecked without a ui section, a failure when nothing
// answers where it listens or it answers with an error.
func TestStatusUI(t *testing.T) {
	path, _ := setup(t)
	c, err := agentcfg.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	var r Report
	c.UI = nil
	checkUI(context.Background(), &r, c)
	if r.Problems != 0 || len(r.Checks) != 1 || r.Checks[0].Line() != "     web UI: no ui section in config.yaml: not checked" {
		t.Errorf("no ui section: %+v", r.Checks)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := ln.Addr().String()
	ln.Close()
	c.UI = &agentcfg.UI{Listen: dead}
	r = Report{}
	checkUI(context.Background(), &r, c)
	if r.Problems != 1 || !strings.HasPrefix(r.Checks[0].Line(), "FAIL web UI: "+dead+" doesn't answer: ") {
		t.Errorf("nothing listening: %+v", r.Checks)
	}

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "database is locked", http.StatusInternalServerError)
	}))
	defer broken.Close()
	c.UI = &agentcfg.UI{Listen: strings.TrimPrefix(broken.URL, "http://")}
	r = Report{}
	checkUI(context.Background(), &r, c)
	if r.Problems != 1 || r.Checks[0].Line() != "FAIL web UI: "+c.UI.Listen+" answers HTTP 500" {
		t.Errorf("UI failing: %+v", r.Checks)
	}
}

// The database: none yet is said, a damaged one fails.
func TestStatusDatabase(t *testing.T) {
	path, _ := setup(t)
	c, err := agentcfg.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	var r Report
	checkDatabase(context.Background(), &r, c)
	if r.Problems != 0 || !strings.HasSuffix(r.Checks[0].Line(), "quick_check ok") {
		t.Errorf("healthy: %+v", r.Checks)
	}
	c.Database = filepath.Join(t.TempDir(), "none.db")
	r = Report{}
	checkDatabase(context.Background(), &r, c)
	if r.Problems != 0 || !strings.Contains(r.Checks[0].Line(), "none.db doesn't exist yet") {
		t.Errorf("no database: %+v", r.Checks)
	}
	// Not a database at all: opening it fails.
	_ = os.WriteFile(c.Database, []byte(strings.Repeat("not sqlite ", 1000)), 0o600)
	r = Report{}
	checkDatabase(context.Background(), &r, c)
	if r.Problems != 1 || !strings.HasPrefix(r.Checks[0].Line(), "FAIL database: ") {
		t.Errorf("not a database: %+v", r.Checks)
	}
}

// certwatch: nothing said without certificates (404), the reloads once
// there were some.
func TestStatusCertWatch(t *testing.T) {
	path, f := setup(t)
	c, err := agentcfg.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	a := newAdmin(c.AdminListen)
	var r Report
	checkCertWatch(context.Background(), a, &r)
	if len(r.Checks) != 0 {
		t.Errorf("no certwatch: %+v", r.Checks)
	}
	for _, w := range []map[string]any{{"files": 2, "reloads": 0}, {"files": 2, "reloads": 3, "last_reload": now}} {
		f.mu.Lock()
		f.certwatch = w
		f.mu.Unlock()
		checkCertWatch(context.Background(), a, &r)
	}
	if r.Problems != 0 || len(r.Checks) != 2 ||
		r.Checks[0].Line() != "ok   certwatch: watching 2 file(s), no renewal since the agent started" ||
		r.Checks[1].Line() != "ok   certwatch: watching 2 file(s), 3 reload(s) after a renewal, the last at 2026-11-27 12:00 UTC" {
		t.Errorf("certwatch: %+v", r.Checks)
	}
}

// Every admin call to one address shares one transport, so its
// connections are reused rather than left idle.
func TestOneTransportPerAddress(t *testing.T) {
	a, b := newAdmin("127.0.0.1:2019"), newAdmin("127.0.0.1:2019")
	if a.client.Transport != b.client.Transport {
		t.Error("two transports for one address")
	}
	if newAdmin("127.0.0.2:2019").client.Transport == a.client.Transport {
		t.Error("one transport for two addresses")
	}
	if transportFor("127.0.0.1:2019").Proxy != nil {
		t.Error("the admin endpoint is reached through the environment's proxy")
	}
}

func TestApplyFreshAgentOnDefaultEndpoint(t *testing.T) {
	path, f := setup(t)
	if c, _ := agentcfg.Load(path); c == nil || c.AdminListen == DefaultAdminListen {
		t.Skip("test needs a non-default admin_listen")
	}
	// Nothing on the configured endpoint; the fake listens on the default.
	data, _ := os.ReadFile(path)
	_ = os.WriteFile(path, []byte(strings.Replace(string(data), "admin_listen: 127.0.0.1", "admin_listen: 127.0.0.2", 1)), 0o644)
	ln, err := net.Listen("tcp", "127.0.0.1:2019")
	if err != nil {
		t.Skipf("default admin port busy: %v", err)
	}
	srv := httptest.NewUnstartedServer(f)
	srv.Listener = ln
	srv.Start()
	defer srv.Close()
	if err := Apply(context.Background(), path, io.Discard); err != nil || f.loads != 1 {
		t.Errorf("apply to a fresh agent: %v, loads %d", err, f.loads)
	}
}

func TestStatusPlainSite(t *testing.T) {
	path, _ := setup(t)
	s, err := store.Open(context.Background(), filepath.Join(filepath.Dir(path), "ozone.db"))
	if err != nil {
		t.Fatal(err)
	}
	err = s.Update(context.Background(), func(tx *store.Tx) error {
		return tx.AddSite(context.Background(), store.Site{Name: "plain.patapouf.club", Upstream: "http://10.0.10.21"})
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(context.Background(), path, io.Discard); err != nil {
		t.Fatal(err)
	}
	n, out := status(t, path)
	if n != 0 || !strings.Contains(out, "plain.patapouf.club: plain HTTP, no certificate") {
		t.Errorf("%d problems:\n%s", n, out)
	}
}

// A single-label alias is reported, not checked; a full-name alias gets
// its DNS lookup and, on an HTTPS site, its certificate checked.
func TestStatusAliases(t *testing.T) {
	path, f := setup(t)
	f.certNames = []string{"vault.patapouf.club", "ozone.patapouf.club", "pdf.patapouf.club", "bentopdf.patapouf.club"}
	s, err := store.Open(context.Background(), filepath.Join(filepath.Dir(path), "ozone.db"))
	if err != nil {
		t.Fatal(err)
	}
	err = s.Update(context.Background(), func(tx *store.Tx) error {
		return tx.AddSite(context.Background(), store.Site{Name: "pdf.patapouf.club", Upstream: "http://10.0.10.30", Certificate: "home",
			Aliases: []string{"pdf", "bentopdf.patapouf.club", "old.pdf.patapouf.club"}})
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(context.Background(), path, io.Discard); err != nil {
		t.Fatal(err)
	}
	n, out := status(t, path)
	for _, want := range []string{
		"     pdf.patapouf.club: alias http://pdf/ (plain HTTP only)",
		"ok   bentopdf.patapouf.club: DNS answers 10.0.10.1",
		"ok   bentopdf.patapouf.club: certificate home valid until 2027-01-26",
		"ok   old.pdf.patapouf.club: DNS answers 10.0.10.1",
		"FAIL old.pdf.patapouf.club: certificate doesn't cover it (covers [vault.patapouf.club ozone.patapouf.club pdf.patapouf.club bentopdf.patapouf.club])",
		"1 problem(s)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if n != 1 || strings.Contains(out, "pdf: DNS") || strings.Contains(out, "pdf: certificate") {
		t.Errorf("%d problems:\n%s", n, out)
	}
}

func TestLogs(t *testing.T) {
	path, f := setup(t)
	c, err := agentcfg.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := Logs(context.Background(), c, LogQuery{After: 6, Limit: 100, Wait: 25 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if f.logsQuery != "after=6&limit=100&wait=25s" {
		t.Errorf("query %q", f.logsQuery)
	}
	if p.Boot != "b00t" || p.Last != 8 || len(p.Entries) != 2 {
		t.Fatalf("page %+v", p)
	}
	h, d := p.Entries[0], p.Entries[1]
	if h.Seq != 7 || h.Kind != "http" || !h.TLS || h.Status != 200 || h.Size != 12 || h.DurationMs != 1.5 || !h.Time.Equal(now) {
		t.Errorf("http entry %+v", h)
	}
	if d.Kind != "dns" || d.QType != "A" || d.Result != "local" || d.Rcode != "NOERROR" {
		t.Errorf("dns entry %+v", d)
	}
	// Defaults are left to the agent.
	if _, err := Logs(context.Background(), c, LogQuery{}); err != nil || f.logsQuery != "after=0" {
		t.Errorf("defaults: %q %v", f.logsQuery, err)
	}
	if _, err := Logs(context.Background(), c, LogQuery{Tail: 20, Host: "a.example"}); err != nil || f.logsQuery != "after=0&host=a.example&tail=20" {
		t.Errorf("tail and host: %q %v", f.logsQuery, err)
	}
}

// TestLogTypesMirrorAccesslog keeps LogEntry and LogPage in step with
// what the agent sends.
func TestLogTypesMirrorAccesslog(t *testing.T) {
	same := func(a, b reflect.Type) {
		t.Helper()
		if a.NumField() != b.NumField() {
			t.Fatalf("%s has %d fields, %s %d", a, a.NumField(), b, b.NumField())
		}
		for i := range a.NumField() {
			fa, fb := a.Field(i), b.Field(i)
			if fa.Name != fb.Name || fa.Tag != fb.Tag || (fa.Type.Kind() != fb.Type.Kind()) {
				t.Errorf("%s.%s %s `%s` vs %s.%s %s `%s`", a, fa.Name, fa.Type, fa.Tag, b, fb.Name, fb.Type, fb.Tag)
			}
		}
	}
	same(reflect.TypeFor[LogEntry](), reflect.TypeFor[accesslog.Entry]())
	same(reflect.TypeFor[LogPage](), reflect.TypeFor[accesslog.Page]())
	same(reflect.TypeFor[Answer](), reflect.TypeFor[zonedns.Answer]())
}

func TestImport(t *testing.T) {
	data, err := os.ReadFile("../../deploy/agents/dev.yaml")
	if err != nil {
		t.Fatal(err)
	}
	orig := string(data) + "database: ozone.db\n"
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	// The account, as ozone passwd wrote it before the database.
	const hash = "$argon2id$v=19$m=65536,t=3,p=4$c2FsdHNhbHRzYWx0c2FsdA$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2U"
	passwd := filepath.Join(filepath.Dir(path), "ui.passwd")
	if err := os.WriteFile(passwd, []byte("admin:"+hash+"\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Import(context.Background(), path, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"1 zone(s), 4 DNS server(s), 1 record(s) in 1 group(s), 1 site(s)",
		`DNS server "cloudflare-dns.com": default, position 1`,
		`DNS server "192.168.200.19": zeetim.com, insia.net`,
		"removed zones, dns, sites from " + path,
		"web UI account admin moved from " + passwd,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
	stripped, _ := os.ReadFile(path)
	for _, gone := range []string{"zones:", "dns:", "sites:", "forwarders"} {
		if strings.Contains(string(stripped), gone) {
			t.Errorf("%s still in:\n%s", gone, stripped)
		}
	}
	for _, kept := range []string{"# dev-agent (DEV): the dev services.", "certificates:\n  # Certimate's files", "# The web UI, published by the agent itself", "ui: {name: ozone.dev.patapouf.club, certificate: dev}"} {
		if !strings.Contains(string(stripped), kept) {
			t.Errorf("%q lost:\n%s", kept, stripped)
		}
	}
	c, err := agentcfg.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	seeded, _ := agentcfg.Seed("../../deploy/agents/dev.yaml")
	a, _ := render.Agent(c)
	b, _ := render.Agent(seeded)
	if !bytes.Equal(a, b) {
		t.Error("the imported configuration renders differently from the file")
	}
	if st, _ := os.Stat(filepath.Join(filepath.Dir(path), "ozone.db")); st.Mode().Perm() != 0o600 {
		t.Errorf("database mode %v", st.Mode())
	}
	if _, err := os.Stat(passwd); !errors.Is(err, os.ErrNotExist) {
		t.Error("ui.passwd left behind")
	}
	db, err := store.Open(context.Background(), filepath.Join(filepath.Dir(path), "ozone.db"))
	if err != nil {
		t.Fatal(err)
	}
	if a, err := db.Admin(context.Background()); err != nil || a.User != "admin" || a.Hash != hash {
		t.Errorf("account: %+v %v", a, err)
	}
	db.Close()

	// Again: nothing to do.
	out.Reset()
	if err := Import(context.Background(), path, &out); err != nil || !strings.Contains(out.String(), "nothing to import") {
		t.Errorf("second import: %v %q", err, out.String())
	}
	// The sections back as they were (an import cut short): stripped again.
	_ = os.WriteFile(path, []byte(orig), 0o644)
	out.Reset()
	if err := Import(context.Background(), path, &out); err != nil || !strings.Contains(out.String(), "already holds this configuration") {
		t.Errorf("same configuration: %v %q", err, out.String())
	}
	// Different: refused, the file untouched.
	changed := strings.Replace(orig, "http://10.0.50.7:3000", "http://10.0.50.8:3000", 1)
	_ = os.WriteFile(path, []byte(changed), 0o644)
	if err := Import(context.Background(), path, &out); err == nil || !strings.Contains(err.Error(), "different configuration") {
		t.Errorf("different configuration: %v", err)
	}
	if b, _ := os.ReadFile(path); string(b) != changed {
		t.Error("a refused import changed the file")
	}
	// Invalid: nothing written anywhere.
	bad := filepath.Join(t.TempDir(), "config.yaml")
	_ = os.WriteFile(bad, []byte("name: x\naddress: 10.0.0.1\ndatabase: ozone.db\nzones: [{suffix: x.test}]\nsites: [{name: y.test, upstream: \"http://10.0.0.2\"}]\n"), 0o644)
	if err := Import(context.Background(), bad, &out); err == nil || !strings.Contains(err.Error(), "not under any") {
		t.Errorf("invalid import: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(bad), "ozone.db")); err == nil {
		t.Error("an invalid import created the database")
	}
}

func TestLookup(t *testing.T) {
	path, _ := setup(t)
	c, err := agentcfg.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	a, err := Lookup(context.Background(), c, "", "vault.patapouf.club", "A")
	if err != nil || a.Result != "local" || a.Values[0] != "10.0.10.1" {
		t.Errorf("resolver: %+v %v", a, err)
	}
	a, err = Lookup(context.Background(), c, "office", "x.test", "A")
	if err != nil || a.Server != "office" || !a.Rejected || a.Result != "rejected" {
		t.Errorf("server: %+v %v", a, err)
	}
	if _, err := Lookup(context.Background(), c, "nope", "x.test", "A"); !errors.Is(err, ErrUnknownServer) {
		t.Errorf("unknown server: %v", err)
	}
}
