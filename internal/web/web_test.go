package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nebuloss/ozone/internal/model"
	"github.com/nebuloss/ozone/internal/pki"
	"github.com/nebuloss/ozone/internal/push"
	"github.com/nebuloss/ozone/internal/render"
	"github.com/nebuloss/ozone/internal/status"
	"github.com/nebuloss/ozone/internal/store"
)

const testPassword = "correct horse battery"

// downAgents answers nothing: every agent is unreachable.
type downAgents struct{}

var errDown = errors.New("connection refused")

func (downAgents) Running(context.Context, string) ([]byte, error) { return nil, errDown }
func (downAgents) LookupName(context.Context, string, string, string) (push.Lookup, error) {
	return push.Lookup{}, errDown
}
func (downAgents) DialFrom(context.Context, string, string) (push.Dial, error) {
	return push.Dial{}, errDown
}
func (downAgents) ServedCertificate(context.Context, string, string) (push.Certificate, error) {
	return push.Certificate{}, errDown
}
func (downAgents) DNSStats(context.Context, string) (push.Stats, error) { return push.Stats{}, errDown }

type browser struct {
	t      *testing.T
	srv    *httptest.Server
	client *http.Client
	dir    string
}

func newBrowser(t *testing.T) *browser {
	t.Helper()
	dir := t.TempDir()
	data, err := os.ReadFile("../../deploy/sites.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// Loopback addresses nobody listens on, so pushes fail fast.
	yml := strings.ReplaceAll(string(data), "10.0.", "127.0.")
	if err := os.WriteFile(filepath.Join(dir, "sites.yaml"), []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	line, err := HashPassword("admin", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "password"), []byte(line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := pki.Init(filepath.Join(dir, "pki"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{
		Store: st,
		Render: func(c *model.Config, agent string) ([]byte, error) {
			return render.Agent(c, agent, render.Options{ControllerCert: ca.ClientDER()})
		},
		Client:       push.New(ca),
		Checker:      &status.Checker{Agents: downAgents{}},
		PasswordFile: filepath.Join(dir, "password"),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, srv: srv, dir: dir, client: &http.Client{
		Jar:           jar,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (b *browser) get(path string) (int, string) {
	b.t.Helper()
	resp, err := b.client.Get(b.srv.URL + path)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// post submits a form and follows one redirect, like a browser.
func (b *browser) post(path string, form url.Values) (int, string) {
	b.t.Helper()
	resp, err := b.client.PostForm(b.srv.URL+path, form)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusSeeOther {
		return b.get(resp.Header.Get("Location"))
	}
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

var csrfRE = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func (b *browser) csrf() string {
	b.t.Helper()
	_, body := b.get("/sites")
	m := csrfRE.FindStringSubmatch(body)
	if m == nil {
		b.t.Fatal("no CSRF token on the page")
	}
	return m[1]
}

func (b *browser) login() {
	b.t.Helper()
	code, body := b.post("/login", url.Values{"user": {"admin"}, "password": {testPassword}})
	if code != http.StatusOK || !strings.Contains(body, "Log out admin") {
		b.t.Fatalf("login: %d\n%s", code, body)
	}
}

func TestLoginRequired(t *testing.T) {
	b := newBrowser(t)
	resp, err := b.client.Get(b.srv.URL + "/sites")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
		t.Errorf("anonymous /sites: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if code, _ := b.post("/sites/delete", url.Values{"name": {"vault.patapouf.club"}}); code != http.StatusUnauthorized {
		t.Errorf("anonymous POST: %d", code)
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Error("no CSP")
	}
}

func TestLoginThrottled(t *testing.T) {
	b := newBrowser(t)
	saved := failureBackoff
	failureBackoff = 0
	defer func() { failureBackoff = saved }()
	for i := range loginFailures {
		if code, body := b.post("/login", url.Values{"user": {"admin"}, "password": {"wrong password!"}}); code != http.StatusUnauthorized || !strings.Contains(body, "Wrong user or password") {
			t.Fatalf("attempt %d: %d", i, code)
		}
	}
	// Locked out, even with the right password.
	if code, body := b.post("/login", url.Values{"user": {"admin"}, "password": {testPassword}}); code != http.StatusTooManyRequests || !strings.Contains(body, "Too many") {
		t.Errorf("after %d failures: %d", loginFailures, code)
	}
}

func TestCSRF(t *testing.T) {
	b := newBrowser(t)
	b.login()
	if code, _ := b.post("/sites/delete", url.Values{"name": {"vault.patapouf.club"}}); code != http.StatusForbidden {
		t.Errorf("POST without token: %d", code)
	}
	if code, _ := b.post("/sites/delete", url.Values{"name": {"vault.patapouf.club"}, "csrf": {"forged"}}); code != http.StatusForbidden {
		t.Errorf("POST with a forged token: %d", code)
	}
}

func TestEditSitesAndUndo(t *testing.T) {
	b := newBrowser(t)
	b.login()
	csrf := b.csrf()

	// Add.
	code, body := b.post("/sites/save", url.Values{
		"csrf": {csrf}, "name": {"Wiki.patapouf.club"}, "zone": {"home"},
		"upstream": {"http://10.0.10.20:3000"}, "short_name": {"on"},
	})
	if code != http.StatusOK || !strings.Contains(body, "Add wiki.patapouf.club") || !strings.Contains(body, "wiki.patapouf.club") {
		t.Fatalf("add: %d\n%s", code, body)
	}
	data, _ := os.ReadFile(filepath.Join(b.dir, "sites.yaml"))
	if !strings.Contains(string(data), "name: wiki.patapouf.club") || !strings.Contains(string(data), "short_name: true") {
		t.Errorf("sites.yaml after add:\n%s", data)
	}

	// An invalid change is refused with the reason, and the form keeps the input.
	code, body = b.post("/sites/save", url.Values{
		"csrf": {csrf}, "name": {"x.dev.patapouf.club"}, "zone": {"home"}, "upstream": {"http://10.0.10.21"},
	})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "belongs to zone dev") || !strings.Contains(body, `value="x.dev.patapouf.club"`) {
		t.Errorf("invalid site: %d\n%s", code, body)
	}

	// Rename.
	code, body = b.post("/sites/save", url.Values{
		"csrf": {csrf}, "original": {"wiki.patapouf.club"}, "name": {"docs.patapouf.club"}, "zone": {"home"},
		"upstream": {"http://10.0.10.20:3000"},
	})
	if code != http.StatusOK || !strings.Contains(body, "Rename wiki.patapouf.club to docs.patapouf.club") {
		t.Fatalf("rename: %d", code)
	}

	// Remove, then undo the removal.
	if code, body = b.post("/sites/delete", url.Values{"csrf": {csrf}, "name": {"docs.patapouf.club"}}); code != http.StatusOK || strings.Contains(body, ">docs.patapouf.club<") {
		t.Fatalf("remove: %d", code)
	}
	_, hist := b.get("/history")
	for _, want := range []string{"Add wiki.patapouf.club", "Rename wiki.patapouf.club to docs.patapouf.club", "Remove docs.patapouf.club", "Start the history"} {
		if !strings.Contains(hist, want) {
			t.Errorf("history lacks %q", want)
		}
	}
	m := regexp.MustCompile(`Remove docs\.patapouf\.club <span class="muted">([0-9a-f]+)</span>`).FindStringSubmatch(hist)
	if m == nil {
		t.Fatal("no hash for the removal")
	}
	if code, body = b.post("/history/undo", url.Values{"csrf": {csrf}, "hash": {m[1]}}); code != http.StatusOK || !strings.Contains(body, "Undone") {
		t.Fatalf("undo: %d", code)
	}
	if _, body = b.get("/sites"); !strings.Contains(body, ">docs.patapouf.club<") {
		t.Error("undo did not bring the site back")
	}
}

func TestStatusAndPush(t *testing.T) {
	b := newBrowser(t)
	b.login()
	code, body := b.get("/")
	if code != http.StatusOK || !strings.Contains(body, "unreachable: connection refused") || !strings.Contains(body, "vault.patapouf.club") {
		t.Fatalf("status: %d\n%s", code, body)
	}
	_, body = b.post("/push", url.Values{"csrf": {b.csrf()}})
	if !strings.Contains(body, "Push: adm: FAILED") || !strings.Contains(body, "srv: FAILED") {
		t.Errorf("push to unreachable agents:\n%s", body)
	}
}

func TestLogout(t *testing.T) {
	b := newBrowser(t)
	b.login()
	b.post("/logout", url.Values{"csrf": {b.csrf()}})
	resp, err := b.client.Get(b.srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("after logout: %d", resp.StatusCode)
	}
}

func TestHashPassword(t *testing.T) {
	if _, err := HashPassword("admin", "short"); err == nil {
		t.Error("short password accepted")
	}
	if _, err := HashPassword("ad min", testPassword); err == nil {
		t.Error("user with a space accepted")
	}
	line, _ := HashPassword("admin", testPassword)
	path := filepath.Join(t.TempDir(), "password")
	_ = os.WriteFile(path, []byte(line), 0o600)
	a, err := loadAccount(path)
	if err != nil {
		t.Fatal(err)
	}
	if !a.check("admin", testPassword) || a.check("admin", testPassword+"x") || a.check("root", testPassword) {
		t.Error("password check wrong")
	}
}
