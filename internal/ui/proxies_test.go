package ui

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestTrustedProxies(t *testing.T) {
	p, skipped := parseProxies([]string{"10.0.60.5", "192.0.2.0/24", "fd00::1", "not a proxy"})
	if len(p) != 3 || len(skipped) != 1 || skipped[0] != "not a proxy" {
		t.Fatalf("parsed %v, skipped %v", p, skipped)
	}
	for _, c := range []struct {
		why                string
		remote, xff, proto string
		client             string
		https              bool
	}{
		{"through the proxy", "10.0.60.5:4000", "203.0.113.7", "https", "203.0.113.7", true},
		{"what the client sent itself is ignored", "10.0.60.5:4000", "198.51.100.1, 203.0.113.7", "https", "203.0.113.7", true},
		{"the agent behind the proxy", "127.0.0.1:4000", "203.0.113.7, 10.0.60.5", "https", "203.0.113.7", true},
		{"a trusted range", "192.0.2.9:4000", "203.0.113.8", "http", "203.0.113.8", false},
		{"the nearest proxy's scheme counts", "10.0.60.5:4000", "203.0.113.7", "https, http", "203.0.113.7", false},
		{"an untrusted peer", "10.0.60.6:4000", "203.0.113.7", "https", "10.0.60.6", false},
		{"IPv6", "[fd00::1]:4000", "2001:db8::7", "https", "2001:db8::7", true},
		{"every hop trusted: the farthest", "10.0.60.5:4000", "192.0.2.1", "", "192.0.2.1", false},
		{"nonsense: the last hop known", "10.0.60.5:4000", "unknown", "", "10.0.60.5", false},
		{"no header", "10.0.60.5:4000", "", "", "10.0.60.5", false},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		if c.xff != "" {
			r.Header.Set("X-Forwarded-For", c.xff)
		}
		if c.proto != "" {
			r.Header.Set("X-Forwarded-Proto", c.proto)
		}
		if got := p.clientOf(r); got != c.client {
			t.Errorf("%s: client %q, want %q", c.why, got, c.client)
		}
		if got := p.overHTTPS(r); got != c.https {
			t.Errorf("%s: over HTTPS %v, want %v", c.why, got, c.https)
		}
	}
	// X-Forwarded-For over several lines is one list.
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.60.5:4000"
	r.Header.Add("X-Forwarded-For", "198.51.100.1")
	r.Header.Add("X-Forwarded-For", "203.0.113.7")
	if got := p.clientOf(r); got != "203.0.113.7" {
		t.Errorf("two header lines: %q", got)
	}
}

// Behind another agent's proxy listed in ui.trusted_proxies, each client
// has its own lockout, and the cookie is Secure.
func TestLoginBehindTrustedProxy(t *testing.T) {
	f := newFixture(t)
	const ui = "ui: {name: proxy.dev.example.org, certificate: dev}"
	if !strings.Contains(f.initial, ui) {
		t.Fatal("fixture changed")
	}
	trusted := strings.Replace(f.initial, ui, "ui: {name: proxy.dev.example.org, certificate: dev, trusted_proxies: [10.0.60.5]}", 1)
	if err := os.WriteFile(f.config, []byte(trusted), 0o644); err != nil {
		t.Fatal(err)
	}
	f.start()
	login := func(client, pw string) *http.Response {
		b, _ := json.Marshal(map[string]string{"password": pw})
		r := httptest.NewRequest("POST", "/api/login", bytes.NewReader(b))
		r.RemoteAddr = "10.0.60.5:40000"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Forwarded-For", client)
		r.Header.Set("X-Forwarded-Proto", "https")
		w := httptest.NewRecorder()
		f.srv.ServeHTTP(w, r)
		return w.Result()
	}
	for range loginFailures {
		login("203.0.113.7", "wrong password!")
	}
	if code := login("203.0.113.7", password).StatusCode; code != http.StatusTooManyRequests {
		t.Fatalf("the failing client isn't locked out: %d", code)
	}
	resp := login("203.0.113.8", password)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("another client behind the same proxy is locked out: %d", resp.StatusCode)
	}
	if c := resp.Cookies(); len(c) != 1 || !c[0].Secure {
		t.Fatalf("cookie not Secure behind an HTTPS proxy: %+v", c)
	}
	if !strings.Contains(f.logged.String(), "client=203.0.113.8") {
		t.Errorf("the log doesn't name the client: %s", f.logged.String())
	}
}

// A client that failed once and never came back is forgotten.
func TestLoginFailuresPruned(t *testing.T) {
	ss := newSessions()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ss.now = func() time.Time { return now }
	fail := func(client string) {
		if err := ss.begin(client); err != nil {
			t.Fatal(err)
		}
		ss.end(client, true)
	}
	fail("10.0.0.1")
	fail("10.0.0.2")
	now = now.Add(loginLockout - time.Minute)
	fail("10.0.0.2") // still within its lockout: kept
	now = now.Add(2 * time.Minute)
	fail("10.0.0.3")
	if _, ok := ss.failures["10.0.0.1"]; ok {
		t.Errorf("an expired client kept: %v", ss.failures)
	}
	if len(ss.failures["10.0.0.2"]) == 0 || len(ss.failures["10.0.0.3"]) != 1 {
		t.Errorf("recent failures lost: %v", ss.failures)
	}
}
