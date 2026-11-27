// Package pki holds the controller's certificate authority: a root whose
// key never leaves the controller, the controller's client certificate
// (pinned by every agent's admin endpoint), and one intermediate CA per
// agent, name-constrained to the agent's address. An agent's Caddy signs
// its own admin endpoint certificate with its intermediate, so a
// compromised agent can't impersonate another.
package pki

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"time"
)

// Lifetimes.
const (
	RootLifetime         = 20 * 365 * 24 * time.Hour
	ClientLifetime       = 5 * 365 * 24 * time.Hour
	IntermediateLifetime = 5 * 365 * 24 * time.Hour
)

// File names in the controller's PKI directory.
const (
	RootCertFile   = "root.crt"
	RootKeyFile    = "root.key"
	ClientCertFile = "client.crt"
	ClientKeyFile  = "client.key"
)

// File names in an agent's PKI directory (written by Enroll).
const (
	AgentRootFile            = "root.crt"
	AgentIntermediateFile    = "intermediate.crt"
	AgentIntermediateKeyFile = "intermediate.key"
)

// CA is the controller's authority, loaded from its directory.
type CA struct {
	Root    *x509.Certificate
	rootKey crypto.Signer
	Client  tls.Certificate // leaf first; Leaf is set
	dir     string
}

// Init creates the root and the client certificate in dir. It refuses to
// overwrite an existing root.
func Init(dir string) (*CA, error) {
	if _, err := os.Stat(filepath.Join(dir, RootKeyFile)); err == nil {
		return nil, fmt.Errorf("%s already holds a CA", dir)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	key, err := newKey()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: "ozone root CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(RootLifetime),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            1,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, err
	}
	root, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	ca := &CA{Root: root, rootKey: key, dir: dir}
	if err := writeKey(filepath.Join(dir, RootKeyFile), key); err != nil {
		return nil, err
	}
	if err := writeCerts(filepath.Join(dir, RootCertFile), root); err != nil {
		return nil, err
	}
	if err := ca.issueClient(); err != nil {
		return nil, err
	}
	return ca, nil
}

// Load reads the CA from dir.
func Load(dir string) (*CA, error) {
	root, err := readCert(filepath.Join(dir, RootCertFile))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("no CA in %s (run ozonectl ca init)", dir)
		}
		return nil, err
	}
	key, err := readKey(filepath.Join(dir, RootKeyFile))
	if err != nil {
		return nil, err
	}
	if !publicKeysEqual(root.PublicKey, key.Public()) {
		return nil, errors.New("root key does not match the root certificate")
	}
	client, err := tls.LoadX509KeyPair(filepath.Join(dir, ClientCertFile), filepath.Join(dir, ClientKeyFile))
	if err != nil {
		return nil, err
	}
	return &CA{Root: root, rootKey: key, Client: client, dir: dir}, nil
}

// issueClient creates the controller's client certificate.
func (ca *CA) issueClient() error {
	key, err := newKey()
	if err != nil {
		return err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial(),
		Subject:      pkix.Name{CommonName: "ozonectl"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(ClientLifetime),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Root, key.Public(), ca.rootKey)
	if err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}
	if err := writeKey(filepath.Join(ca.dir, ClientKeyFile), key); err != nil {
		return err
	}
	if err := writeCerts(filepath.Join(ca.dir, ClientCertFile), leaf); err != nil {
		return err
	}
	ca.Client = tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
	return nil
}

// ClientDER is the controller's client certificate, as agents pin it.
func (ca *CA) ClientDER() []byte { return ca.Client.Certificate[0] }

// Enroll issues the agent's intermediate CA, limited to ip, and writes the
// agent's PKI directory into out: the root certificate (no key), the
// intermediate certificate and its key.
func (ca *CA) Enroll(name string, ip netip.Addr, out string) error {
	key, err := newKey()
	if err != nil {
		return err
	}
	now := time.Now()
	bits := ip.BitLen()
	tmpl := &x509.Certificate{
		SerialNumber:          serial(),
		Subject:               pkix.Name{CommonName: "ozone agent " + name},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(IntermediateLifetime),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLenZero:        true,
		// The agent can sign for its own address and nothing else: no
		// other IP, and no real DNS name (only the reserved .invalid).
		PermittedIPRanges:           []*net.IPNet{{IP: ip.AsSlice(), Mask: net.CIDRMask(bits, bits)}},
		PermittedDNSDomains:         []string{"invalid"},
		PermittedDNSDomainsCritical: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.Root, key.Public(), ca.rootKey)
	if err != nil {
		return err
	}
	inter, err := x509.ParseCertificate(der)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		return err
	}
	if err := writeCerts(filepath.Join(out, AgentRootFile), ca.Root); err != nil {
		return err
	}
	if err := writeCerts(filepath.Join(out, AgentIntermediateFile), inter); err != nil {
		return err
	}
	return writeKey(filepath.Join(out, AgentIntermediateKeyFile), key)
}

// ClientTLS is the TLS config for talking to agents: the controller's
// client certificate, and only this CA's root trusted.
func (ca *CA) ClientTLS() *tls.Config {
	pool := x509.NewCertPool()
	pool.AddCert(ca.Root)
	client := ca.Client
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		RootCAs:    pool,
		// Always present the certificate: agents pin the certificate
		// itself, so the CA names they advertise never match its issuer,
		// and Go would otherwise send none.
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return &client, nil
		},
	}
}

// Fingerprint is the SHA-256 of a certificate, for display.
func Fingerprint(c *x509.Certificate) string {
	sum := sha256.Sum256(c.Raw)
	return fmt.Sprintf("%x", sum)
}

func newKey() (*ecdsa.PrivateKey, error) { return ecdsa.GenerateKey(elliptic.P256(), rand.Reader) }

func serial() *big.Int {
	n, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		panic(err)
	}
	return n
}

func writeKey(path string, key *ecdsa.PrivateKey) error {
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	return writeFile(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0o600)
}

func writeCerts(path string, certs ...*x509.Certificate) error {
	var out []byte
	for _, c := range certs {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})...)
	}
	return writeFile(path, out, 0o644)
}

// writeFile writes atomically, so a crash never leaves half a key.
func writeFile(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func readCert(path string) (*x509.Certificate, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("%s: no certificate", path)
	}
	return x509.ParseCertificate(block.Bytes)
}

func readKey(path string) (crypto.Signer, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, fmt.Errorf("%s: no key", path)
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	s, ok := k.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("%s: not a signing key", path)
	}
	return s, nil
}

func publicKeysEqual(a, b crypto.PublicKey) bool {
	ea, ok := a.(interface{ Equal(crypto.PublicKey) bool })
	return ok && ea.Equal(b)
}
