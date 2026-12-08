package agentcmd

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
	"io"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/render"
)

// writePair writes a self-signed certificate and its key into dir.
func writePair(t *testing.T, dir string) (cert, key string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "*.patapouf.club"},
		DNSNames:     []string{"*.patapouf.club"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cert, key = filepath.Join(dir, "fullchain.pem"), filepath.Join(dir, "privkey.pem")
	if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder}), 0o600); err != nil {
		t.Fatal(err)
	}
	return cert, key
}

var certPath = regexp.MustCompile(`/certs/([^/\s]+)/(fullchain|privkey)\.pem`)

// withCertPair points an example's certificates at real files under dir.
func withCertPair(t *testing.T, dir string, config []byte) []byte {
	t.Helper()
	made := map[string]bool{}
	return certPath.ReplaceAllFunc(config, func(m []byte) []byte {
		sub := certPath.FindSubmatch(m)
		d := filepath.Join(dir, "certs", string(sub[1]))
		if !made[d] {
			writePair(t, d)
			made[d] = true
		}
		return []byte(filepath.Join(d, string(sub[2])+".pem"))
	})
}

// A certificate whose key is gone: apply loads everything else, its sites
// lose HTTPS, and status and check say why.
func TestUnloadableCertificate(t *testing.T) {
	path, f := setup(t)
	c, err := agentcfg.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(c.Certificates[0].Key); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Apply(context.Background(), path, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "warning: certificate home:") || !strings.Contains(out.String(), "HTTPS is off for ozone.patapouf.club, vault.patapouf.club") {
		t.Errorf("apply output: %q", out.String())
	}
	if strings.Contains(string(f.running), c.Certificates[0].Key) || !strings.Contains(string(f.running), `"zonedns"`) {
		t.Errorf("loaded config still has the certificate, or lost DNS:\n%s", f.running)
	}
	want, _ := render.AgentWithout(c, map[string]bool{"home": true})
	if !bytes.Equal(f.running, want) {
		t.Error("apply didn't load the config without the certificate")
	}

	n, report := status(t, path)
	for _, want := range []string{
		"ok   agent srv: running its configuration",
		"FAIL certificate home: open " + c.Certificates[0].Key,
		"not loaded, so HTTPS is off for ozone.patapouf.club, vault.patapouf.club (restore the files, then run ozone apply)",
		"FAIL vault.patapouf.club: certificate home can't be loaded: not served over HTTPS",
		"ok   vault.patapouf.club: DNS answers 10.0.10.1",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("missing %q in:\n%s", want, report)
		}
	}
	if n != 3 { // the certificate, and each of its two sites
		t.Errorf("%d problems:\n%s", n, report)
	}

	out.Reset()
	if err := Check(path, &out); err != nil || !strings.Contains(out.String(), "warning: certificate home:") || !strings.Contains(out.String(), ": valid") {
		t.Errorf("check: %v %q", err, out.String())
	}
}

func TestPrestart(t *testing.T) {
	dir := t.TempDir()
	cert, key := writePair(t, filepath.Join(dir, "good"))
	c, err := agentcfg.Load(example(t, "srv", ""))
	if err != nil {
		t.Fatal(err)
	}
	c.Certificates[0].Cert, c.Certificates[0].Key = cert, key
	gone := &agentcfg.Certificate{Name: "gone", Cert: filepath.Join(dir, "gone/fullchain.pem"), Key: filepath.Join(dir, "gone/privkey.pem")}
	c.Certificates = append(c.Certificates, gone)
	raw, err := render.Agent(c)
	if err != nil {
		t.Fatal(err)
	}
	autosave := filepath.Join(dir, "autosave.json")
	if err := os.WriteFile(autosave, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Prestart(autosave, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "certificate "+gone.Cert+": open "+gone.Cert) {
		t.Errorf("output: %q", out.String())
	}
	b, _ := os.ReadFile(autosave)
	var cfg struct {
		Apps struct {
			TLS struct {
				Certificates struct {
					LoadFiles []struct{ Certificate, Key string } `json:"load_files"`
				} `json:"certificates"`
			} `json:"tls"`
			Certwatch struct {
				Paths []string `json:"paths"`
			} `json:"certwatch"`
			Zonedns json.RawMessage `json:"zonedns"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	lf := cfg.Apps.TLS.Certificates.LoadFiles
	if len(lf) != 1 || lf[0].Certificate != cert || strings.Join(cfg.Apps.Certwatch.Paths, " ") != cert+" "+key {
		t.Errorf("repaired: %+v, watching %v", lf, cfg.Apps.Certwatch.Paths)
	}
	if len(cfg.Apps.Zonedns) == 0 || !strings.Contains(string(b), `"tls_connection_policies"`) {
		t.Error("more than the certificate was removed")
	}
	if st, _ := os.Stat(autosave); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}

	// Nothing more to remove: the file is left as it is.
	before, _ := os.ReadFile(autosave)
	out.Reset()
	if err := Prestart(autosave, &out); err != nil || out.Len() != 0 {
		t.Errorf("second run: %v %q", err, out.String())
	}
	if after, _ := os.ReadFile(autosave); !bytes.Equal(before, after) {
		t.Error("second run rewrote the file")
	}

	// Every certificate gone: certwatch goes too, or it would watch /certs.
	os.Remove(key)
	if err := Prestart(autosave, io.Discard); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(autosave)
	if strings.Contains(string(b), `"certwatch"`) || strings.Contains(string(b), key) {
		t.Errorf("all certificates gone:\n%s", b)
	}

	// A fresh agent has no autosave: nothing is made.
	if err := Prestart(filepath.Join(dir, "none.json"), io.Discard); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "none.json")); !os.IsNotExist(err) {
		t.Error("an autosave was created")
	}
	os.WriteFile(autosave, []byte("{not json"), 0o600)
	if err := Prestart(autosave, io.Discard); err == nil {
		t.Error("garbage accepted")
	}
}
