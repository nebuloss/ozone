package ui

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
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
	t       *testing.T
	dir     string
	paths   agentcfg.Paths
	ts      *httptest.Server
	client  *http.Client
	applied []*agentcfg.Config
	refuse  error
	csrf    string
}

const password = "correct horse battery"

func newFixture(t *testing.T) *fixture {
	t.Helper()
	failureBackoff = 0
	dir := t.TempDir()
	now := time.Now()
	devCert, devKey := writeCert(t, dir, "dev", now.Add(60*24*time.Hour), "*.dev.example.org")
	writeCert(t, dir, "other", now.Add(60*24*time.Hour), "other.example.com")
	config := `name: dev
address: 10.0.50.1
zones:
  - {suffix: dev.example.org, dns: none}
certificates:
  - {name: dev, cert: ` + devCert + `, key: ` + devKey + `}
sites:
  - {name: locked.dev.example.org, upstream: "http://10.0.50.9:80", certificate: dev}
`
	f := &fixture{t: t, dir: dir, paths: agentcfg.Paths{
		Config:  filepath.Join(dir, "config.yaml"),
		Managed: filepath.Join(dir, "state", "managed.yaml"),
	}}
	if err := os.WriteFile(f.paths.Config, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	entry, err := HashPassword("admin", password)
	if err != nil {
		t.Fatal(err)
	}
	pwFile := filepath.Join(dir, "ui.passwd")
	if err := os.WriteFile(pwFile, []byte(entry+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	srv, err := New(Config{
		Paths:        f.paths,
		PasswordFile: pwFile,
		Apply: func(_ context.Context, c *agentcfg.Config) error {
			if f.refuse != nil {
				return f.refuse
			}
			f.applied = append(f.applied, c)
			return nil
		},
		Status: func(_ context.Context, _ agentcfg.Paths, out io.Writer) (int, error) {
			io.WriteString(out, "ok   everything\n")
			return 0, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	f.ts = httptest.NewServer(srv)
	t.Cleanup(f.ts.Close)
	jar, _ := cookiejar.New(nil)
	f.client = &http.Client{Jar: jar}
	return f
}

var csrfRe = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

func (f *fixture) get(path string) (int, string) {
	f.t.Helper()
	resp, err := f.client.Get(f.ts.URL + path)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if m := csrfRe.FindSubmatch(b); m != nil {
		f.csrf = string(m[1])
	}
	return resp.StatusCode, string(b)
}

func (f *fixture) post(path string, form url.Values) (int, string) {
	f.t.Helper()
	if form.Get("csrf") == "" && f.csrf != "" {
		form.Set("csrf", f.csrf)
	}
	resp, err := f.client.PostForm(f.ts.URL+path, form)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (f *fixture) login() {
	f.t.Helper()
	code, body := f.post("/login", url.Values{"user": {"admin"}, "password": {password}})
	if code != http.StatusOK || !strings.Contains(body, "Everything checks out") {
		f.t.Fatalf("login: %d\n%s", code, body)
	}
	f.get("/sites")
}

func (f *fixture) managed() string {
	b, _ := os.ReadFile(f.paths.Managed)
	return string(b)
}

func TestLoginRequired(t *testing.T) {
	f := newFixture(t)
	code, body := f.get("/sites")
	if code != http.StatusOK || !strings.Contains(body, `action="/login"`) {
		t.Fatalf("want the login page, got %d", code)
	}
	code, _ = f.post("/sites/save", url.Values{"name": {"x.dev.example.org"}})
	if code != http.StatusUnauthorized {
		t.Fatalf("POST without session: %d", code)
	}
	code, _ = f.post("/login", url.Values{"user": {"admin"}, "password": {"wrong password!"}})
	if code != http.StatusUnauthorized {
		t.Fatalf("wrong password: %d", code)
	}
}

func TestCSRF(t *testing.T) {
	f := newFixture(t)
	f.login()
	code, _ := f.post("/sites/save", url.Values{"csrf": {"forged"}, "name": {"a.dev.example.org"}, "upstream": {"http://10.0.50.7:3000"}})
	if code != http.StatusForbidden {
		t.Fatalf("forged token: %d", code)
	}
	if f.managed() != "" {
		t.Fatal("managed.yaml written despite a bad token")
	}
}

func TestAddSiteWithCertificate(t *testing.T) {
	f := newFixture(t)
	f.login()
	_, page := f.get("/sites/edit")
	if !strings.Contains(page, `<option value="dev">dev: *.dev.example.org`) {
		t.Fatalf("certificate not offered:\n%s", page)
	}
	code, body := f.post("/sites/save", url.Values{
		"name": {"Forgejo.dev.example.org"}, "upstream": {"http://10.0.50.7:3000"}, "certificate": {"dev"},
	})
	if code != http.StatusOK || !strings.Contains(body, "Saved and applied: forgejo.dev.example.org") {
		t.Fatalf("save: %d\n%s", code, body)
	}
	if len(f.applied) != 1 {
		t.Fatalf("applied %d times", len(f.applied))
	}
	s := f.applied[0].Site("forgejo.dev.example.org")
	if s == nil || s.Certificate != "dev" || s.Locked {
		t.Fatalf("applied site: %+v", s)
	}
	if !strings.Contains(f.managed(), "certificate: dev") {
		t.Fatalf("managed.yaml:\n%s", f.managed())
	}
	if !strings.Contains(body, "locked") {
		t.Fatal("config.yaml's site isn't shown locked")
	}
}

func TestPlainHTTPSite(t *testing.T) {
	f := newFixture(t)
	f.login()
	code, body := f.post("/sites/save", url.Values{"name": {"plain.dev.example.org"}, "upstream": {"http://10.0.50.7:80"}})
	if code != http.StatusOK || !strings.Contains(body, "off (HTTP only)") {
		t.Fatalf("save: %d\n%s", code, body)
	}
}

func TestCertificateMustCoverSite(t *testing.T) {
	f := newFixture(t)
	f.login()
	code, _ := f.post("/certificates/save", url.Values{
		"name": {"other"}, "cert": {filepath.Join(f.dir, "other.crt")}, "key": {filepath.Join(f.dir, "other.key")},
	})
	if code != http.StatusOK {
		t.Fatalf("declare certificate: %d", code)
	}
	before := f.managed()
	code, body := f.post("/sites/save", url.Values{
		"name": {"app.dev.example.org"}, "upstream": {"http://10.0.50.7:3000"}, "certificate": {"other"},
	})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "covers other.example.com, not app.dev.example.org") {
		t.Fatalf("want a refusal: %d\n%s", code, body)
	}
	if f.managed() != before {
		t.Fatal("managed.yaml changed by a refused site")
	}
}

func TestCertificateFilesChecked(t *testing.T) {
	f := newFixture(t)
	f.login()
	code, body := f.post("/certificates/save", url.Values{
		"name": {"broken"}, "cert": {filepath.Join(f.dir, "dev.crt")}, "key": {filepath.Join(f.dir, "other.key")},
	})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "certificate broken") {
		t.Fatalf("mismatched pair accepted: %d\n%s", code, body)
	}
	expired, key := writeCert(t, f.dir, "old", time.Now().Add(-time.Hour), "x.dev.example.org")
	code, body = f.post("/certificates/save", url.Values{"name": {"old"}, "cert": {expired}, "key": {key}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "expired") {
		t.Fatalf("expired certificate accepted: %d\n%s", code, body)
	}
}

func TestLockedEntries(t *testing.T) {
	f := newFixture(t)
	f.login()
	code, body := f.post("/sites/delete", url.Values{"name": {"locked.dev.example.org"}})
	if code != http.StatusOK || !strings.Contains(body, "locked in config.yaml") {
		t.Fatalf("locked site removed: %d\n%s", code, body)
	}
	code, body = f.post("/sites/save", url.Values{"name": {"locked.dev.example.org"}, "upstream": {"http://10.0.50.7:1"}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "already exists") {
		t.Fatalf("duplicate of a locked site accepted: %d\n%s", code, body)
	}
	code, body = f.post("/certificates/delete", url.Values{"name": {"dev"}})
	if !strings.Contains(body, "locked in config.yaml") {
		t.Fatalf("locked certificate removed: %d\n%s", code, body)
	}
}

func TestRefusedChangeRestoresFile(t *testing.T) {
	f := newFixture(t)
	f.login()
	f.post("/sites/save", url.Values{"name": {"a.dev.example.org"}, "upstream": {"http://10.0.50.7:1"}})
	before := f.managed()
	f.refuse = errors.New("caddy said no")
	code, body := f.post("/sites/save", url.Values{"name": {"b.dev.example.org"}, "upstream": {"http://10.0.50.7:2"}})
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "caddy said no") {
		t.Fatalf("want the agent's refusal: %d\n%s", code, body)
	}
	if f.managed() != before {
		t.Fatalf("managed.yaml not restored:\n%s", f.managed())
	}
}

func TestEditAndRemove(t *testing.T) {
	f := newFixture(t)
	f.login()
	f.post("/sites/save", url.Values{"name": {"a.dev.example.org"}, "upstream": {"http://10.0.50.7:1"}})
	code, body := f.post("/sites/save", url.Values{"original": {"a.dev.example.org"}, "name": {"a.dev.example.org"}, "upstream": {"http://10.0.50.7:1"}, "certificate": {"dev"}})
	if code != http.StatusOK {
		t.Fatalf("edit: %d\n%s", code, body)
	}
	if c := f.applied[len(f.applied)-1].Site("a.dev.example.org"); c.Certificate != "dev" {
		t.Fatalf("HTTPS not switched on: %+v", c)
	}
	code, body = f.post("/sites/delete", url.Values{"name": {"a.dev.example.org"}})
	if code != http.StatusOK || !strings.Contains(body, "Removed and applied") {
		t.Fatalf("remove: %d\n%s", code, body)
	}
	if strings.Contains(f.managed(), "a.dev.example.org") {
		t.Fatal("site still in managed.yaml")
	}
}

func TestLoginLockout(t *testing.T) {
	f := newFixture(t)
	for range loginFailures {
		f.post("/login", url.Values{"user": {"admin"}, "password": {"wrong password!"}})
	}
	code, _ := f.post("/login", url.Values{"user": {"admin"}, "password": {password}})
	if code != http.StatusTooManyRequests {
		t.Fatalf("not locked out: %d", code)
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
	fwd := map[string]string{"X-Forwarded-For": "10.0.40.5", "X-Forwarded-Proto": "https"}
	if r := req("127.0.0.1:5000", fwd); clientOf(r) != "10.0.40.5" || !overHTTPS(r) {
		t.Error("headers from the agent ignored")
	}
	if r := req("10.0.50.20:5000", fwd); clientOf(r) != "10.0.50.20" || overHTTPS(r) {
		t.Error("headers from a direct client trusted")
	}
}
