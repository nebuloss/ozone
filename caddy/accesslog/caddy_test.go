package accesslog

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	_ "github.com/caddyserver/caddy/v2/modules/standard"
)

// TestCaddyFeedsRing runs Caddy with the logging internal/render writes
// (the encoder), and with the one it wrote before (JSON to the writer,
// still in configs saved by older versions), and checks a request
// reaches the ring alike.
func TestCaddyFeedsRing(t *testing.T) {
	for name, sink := range map[string]string{
		"encoder": `"writer": {"output": "ozone"}, "encoder": {"format": "ozone"}`,
		"writer":  `"writer": {"output": "ozone"}, "encoder": {"format": "json"}`,
	} {
		t.Run(name, func(t *testing.T) { caddyFeedsRing(t, sink) })
	}
}

func caddyFeedsRing(t *testing.T, sink string) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Upstream", "yes")
		w.Header().Set("Set-Cookie", "s=secret-session")
		w.WriteHeader(http.StatusAccepted)
	}))
	defer up.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	cfg := `{
  "admin": {"disabled": true},
  "logging": {"logs": {
    "ozone_access": {` + sink + `, "include": ["http.log.access.ozone"]},
    "default": {"exclude": ["http.log.access.ozone"]}
  }},
  "apps": {"http": {"servers": {"test": {
    "listen": ["` + addr + `"],
    "automatic_https": {"disable": true},
    "logs": {"default_logger_name": "ozone"},
    "routes": [
      {"match": [{"path": ["/broken"]}], "handle": [{"handler": "reverse_proxy", "upstreams": [{"dial": "127.0.0.1:1"}]}]},
      {"match": [{"path": ["/proxied"]}], "handle": [{"handler": "reverse_proxy", "upstreams": [{"dial": "` + up.Listener.Addr().String() + `"}]}]},
      {"handle": [{"handler": "static_response", "status_code": 418, "body": "teapot"}]}
    ]
  }}}}
}`
	if err := caddy.Load([]byte(cfg), true); err != nil {
		t.Fatal(err)
	}
	defer caddy.Stop() //nolint:errcheck

	before := Since(context.Background(), 0, 0, 0).Last
	req, _ := http.NewRequest(http.MethodGet, "http://"+addr+"/brew?cup=1", nil)
	req.Host = "Teapot.Example:8080"
	req.Header.Set("User-Agent", "ozone-test")
	req.Header.Set("Referer", "http://example/")
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("Cookie", "session=secret-session")
	req.Header.Set("X-Api-Key", "secret-key")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	p := Since(context.Background(), before, 0, 5*time.Second)
	if len(p.Entries) != 1 {
		t.Fatalf("entries: %+v", p.Entries)
	}
	e := p.Entries[0]
	if e.Kind != "http" || e.Client != "127.0.0.1" || e.Host != "teapot.example" || e.Method != "GET" ||
		e.URI != "/brew?cup=1" || e.Proto != "HTTP/1.1" || e.TLS || e.Status != 418 || e.Size != 6 ||
		e.UserAgent != "ozone-test" || e.Referer != "http://example/" || e.Time.IsZero() || time.Since(e.Time) > time.Minute {
		t.Errorf("entry: %+v", e)
	}
	if e.ID == "" || e.Detail != nil {
		t.Errorf("listed entry: id %q, detail %+v", e.ID, e.Detail)
	}
	full, ok := Get(e.ID)
	if !ok || full.Detail == nil {
		t.Fatalf("get %s: %+v", e.ID, full)
	}
	headers := func(list []Header) map[string]string {
		m := map[string]string{}
		for _, h := range list {
			m[h.Name] = h.Value
		}
		return m
	}
	req2 := headers(full.Detail.RequestHeaders)
	if req2["User-Agent"] != "ozone-test" || req2["Authorization"] != Masked || req2["Cookie"] != Masked || req2["X-Api-Key"] != Masked {
		t.Errorf("request headers: %+v", full.Detail.RequestHeaders)
	}
	if len(full.Detail.ResponseHeaders) == 0 {
		t.Errorf("response headers: %+v", full.Detail.ResponseHeaders)
	}
	if raw, _ := json.Marshal(full); strings.Contains(string(raw), "secret") {
		t.Errorf("a secret is kept: %s", raw)
	}

	// Proxied: the upstream's headers, masked, and with the encoder, which
	// upstream answered.
	before = p.Last
	resp, err = http.Get("http://" + addr + "/proxied")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	p = Since(context.Background(), before, 0, 5*time.Second)
	if len(p.Entries) != 1 || p.Entries[0].Status != http.StatusAccepted {
		t.Fatalf("proxied: %+v", p.Entries)
	}
	full, _ = Get(p.Entries[0].ID)
	if d := full.Detail; d == nil || headers(d.ResponseHeaders)["X-Upstream"] != "yes" || headers(d.ResponseHeaders)["Set-Cookie"] != Masked {
		t.Errorf("proxied response headers: %+v", full.Detail)
	} else if strings.Contains(sink, `"format": "ozone"`) &&
		(d.Upstream != up.Listener.Addr().String() || d.UpstreamStatus != http.StatusAccepted || d.UpstreamMs <= 0) {
		t.Errorf("upstream: %q %d %v", d.Upstream, d.UpstreamStatus, d.UpstreamMs)
	}

	// A failed upstream: its 502 is kept. (Caddy logs why in its error
	// log, not in the access log.)
	before = p.Last
	resp, err = http.Get("http://" + addr + "/broken")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	p = Since(context.Background(), before, 0, 5*time.Second)
	if len(p.Entries) != 1 || p.Entries[0].Status != 502 {
		t.Errorf("failed upstream: %+v", p.Entries)
	}
}
