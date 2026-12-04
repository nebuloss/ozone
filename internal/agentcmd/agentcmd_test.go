package agentcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/render"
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
		v := []string{"10.0.10.1"}
		if f.dnsWrong {
			v = []string{}
		}
		write(map[string]any{"rcode": "NOERROR", "values": v})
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
	case "/ozone/stats":
		write(map[string]any{"results": []map[string]any{{"key": "local", "value": 3}}})
	default:
		http.NotFound(w, r)
	}
}

// setup writes the srv example pointing at a fake agent.
func setup(t *testing.T) (agentcfg.Paths, *fakeAgent) {
	t.Helper()
	f := &fakeAgent{deadDial: map[string]bool{}, certNames: []string{"*.patapouf.club"}, expiry: now.Add(60 * 24 * time.Hour)}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	data, err := os.ReadFile("../../deploy/agents/srv.yaml")
	if err != nil {
		t.Fatal(err)
	}
	data = append(data, []byte("admin_listen: "+strings.TrimPrefix(srv.URL, "http://")+"\n")...)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return agentcfg.Paths{Config: path, Managed: filepath.Join(dir, "managed.yaml")}, f
}

func TestCheck(t *testing.T) {
	var out bytes.Buffer
	if err := Check(agentcfg.Paths{Config: "../../deploy/agents/adm.yaml"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "agent adm at 10.0.0.4") || !strings.Contains(out.String(), "DNS on 10.0.0.9, 5 forwarder(s): valid") {
		t.Errorf("check output: %q", out.String())
	}
	bad := filepath.Join(t.TempDir(), "config.yaml")
	_ = os.WriteFile(bad, []byte("name: x\naddress: nope\nzones: [{suffix: x.test, dns: none}]\nsites: []\n"), 0o644)
	if err := Check(agentcfg.Paths{Config: bad}, &out); err == nil || !strings.Contains(err.Error(), "not an IP address") {
		t.Errorf("invalid file: %v", err)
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

func status(t *testing.T, path agentcfg.Paths) (int, string) {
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
		"4 problem(s)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if n != 4 {
		t.Errorf("%d problems, want 4", n)
	}
}

func TestStatusAgentDown(t *testing.T) {
	path, _ := setup(t)
	data, _ := os.ReadFile(path.Config)
	_ = os.WriteFile(path.Config, []byte(strings.Replace(string(data), "admin_listen: 127.0.0.1", "admin_listen: 127.0.0.2", 1)), 0o644)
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
	data, _ := os.ReadFile(path.Config)
	_ = os.WriteFile(path.Config, []byte(strings.Replace(string(data), "admin_listen: 127.0.0.1", "admin_listen: 127.0.0.2", 1)), 0o644)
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
	m := &agentcfg.Managed{Sites: []*agentcfg.Site{{Name: "plain.patapouf.club", Upstream: "http://10.0.10.21"}}}
	data, _ := agentcfg.Marshal(m)
	_ = os.WriteFile(path.Managed, data, 0o600)
	if err := Apply(context.Background(), path, io.Discard); err != nil {
		t.Fatal(err)
	}
	n, out := status(t, path)
	if n != 0 || !strings.Contains(out, "plain.patapouf.club: plain HTTP, no certificate") {
		t.Errorf("%d problems:\n%s", n, out)
	}
}
