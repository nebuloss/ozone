package ui

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
)

// certInfo is what the UI shows about a certificate.
type certInfo struct {
	*agentcfg.Certificate
	Names    []string
	NotAfter time.Time
	Issuer   string
	Error    string   // the files can't be read, or don't make a pair
	UsedBy   []string // sites using it
	Expired  bool
	Soon     bool // expires within 14 days
}

const soonDays = 14

// inspect reads the certificate's files as the agent will: the chain and
// the key must load as a pair.
func inspect(c *agentcfg.Certificate, now time.Time) certInfo {
	info := certInfo{Certificate: c}
	pair, err := tls.LoadX509KeyPair(c.Cert, c.Key)
	if err != nil {
		info.Error = err.Error()
		return info
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		info.Error = err.Error()
		return info
	}
	info.Names = leaf.DNSNames
	info.NotAfter = leaf.NotAfter
	info.Issuer = leaf.Issuer.CommonName
	info.Expired = now.After(leaf.NotAfter)
	info.Soon = !info.Expired && leaf.NotAfter.Sub(now) < soonDays*24*time.Hour
	return info
}

// usable explains why a certificate can't be used, or returns nil.
func usable(info certInfo) error {
	switch {
	case info.Error != "":
		return fmt.Errorf("certificate %s: %s", info.Name, info.Error)
	case info.Expired:
		return fmt.Errorf("certificate %s expired on %s", info.Name, info.NotAfter.Format(time.DateOnly))
	case len(info.Names) == 0:
		return fmt.Errorf("certificate %s names no host", info.Name)
	}
	return nil
}

// covers reports whether the certificate is valid for name.
func covers(info certInfo, name string) bool {
	if info.Error != "" {
		return false
	}
	c := &x509.Certificate{DNSNames: info.Names}
	return c.VerifyHostname(name) == nil
}
