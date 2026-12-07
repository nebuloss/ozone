package accesslog

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	_ "github.com/caddyserver/caddy/v2/modules/standard"
)

// TestCaddyFeedsWriter runs Caddy with the logging internal/render
// writes and checks a request reaches the ring.
func TestCaddyFeedsWriter(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	cfg := `{
  "admin": {"disabled": true},
  "logging": {"logs": {
    "ozone_access": {"writer": {"output": "ozone"}, "encoder": {"format": "json"}, "include": ["http.log.access.ozone"]},
    "default": {"exclude": ["http.log.access.ozone"]}
  }},
  "apps": {"http": {"servers": {"test": {
    "listen": ["` + addr + `"],
    "automatic_https": {"disable": true},
    "logs": {"default_logger_name": "ozone"},
    "routes": [{"handle": [{"handler": "static_response", "status_code": 418, "body": "teapot"}]}]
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
}
