package render

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caddyserver/caddy/v2"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/store"
)

// serveSite runs a real Caddy with one site's routes on a loopback port,
// in front of upstream, and returns its base URL.
func serveSite(t *testing.T, s *agentcfg.Site) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cfg := obj{
		"admin":   obj{"disabled": true},
		"logging": obj{"logs": obj{"default": obj{"level": "ERROR"}}},
		"apps": obj{"http": obj{"servers": obj{"site": obj{
			"listen":          []string{addr},
			"automatic_https": obj{"disable": true},
			"routes":          []obj{{"handle": []obj{{"handler": "subroute", "routes": siteRoutes(s)}}}},
		}}}},
	}
	raw, _ := json.Marshal(cfg)
	if err := caddy.Load(raw, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = caddy.Stop() })
	return "http://" + addr
}

func TestSiteRules(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		fmt.Fprintf(w, "upstream %s %d", r.URL.Path, n)
	}))
	defer up.Close()
	base := serveSite(t, &agentcfg.Site{Site: store.Site{
		Name: "a.example.org", Upstream: up.URL, BlockExploits: true, MaxBodyMB: 1,
		Redirects: []store.Redirect{{Path: "/", To: "/mcp", Code: 301}, {Path: "/old", To: "https://example.com/new"}},
	}})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	do := func(method, path, ua string, body io.Reader) (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, body)
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Location"), string(b)
	}

	for _, c := range []struct {
		path, ua string
		want     int
	}{
		{"/app?id=1", "", 200},
		{"/app?next=page2&q=union", "", 200},
		{"/app?id=1%20union%20select%20password(", "", 403},
		{"/app?page=http://evil.example/x", "", 403},
		{"/app?q=%3Cscript%3Ealert(1)%3C/script%3E", "", 403},
		{"/app?f=../../etc/passwd", "", 403},
		{"/app?x=proc/self/environ", "", 403},
		{"/app?buy=cheap+viagra", "", 403},
		{"/app", "libwww-perl/6.0", 403},
		{"/app", "Mozilla/5.0", 200},
	} {
		if code, _, _ := do("GET", c.path, c.ua, nil); code != c.want {
			t.Errorf("GET %s (%s): %d, want %d", c.path, c.ua, code, c.want)
		}
	}

	if code, loc, _ := do("GET", "/", "", nil); code != 301 || loc != "/mcp" {
		t.Errorf("/: %d %q", code, loc)
	}
	if code, loc, _ := do("GET", "/old", "", nil); code != 302 || loc != "https://example.com/new" {
		t.Errorf("/old: %d %q", code, loc)
	}
	if code, _, body := do("GET", "/mcp", "", nil); code != 200 || body != "upstream /mcp 0" {
		t.Errorf("/mcp: %d %q", code, body)
	}

	small := strings.Repeat("x", 512<<10)
	if code, _, body := do("POST", "/upload", "", strings.NewReader(small)); code != 200 || !strings.HasSuffix(body, fmt.Sprint(len(small))) {
		t.Errorf("small upload: %d %q", code, body)
	}
	big := strings.Repeat("x", 2<<20)
	if code, _, _ := do("POST", "/upload", "", strings.NewReader(big)); code != http.StatusRequestEntityTooLarge {
		t.Errorf("big upload: %d, want 413", code)
	}
}

func TestWebsocketFallback(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "vitrine upgrade=%q", r.Header.Get("Upgrade"))
	}))
	defer page.Close()
	tunnel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/secret" {
			fmt.Fprint(w, "tunnel")
			return
		}
		http.Error(w, "sing-box: bad path", http.StatusBadRequest)
	}))
	defer tunnel.Close()
	base := serveSite(t, &agentcfg.Site{Site: store.Site{Name: "cdn.example.org", Upstream: page.URL, WebsocketUpstream: tunnel.URL, WebsocketFallback: true}})
	upgrade := func(path string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", base+path, nil)
		req.Header.Set("Connection", "Upgrade")
		req.Header.Set("Upgrade", "websocket")
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := upgrade("/secret"); code != 200 || body != "tunnel" {
		t.Errorf("tunnel path: %d %q", code, body)
	}
	if code, body := upgrade("/probe"); code != 404 || !strings.HasPrefix(body, "vitrine") {
		t.Errorf("refused upgrade: %d %q, want the page as 404", code, body)
	}
	resp, err := http.Get(base + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(string(b), "vitrine") {
		t.Errorf("plain request: %d %q", resp.StatusCode, b)
	}
}

func TestUIAllow(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ui") }))
	defer up.Close()
	for _, x := range []struct {
		allow []string
		want  int
	}{{nil, 200}, {[]string{"127.0.0.0/8"}, 200}, {[]string{"10.0.0.0/24", "10.0.40.0/24"}, 403}} {
		c := agentcfg.Merge(&agentcfg.File{Name: "t", Address: "127.0.0.1", UI: &agentcfg.UI{Name: "proxy.example.org", Certificate: "c", Allow: x.allow}}, &store.Data{})
		s := c.Site("proxy.example.org")
		if s == nil {
			t.Fatal("no UI site")
		}
		s.Upstream = up.URL
		base := serveSite(t, s)
		resp, err := http.Get(base + "/")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != x.want {
			t.Errorf("allow %v: %d, want %d", x.allow, resp.StatusCode, x.want)
		}
		_ = caddy.Stop()
	}
}
