package pki

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestInitLoad(t *testing.T) {
	dir := t.TempDir()
	ca, err := Init(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Init(dir); err == nil {
		t.Error("Init overwrote an existing CA")
	}
	for _, f := range []string{RootKeyFile, ClientKeyFile} {
		info, err := os.Stat(filepath.Join(dir, f))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v %v", f, info.Mode(), err)
		}
	}
	again, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !again.Root.Equal(ca.Root) || string(again.ClientDER()) != string(ca.ClientDER()) {
		t.Error("Load returned a different CA")
	}
	if _, err := Load(t.TempDir()); err == nil {
		t.Error("Load of an empty directory succeeded")
	}

	// The client certificate chains to the root, for client auth.
	pool := x509.NewCertPool()
	pool.AddCert(ca.Root)
	if _, err := ca.Client.Leaf.Verify(x509.VerifyOptions{Roots: pool, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Errorf("client certificate: %v", err)
	}
}

func TestLoadRejectsMismatchedKey(t *testing.T) {
	dir := t.TempDir()
	if _, err := Init(dir); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	if _, err := Init(other); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(other, RootKeyFile))
	if err := os.WriteFile(filepath.Join(dir, RootKeyFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir); err == nil {
		t.Error("mismatched root key accepted")
	}
}

// leaf signs a server certificate with the agent's intermediate, as the
// agent's Caddy would.
func leaf(t *testing.T, dir string, ips []string, names []string) *x509.Certificate {
	t.Helper()
	inter, err := readCert(filepath.Join(dir, AgentIntermediateFile))
	if err != nil {
		t.Fatal(err)
	}
	ikey, err := readKey(filepath.Join(dir, AgentIntermediateKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: "leaf"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     names,
	}
	for _, s := range ips {
		tmpl.IPAddresses = append(tmpl.IPAddresses, net.ParseIP(s))
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, inter, key.Public(), ikey)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return c
}

func TestEnrollConstrainsTheAgent(t *testing.T) {
	ca, err := Init(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "srv")
	if err := ca.Enroll("srv", netip.MustParseAddr("10.0.10.1"), out); err != nil {
		t.Fatal(err)
	}
	// The root goes to the agent without its key.
	data, _ := os.ReadFile(filepath.Join(out, AgentRootFile))
	if block, rest := pem.Decode(data); block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		t.Error("agent root file holds more than the root certificate")
	}
	if info, _ := os.Stat(filepath.Join(out, AgentIntermediateKeyFile)); info.Mode().Perm() != 0o600 {
		t.Errorf("intermediate key mode %v", info.Mode())
	}

	inter, _ := readCert(filepath.Join(out, AgentIntermediateFile))
	roots := x509.NewCertPool()
	roots.AddCert(ca.Root)
	inters := x509.NewCertPool()
	inters.AddCert(inter)
	verify := func(c *x509.Certificate, name string) error {
		_, err := c.Verify(x509.VerifyOptions{DNSName: name, Roots: roots, Intermediates: inters})
		return err
	}

	if err := verify(leaf(t, out, []string{"10.0.10.1"}, nil), "10.0.10.1"); err != nil {
		t.Errorf("own address: %v", err)
	}
	if err := verify(leaf(t, out, []string{"10.0.0.4"}, nil), "10.0.0.4"); err == nil {
		t.Error("agent signed for another agent's address")
	}
	if err := verify(leaf(t, out, []string{"10.0.10.1"}, []string{"adm.patapouf.club"}), "10.0.10.1"); err == nil {
		t.Error("agent signed a DNS name")
	}
	// An intermediate can't create further CAs.
	if !inter.MaxPathLenZero || inter.MaxPathLen != 0 {
		t.Error("intermediate may sign CAs")
	}
}

func TestClientTLS(t *testing.T) {
	ca, err := Init(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := ca.ClientTLS()
	if cfg.GetClientCertificate == nil || cfg.RootCAs == nil || cfg.InsecureSkipVerify {
		t.Errorf("client TLS: %+v", cfg)
	}
	if len(Fingerprint(ca.Root)) != 64 {
		t.Error("fingerprint length")
	}
}
