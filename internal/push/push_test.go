package push

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	_ "github.com/caddyserver/caddy/v2/modules/standard"
	"github.com/caddyserver/certmagic"

	_ "github.com/nebuloss/ozone/caddy/agentapi"
	_ "github.com/nebuloss/ozone/caddy/certwatch"
	_ "github.com/nebuloss/ozone/caddy/zonedns"
	"github.com/nebuloss/ozone/internal/model"
	"github.com/nebuloss/ozone/internal/pki"
	"github.com/nebuloss/ozone/internal/render"
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// lab is one agent on 127.0.0.1, enrolled with a fresh CA, running in
// process with its rendered config.
type lab struct {
	ca       *pki.CA
	model    *model.Config
	adminAPI string
	storage  string
}

func startLab(t *testing.T) *lab {
	t.Helper()
	dir := t.TempDir()
	ca, err := pki.Init(filepath.Join(dir, "ca"))
	if err != nil {
		t.Fatal(err)
	}
	agentPKI := filepath.Join(dir, "agent-pki")
	if err := ca.Enroll("lab", netip.MustParseAddr("127.0.0.1"), agentPKI); err != nil {
		t.Fatal(err)
	}
	certs := filepath.Join(dir, "certs")
	writeCertPair(t, certs)

	old := caddy.ConfigAutosavePath
	caddy.ConfigAutosavePath = filepath.Join(dir, "autosave.json")
	// The admin identity certificate lives in Caddy's default storage, not
	// the config's; keep each test's apart.
	oldStorage := caddy.DefaultStorage
	caddy.DefaultStorage = &certmagic.FileStorage{Path: filepath.Join(dir, "default-storage")}
	t.Cleanup(func() { caddy.ConfigAutosavePath, caddy.DefaultStorage = old, oldStorage })

	adminAPI := "https://127.0.0.1:" + strconv.Itoa(freePort(t))
	yml := `
zones:
  lab: {agent: lab, suffixes: [lab.test], dns: none}
agents:
  lab: {address: 127.0.0.1, admin_api: "` + adminAPI + `", certs: "` + certs + `", pki: "` + agentPKI + `"}
sites: []
`
	m, err := model.Parse(strings.NewReader(yml))
	if err != nil {
		t.Fatal(err)
	}
	l := &lab{ca: ca, model: m, adminAPI: adminAPI, storage: filepath.Join(dir, "storage")}
	if err := caddy.Load(l.render(t, nil), true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = caddy.Stop() })
	return l
}

// render renders the lab agent, with its storage kept in the test
// directory, then applies patch to the decoded config.
func (l *lab) render(t *testing.T, patch func(map[string]any)) []byte {
	t.Helper()
	raw, err := render.Agent(l.model, "lab", render.Options{ControllerCert: l.ca.ClientDER()})
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["storage"] = map[string]any{"module": "file_system", "root": l.storage}
	cfg["logging"] = map[string]any{"logs": map[string]any{"default": map[string]any{"level": "ERROR"}}}
	if patch != nil {
		patch(cfg)
	}
	out, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// waitRunning retries until the agent's identity certificate is issued
// and the endpoint answers.
func waitRunning(t *testing.T, c *Client, adminAPI string) []byte {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		cfg, err := c.Running(ctx, adminAPI)
		cancel()
		if err == nil {
			return cfg
		}
		if time.Now().After(deadline) {
			t.Fatalf("admin endpoint never answered: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestPushOverMutualTLS(t *testing.T) {
	l := startLab(t)
	c := New(l.ca)
	ctx := context.Background()

	running := waitRunning(t, c, l.adminAPI)
	if same, err := Same(running, l.render(t, nil)); err != nil || !same {
		t.Fatalf("running config differs from the rendered one (%v):\n%s", err, running)
	}

	// A new config is applied whole.
	next := l.render(t, func(cfg map[string]any) {
		cfg["apps"].(map[string]any)["certwatch"].(map[string]any)["debounce"] = "7s"
	})
	if err := c.Load(ctx, l.adminAPI, next); err != nil {
		t.Fatal(err)
	}
	running = waitRunning(t, c, l.adminAPI)
	if same, _ := Same(running, next); !same {
		t.Fatalf("new config not running:\n%s", running)
	}

	// A bad config is refused, and the running one stays.
	bad := l.render(t, func(cfg map[string]any) {
		cfg["apps"].(map[string]any)["certwatch"].(map[string]any)["paths"] = []string{"relative"}
	})
	err := c.Load(ctx, l.adminAPI, bad)
	if err == nil || !IsRefusal(err) || !strings.Contains(err.Error(), "not absolute") {
		t.Fatalf("bad config: %v", err)
	}
	running = waitRunning(t, c, l.adminAPI)
	if same, _ := Same(running, next); !same {
		t.Fatal("a refused config replaced the running one")
	}
}

func TestAdminEndpointRefusals(t *testing.T) {
	l := startLab(t)
	c := New(l.ca)
	waitRunning(t, c, l.adminAPI)
	ctx := context.Background()

	// The controller may only POST /load and GET /config/.
	req, _ := http.NewRequestWithContext(ctx, http.MethodDelete, l.adminAPI+"/config/", nil)
	if _, err := c.do(req); err == nil || !IsRefusal(err) {
		t.Errorf("DELETE /config/ allowed: %v", err)
	}
	req, _ = http.NewRequestWithContext(ctx, http.MethodPost, l.adminAPI+"/stop", nil)
	if _, err := c.do(req); err == nil || !IsRefusal(err) {
		t.Errorf("POST /stop allowed: %v", err)
	}

	// Another CA's controller is turned away at the TLS handshake...
	other, err := pki.Init(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	foreign := other.ClientTLS()
	foreign.InsecureSkipVerify = true // it can't verify the agent either; this checks the agent's side
	impostor := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: foreign}}
	if resp, err := impostor.Get(l.adminAPI + "/config/"); err == nil {
		resp.Body.Close()
		t.Errorf("a foreign client certificate got %d", resp.StatusCode)
	}

	// ...and our controller refuses an agent it can't verify.
	if _, err := New(other).Running(ctx, l.adminAPI); err == nil || IsRefusal(err) {
		t.Errorf("unverified agent accepted: %v", err)
	}
}

func TestAgentChecks(t *testing.T) {
	l := startLab(t)
	c := New(l.ca)
	waitRunning(t, c, l.adminAPI)
	ctx := context.Background()

	// The lab agent serves no DNS.
	if _, err := c.DNSStats(ctx, l.adminAPI); err == nil || !strings.Contains(err.Error(), "no DNS") {
		t.Errorf("stats without DNS: %v", err)
	}
	if _, err := c.LookupName(ctx, l.adminAPI, "x.lab.test", "A"); err == nil {
		t.Error("lookup without DNS answered")
	}

	// TCP reachability, from the agent.
	up, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	d, err := c.DialFrom(ctx, l.adminAPI, up.Addr().String())
	if err != nil || !d.OK {
		t.Errorf("dial to a listener: %+v %v", d, err)
	}
	d, err = c.DialFrom(ctx, l.adminAPI, "127.0.0.1:"+strconv.Itoa(freePort(t)))
	if err != nil || d.OK || d.Error == "" {
		t.Errorf("dial to nothing: %+v %v", d, err)
	}
	if _, err := c.DialFrom(ctx, l.adminAPI, "no-port"); err == nil || !IsRefusal(err) {
		t.Errorf("bad addr: %v", err)
	}
}

func TestSame(t *testing.T) {
	same, err := Same([]byte(`{"a":1,"b":[1,2]}`), []byte("{\n \"b\": [1, 2],\n \"a\": 1\n}"))
	if err != nil || !same {
		t.Errorf("Same = %v, %v", same, err)
	}
	if same, _ := Same([]byte(`{"a":1}`), []byte(`{"a":2}`)); same {
		t.Error("different configs reported the same")
	}
	if _, err := Same([]byte(`{`), []byte(`{}`)); err == nil {
		t.Error("invalid JSON accepted")
	}
}

func writeCertPair(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "*.lab.test"},
		DNSNames:     []string{"*.lab.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	kder, _ := x509.MarshalECPrivateKey(key)
	_ = os.WriteFile(filepath.Join(dir, "fullchain.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "privkey.pem"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600)
}
