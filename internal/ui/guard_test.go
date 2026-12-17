package ui

import (
	"net/http"
	"strings"
	"testing"

	"github.com/nebuloss/ozone/internal/store"
)

func TestChecksUndoAChangeThatBreaksASite(t *testing.T) {
	f := newFixture(t)
	f.login()
	site := store.Site{Name: "app.dev.example.org", Upstream: "http://10.0.50.7:80", Certificate: "dev",
		HealthChecks: []store.HealthCheck{{Path: "/health", Status: 200}, {Path: " "}}}
	if code, body := f.do("POST", "/api/sites", site, nil); code != http.StatusOK {
		t.Fatalf("add: %d %s", code, body)
	}
	got := f.data().Sites
	if len(got) != 2 || len(got[0].HealthChecks) != 1 || got[0].HealthChecks[0] != (store.HealthCheck{Path: "/health", Status: 200}) {
		t.Fatalf("stored checks: %+v", got)
	}

	// Breaking the upstream: undone, the agent put back, nothing stored.
	applied := f.appliedCount()
	site.Upstream = "http://broken:80"
	code, body := f.do("PUT", "/api/sites/app.dev.example.org", site, nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "app.dev.example.org: GET /health: answered 502, want 200") {
		t.Fatalf("breaking change: %d %s", code, body)
	}
	if up := f.data().Sites[0].Upstream; up != "http://10.0.50.7:80" {
		t.Fatalf("stored upstream %s", up)
	}
	if f.appliedCount() != applied+2 || f.lastApplied().Site("app.dev.example.org").Upstream != "http://10.0.50.7:80" {
		t.Fatalf("the agent wasn't put back: %d applies", f.appliedCount()-applied)
	}

	// A change that keeps it answering goes through.
	site.Upstream = "http://10.0.50.8:80"
	if code, body := f.do("PUT", "/api/sites/app.dev.example.org", site, nil); code != http.StatusOK {
		t.Fatalf("good change: %d %s", code, body)
	}

	// A check failing already doesn't hold changes back.
	site.Upstream = "http://broken:80"
	site.HealthChecks = nil
	if code, body := f.do("PUT", "/api/sites/app.dev.example.org", site, nil); code != http.StatusOK {
		t.Fatalf("dropping the checks: %d %s", code, body)
	}
	site.HealthChecks = []store.HealthCheck{{Path: "/"}}
	if code, body := f.do("PUT", "/api/sites/app.dev.example.org", site, nil); code != http.StatusOK {
		t.Fatalf("a check on a broken site: %d %s", code, body)
	}
	site.Upstream = "http://broken-too:80"
	if code, body := f.do("PUT", "/api/sites/app.dev.example.org", site, nil); code != http.StatusOK {
		t.Fatalf("a change to a broken site: %d %s", code, body)
	}
}

func TestChecksAreValidated(t *testing.T) {
	f := newFixture(t)
	f.login()
	for _, k := range []store.HealthCheck{{Path: "health"}, {Path: "/a b"}, {Path: "/", Status: 42}} {
		site := store.Site{Name: "app.dev.example.org", Upstream: "http://10.0.50.7:80", HealthChecks: []store.HealthCheck{k}}
		if code, body := f.do("POST", "/api/sites", site, nil); code != http.StatusUnprocessableEntity || !strings.Contains(body, "check") {
			t.Errorf("%+v: %d %s", k, code, body)
		}
	}
	twice := store.Site{Name: "app.dev.example.org", Upstream: "http://10.0.50.7:80", HealthChecks: []store.HealthCheck{{Path: "/"}, {Path: "/", Status: 200}}}
	if code, body := f.do("POST", "/api/sites", twice, nil); code != http.StatusUnprocessableEntity || !strings.Contains(body, "listed twice") {
		t.Errorf("twice: %d %s", code, body)
	}
}
