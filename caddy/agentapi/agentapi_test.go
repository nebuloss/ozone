package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"codeberg.org/miekg/dns"
	"github.com/caddyserver/caddy/v2"

	"github.com/nebuloss/ozone/caddy/accesslog"
	"github.com/nebuloss/ozone/caddy/zonedns"
)

func call(t *testing.T, method, target string) (*httptest.ResponseRecorder, error) {
	t.Helper()
	for _, r := range (API{}).Routes() {
		req := httptest.NewRequest(method, target, nil)
		// A pattern ending in / is a subtree, as in Caddy's admin mux.
		if req.URL.Path == r.Pattern || (strings.HasSuffix(r.Pattern, "/") && strings.HasPrefix(req.URL.Path, r.Pattern)) {
			w := httptest.NewRecorder()
			return w, r.Handler.ServeHTTP(w, req)
		}
	}
	t.Fatalf("no route for %s", target)
	return nil, nil
}

func status(err error) int {
	var api caddy.APIError
	if errors.As(err, &api) {
		return api.HTTPStatus
	}
	return 0
}

func TestModule(t *testing.T) {
	if id := (API{}).CaddyModule().ID; id != "admin.api.ozone" {
		t.Errorf("module ID %s", id)
	}
}

func TestGetOnly(t *testing.T) {
	if _, err := call(t, http.MethodPost, "/ozone/dial?addr=127.0.0.1:1"); status(err) != http.StatusMethodNotAllowed {
		t.Errorf("POST: %v", err)
	}
}

func TestDial(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	w, err := call(t, http.MethodGet, "/ozone/dial?addr="+addr)
	if err != nil {
		t.Fatal(err)
	}
	var d DialResult
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || !d.OK {
		t.Errorf("dial to a listener: %s %v", w.Body, err)
	}
	ln.Close()
	w, _ = call(t, http.MethodGet, "/ozone/dial?addr="+addr)
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil || d.OK || d.Error == "" {
		t.Errorf("dial to nothing: %s", w.Body)
	}
	if _, err := call(t, http.MethodGet, "/ozone/dial?addr=nohost"); status(err) != http.StatusBadRequest {
		t.Errorf("bad addr: %v", err)
	}
}

func TestBadRequests(t *testing.T) {
	for _, target := range []string{"/ozone/lookup", "/ozone/lookup?name=x&type=BOGUS", "/ozone/certificate", "/ozone/certificate?sni=x&addr=nohost"} {
		if _, err := call(t, http.MethodGet, target); status(err) != http.StatusBadRequest {
			t.Errorf("%s: %v", target, err)
		}
	}
}

func TestNoDNS(t *testing.T) {
	// No config is running, so there is no zonedns app.
	for _, target := range []string{"/ozone/stats", "/ozone/lookup?name=x.example", "/ozone/certwatch"} {
		if _, err := call(t, http.MethodGet, target); status(err) != http.StatusNotFound {
			t.Errorf("%s: %v", target, err)
		}
	}
}

func TestCertificateNothingServed(t *testing.T) {
	// Nothing listens on 127.0.0.1:443 in the test (or something else
	// does); either way the endpoint answers with a result, not an error.
	w, err := call(t, http.MethodGet, "/ozone/certificate?sni=x.example")
	if err != nil {
		t.Fatal(err)
	}
	var c CertificateResult
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
}

func TestLogEntry(t *testing.T) {
	before := accesslog.Since(context.Background(), 0, 0, 0).Last
	accesslog.Add(accesslog.Entry{Kind: "http", Client: "10.0.10.5", Host: "entry.agentapi.test", Detail: &accesslog.Detail{
		RequestHeaders: []accesslog.Header{{Name: "Authorization", Value: accesslog.Masked}},
	}})
	w, err := call(t, http.MethodGet, "/ozone/logs?after="+strconv.FormatUint(before, 10))
	if err != nil {
		t.Fatal(err)
	}
	var p accesslog.Page
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || len(p.Entries) != 1 {
		t.Fatalf("list: %s %v", w.Body, err)
	}
	if strings.Contains(w.Body.String(), "detail") || p.Entries[0].ID == "" {
		t.Errorf("the list carries the detail, or no id: %s", w.Body)
	}
	w, err = call(t, http.MethodGet, "/ozone/logs/"+p.Entries[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	var e accesslog.Entry
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil || e.Host != "entry.agentapi.test" || e.Detail == nil || e.Detail.RequestHeaders[0].Name != "Authorization" {
		t.Errorf("entry: %s %v", w.Body, err)
	}
	for _, id := range []string{"AAAAAAAAAAAAAAAAAAAAAA", "nope", ""} {
		if _, err := call(t, http.MethodGet, "/ozone/logs/"+id); status(err) != http.StatusNotFound || !strings.Contains(err.Error(), "keeps the last 5000") {
			t.Errorf("unknown %q: %v", id, err)
		}
	}
}

func TestLogs(t *testing.T) {
	before := accesslog.Since(context.Background(), 0, 0, 0).Last
	for range 3 {
		accesslog.Add(accesslog.Entry{Kind: "dns", Client: "10.0.10.5", Host: "agentapi.test"})
	}
	w, err := call(t, http.MethodGet, "/ozone/logs?after="+strconv.FormatUint(before, 10)+"&limit=2")
	if err != nil {
		t.Fatal(err)
	}
	var p accesslog.Page
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Entries) != 2 || p.Entries[0].Seq != before+1 || p.Last != before+3 || p.Boot != accesslog.Boot {
		t.Errorf("page: %s", w.Body)
	}
	// Nothing new: wait is bounded by the request.
	start := time.Now()
	w, err = call(t, http.MethodGet, "/ozone/logs?after="+strconv.FormatUint(p.Last, 10)+"&wait=50ms")
	if err != nil || !strings.Contains(w.Body.String(), `"entries":[]`) || time.Since(start) < 50*time.Millisecond {
		t.Errorf("wait: %s %v", w.Body, err)
	}
	// host counts before tail: the newest of that host's, however busy the rest.
	accesslog.Add(accesslog.Entry{Kind: "http", Client: "10.0.10.5", Host: "quiet.agentapi.test"})
	for range 3 {
		accesslog.Add(accesslog.Entry{Kind: "dns", Client: "10.0.10.5", Host: "agentapi.test"})
	}
	w, err = call(t, http.MethodGet, "/ozone/logs?after="+strconv.FormatUint(before, 10)+"&host=quiet.agentapi.test&tail=5")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || len(p.Entries) != 1 || p.Entries[0].Host != "quiet.agentapi.test" || p.Last != before+7 {
		t.Errorf("host: %s", w.Body)
	}
	w, err = call(t, http.MethodGet, "/ozone/logs?after="+strconv.FormatUint(before, 10)+"&tail=2")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || len(p.Entries) != 2 || p.Entries[0].Seq != before+6 {
		t.Errorf("tail: %s", w.Body)
	}
	for _, q := range []string{"after=-1", "limit=0", "limit=x", "tail=0", "limit=1&tail=1", "wait=forever", "wait=-1s"} {
		if _, err := call(t, http.MethodGet, "/ozone/logs?"+q); status(err) != http.StatusBadRequest {
			t.Errorf("%s: %v", q, err)
		}
	}
}

// fakeDNS answers every A query with addr, over UDP.
func fakeDNS(t *testing.T, addr string) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 4096)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			q := &dns.Msg{Data: append([]byte(nil), buf[:n]...)}
			if q.Unpack() != nil || len(q.Question) != 1 {
				continue
			}
			r := new(dns.Msg)
			r.ID, r.Response, r.RecursionAvailable, r.Question = q.ID, true, true, q.Question
			rr, err := dns.New(q.Question[0].Header().Name + " 60 IN A " + addr)
			if err != nil {
				continue
			}
			r.Answer = []dns.RR{rr}
			if r.Pack() == nil {
				_, _ = pc.WriteTo(r.Data, from)
			}
		}
	}()
	return pc.LocalAddr().String()
}

// TestLookupServer runs zonedns in-process and asks one of its servers
// directly through /ozone/lookup?server=.
func TestLookupServer(t *testing.T) {
	ln, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := ln.LocalAddr().String()
	ln.Close()
	cfg := map[string]any{
		"admin":   map[string]any{"disabled": true},
		"logging": map[string]any{"logs": map[string]any{"default": map[string]any{"level": "ERROR"}}},
		"apps": map[string]any{"zonedns": map[string]any{
			"listen": []string{"udp/" + listen},
			"allow":  []string{"127.0.0.0/8"},
			"zones":  []any{map[string]any{"name": "corp.test"}},
			"servers": []any{
				map[string]any{"name": "office", "names": []string{"office.test"}, "reject": []string{"192.168.1.0/24"},
					"upstreams": []any{map[string]any{"addr": fakeDNS(t, "192.168.1.20")}}},
				map[string]any{"name": "public", "upstreams": []any{map[string]any{"addr": fakeDNS(t, "203.0.113.7")}}},
			},
		}},
	}
	raw, _ := json.Marshal(cfg)
	if err := caddy.Load(raw, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = caddy.Stop() })

	ask := func(target string) zonedns.Answer {
		t.Helper()
		w, err := call(t, http.MethodGet, target)
		if err != nil {
			t.Fatalf("%s: %v", target, err)
		}
		var a zonedns.Answer
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	// office's answer has an address in its reject list: reported, as
	// that server's, even for a name of the agent's own zone.
	if a := ask("/ozone/lookup?name=x.corp.test&server=office"); !a.Rejected || a.Result != "rejected" || a.Server != "office" || len(a.Values) != 1 || a.Values[0] != "192.168.1.20" {
		t.Errorf("office: %+v", a)
	}
	if a := ask("/ozone/lookup?name=x.office.test&type=A&server=public"); a.Rejected || a.Result != "forwarded" || a.Values[0] != "203.0.113.7" {
		t.Errorf("public: %+v", a)
	}
	// Through the resolver, office's rejected answer is a failure: the
	// default answers, and says so.
	if a := ask("/ozone/lookup?name=x.office.test"); a.Server != "public" || a.Values[0] != "203.0.113.7" {
		t.Errorf("resolver: %+v", a)
	}
	if _, err := call(t, http.MethodGet, "/ozone/lookup?name=x.test&server=nope"); status(err) != http.StatusNotFound {
		t.Errorf("unknown server: %v", err)
	}
	// One upstream of a server, by its protocol and address.
	up := cfg["apps"].(map[string]any)["zonedns"].(map[string]any)["servers"].([]any)[1].(map[string]any)["upstreams"].([]any)[0].(map[string]any)["addr"].(string)
	if a := ask("/ozone/lookup?name=.&type=NS&server=public&upstream=udp://" + up); a.Upstream != "udp://"+up || a.Rcode != "NOERROR" || a.Error != "" {
		t.Errorf("upstream: %+v", a)
	}
	if _, err := call(t, http.MethodGet, "/ozone/lookup?name=.&server=public&upstream=tcp://"+up); status(err) != http.StatusNotFound {
		t.Errorf("unknown upstream: %v", err)
	}
}

// TestCertWatch runs a config with certwatch: the endpoint says how many
// files it watches, and no reload yet.
func TestCertWatch(t *testing.T) {
	cert := filepath.Join(t.TempDir(), "fullchain.pem")
	if err := os.WriteFile(cert, []byte("cert"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := map[string]any{
		"admin":   map[string]any{"disabled": true},
		"logging": map[string]any{"logs": map[string]any{"default": map[string]any{"level": "ERROR"}}},
		"apps":    map[string]any{"certwatch": map[string]any{"paths": []string{cert}}},
	}
	raw, _ := json.Marshal(cfg)
	if err := caddy.Load(raw, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = caddy.Stop() })
	w, err := call(t, http.MethodGet, "/ozone/certwatch")
	if err != nil {
		t.Fatal(err)
	}
	var got CertWatch
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Files != 1 || got.Reloads != 0 || got.Error != "" {
		t.Errorf("certwatch: %+v %v (%s)", got, err, w.Body.String())
	}
}
