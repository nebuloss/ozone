package ui

import (
	"bufio"
	"context"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/agentcmd"
	"github.com/nebuloss/ozone/internal/live"
)

func TestConfigView(t *testing.T) {
	f := newFixture(t)
	f.login()
	var v configViewJSON
	if code, body := f.do("GET", "/api/config", nil, &v); code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	origin := map[string]string{}
	groups := map[string]bool{}
	for _, s := range v.Settings {
		origin[s.Group+"/"+s.Key] = s.Origin + "=" + s.Value
		groups[s.Group] = true
	}
	for key, want := range map[string]string{
		"Agent/name":                  "file=dev",
		"Agent/admin_listen":          "default=localhost:2019",
		"Agent/database":              "file=" + f.db.Path(),
		"Agent/proxy_protocol":        "default=",
		"Zones/dev.example.org":       "database=authoritative",
		"DNS/enabled":                 "database=on",
		"DNS/listen":                  "default=10.0.50.1",
		"DNS/allow":                   "database=10.0.50.0/24",
		"DNS servers/Example":         "database=10.0.10.1 · for example.com · no fallback",
		"Records/hermes.example.net":  "database=A 192.0.2.10 · Example overrides",
		"Web UI/ui.name":              "file=proxy.dev.example.org",
		"Certificates/dev":            "file=",
		"Sites/first.dev.example.org": "database=http://10.0.50.9:80 · HTTPS with dev",
		"Sites/proxy.dev.example.org": "file=http://127.0.0.1:2080 · HTTPS with dev",
	} {
		if got := origin[key]; got != want && !(strings.HasSuffix(want, "=") && strings.HasPrefix(got, want)) {
			t.Errorf("%s: %q, want %q", key, got, want)
		}
	}
	for _, g := range []string{"Agent", "Zones", "DNS", "DNS servers", "Records", "Web UI", "Certificates", "Sites"} {
		if !groups[g] {
			t.Errorf("group %s missing", g)
		}
	}
	if v.Path != f.config || v.Database != f.db.Path() || v.Error != "" {
		t.Fatalf("path %q, database %q, error %q", v.Path, v.Database, v.Error)
	}
}

func TestLogsTailAndAfter(t *testing.T) {
	f := newFixture(t)
	f.login()
	for i := uint64(1); i <= 700; i++ {
		f.log = append(f.log, agentcmd.LogEntry{Seq: i, Kind: "http", Host: "a.dev.example.org"})
	}
	var p agentcmd.LogPage
	f.do("GET", "/api/logs", nil, &p)
	if len(p.Entries) != logTail || p.Entries[0].Seq != 201 || p.Last != 700 {
		t.Fatalf("tail: %d entries from %d, last %d", len(p.Entries), p.Entries[0].Seq, p.Last)
	}
	f.do("GET", "/api/logs?after=698", nil, &p)
	if len(p.Entries) != 2 || p.Entries[0].Seq != 699 {
		t.Fatalf("after: %+v", p.Entries)
	}
	if code, _ := f.do("GET", "/api/logs?after=x", nil, nil); code != http.StatusBadRequest {
		t.Fatalf("bad after: %d", code)
	}
}

// TestLogEntry: one entry by id, with its detail; a forgotten one is a 404
// that says why.
func TestLogEntry(t *testing.T) {
	f := newFixture(t)
	f.login()
	f.log = append(f.log, agentcmd.LogEntry{Seq: 1, ID: "Zm9vYmFyYmF6cXV4cXV1eA", Kind: "http", Host: "a.dev.example.org", Detail: &agentcmd.LogDetail{
		RequestHeaders: []agentcmd.LogHeader{{Name: "Cookie", Value: "•••"}},
		Upstream:       "10.0.50.9:80",
	}})
	var e agentcmd.LogEntry
	if code, body := f.do("GET", "/api/logs/Zm9vYmFyYmF6cXV4cXV1eA", nil, &e); code != http.StatusOK || e.Detail == nil || e.Detail.Upstream != "10.0.50.9:80" || e.Detail.RequestHeaders[0].Value != "•••" {
		t.Fatalf("found: %d %s", code, body)
	}
	code, body := f.do("GET", "/api/logs/AAAAAAAAAAAAAAAAAAAAAA", nil, nil)
	if code != http.StatusNotFound || !strings.Contains(body, "no longer in the agent's memory: it keeps the last 5000") {
		t.Fatalf("unknown: %d %s", code, body)
	}
	// Like every call, signed in only.
	f.client.Jar, _ = cookiejar.New(nil)
	if code, _ := f.do("GET", "/api/logs/Zm9vYmFyYmF6cXV4cXV1eA", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("signed out: %d", code)
	}
}

// TestLogsByHost: a quiet site's requests are found among a busy agent's,
// the host filter applying before the tail.
func TestLogsByHost(t *testing.T) {
	f := newFixture(t)
	f.login()
	for i := uint64(1); i <= 700; i++ {
		host := "busy.dev.example.org"
		if i%100 == 0 {
			host = "quiet.dev.example.org"
		}
		f.log = append(f.log, agentcmd.LogEntry{Seq: i, Kind: "http", Host: host})
	}
	var p agentcmd.LogPage
	f.do("GET", "/api/logs?host=Quiet.dev.example.org", nil, &p)
	if len(p.Entries) != 7 || p.Entries[0].Seq != 100 || p.Last != 700 {
		t.Fatalf("host: %+v, last %d", p.Entries, p.Last)
	}
	f.do("GET", "/api/logs?host=quiet.dev.example.org&tail=2", nil, &p)
	if len(p.Entries) != 2 || p.Entries[0].Seq != 600 {
		t.Fatalf("host tail: %+v", p.Entries)
	}
	f.do("GET", "/api/logs?host=quiet.dev.example.org&after=550", nil, &p)
	if len(p.Entries) != 2 || p.Entries[0].Seq != 600 {
		t.Fatalf("host after: %+v", p.Entries)
	}
	f.do("GET", "/api/logs?tail=20", nil, &p)
	if len(p.Entries) != 20 || p.Entries[0].Seq != 681 {
		t.Fatalf("tail 20: %d entries", len(p.Entries))
	}
}

// TestFollowLogsDoesNotSpin: with an agent logging without pause, the
// follower reads at most about once per logPace, and reads the
// configuration again only when it changes.
func TestFollowLogsDoesNotSpin(t *testing.T) {
	f := newFixture(t)
	var mu sync.Mutex
	var calls int
	configs := map[*agentcfg.Config]bool{}
	var seq uint64
	f.srv.cfg.Logs = func(_ context.Context, c *agentcfg.Config, q agentcmd.LogQuery) (*agentcmd.LogPage, error) {
		mu.Lock()
		defer mu.Unlock()
		calls++
		configs[c] = true
		// Always something new: a resolver under steady traffic.
		seq++
		return &agentcmd.LogPage{Boot: "b1", Last: seq, Entries: []agentcmd.LogEntry{{Seq: seq, Kind: "dns", Host: "x.example"}}}, nil
	}
	sub := f.srv.hub.Subscribe([]live.Topic{live.Logs})
	defer f.srv.hub.Unsubscribe(sub)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		f.srv.followLogs(ctx)
		close(done)
	}()
	time.Sleep(1200 * time.Millisecond)
	f.srv.hub.Changed(live.Config)
	time.Sleep(800 * time.Millisecond)
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	// 2 s at one read per 500 ms is about 4; without the pace, thousands.
	if calls < 2 || calls > 6 {
		t.Errorf("%d reads of the agent's log in 2 s", calls)
	}
	// Read once at the start and once after the change.
	if len(configs) != 2 {
		t.Errorf("configuration read %d times", len(configs))
	}
}

func TestEventsTellAChange(t *testing.T) {
	f := newFixture(t)
	f.login()
	ctx, cancel := context.WithCancel(context.Background())
	go f.srv.Run(ctx)

	req, _ := http.NewRequestWithContext(ctx, "GET", f.ts.URL+"/api/events?topics=sites,bogus", nil)
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	lines := make(chan string, 64)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	if code, body := f.do("POST", "/api/sites", newSite("new.dev.example.org", "http://10.0.50.7:80", ""), nil); code/100 != 2 {
		t.Fatalf("add: %d %s", code, body)
	}
	deadline := time.After(5 * time.Second)
	for got := false; !got; {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatal("stream ended")
			}
			got = l == "event: sites"
		case <-deadline:
			t.Fatal("no notice for the change")
		}
	}
	// Stopping the UI ends the stream, so the tab reconnects to the next one.
	cancel()
	for {
		select {
		case _, ok := <-lines:
			if !ok {
				return
			}
		case <-time.After(5 * time.Second):
			t.Fatal("stream outlived the UI")
		}
	}
}

func TestEventsNeedASession(t *testing.T) {
	f := newFixture(t)
	if code, _ := f.do("GET", "/api/events?topics=sites", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("%d", code)
	}
}
