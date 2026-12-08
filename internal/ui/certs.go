package ui

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"sort"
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

// uncovered is the first full-name alias the certificate doesn't cover;
// single labels are served over plain HTTP only.
func uncovered(info certInfo, aliases []string) string {
	for _, a := range aliases {
		if !agentcfg.IsLabel(a) && !covers(info, a) {
			return a
		}
	}
	return ""
}

// --- the API: config.yaml's certificates, read-only here

type certJSON struct {
	Name     string     `json:"name"`
	Cert     string     `json:"cert"`
	Key      string     `json:"key"`
	Names    []string   `json:"names"`
	NotAfter *time.Time `json:"not_after"`
	DaysLeft int        `json:"days_left"`
	Issuer   string     `json:"issuer"`
	Error    string     `json:"error,omitempty"`
	Expired  bool       `json:"expired"`
	Soon     bool       `json:"soon"`
	UsedBy   []string   `json:"used_by"`
	// Covers is set when the list was asked for a site name (?for=).
	Covers *bool `json:"covers,omitempty"`
}

func (s *Server) certJSON(ci certInfo) certJSON {
	out := certJSON{
		Name: ci.Name, Cert: ci.Cert, Key: ci.Key,
		Names: ci.Names, Issuer: ci.Issuer, Error: ci.Error,
		Expired: ci.Expired, Soon: ci.Soon, UsedBy: ci.UsedBy,
	}
	if out.Names == nil {
		out.Names = []string{}
	}
	if out.UsedBy == nil {
		out.UsedBy = []string{}
	}
	if ci.Error == "" {
		t := ci.NotAfter
		out.NotAfter = &t
		out.DaysLeft = int(t.Sub(s.cfg.Now()).Hours() / 24)
	}
	return out
}

func (s *Server) certInfos(c *agentcfg.Config) []certInfo {
	var out []certInfo
	for _, x := range c.Certificates {
		if x == nil {
			continue
		}
		info := inspect(x, s.cfg.Now())
		for _, site := range c.Sites {
			if site.Certificate == x.Name {
				info.UsedBy = append(info.UsedBy, site.Name)
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// listCerts lists the certificates; with ?for=NAME, each says whether it
// covers that site name (the site form's picker).
func (s *Server) listCerts(w http.ResponseWriter, r *http.Request, _ *session) {
	_, _, c, ok := s.load(w, r)
	if !ok {
		return
	}
	forName := agentcfg.Name(r.URL.Query().Get("for"))
	out := []certJSON{}
	for _, ci := range s.certInfos(c) {
		j := s.certJSON(ci)
		if forName != "" {
			v := covers(ci, forName)
			j.Covers = &v
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getCert(w http.ResponseWriter, r *http.Request, _ *session) {
	_, _, c, ok := s.load(w, r)
	if !ok {
		return
	}
	for _, ci := range s.certInfos(c) {
		if ci.Name == r.PathValue("name") {
			writeJSON(w, http.StatusOK, s.certJSON(ci))
			return
		}
	}
	writeError(w, http.StatusNotFound, "no such certificate")
}
