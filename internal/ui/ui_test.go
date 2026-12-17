package ui

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/agentcmd"
	"github.com/nebuloss/ozone/internal/store"
)

func writeCert(t *testing.T, dir, name string, notAfter time.Time, hosts ...string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: hosts[0]},
		Issuer:       pkix.Name{CommonName: "test"},
		DNSNames:     hosts,
		NotBefore:    notAfter.Add(-90 * 24 * time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cert := filepath.Join(dir, name+".crt")
	keyPath := filepath.Join(dir, name+".key")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600); err != nil {
		t.Fatal(err)
	}
	return cert, keyPath
}

type fixture struct {
	probes  []string // the checks run: site name and path
	t       *testing.T
	dir     string
	config  string // config.yaml's path
	initial string // and what it held
	db      *store.Store
	ts      *httptest.Server
	client  *http.Client
	csrf    string
	mu      sync.Mutex
	applied []*agentcfg.Config
	refuse  error
	report  *agentcmd.Report
	runs    int
	srv     *Server
	log     []agentcmd.LogEntry
	lookups []string  // server names asked
	logged  logBuffer // what the UI logged
}

// logBuffer is the UI's log, written and read from several goroutines.
type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

const password = "correct horse battery"

// newFixture is an agent with config.yaml, a database holding a zone, DNS
// (a server, a record) and one site, and the account admin/password.
func newFixture(t *testing.T) *fixture {
	f := newBareFixture(t, true)
	ctx := context.Background()
	err := f.db.Update(ctx, func(tx *store.Tx) error {
		return tx.Import(ctx, &store.Data{
			DNS:   store.DNSSettings{Enabled: true, Allow: []string{"10.0.50.0/24"}},
			Zones: []store.Zone{{Suffix: "dev.example.org", Mode: "authoritative"}},
			Servers: []store.Server{
				{Name: "Example", Names: []string{"example.com"}, NoFallback: true, Upstreams: []store.Upstream{{Proto: "udp", Addr: "10.0.10.1"}}},
			},
			Groups:  []store.Group{{ID: 1, Name: "Example overrides"}},
			Records: []store.Record{{GroupID: 1, Name: "hermes.example.net", Type: "A", Value: "192.0.2.10"}},
			Sites:   []store.Site{{Name: "first.dev.example.org", Upstream: "http://10.0.50.9:80", Certificate: "dev"}},
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	hash, err := HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetAdmin(ctx, "admin", hash); err != nil {
		t.Fatal(err)
	}
	f.start()
	return f
}

// newBareFixture is config.yaml and an empty database; start serves it.
func newBareFixture(t *testing.T, withUI bool) *fixture {
	t.Helper()
	failureBackoff = 0
	dir := t.TempDir()
	now := time.Now()
	devCert, devKey := writeCert(t, dir, "dev", now.Add(60*24*time.Hour), "*.dev.example.org")
	otherCert, otherKey := writeCert(t, dir, "other", now.Add(60*24*time.Hour), "other.example.com")
	config := `# The lab agent, written by provisioning.
name: dev
address: 10.0.50.1
database: ozone.db
certificates:
  - {name: dev, cert: ` + devCert + `, key: ` + devKey + `}
  - {name: other, cert: ` + otherCert + `, key: ` + otherKey + `}
`
	if withUI {
		config += "ui: {name: proxy.dev.example.org, certificate: dev}\n"
	}
	f := &fixture{t: t, dir: dir, report: &agentcmd.Report{Version: "test", Checks: []agentcmd.Result{
		{State: agentcmd.OK, Subject: "agent dev", Detail: "running its configuration"},
	}}, config: filepath.Join(dir, "config.yaml"), initial: config}
	if err := os.WriteFile(f.config, []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(context.Background(), filepath.Join(dir, "ozone.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f.db = db
	return f
}

func (f *fixture) start() {
	t := f.t
	srv, err := New(Config{
		ConfigPath: f.config,
		Store:      f.db,
		Version:    "test",
		Logger:     slog.New(slog.NewTextHandler(&f.logged, nil)),
		Apply: func(_ context.Context, c *agentcfg.Config) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.refuse != nil {
				return f.refuse
			}
			f.applied = append(f.applied, c)
			return nil
		},
		// A site answers 502 when its upstream says "broken", 200 else.
		Probe: func(_ context.Context, _ *agentcfg.Config, x *agentcfg.Site, path string) (int, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.probes = append(f.probes, x.Name+path)
			if strings.Contains(x.Upstream, "broken") {
				return 502, nil
			}
			return 200, nil
		},
		Status: func(_ context.Context, _ *agentcfg.Config) (*agentcmd.Report, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.runs++
			r := *f.report
			return &r, nil
		},
		Lookup: func(_ context.Context, _ *agentcfg.Config, server, name, qtype string) (*agentcmd.Answer, error) {
			f.mu.Lock()
			f.lookups = append(f.lookups, server)
			f.mu.Unlock()
			switch server {
			case "":
				return &agentcmd.Answer{Rcode: "NOERROR", Result: "local", Values: []string{"10.0.50.1"}}, nil
			case "Gone":
				return nil, fmt.Errorf("%w: no such DNS server", agentcmd.ErrUnknownServer)
			}
			return &agentcmd.Answer{Rcode: "NOERROR", Result: "rejected", Server: server, Rejected: true, Values: []string{"192.168.1.4"}}, nil
		},
		Logs: func(_ context.Context, _ *agentcfg.Config, q agentcmd.LogQuery) (*agentcmd.LogPage, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			p := &agentcmd.LogPage{Boot: "b1", Entries: []agentcmd.LogEntry{}}
			for _, e := range f.log {
				p.Last = e.Seq
				if e.Seq > q.After && (q.Host == "" || e.Host == q.Host) && (q.Tail > 0 || q.Limit <= 0 || len(p.Entries) < q.Limit) {
					p.Entries = append(p.Entries, e)
				}
			}
			if q.Tail > 0 && len(p.Entries) > q.Tail {
				p.Entries = p.Entries[len(p.Entries)-q.Tail:]
			}
			return p, nil
		},
		LogEntry: func(_ context.Context, _ *agentcfg.Config, id string) (*agentcmd.LogEntry, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			for _, e := range f.log {
				if e.ID == id {
					return &e, nil
				}
			}
			return nil, fmt.Errorf("%w: no such log entry", agentcmd.ErrLogGone)
		},
		Web: fstest.MapFS{
			"index.html":    {Data: []byte("<!doctype html><title>ozone</title>")},
			"assets/app.js": {Data: []byte("console.log(1)")},
			"theme.js":      {Data: []byte("document.documentElement.dataset.theme = 'dark'")},
			"favicon.svg":   {Data: []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"/>")},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.srv = srv
	f.ts = httptest.NewServer(srv)
	t.Cleanup(f.ts.Close)
	jar, _ := cookiejar.New(nil)
	f.client = &http.Client{Jar: jar}
}

// do sends a JSON request with the session's CSRF token and decodes the
// answer into out when given.
func (f *fixture) do(method, path string, body any, out any) (int, string) {
	f.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, f.ts.URL+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if f.csrf != "" {
		req.Header.Set(csrfHeader, f.csrf)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode/100 == 2 {
		if err := json.Unmarshal(b, out); err != nil {
			f.t.Fatalf("%s %s: %v\n%s", method, path, err, b)
		}
	}
	return resp.StatusCode, string(b)
}

func (f *fixture) login() {
	f.t.Helper()
	var s sessionJSON
	if code, body := f.do("POST", "/api/login", map[string]string{"user": "admin", "password": password}, &s); code != http.StatusOK {
		f.t.Fatalf("login: %d %s", code, body)
	}
	if s.User != "admin" || s.CSRF == "" || s.Agent == nil || s.Agent.Name != "dev" || !s.DNS {
		f.t.Fatalf("session: %+v", s)
	}
	f.csrf = s.CSRF
}

// data is the database now.
func (f *fixture) data() *store.Data {
	f.t.Helper()
	d, err := f.db.Data(context.Background())
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

func (f *fixture) file() string {
	b, _ := os.ReadFile(f.config)
	return string(b)
}

func (f *fixture) lastApplied() *agentcfg.Config {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.applied) == 0 {
		return nil
	}
	return f.applied[len(f.applied)-1]
}

func (f *fixture) appliedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.applied)
}

func newSite(name, upstream, cert string) store.Site {
	return store.Site{Name: name, Upstream: upstream, Certificate: cert}
}

func TestLoginRequired(t *testing.T) {
	f := newFixture(t)
	code, body := f.do("GET", "/api/session", nil, nil)
	if code != http.StatusUnauthorized || !strings.Contains(body, `"name":"dev"`) || !strings.Contains(body, `"needs_setup":false`) {
		t.Fatalf("session before login: %d %s", code, body)
	}
	if code, _ := f.do("GET", "/api/sites", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("sites without session: %d", code)
	}
	if code, _ := f.do("POST", "/api/login", map[string]string{"user": "admin", "password": "wrong password!"}, nil); code != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", code)
	}
	if code, _ := f.do("POST", "/api/login", map[string]string{"user": "root", "password": password}, nil); code != http.StatusUnauthorized {
		t.Fatalf("wrong user: %d", code)
	}
	// The password alone signs in: there is one account.
	if code, body := f.do("POST", "/api/login", map[string]string{"password": password}, nil); code != http.StatusOK {
		t.Fatalf("password only: %d %s", code, body)
	}
	f.do("POST", "/api/logout", nil, nil)
	// The account is the console's only: nothing on the web sets or
	// changes it.
	f.login()
	for _, p := range []string{"/api/setup", "/api/password"} {
		if code, _ := f.do("POST", p, map[string]string{"user": "evil", "password": "a long password!", "current": password, "next": "a long password!"}, nil); code != http.StatusNotFound {
			t.Errorf("POST %s: %d", p, code)
		}
	}
}

// No account yet: the login page is told to have one set on the agent's
// console, and logging in says so too.
func TestFirstRunNeedsConsole(t *testing.T) {
	f := newBareFixture(t, false)
	f.start()
	code, body := f.do("GET", "/api/session", nil, nil)
	if code != http.StatusUnauthorized || !strings.Contains(body, `"needs_setup":true`) || !strings.Contains(body, `"min_password_len":8`) || !strings.Contains(body, `"agent":{"name":"dev"`) {
		t.Fatalf("first run: %d %s", code, body)
	}
	code, body = f.do("POST", "/api/login", map[string]string{"user": "admin", "password": password}, nil)
	if code != http.StatusConflict || !strings.Contains(body, "There is no account yet: run ozone passwd on the agent.") {
		t.Fatalf("login before an account: %d %s", code, body)
	}
	if code, _ := f.do("POST", "/api/setup", map[string]string{"user": "admin", "password": password}, nil); code != http.StatusNotFound {
		t.Fatalf("setup from the web: %d", code)
	}

	// ozone passwd on the agent.
	hash, _ := HashPassword(password)
	if err := f.db.SetAdmin(context.Background(), "admin", hash); err != nil {
		t.Fatal(err)
	}
	f.srv.accountChanged(context.Background())
	if _, body := f.do("GET", "/api/session", nil, nil); !strings.Contains(body, `"needs_setup":false`) {
		t.Fatalf("after ozone passwd: %s", body)
	}
	var s sessionJSON
	if code, body := f.do("POST", "/api/login", map[string]string{"user": "admin", "password": password}, &s); code != http.StatusOK || s.DNS {
		t.Fatalf("login: %d %s", code, body)
	}
	f.csrf = s.CSRF

	// The empty database doesn't validate (no zones): pages still answer,
	// the config view says why, and the first zone can be added.
	var list sitesList
	if code, _ := f.do("GET", "/api/sites", nil, &list); code != http.StatusOK || len(list.Sites) != 0 {
		t.Fatalf("sites: %+v", list)
	}
	var v configViewJSON
	f.do("GET", "/api/config", nil, &v)
	if !strings.Contains(v.Error, "no zones") {
		t.Fatalf("config error: %q", v.Error)
	}
	if code, body := f.do("POST", "/api/sites", newSite("a.dev.example.org", "http://10.0.50.7", ""), nil); code != http.StatusUnprocessableEntity || !strings.Contains(body, "no zones") {
		t.Fatalf("site before a zone: %d %s", code, body)
	}
	if code, body := f.do("POST", "/api/dns/zones", map[string]string{"suffix": "Dev.Example.org."}, nil); code != http.StatusOK || !strings.Contains(body, `"mode":"authoritative"`) {
		t.Fatalf("first zone: %d %s", code, body)
	}
	if code, body := f.do("POST", "/api/sites", newSite("a.dev.example.org", "http://10.0.50.7", ""), nil); code != http.StatusOK {
		t.Fatalf("first site: %d %s", code, body)
	}
}

// ozone passwd, from the console, ends every session when the watch
// sees it.
func TestPasswdFromShellEndsSessions(t *testing.T) {
	f := newFixture(t)
	f.login()
	jar, _ := cookiejar.New(nil)
	second := &fixture{t: t, ts: f.ts, client: &http.Client{Jar: jar}}
	second.login()
	// Nothing changed: the sessions stay.
	f.srv.accountChanged(context.Background())
	if code, _ := f.do("GET", "/api/sites", nil, nil); code != http.StatusOK {
		t.Fatalf("session ended for nothing: %d", code)
	}
	hash, _ := HashPassword("set from the shell")
	if err := f.db.SetAdmin(context.Background(), "root", hash); err != nil {
		t.Fatal(err)
	}
	f.srv.accountChanged(context.Background())
	for _, x := range []*fixture{f, second} {
		if code, _ := x.do("GET", "/api/sites", nil, nil); code != http.StatusUnauthorized {
			t.Fatalf("session survived: %d", code)
		}
	}
	if code, _ := f.do("POST", "/api/login", map[string]string{"user": "admin", "password": password}, nil); code != http.StatusUnauthorized {
		t.Fatalf("old account: %d", code)
	}
	if code, _ := f.do("POST", "/api/login", map[string]string{"user": "root", "password": "set from the shell"}, nil); code != http.StatusOK {
		t.Fatalf("new account: %d", code)
	}

	// A login right after `ozone passwd`, before the database watch has
	// noticed: the watch, coming late, must not end it.
	hash, _ = HashPassword("set again from the shell")
	if err := f.db.SetAdmin(context.Background(), "root", hash); err != nil {
		t.Fatal(err)
	}
	if code, _ := f.do("POST", "/api/login", map[string]string{"user": "root", "password": "set again from the shell"}, nil); code != http.StatusOK {
		t.Fatalf("login after passwd: %d", code)
	}
	f.srv.accountChanged(context.Background())
	if code, _ := f.do("GET", "/api/sites", nil, nil); code != http.StatusOK {
		t.Fatalf("the late watch ended the new login: %d", code)
	}
}

func TestCSRFAndContentType(t *testing.T) {
	f := newFixture(t)
	f.login()
	before := f.data()
	good := f.csrf
	f.csrf = "forged"
	if code, _ := f.do("POST", "/api/sites", newSite("a.dev.example.org", "http://10.0.50.7:3000", ""), nil); code != http.StatusForbidden {
		t.Fatalf("forged token: %d", code)
	}
	f.csrf = good
	req, _ := http.NewRequest("POST", f.ts.URL+"/api/sites", strings.NewReader("name=a.dev.example.org"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set(csrfHeader, good)
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnsupportedMediaType {
		t.Fatalf("form body: %d", resp.StatusCode)
	}
	if !agentcfg.SameData(before, f.data()) {
		t.Fatal("the database changed by a refused request")
	}
}

func TestAddSiteWithCertificate(t *testing.T) {
	f := newFixture(t)
	f.login()
	var certs []certJSON
	f.do("GET", "/api/certificates?for=forgejo.dev.example.org", nil, &certs)
	if len(certs) != 2 || certs[0].Name != "dev" || certs[0].Covers == nil || !*certs[0].Covers || *certs[1].Covers || certs[0].Names[0] != "*.dev.example.org" {
		t.Fatalf("certificates for the name: %+v", certs)
	}
	var saved siteJSON
	code, body := f.do("POST", "/api/sites", newSite("Forgejo.dev.example.org", "http://10.0.50.7:3000", "dev"), &saved)
	if code != http.StatusOK || saved.Name != "forgejo.dev.example.org" || !saved.HTTPS || saved.Cert == nil || strings.Contains(body, "locked") {
		t.Fatalf("save: %d %s", code, body)
	}
	s := f.lastApplied().Site("forgejo.dev.example.org")
	if s == nil || s.Certificate != "dev" {
		t.Fatalf("applied site: %+v", s)
	}
	if d := f.data(); len(d.Sites) != 2 || d.Sites[1].Name != "forgejo.dev.example.org" {
		t.Fatalf("database: %+v", d.Sites)
	}
	if f.file() != f.initial {
		t.Fatal("config.yaml written")
	}
	var list sitesList
	f.do("GET", "/api/sites", nil, &list)
	if len(list.Sites) != 3 || list.Sites[2].Name != "proxy.dev.example.org" || list.Zones[0] != "dev.example.org" {
		t.Fatalf("list: %+v", list)
	}
	if code, _ := f.do("POST", "/api/sites", newSite("forgejo.dev.example.org", "http://10.0.50.7:3001", ""), nil); code != http.StatusConflict {
		t.Fatalf("duplicate: %d", code)
	}
	if code, _ := f.do("POST", "/api/sites", newSite("", "http://10.0.50.7:3001", ""), nil); code != http.StatusBadRequest {
		t.Fatalf("no name: %d", code)
	}
}

func TestCertificateMustCoverSite(t *testing.T) {
	f := newFixture(t)
	f.login()
	before := f.data()
	code, body := f.do("POST", "/api/sites", newSite("app.dev.example.org", "http://10.0.50.7:3000", "other"), nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "covers other.example.com, not app.dev.example.org") {
		t.Fatalf("want a refusal: %d %s", code, body)
	}
	if !agentcfg.SameData(before, f.data()) {
		t.Fatal("the database changed by a refused site")
	}
}

func TestSiteAliases(t *testing.T) {
	f := newFixture(t)
	f.login()
	in := newSite("wiki.dev.example.org", "http://10.0.50.7:3000", "dev")
	in.Aliases = []string{" Wiki ", "", "Docs.Dev.Example.Org."}
	var saved siteJSON
	if code, body := f.do("POST", "/api/sites", in, &saved); code != http.StatusOK {
		t.Fatalf("save: %d %s", code, body)
	}
	want := []string{"wiki", "docs.dev.example.org"}
	if !reflect.DeepEqual(saved.Aliases, want) || saved.Problem != "" {
		t.Fatalf("saved: %+v", saved)
	}
	if s := f.lastApplied().Site("wiki.dev.example.org"); s == nil || !reflect.DeepEqual(s.Aliases, want) {
		t.Fatalf("applied: %+v", s)
	}
	if d := f.data(); !reflect.DeepEqual(d.Sites[len(d.Sites)-1].Aliases, want) {
		t.Fatalf("database: %+v", d.Sites)
	}
	// Without aliases the list is [], not null.
	if _, body := f.do("GET", "/api/sites/first.dev.example.org", nil, nil); !strings.Contains(body, `"aliases":[]`) || !strings.Contains(body, `"redirects":[]`) {
		t.Fatalf("no aliases: %s", body)
	}
}

// A full-name alias of an HTTPS site must be covered by its certificate;
// a single label needn't be (it is served over plain HTTP only).
func TestCertificateMustCoverAlias(t *testing.T) {
	f := newFixture(t)
	f.login()
	before := f.data()
	in := newSite("app.dev.example.org", "http://10.0.50.7:3000", "dev")
	in.Aliases = []string{"app", "old.app.dev.example.org"}
	code, body := f.do("POST", "/api/sites", in, nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "not the alias old.app.dev.example.org") {
		t.Fatalf("want a refusal: %d %s", code, body)
	}
	if !agentcfg.SameData(before, f.data()) {
		t.Fatal("the database changed by a refused site")
	}
	// Written past the UI, the sites list says what is wrong.
	ctx := context.Background()
	if err := f.db.Update(ctx, func(tx *store.Tx) error { return tx.AddSite(ctx, agentcfg.CleanSite(in)) }); err != nil {
		t.Fatal(err)
	}
	var list sitesList
	f.do("GET", "/api/sites", nil, &list)
	var problem string
	for _, x := range list.Sites {
		if x.Name == "app.dev.example.org" {
			problem = x.Problem
		}
	}
	if problem != "the certificate doesn't cover the alias old.app.dev.example.org" {
		t.Fatalf("problem: %q", problem)
	}
}

func TestCertificatesReadOnly(t *testing.T) {
	f := newFixture(t)
	f.login()
	var one certJSON
	if code, _ := f.do("GET", "/api/certificates/dev", nil, &one); code != http.StatusOK || one.Cert == "" || len(one.UsedBy) != 2 {
		t.Fatalf("get: %d %+v", code, one)
	}
	for _, req := range [][2]string{{"POST", "/api/certificates"}, {"PUT", "/api/certificates/dev"}, {"DELETE", "/api/certificates/dev"}, {"POST", "/api/certificates/inspect"}} {
		if code, _ := f.do(req[0], req[1], map[string]string{"name": "x"}, nil); code != http.StatusMethodNotAllowed && code != http.StatusNotFound {
			t.Errorf("%s %s: %d", req[0], req[1], code)
		}
	}
	if code, _ := f.do("GET", "/api/certificates/nope", nil, nil); code != http.StatusNotFound {
		t.Errorf("missing: %d", code)
	}
}

func TestUISiteNotEditable(t *testing.T) {
	f := newFixture(t)
	f.login()
	for _, req := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/sites", newSite("proxy.dev.example.org", "http://10.0.50.7:1", "")},
		{"PUT", "/api/sites/proxy.dev.example.org", newSite("proxy.dev.example.org", "http://10.0.50.7:1", "")},
		{"PUT", "/api/sites/first.dev.example.org", newSite("proxy.dev.example.org", "http://10.0.50.7:1", "")},
		{"DELETE", "/api/sites/proxy.dev.example.org", nil},
	} {
		code, body := f.do(req.method, req.path, req.body, nil)
		if code != http.StatusConflict || !strings.Contains(body, "the web UI's own site") {
			t.Errorf("%s %s: %d %s", req.method, req.path, code, body)
		}
	}
	if code, _ := f.do("DELETE", "/api/sites/gone.dev.example.org", nil, nil); code != http.StatusNotFound {
		t.Errorf("missing site: %d", code)
	}
}

func TestRefusedChangeIsRolledBack(t *testing.T) {
	f := newFixture(t)
	f.login()
	f.do("POST", "/api/sites", newSite("a.dev.example.org", "http://10.0.50.7:1", ""), nil)
	before := f.data()
	f.mu.Lock()
	f.refuse = errors.New("caddy said no")
	f.mu.Unlock()
	for _, req := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/sites", newSite("b.dev.example.org", "http://10.0.50.7:2", "")},
		{"DELETE", "/api/sites/a.dev.example.org", nil},
		{"POST", "/api/dns/records", map[string]any{"name": "x.example.net", "type": "A", "value": "192.0.2.1", "group_id": 1}},
		{"DELETE", "/api/dns/groups/1", nil},
		{"PUT", "/api/dns/settings", map[string]any{"enabled": false}},
	} {
		code, body := f.do(req.method, req.path, req.body, nil)
		if code != http.StatusUnprocessableEntity || !strings.Contains(body, "caddy said no") {
			t.Fatalf("%s %s: want the agent's refusal: %d %s", req.method, req.path, code, body)
		}
	}
	if !agentcfg.SameData(before, f.data()) {
		t.Fatalf("not rolled back: %+v", f.data())
	}
}

func TestEditAndRemove(t *testing.T) {
	f := newFixture(t)
	f.login()
	f.do("POST", "/api/sites", newSite("a.dev.example.org", "http://10.0.50.7:1", ""), nil)
	if code, body := f.do("PUT", "/api/sites/a.dev.example.org", newSite("b.dev.example.org", "http://10.0.50.7:1", "dev"), nil); code != http.StatusOK {
		t.Fatalf("edit: %d %s", code, body)
	}
	if s := f.lastApplied().Site("b.dev.example.org"); s == nil || s.Certificate != "dev" || f.lastApplied().Site("a.dev.example.org") != nil {
		t.Fatalf("rename with HTTPS: %+v", f.lastApplied().Sites)
	}
	var one siteJSON
	if code, _ := f.do("GET", "/api/sites/b.dev.example.org", nil, &one); code != http.StatusOK || one.Certificate != "dev" {
		t.Fatalf("get: %+v", one)
	}
	if code, _ := f.do("PUT", "/api/sites/b.dev.example.org", newSite("first.dev.example.org", "http://10.0.50.7:1", ""), nil); code != http.StatusConflict {
		t.Fatalf("rename onto another: %d", code)
	}
	if code, _ := f.do("DELETE", "/api/sites/b.dev.example.org", nil, nil); code != http.StatusNoContent {
		t.Fatalf("remove: %d", code)
	}
	if code, _ := f.do("GET", "/api/sites/b.dev.example.org", nil, nil); code != http.StatusNotFound {
		t.Fatalf("removed site: %d", code)
	}
}

func TestOverviewIsCached(t *testing.T) {
	f := newFixture(t)
	f.mu.Lock()
	f.report.Checks = append(f.report.Checks,
		agentcmd.Result{State: agentcmd.OK, Subject: "first.dev.example.org", Detail: "DNS answers 10.0.50.1"},
		agentcmd.Result{State: agentcmd.Fail, Subject: "server Example", Detail: "10.0.10.1:53 unreachable"},
		agentcmd.Result{State: agentcmd.Info, Subject: "DNS queries since start", Detail: "none yet"},
	)
	f.report.Problems = 1
	f.mu.Unlock()
	f.login()
	var o overviewJSON
	f.do("GET", "/api/overview?fresh=1", nil, &o) // the startup run had the old report
	if o.Problems != 1 || len(o.Groups) != 3 || o.Groups[0].Subject != "server Example" || o.Groups[0].Kind != "server" || o.Groups[1].Kind != "agent" || o.Groups[2].Kind != "site" {
		t.Fatalf("overview: %+v", o)
	}
	if len(o.Info) != 1 || o.Sites != 2 || o.HTTPS != 2 || o.NextExpiry == nil || o.DNS == nil || o.DNS.Servers != 1 {
		t.Fatalf("overview facts: %+v", o)
	}
	f.mu.Lock()
	before := f.runs
	f.mu.Unlock()
	f.do("GET", "/api/overview", nil, &o)
	f.mu.Lock()
	runs := f.runs
	f.mu.Unlock()
	if runs != before {
		t.Fatalf("a second look ran the checks again (%d runs)", runs-before)
	}
	f.do("GET", "/api/overview?fresh=1", nil, &o)
	f.mu.Lock()
	runs = f.runs
	f.mu.Unlock()
	if runs != before+1 {
		t.Fatalf("fresh didn't run the checks (%d runs)", runs)
	}
}

// The overview calls the DNS upstreams servers, as the UI does: the count is
// "servers" and a server's checks are a group of kind "server".
func TestOverviewNamesServers(t *testing.T) {
	f := newFixture(t)
	f.mu.Lock()
	f.report.Checks = append(f.report.Checks, agentcmd.Result{State: agentcmd.OK, Subject: "server Example", Detail: "10.0.10.1:53 answers"})
	f.mu.Unlock()
	f.login()
	code, body := f.do("GET", "/api/overview?fresh=1", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("overview: %d %s", code, body)
	}
	for _, want := range []string{`"servers":1`, `"subject":"server Example","kind":"server"`} {
		if !strings.Contains(body, want) {
			t.Errorf("overview lacks %s: %s", want, body)
		}
	}
	if strings.Contains(strings.ToLower(body), "forwarder") {
		t.Errorf("overview still says forwarder: %s", body)
	}
}

func TestDNSView(t *testing.T) {
	f := newFixture(t)
	f.login()
	code, body := f.do("GET", "/api/dns", nil, nil)
	for _, want := range []string{
		`"enabled":true`, `"listen":[]`, `"allow":["10.0.50.0/24"]`,
		`"zones":[{"suffix":"dev.example.org","mode":"authoritative","names":[{"name":"first.dev.example.org","type":"A","value":"10.0.50.1","site":true},{"name":"proxy.dev.example.org","type":"A","value":"10.0.50.1","site":true}]}]`,
		`"groups":[{"id":1,"name":"Example overrides","records":[{"id":1,"name":"hermes.example.net","type":"A","value":"192.0.2.10"}]}]`,
		`"records":[{"id":1,"name":"hermes.example.net","type":"A","value":"192.0.2.10","group_id":1}]`,
		`"servers":[{"id":1,"name":"Example","upstreams":[{"proto":"udp","addr":"10.0.10.1","server_name":""}],"names":["example.com"],"except":[],"reject":[],"no_fallback":true,"position":0}]`,
	} {
		if code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("dns: missing %s in %d %s", want, code, body)
		}
	}
}

func TestDNSSettings(t *testing.T) {
	f := newFixture(t)
	f.login()
	var d dnsJSON
	if code, body := f.do("PUT", "/api/dns/settings", map[string]any{"enabled": true, "listen": []string{"10.0.50.2", " "}, "allow": []string{"10.0.50.0/24", "10.0.40.9"}}, &d); code != http.StatusOK || len(d.Listen) != 1 || len(d.Allow) != 2 {
		t.Fatalf("settings: %d %s", code, body)
	}
	if c := f.lastApplied(); c.DNS == nil || c.DNS.Listen[0] != "10.0.50.2" {
		t.Fatalf("applied: %+v", c.DNS)
	}
	if code, body := f.do("PUT", "/api/dns/settings", map[string]any{"enabled": true, "allow": []string{}}, nil); code != http.StatusUnprocessableEntity || !strings.Contains(body, "nobody could query it") {
		t.Fatalf("no allow: %d %s", code, body)
	}
	if code, _ := f.do("PUT", "/api/dns/settings", map[string]any{"enabled": false, "allow": []string{"10.0.50.0/24"}}, nil); code != http.StatusOK {
		t.Fatalf("off: %d", code)
	}
	if c := f.lastApplied(); c.DNS != nil {
		t.Fatal("DNS still applied")
	}
	if code, _ := f.do("GET", "/api/dns/lookup?name=x.example.com", nil, nil); code != http.StatusConflict {
		t.Fatalf("lookup with DNS off: %d", code)
	}
}

func TestDNSServers(t *testing.T) {
	f := newFixture(t)
	f.login()
	var s serverJSON
	code, body := f.do("POST", "/api/dns/servers", map[string]any{
		"name":      "Cloudflare",
		"upstreams": []map[string]string{{"proto": "TLS", "addr": "1.1.1.1:853", "server_name": "cloudflare-dns.com"}},
	}, &s)
	if code != http.StatusOK || s.ID == 0 || s.Position != 1 || s.Upstreams[0].Proto != "tls" || len(s.Names) != 0 {
		t.Fatalf("add: %d %s", code, body)
	}
	// The API's own spelling (decoding above ignores case), lists never null.
	if !strings.Contains(body, `"name":"Cloudflare"`) || !strings.Contains(body, `"server_name":"cloudflare-dns.com"`) || !strings.Contains(body, `"names":[]`) {
		t.Fatalf("add: the answer isn't a serverJSON: %s", body)
	}
	code, body = f.do("POST", "/api/dns/servers", map[string]any{
		"name": "Office", "position": 0,
		"upstreams": []map[string]string{{"addr": "10.2.0.1"}},
		"names":     []string{"Example.NET."}, "except": []string{"hermes.example.net"}, "reject": []string{"192.168.1.0/24"},
	}, &s)
	if code != http.StatusOK || s.Position != 0 || s.Names[0] != "example.net" || s.Except[0] != "hermes.example.net" {
		t.Fatalf("add first: %d %s", code, body)
	}
	office := s.ID
	d := f.lastApplied().DNS
	if len(d.Servers) != 3 || d.Servers[0].Name != "Office" || d.Servers[2].Name != "Cloudflare" || d.Servers[0].Reject[0] != "192.168.1.0/24" {
		t.Fatalf("applied servers: %+v", d.Servers)
	}
	// Edited, it keeps its place unless told.
	path := fmt.Sprintf("/api/dns/servers/%d", office)
	if code, body := f.do("PUT", path, map[string]any{"name": "Office LAN", "upstreams": []map[string]string{{"addr": "10.2.0.1"}, {"addr": "10.2.0.2"}}, "names": []string{"example.net"}}, &s); code != http.StatusOK || s.Name != "Office LAN" || s.Position != 0 || len(s.Upstreams) != 2 || len(s.Except) != 0 {
		t.Fatalf("edit: %d %s", code, body)
	}
	for _, tt := range []struct {
		method, path string
		body         any
		code         int
		want         string
	}{
		{"POST", "/api/dns/servers", map[string]any{"name": "Cloudflare", "upstreams": []map[string]string{{"addr": "1.0.0.1"}}}, http.StatusConflict, "already exists"},
		{"POST", "/api/dns/servers", map[string]any{"name": "", "upstreams": []map[string]string{{"addr": "1.0.0.1"}}}, http.StatusBadRequest, "needs a name"},
		{"POST", "/api/dns/servers", map[string]any{"name": "x", "upstreams": []map[string]string{}}, http.StatusBadRequest, "at least one upstream"},
		{"POST", "/api/dns/servers", map[string]any{"name": "x", "upstreams": []map[string]string{{"proto": "doh", "addr": "1.0.0.1"}}}, http.StatusBadRequest, "proto"},
		{"POST", "/api/dns/servers", map[string]any{"name": "x", "upstreams": []map[string]string{{"addr": "1.0.0.1"}}, "reject": []string{"lan"}}, http.StatusUnprocessableEntity, `reject \"lan\"`},
		{"POST", "/api/dns/servers", map[string]any{"name": "x", "upstreams": []map[string]string{{"addr": "1.0.0.1"}}, "names": []string{"example.com"}}, http.StatusUnprocessableEntity, "DNS server Example's too"},
		{"POST", "/api/dns/servers", map[string]any{"name": "x", "upstreams": []map[string]string{{"addr": "1.0.0.1"}}, "names": []string{"a.dev.example.org"}}, http.StatusUnprocessableEntity, "authoritative zone"},
		{"POST", "/api/dns/servers", map[string]any{"name": "x", "upstreams": []map[string]string{{"addr": "1.0.0.1"}}, "names": []string{"a.test"}, "except": []string{"b.test"}}, http.StatusUnprocessableEntity, "not under any of its names"},
		{"PUT", "/api/dns/servers/999", map[string]any{"name": "x", "upstreams": []map[string]string{{"addr": "1.0.0.1"}}}, http.StatusNotFound, "not found"},
		{"PUT", "/api/dns/servers/abc", map[string]any{"name": "x", "upstreams": []map[string]string{{"addr": "1.0.0.1"}}}, http.StatusBadRequest, "not an id"},
		{"DELETE", "/api/dns/servers/999", nil, http.StatusNotFound, "not found"},
	} {
		code, body := f.do(tt.method, tt.path, tt.body, nil)
		if code != tt.code || !strings.Contains(body, tt.want) {
			t.Errorf("%s %s %v: %d %s, want %d %q", tt.method, tt.path, tt.body, code, body, tt.code, tt.want)
		}
	}
	if code, _ := f.do("DELETE", path, nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	if d := f.data(); len(d.Servers) != 2 || d.Servers[0].Name != "Example" || d.Servers[1].Position != 1 {
		t.Fatalf("after delete: %+v", d.Servers)
	}
}

func TestDNSZones(t *testing.T) {
	f := newFixture(t)
	f.login()
	var z zoneJSON
	if code, body := f.do("POST", "/api/dns/zones", map[string]string{"suffix": "lab.example.org", "mode": "explicit"}, &z); code != http.StatusOK || z.Mode != "explicit" || z.Suffix != "lab.example.org" {
		t.Fatalf("add zone: %d %s", code, body)
	}
	if strings.Contains(fmt.Sprint(f.do("GET", "/api/dns", nil, nil)), `"kind"`) {
		t.Error("zones still have a kind")
	}
	if code, _ := f.do("POST", "/api/dns/zones", map[string]string{"suffix": "lab.example.org"}, nil); code != http.StatusConflict {
		t.Fatalf("duplicate zone: %d", code)
	}
	for _, in := range []map[string]string{
		{"suffix": "x.test", "mode": "open"},
		{"suffix": ""},
		{"suffix": "x.test", "kind": "records"}, // no such field any more
	} {
		if code, _ := f.do("POST", "/api/dns/zones", in, nil); code != http.StatusBadRequest {
			t.Errorf("zone %v: %d", in, code)
		}
	}
	if code, body := f.do("PUT", "/api/dns/zones/lab.example.org", map[string]string{"suffix": "lab2.example.org", "mode": "none"}, &z); code != http.StatusOK || z.Mode != "none" || z.Suffix != "lab2.example.org" {
		t.Fatalf("edit zone: %d %s", code, body)
	}
	if code, _ := f.do("PUT", "/api/dns/zones/nope.test", map[string]string{"suffix": "nope.test"}, nil); code != http.StatusNotFound {
		t.Fatalf("edit missing zone: %d", code)
	}
	// A zone still naming sites can't go.
	if code, body := f.do("DELETE", "/api/dns/zones/dev.example.org", nil, nil); code != http.StatusConflict || !strings.Contains(body, "first.dev.example.org, proxy.dev.example.org") {
		t.Fatalf("zone with sites removed: %d %s", code, body)
	}
	if code, _ := f.do("DELETE", "/api/dns/zones/lab2.example.org", nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete zone: %d", code)
	}
	if code, _ := f.do("DELETE", "/api/dns/zones/lab2.example.org", nil, nil); code != http.StatusNotFound {
		t.Fatalf("delete missing zone: %d", code)
	}
}

func TestDNSGroupsAndRecords(t *testing.T) {
	f := newFixture(t)
	f.login()
	var g recordGroupJSON
	if code, body := f.do("POST", "/api/dns/groups", map[string]string{"name": " Lab "}, &g); code != http.StatusOK || g.ID == 0 || g.Name != "Lab" || g.Records == nil || len(g.Records) != 0 {
		t.Fatalf("add group: %d %s", code, body)
	}
	lab := g.ID
	for _, tt := range []struct {
		method, path string
		body         any
		code         int
	}{
		{"POST", "/api/dns/groups", map[string]string{"name": "Lab"}, http.StatusConflict},
		{"POST", "/api/dns/groups", map[string]string{"name": " "}, http.StatusBadRequest},
		{"PUT", "/api/dns/groups/999", map[string]string{"name": "x"}, http.StatusNotFound},
		{"PUT", "/api/dns/groups/x", map[string]string{"name": "x"}, http.StatusBadRequest},
		{"PUT", fmt.Sprintf("/api/dns/groups/%d", lab), map[string]string{"name": "Example overrides"}, http.StatusConflict},
		{"DELETE", "/api/dns/groups/999", nil, http.StatusNotFound},
	} {
		if code, body := f.do(tt.method, tt.path, tt.body, nil); code != tt.code {
			t.Errorf("%s %s %v: %d %s, want %d", tt.method, tt.path, tt.body, code, body, tt.code)
		}
	}
	if code, _ := f.do("PUT", fmt.Sprintf("/api/dns/groups/%d", lab), map[string]string{"name": "Lab LAN"}, &g); code != http.StatusOK || g.Name != "Lab LAN" {
		t.Fatalf("rename group: %d %+v", code, g)
	}

	// Records go anywhere but on a site's name, in a group.
	var rec recordJSON
	rec1 := map[string]any{"name": "NAS.dev.example.org", "type": "a", "value": "10.0.50.30", "group_id": lab}
	if code, body := f.do("POST", "/api/dns/records", rec1, &rec); code != http.StatusOK || rec.ID == 0 || rec.Name != "nas.dev.example.org" || rec.Type != "A" || rec.GroupID != lab {
		t.Fatalf("record in the sites zone: %d %s", code, body)
	}
	if c := f.lastApplied(); len(c.Records) != 2 || c.Records[1].Group != "Lab LAN" {
		t.Fatalf("applied records: %+v", c.Records)
	}
	for _, tt := range []struct {
		body any
		code int
		want string
	}{
		{rec1, http.StatusConflict, "already exists"},
		{map[string]any{"name": "first.dev.example.org", "type": "A", "value": "10.0.50.9", "group_id": lab}, http.StatusUnprocessableEntity, "is the name of site first.dev.example.org"},
		{map[string]any{"name": "proxy.dev.example.org", "type": "A", "value": "10.0.50.9", "group_id": lab}, http.StatusUnprocessableEntity, "is the name of site proxy.dev.example.org"},
		{map[string]any{"name": "x.example.org", "type": "A", "value": "10.0.50.9"}, http.StatusBadRequest, "group_id is required"},
		{map[string]any{"name": "x.example.org", "type": "A", "value": "10.0.50.9", "group_id": 999}, http.StatusBadRequest, "no group 999"},
		{map[string]any{"name": "x.example.org", "type": "A", "value": "2001:db8::1", "group_id": lab}, http.StatusUnprocessableEntity, "not an A value"},
		{map[string]any{"name": "x.example.org", "type": "TXT", "value": "x", "group_id": lab}, http.StatusBadRequest, "type"},
	} {
		if code, body := f.do("POST", "/api/dns/records", tt.body, nil); code != tt.code || !strings.Contains(body, tt.want) {
			t.Errorf("record %v: %d %s, want %d %q", tt.body, code, body, tt.code, tt.want)
		}
	}
	// A site may not take a record's name either.
	if code, body := f.do("POST", "/api/sites", newSite("nas.dev.example.org", "http://10.0.50.7", ""), nil); code != http.StatusUnprocessableEntity || !strings.Contains(body, "is the name of site nas.dev.example.org") {
		t.Fatalf("site on a record's name: %d %s", code, body)
	}

	// Edited, and moved to another group.
	path := fmt.Sprintf("/api/dns/records/%d", rec.ID)
	if code, body := f.do("PUT", path, map[string]any{"name": "nas.dev.example.org", "type": "CNAME", "value": "First.dev.example.org.", "group_id": 1}, &rec); code != http.StatusOK || rec.Value != "first.dev.example.org" || rec.GroupID != 1 {
		t.Fatalf("edit record: %d %s", code, body)
	}
	if code, _ := f.do("PUT", path, map[string]any{"name": "nas.dev.example.org", "type": "A", "value": "10.0.50.30"}, nil); code != http.StatusBadRequest {
		t.Fatalf("edit without a group: %d", code)
	}
	if code, _ := f.do("PUT", "/api/dns/records/999", map[string]any{"name": "y.example.org", "type": "A", "value": "10.0.50.30", "group_id": 1}, nil); code != http.StatusNotFound {
		t.Fatalf("edit missing record: %d", code)
	}
	var d dnsJSON
	f.do("GET", "/api/dns", nil, &d)
	if len(d.Groups) != 2 || d.Groups[0].Name != "Example overrides" || len(d.Groups[0].Records) != 2 || d.Groups[0].Records[1].ID != rec.ID ||
		d.Groups[1].Name != "Lab LAN" || len(d.Groups[1].Records) != 0 || len(d.Records) != 2 || d.Records[1].GroupID != 1 ||
		len(d.Zones) != 1 || len(d.Zones[0].Names) != 2 {
		t.Fatalf("dns: %+v", d)
	}
	if code, _ := f.do("DELETE", path, nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete record: %d", code)
	}
	if code, _ := f.do("DELETE", path, nil, nil); code != http.StatusNotFound {
		t.Fatalf("delete missing record: %d", code)
	}
	// A group goes with its records.
	if code, body := f.do("DELETE", "/api/dns/groups/1", nil, nil); code != http.StatusNoContent {
		t.Fatalf("delete group: %d %s", code, body)
	}
	if d := f.data(); len(d.Records) != 0 || len(d.Groups) != 1 {
		t.Fatalf("left: %+v %+v", d.Groups, d.Records)
	}
	if c := f.lastApplied(); len(c.Records) != 0 {
		t.Fatalf("applied records: %+v", c.Records)
	}
}

func TestLookup(t *testing.T) {
	f := newFixture(t)
	f.login()
	code, body := f.do("GET", "/api/dns/lookup?name=first.dev.example.org&type=a", nil, nil)
	if code != http.StatusOK || !strings.Contains(body, `"values":["10.0.50.1"]`) || !strings.Contains(body, `"type":"A"`) || strings.Contains(body, `"rejected"`) {
		t.Fatalf("lookup: %d %s", code, body)
	}
	if code, _ := f.do("GET", "/api/dns/lookup?name=x&type=BOGUS", nil, nil); code != http.StatusBadRequest {
		t.Fatalf("bad type: %d", code)
	}
	// One server, asked directly: by its id, the agent gets its name.
	code, body = f.do("GET", "/api/dns/lookup?name=www.example.com&server=1", nil, nil)
	for _, want := range []string{`"server":"Example"`, `"rejected":true`, `"result":"rejected"`, `"name":"www.example.com"`, `"took_ms":`} {
		if code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("server lookup: missing %s in %d %s", want, code, body)
		}
	}
	if f.lookups[len(f.lookups)-1] != "Example" {
		t.Errorf("asked %v", f.lookups)
	}
	if code, _ := f.do("GET", "/api/dns/lookup?name=x.test&server=99", nil, nil); code != http.StatusNotFound {
		t.Errorf("unknown server: %d", code)
	}
	if code, _ := f.do("GET", "/api/dns/lookup?name=x.test&server=x", nil, nil); code != http.StatusBadRequest {
		t.Errorf("bad server: %d", code)
	}
	// The database has it, the running agent not.
	f.db.Update(context.Background(), func(tx *store.Tx) error {
		_, err := tx.AddServer(context.Background(), store.Server{Name: "Gone", Upstreams: []store.Upstream{{Proto: "udp", Addr: "10.9.9.9"}}}, -1)
		return err
	})
	if code, body := f.do("GET", "/api/dns/lookup?name=x.test&server=2", nil, nil); code != http.StatusConflict || !strings.Contains(body, "apply") {
		t.Errorf("server not running: %d %s", code, body)
	}
}

func TestSettings(t *testing.T) {
	f := newFixture(t)
	f.login()
	var s settingsJSON
	if code, _ := f.do("GET", "/api/settings", nil, &s); code != http.StatusOK || len(s.ProxyProtocol) != 0 {
		t.Fatalf("get: %+v", s)
	}
	if code, _ := f.do("PUT", "/api/settings", settingsJSON{ProxyProtocol: []string{"10.0.60.1"}}, &s); code != http.StatusOK || s.ProxyProtocol[0] != "10.0.60.1" {
		t.Fatalf("put: %+v", s)
	}
	if c := f.lastApplied(); c.ProxyProtocol[0] != "10.0.60.1" {
		t.Fatalf("applied: %v", c.ProxyProtocol)
	}
	if code, _ := f.do("PUT", "/api/settings", settingsJSON{ProxyProtocol: []string{"haproxy"}}, nil); code != http.StatusUnprocessableEntity {
		t.Fatalf("bad source: %d", code)
	}
}

// config.yaml still has the sections the database now holds: nothing
// changes until `ozone import`.
func TestLegacyFileRefusesChanges(t *testing.T) {
	f := newFixture(t)
	f.login()
	if err := os.WriteFile(f.config, []byte(f.initial+"zones: [{suffix: dev.example.org}]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	n := f.appliedCount()
	code, body := f.do("POST", "/api/sites", newSite("a.dev.example.org", "http://10.0.50.7", ""), nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "ozone import") || f.appliedCount() != n {
		t.Fatalf("legacy file: %d %s", code, body)
	}
}

func TestFrontend(t *testing.T) {
	f := newFixture(t)
	for _, p := range []string{"/", "/sites", "/sites/forgejo.dev.example.org", "/dns/lookup"} {
		code, body := f.do("GET", p, nil, nil)
		if code != http.StatusOK || !strings.Contains(body, "<title>ozone</title>") {
			t.Fatalf("%s: %d %s", p, code, body)
		}
	}
	if code, body := f.do("GET", "/assets/app.js", nil, nil); code != http.StatusOK || body != "console.log(1)" {
		t.Fatalf("asset: %d %s", code, body)
	}
	if code, _ := f.do("GET", "/assets/missing.js", nil, nil); code != http.StatusNotFound {
		t.Fatalf("missing asset: %d", code)
	}
	if code, _ := f.do("GET", "/api/nope", nil, nil); code != http.StatusNotFound {
		t.Fatalf("unknown API: %d", code)
	}
}

func TestLoginLockout(t *testing.T) {
	f := newFixture(t)
	for range loginFailures {
		f.do("POST", "/api/login", map[string]string{"user": "admin", "password": "wrong password!"}, nil)
	}
	if code, _ := f.do("POST", "/api/login", map[string]string{"user": "admin", "password": password}, nil); code != http.StatusTooManyRequests {
		t.Fatalf("not locked out: %d", code)
	}
}

func TestPasswordHash(t *testing.T) {
	h, err := HashPassword(password)
	if err != nil || !strings.HasPrefix(h, "$argon2id$v=19$m=65536,t=3,p=4$") {
		t.Fatalf("%s %v", h, err)
	}
	if !passwordMatches(h, password) || passwordMatches(h, password+"!") || passwordMatches("junk", password) {
		t.Fatal("matching wrong")
	}
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("short password hashed")
	}
}

func TestProxyHeadersTrustedFromAgentOnly(t *testing.T) {
	req := func(remote string, h map[string]string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		for k, v := range h {
			r.Header.Set(k, v)
		}
		return r
	}
	var none proxies
	fwd := map[string]string{"X-Forwarded-For": "10.0.40.5", "X-Forwarded-Proto": "https"}
	if r := req("127.0.0.1:5000", fwd); none.clientOf(r) != "10.0.40.5" || !none.overHTTPS(r) {
		t.Error("headers from the agent ignored")
	}
	if r := req("10.0.50.20:5000", fwd); none.clientOf(r) != "10.0.50.20" || none.overHTTPS(r) {
		t.Error("headers from a direct client trusted")
	}
}

func TestNotices(t *testing.T) {
	f := newFixture(t)
	f.mu.Lock()
	f.report.Checks = append(f.report.Checks,
		agentcmd.Result{State: agentcmd.Fail, Subject: "server Example", Detail: "10.0.10.1:53 unreachable"},
		agentcmd.Result{State: agentcmd.Fail, Subject: "first.dev.example.org", Detail: "upstream 10.0.50.9:80 refused"},
	)
	f.mu.Unlock()
	f.login()
	var o overviewJSON
	f.do("GET", "/api/overview?fresh=1", nil, &o)

	var got struct{ Notices []noticeJSON }
	if code, body := f.do("GET", "/api/notices", nil, &got); code != 200 {
		t.Fatalf("notices: %d %s", code, body)
	}
	links := map[string]string{}
	for _, n := range got.Notices {
		links[n.ID] = n.Link
		if n.Since.IsZero() || !n.Read.IsZero() {
			t.Fatalf("notice %+v", n)
		}
	}
	server, site := "check:server Example:10.0.10.1", "check:first.dev.example.org:upstream"
	if links[server] != "/dns/servers/Example" || links[site] != "/sites/first.dev.example.org" || len(got.Notices) != 2 {
		t.Fatalf("notices: %+v", got.Notices)
	}

	if code, body := f.do("POST", "/api/notices/read", map[string]any{"ids": []string{site}}, nil); code != http.StatusNoContent {
		t.Fatalf("mark: %d %s", code, body)
	}
	f.do("GET", "/api/notices", nil, &got)
	for _, n := range got.Notices {
		if (n.ID == site) == n.Read.IsZero() {
			t.Fatalf("read mark: %+v", n)
		}
	}

	// The problem goes: so does its mark, and coming back it is news.
	f.mu.Lock()
	f.report.Checks = f.report.Checks[:2]
	f.mu.Unlock()
	f.do("GET", "/api/overview?fresh=1", nil, &o)
	f.do("GET", "/api/notices", nil, &got)
	if len(got.Notices) != 1 {
		t.Fatalf("after the fix: %+v", got.Notices)
	}
	if marks, _ := f.db.NoticesRead(context.Background()); len(marks) != 0 {
		t.Fatalf("marks kept: %v", marks)
	}
}

func TestDiagnostics(t *testing.T) {
	f := newFixture(t)
	f.login()
	var o overviewJSON
	f.do("GET", "/api/overview?fresh=1", nil, &o)
	var d diagnosticsJSON
	if code, body := f.do("GET", "/api/diagnostics", nil, &d); code != 200 {
		t.Fatalf("diagnostics: %d %s", code, body)
	}
	if d.Checks.Runs == 0 || d.Checks.OK != 1 || d.Applied == nil || !*d.Applied || d.Sessions != 1 || d.UI.Goroutines == 0 || len(d.Live.Topics) == 0 {
		t.Fatalf("diagnostics: %+v", d)
	}
}

func TestSiteRulesThroughAPI(t *testing.T) {
	f := newFixture(t)
	f.login()
	in := newSite("mcp.dev.example.org", "http://10.0.50.96:8090", "dev")
	in.BlockExploits, in.MaxBodyMB = true, 20
	in.Redirects = []store.Redirect{{Path: "/", To: "/mcp", Code: 301}, {Path: " ", To: ""}}
	if code, body := f.do("POST", "/api/sites", in, nil); code != http.StatusCreated && code != http.StatusOK {
		t.Fatalf("create: %d %s", code, body)
	}
	s := f.lastApplied().Site("mcp.dev.example.org")
	if s == nil || !s.BlockExploits || s.MaxBodyMB != 20 || len(s.Redirects) != 1 || s.Redirects[0].To != "/mcp" {
		t.Fatalf("applied: %+v", s)
	}
	var one siteJSON
	f.do("GET", "/api/sites/mcp.dev.example.org", nil, &one)
	if !one.BlockExploits || one.MaxBodyMB != 20 || len(one.Redirects) != 1 {
		t.Fatalf("read back: %+v", one)
	}
	in.Redirects = []store.Redirect{{Path: "mcp", To: "/x"}}
	if code, body := f.do("PUT", "/api/sites/mcp.dev.example.org", in, nil); code != http.StatusBadRequest && code != http.StatusUnprocessableEntity {
		t.Fatalf("bad redirect accepted: %d %s", code, body)
	}
}
