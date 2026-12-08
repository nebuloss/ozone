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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nebuloss/ozone/caddy/accesslog"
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

// setup imports the srv example, pointing at a fake agent.
func setup(t *testing.T) (string, *fakeAgent) {
	t.Helper()
	f := &fakeAgent{deadDial: map[string]bool{}, certNames: []string{"*.patapouf.club"}, expiry: now.Add(60 * 24 * time.Hour)}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return example(t, "srv", "admin_listen: "+strings.TrimPrefix(srv.URL, "http://")+"\n"), f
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
		"ok   server cloudflare-dns.com 1.1.1.1:853 reachable",
		"ok   server dns.quad9.net 9.9.9.9:853 reachable",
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
		"ok   ozone.patapouf.club: upstream 127.0.0.1:2080 reachable",
		"6 problem(s)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if n != 6 {
		t.Errorf("%d problems, want 6", n)
	}
}

func TestStatusAgentDown(t *testing.T) {
	path, _ := setup(t)
	data, _ := os.ReadFile(path)
	_ = os.WriteFile(path, []byte(strings.Replace(string(data), "admin_listen: 127.0.0.1", "admin_listen: 127.0.0.2", 1)), 0o644)
	n, out := status(t, path)
	if n != 1 || !strings.Contains(out, "not running or admin endpoint unreachable") {
		t.Errorf("agent down: %d\n%s", n, out)
	}
}

func TestDNSTCPAddr(t *testing.T) {
	for _, tt := range []struct {
		u    agentcfg.Upstream
		want string
	}{
		{agentcfg.Upstream{Addr: "10.0.10.1"}, "10.0.10.1:53"},
		{agentcfg.Upstream{Addr: "10.0.10.1:5353"}, "10.0.10.1:5353"},
		{agentcfg.Upstream{Proto: "tls", Addr: "1.1.1.1"}, "1.1.1.1:853"},
		{agentcfg.Upstream{Addr: "[2001:db8::1]"}, "[2001:db8::1]:53"},
	} {
		if got := dnsTCPAddr(tt.u); got != tt.want {
			t.Errorf("dnsTCPAddr(%+v) = %s, want %s", tt.u, got, tt.want)
		}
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
