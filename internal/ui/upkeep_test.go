package ui

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	"github.com/nebuloss/ozone/internal/agentcmd"
)

// Each change made is logged with what it was; each refused one at WARN,
// with who asked, the request and why, whichever step refused it.
func TestChangesAreLogged(t *testing.T) {
	f := newFixture(t)
	f.login()
	has := func(why string, parts ...string) {
		t.Helper()
		for _, line := range strings.Split(f.logged.String(), "\n") {
			all := true
			for _, p := range parts {
				all = all && strings.Contains(line, p)
			}
			if all {
				return
			}
		}
		t.Errorf("%s: no line with %q in\n%s", why, parts, f.logged.String())
	}

	f.do("POST", "/api/sites", newSite("new.dev.example.org", "http://10.0.50.7:80", ""), nil)
	has("site added", "level=INFO", `msg="site saved"`, "user=admin", `action="POST /api/sites"`, "site=new.dev.example.org", "upstream=http://10.0.50.7:80")
	f.do("DELETE", "/api/dns/records/1", nil, nil)
	has("record removed", `msg="record removed"`, `action="DELETE /api/dns/records/1"`, `name="hermes.example.net A 192.0.2.10"`)

	f.mu.Lock()
	f.refuse = errors.New("caddy said no")
	f.mu.Unlock()
	if code, _ := f.do("DELETE", "/api/sites/first.dev.example.org", nil, nil); code != http.StatusUnprocessableEntity {
		t.Fatalf("refusal: %d", code)
	}
	has("agent refused", "level=WARN", `msg="change refused"`, "user=admin", `action="DELETE /api/sites/first.dev.example.org"`, "status=422", "caddy said no")
	f.mu.Lock()
	f.refuse = nil
	f.mu.Unlock()

	f.do("POST", "/api/dns/records", map[string]any{"name": "x.example.net", "type": "MX", "value": "x", "group_id": 1}, nil)
	has("bad input", "level=WARN", `action="POST /api/dns/records"`, "status=400", `type \"MX\"`)
	f.do("POST", "/api/sites", map[string]any{"bogus": 1}, nil)
	has("unreadable body", "level=WARN", "status=400", "bad request")
	csrf := f.csrf
	f.csrf = ""
	f.do("PUT", "/api/settings", map[string]any{"proxy_protocol": []string{}}, nil)
	f.csrf = csrf
	has("no CSRF token", "level=WARN", `action="PUT /api/settings"`, "status=403", "CSRF")
}

// A live stream ends with its session: at logout, or when the password
// changes, not up to streamLife later. Other sessions' streams go on.
func TestStreamEndsWithItsSession(t *testing.T) {
	for _, end := range []string{"logout", "passwd"} {
		t.Run(end, func(t *testing.T) {
			f := newFixture(t)
			f.login()
			jar, _ := cookiejar.New(nil)
			other := &fixture{t: t, ts: f.ts, client: &http.Client{Jar: jar}}
			other.login()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			open := func(x *fixture) chan struct{} {
				req, _ := http.NewRequestWithContext(ctx, "GET", f.ts.URL+"/api/events?topics=sites", nil)
				resp, err := x.client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("stream: %d", resp.StatusCode)
				}
				done := make(chan struct{})
				go func() {
					io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					close(done)
				}()
				return done
			}
			mine, theirs := open(f), open(other)
			switch end {
			case "logout":
				if code, _ := f.do("POST", "/api/logout", nil, nil); code != http.StatusNoContent {
					t.Fatalf("logout: %d", code)
				}
			case "passwd":
				hash, _ := HashPassword("set from the shell")
				if err := f.db.SetAdmin(context.Background(), "admin", hash); err != nil {
					t.Fatal(err)
				}
				f.srv.accountChanged(context.Background())
			}
			select {
			case <-mine:
			case <-time.After(5 * time.Second):
				t.Fatal("the stream outlived its session")
			}
			select {
			case <-theirs:
				if end == "logout" {
					t.Fatal("another session's stream ended at logout")
				}
			case <-time.After(300 * time.Millisecond):
				if end == "passwd" {
					t.Fatal("a stream outlived the password")
				}
			}
		})
	}
}

// The UI's own commits aren't seen again by the file watch: one check run
// per change, not two. A write from elsewhere still is.
func TestOwnChangesNotWatchedAgain(t *testing.T) {
	f := newFixture(t)
	f.srv.files.poll = 20 * time.Millisecond
	f.login()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.srv.Run(ctx)
	runs := func() int {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.runs
	}
	settled := func() int {
		// The checks run in the background: wait until they stop moving.
		n := runs()
		for {
			time.Sleep(200 * time.Millisecond)
			if m := runs(); m == n && !f.srv.checks.stats().Running {
				return m
			}
			n = runs()
		}
	}
	before := settled()
	if code, body := f.do("POST", "/api/sites", newSite("new.dev.example.org", "http://10.0.50.7:80", ""), nil); code != http.StatusOK {
		t.Fatalf("add: %d %s", code, body)
	}
	if code, _ := f.do("POST", "/api/notices/read", map[string]any{"ids": []string{"some notice"}}, nil); code != http.StatusNoContent {
		t.Fatalf("mark: %d", code)
	}
	if n := settled(); n != before+1 {
		t.Fatalf("%d check runs for one change, want 1", n-before)
	}
	// ozone import, say: another process writing.
	if err := f.db.MarkNotices(context.Background(), []string{"from elsewhere"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for runs() == before+1 {
		if time.Now().After(deadline) {
			t.Fatal("a write from elsewhere went unnoticed")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Reading the notices writes nothing, unless a mark's notice is gone.
func TestNoticesReadWritesOnlyToForget(t *testing.T) {
	f := newFixture(t)
	f.login()
	before := f.srv.dataStamp()
	for range 3 {
		if code, _ := f.do("GET", "/api/notices", nil, nil); code != http.StatusOK {
			t.Fatalf("notices: %d", code)
		}
	}
	if f.srv.dataStamp() != before {
		t.Fatal("reading the notices wrote to the database")
	}
	if err := f.db.MarkNotices(context.Background(), []string{"check:gone:DNS"}); err != nil {
		t.Fatal(err)
	}
	f.do("GET", "/api/notices", nil, nil)
	marks, err := f.db.NoticesRead(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := marks["check:gone:DNS"]; ok {
		t.Fatal("a gone notice's mark was kept")
	}
	f.srv.files.mu.Lock()
	own := f.srv.files.data == f.srv.dataStamp()
	f.srv.files.mu.Unlock()
	if !own {
		t.Error("the UI's own write would be taken for a change from elsewhere")
	}
}

// A site's page reads one thing: the site, the zones and its checks.
func TestSiteDetail(t *testing.T) {
	f := newFixture(t)
	f.mu.Lock()
	f.report.Checks = append(f.report.Checks,
		agentcmd.Result{State: agentcmd.OK, Subject: "first.dev.example.org", Detail: "DNS answers 10.0.50.1"},
		agentcmd.Result{State: agentcmd.Fail, Subject: "first.dev.example.org", Detail: "upstream unreachable"},
	)
	f.mu.Unlock()
	f.login()
	f.do("GET", "/api/overview?fresh=1", nil, nil) // the startup run had the old report
	var d siteDetail
	if code, body := f.do("GET", "/api/sites/first.dev.example.org", nil, &d); code != http.StatusOK {
		t.Fatalf("site: %d %s", code, body)
	}
	if d.Name != "first.dev.example.org" || !d.HTTPS || len(d.Zones) != 1 || d.Zones[0] != "dev.example.org" {
		t.Fatalf("site: %+v", d)
	}
	if d.Checks == nil || d.Checks.Kind != "site" || d.Checks.State != agentcmd.Fail || len(d.Checks.Checks) != 2 || d.CheckedAt.IsZero() {
		t.Fatalf("checks: %+v at %v", d.Checks, d.CheckedAt)
	}
	f.do("POST", "/api/sites", newSite("new.dev.example.org", "http://10.0.50.7:80", ""), nil)
	_, body := f.do("GET", "/api/sites/new.dev.example.org", nil, nil)
	if !strings.Contains(body, `"checks":null`) || !strings.Contains(body, `"zones":["dev.example.org"]`) {
		t.Fatalf("a site not checked yet: %s", body)
	}
}

// The build's files that keep their names are cached an hour; the hashed
// assets for good; index.html never.
func TestStaticFilesCached(t *testing.T) {
	f := newFixture(t)
	for path, want := range map[string]string{
		"/theme.js":      "public, max-age=3600",
		"/favicon.svg":   "public, max-age=3600",
		"/favicon.ico":   "public, max-age=3600",
		"/assets/app.js": "public, max-age=31536000, immutable",
		"/":              "no-store",
		"/sites":         "no-store",
	} {
		resp, err := f.client.Get(f.ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got := resp.Header.Get("Cache-Control"); resp.StatusCode != http.StatusOK || got != want {
			t.Errorf("%s: %d, Cache-Control %q, want %q", path, resp.StatusCode, got, want)
		}
	}
}
