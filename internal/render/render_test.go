package render

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"flag"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	_ "github.com/caddyserver/caddy/v2/modules/standard"

	_ "github.com/nebuloss/ozone/caddy/certwatch"
	_ "github.com/nebuloss/ozone/caddy/zonedns"
	"github.com/nebuloss/ozone/internal/model"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/")

func loadExample(t *testing.T) *model.Config {
	t.Helper()
	f, err := os.Open("../../deploy/sites.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, err := model.Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestGolden(t *testing.T) {
	c := loadExample(t)
	for name := range c.Agents {
		t.Run(name, func(t *testing.T) {
			got, err := Agent(c, name, Options{})
			if err != nil {
				t.Fatal(err)
			}
			golden := filepath.Join("testdata", name+".json")
			if *update {
				if err := os.WriteFile(golden, append(got, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("%v (run go test ./internal/render -update)", err)
			}
			if !bytes.Equal(append(got, '\n'), want) {
				t.Errorf("%s differs from the rendered config; review, then rerun with -update\n%s", golden, got)
			}
		})
	}
}

func TestDeterministic(t *testing.T) {
	c := loadExample(t)
	first, _ := Agent(c, "adm", Options{})
	for range 20 {
		again, _ := Agent(c, "adm", Options{})
		if !bytes.Equal(first, again) {
			t.Fatal("rendering is not deterministic")
		}
	}
}

// TestCaddyAcceptsConfigs provisions every rendered config with Caddy's
// own validation, against a real certificate pair.
func TestCaddyAcceptsConfigs(t *testing.T) {
	c := loadExample(t)
	certs := t.TempDir()
	writeCertPair(t, certs)
	for _, a := range c.Agents {
		a.Certs = certs
	}
	for name := range c.Agents {
		t.Run(name, func(t *testing.T) {
			raw, err := Agent(c, name, Options{})
			if err != nil {
				t.Fatal(err)
			}
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			var cfg caddy.Config
			if err := dec.Decode(&cfg); err != nil {
				t.Fatal(err)
			}
			if err := caddy.Validate(&cfg); err != nil {
				t.Fatalf("caddy rejects the config: %v", err)
			}
		})
	}
}

func TestContent(t *testing.T) {
	c := loadExample(t)
	get := func(agent string) map[string]any {
		raw, err := Agent(c, agent, Options{})
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	has := func(agent, needle string) bool {
		raw, _ := Agent(c, agent, Options{})
		return strings.Contains(string(raw), needle)
	}

	// Each agent serves its zones' sites only.
	if !has("srv", `"vault.patapouf.club"`) || has("srv", "cafard") || has("dmz", "vault") {
		t.Error("sites rendered on the wrong agent")
	}
	if !has("adm", `"cafard.dmz.patapouf.club"`) || has("adm", `"cafard.patapouf.club"`) {
		t.Error("the admin side of cafard is not on adm only")
	}
	// The dmz agent has no DNS, and takes PROXY headers from haproxy only.
	dmz := get("dmz")
	if _, ok := dmz["apps"].(map[string]any)["zonedns"]; ok {
		t.Error("dmz agent renders zonedns")
	}
	if !has("dmz", `"10.0.60.1/32"`) || !has("dmz", `"REJECT"`) {
		t.Error("dmz proxy_protocol missing")
	}
	// Short names and websockets.
	if !has("srv", `"https://vault.patapouf.club{http.request.uri}"`) {
		t.Error("short-name redirect missing")
	}
	if !has("dmz", `"10.0.60.4:8081"`) || !has("dmz", `"*Upgrade*"`) {
		t.Error("websocket route missing")
	}
	if !has("srv", `"insecure_skip_verify": true`) || !has("srv", `"10.0.10.7:8000"`) {
		t.Error("vault upstream transport wrong")
	}
	// adm forwards dev (authoritative: no fallback) and home (explicit:
	// fallback allowed) to their agents.
	dns := get("adm")["apps"].(map[string]any)["zonedns"].(map[string]any)
	fwd := map[string]bool{}
	for _, f := range dns["forwarders"].([]any) {
		f := f.(map[string]any)
		ups := f["upstreams"].([]any)
		fwd[f["suffix"].(string)+" "+ups[0].(map[string]any)["addr"].(string)] = f["no_fallback"].(bool)
	}
	if nf, ok := fwd["dev.patapouf.club 10.0.50.1:53"]; !ok || !nf {
		t.Errorf("adm forwarders: %v", fwd)
	}
	if nf, ok := fwd["patapouf.club 10.0.10.1:53"]; !ok || nf {
		t.Errorf("adm forwarders: %v", fwd)
	}
	if !has("dev", `"zeetim.com"`) || has("srv", "zeetim") {
		t.Error("Zeetim forwarder on the wrong agent")
	}
	if !has("srv", `"mode": "explicit"`) || !has("adm", `"name": "dmz.patapouf.club"`) {
		t.Error("zones wrong")
	}
}

func TestRemoteAdmin(t *testing.T) {
	c := loadExample(t)
	raw, err := Agent(c, "srv", Options{ControllerCert: []byte("controller")})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"listen": "10.0.10.1:2021"`,
		`"identifiers": [`,
		`"Y29udHJvbGxlcg=="`, // base64 of the certificate
		`"/etc/ozone/pki/intermediate.key"`,
		`"module": "internal"`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("remote admin: missing %s", want)
		}
	}
	if strings.Contains(string(raw), "root.key") {
		t.Error("agent config refers to the root key")
	}
	if _, err := Agent(c, "ghost", Options{}); err == nil {
		t.Error("unknown agent rendered")
	}
}

func writeCertPair(t *testing.T, dir string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "*.patapouf.club"},
		DNSNames:     []string{"*.patapouf.club", "patapouf.club"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, typ string, b []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: b}), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("fullchain.pem", "CERTIFICATE", der)
	write("privkey.pem", "EC PRIVATE KEY", kder)
}
