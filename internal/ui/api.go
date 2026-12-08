package ui

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/agentcmd"
	"github.com/nebuloss/ozone/internal/live"
	"github.com/nebuloss/ozone/internal/store"
)

// --- certificates: config.yaml's, read-only here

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

// --- sites

type siteJSON struct {
	Name                string           `json:"name"`
	Upstream            string           `json:"upstream"`
	Certificate         string           `json:"certificate"`
	WebsocketUpstream   string           `json:"websocket_upstream"`
	TLSInsecureUpstream bool             `json:"tls_insecure_upstream"`
	Aliases             []string         `json:"aliases"`
	BlockExploits       bool             `json:"block_exploits"`
	MaxBodyMB           int              `json:"max_body_mb"`
	Redirects           []store.Redirect `json:"redirects"`
	WebsocketFallback   bool             `json:"websocket_fallback"`
	HTTPS               bool             `json:"https"`
	Cert                *certJSON        `json:"cert,omitempty"`
	Problem             string           `json:"problem,omitempty"`
}

type siteIn struct {
	Name                string           `json:"name"`
	Upstream            string           `json:"upstream"`
	Certificate         string           `json:"certificate"`
	WebsocketUpstream   string           `json:"websocket_upstream"`
	TLSInsecureUpstream bool             `json:"tls_insecure_upstream"`
	Aliases             []string         `json:"aliases"`
	BlockExploits       bool             `json:"block_exploits"`
	MaxBodyMB           int              `json:"max_body_mb"`
	Redirects           []store.Redirect `json:"redirects"`
	WebsocketFallback   bool             `json:"websocket_fallback"`
}

func (in siteIn) site() store.Site {
	var aliases []string
	for _, a := range in.Aliases {
		if a = agentcfg.Name(a); a != "" {
			aliases = append(aliases, a)
		}
	}
	var redirects []store.Redirect
	for _, r := range in.Redirects {
		r.Path, r.To = strings.TrimSpace(r.Path), strings.TrimSpace(r.To)
		if r.Path != "" || r.To != "" {
			redirects = append(redirects, r)
		}
	}
	return store.Site{
		Name:                agentcfg.Name(in.Name),
		Upstream:            strings.TrimSpace(in.Upstream),
		Certificate:         strings.TrimSpace(in.Certificate),
		WebsocketUpstream:   strings.TrimSpace(in.WebsocketUpstream),
		TLSInsecureUpstream: in.TLSInsecureUpstream,
		Aliases:             aliases,
		BlockExploits:       in.BlockExploits,
		MaxBodyMB:           in.MaxBodyMB,
		Redirects:           redirects,
		// Without a websocket upstream there is nothing to hide.
		WebsocketFallback: in.WebsocketFallback && strings.TrimSpace(in.WebsocketUpstream) != "",
	}
}

func (s *Server) sitesJSON(c *agentcfg.Config) []siteJSON {
	infos := map[string]certInfo{}
	for _, ci := range s.certInfos(c) {
		infos[ci.Name] = ci
	}
	out := []siteJSON{}
	for _, x := range c.Sites {
		j := siteJSON{
			Name: x.Name, Upstream: x.Upstream, Certificate: x.Certificate,
			WebsocketUpstream: x.WebsocketUpstream, TLSInsecureUpstream: x.TLSInsecureUpstream,
			Aliases: x.Aliases, HTTPS: x.HTTPS(),
			BlockExploits: x.BlockExploits, MaxBodyMB: x.MaxBodyMB, Redirects: x.Redirects, WebsocketFallback: x.WebsocketFallback,
		}
		if j.Redirects == nil {
			j.Redirects = []store.Redirect{}
		}
		if j.Aliases == nil {
			j.Aliases = []string{}
		}
		if ci, ok := infos[x.Certificate]; ok && x.HTTPS() {
			cj := s.certJSON(ci)
			j.Cert = &cj
			if !covers(ci, x.Name) {
				j.Problem = "the certificate doesn't cover this name"
			} else if a := uncovered(ci, x.Aliases); a != "" {
				j.Problem = "the certificate doesn't cover the alias " + a
			}
		}
		out = append(out, j)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

type sitesList struct {
	Zones []string   `json:"zones"`
	Sites []siteJSON `json:"sites"`
}

func (s *Server) listSites(w http.ResponseWriter, r *http.Request, _ *session) {
	_, _, c, ok := s.load(w, r)
	if !ok {
		return
	}
	out := sitesList{Zones: []string{}, Sites: s.sitesJSON(c)}
	for _, z := range c.Zones {
		out.Zones = append(out.Zones, z.Suffix)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getSite(w http.ResponseWriter, r *http.Request, _ *session) {
	_, _, c, ok := s.load(w, r)
	if !ok {
		return
	}
	for _, j := range s.sitesJSON(c) {
		if j.Name == agentcfg.Name(r.PathValue("name")) {
			writeJSON(w, http.StatusOK, j)
			return
		}
	}
	writeError(w, http.StatusNotFound, "no such site")
}

// uiSite refuses the web UI's own site, which config.yaml's ui section
// sets: it isn't in the database.
func (s *Server) uiSite(names ...string) error {
	f, err := agentcfg.LoadFile(s.cfg.ConfigPath)
	if err != nil || f.UI == nil || f.UI.Name == "" {
		return nil
	}
	for _, n := range names {
		if n != "" && agentcfg.Name(n) == agentcfg.Name(f.UI.Name) {
			return conflicts("%s is the web UI's own site, set in config.yaml (ui.name)", agentcfg.Name(n))
		}
	}
	return nil
}

// saveSite adds a site (POST) or changes one (PUT).
func (s *Server) saveSite(w http.ResponseWriter, r *http.Request, se *session) {
	orig := agentcfg.Name(r.PathValue("name"))
	var in siteIn
	if !readJSON(w, r, &in) {
		return
	}
	site := in.site()
	c, err := s.change(r.Context(), func(tx *store.Tx) error {
		if site.Name == "" {
			return bad("a site needs a name")
		}
		if err := s.uiSite(orig, site.Name); err != nil {
			return err
		}
		if orig == "" {
			return tx.AddSite(r.Context(), site)
		}
		return tx.UpdateSite(r.Context(), orig, site)
	}, func(c *agentcfg.Config) error { return s.checkCertCovers(c, site) }, live.Sites)
	if err != nil {
		changeError(w, err)
		return
	}
	s.cfg.Logger.Info("site saved", "user", se.user, "site", site.Name)
	for _, j := range s.sitesJSON(c) {
		if j.Name == site.Name {
			writeJSON(w, http.StatusOK, j)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkCertCovers refuses a certificate that isn't valid for the site's
// name, as a browser would.
func (s *Server) checkCertCovers(c *agentcfg.Config, site store.Site) error {
	if site.Certificate == "" {
		return nil
	}
	x := c.Certificate(site.Certificate)
	if x == nil {
		return fmt.Errorf("unknown certificate %q", site.Certificate)
	}
	info := inspect(x, s.cfg.Now())
	if err := usable(info); err != nil {
		return err
	}
	if !covers(info, site.Name) {
		return fmt.Errorf("certificate %s covers %s, not %s", x.Name, strings.Join(info.Names, ", "), site.Name)
	}
	if a := uncovered(info, site.Aliases); a != "" {
		return fmt.Errorf("certificate %s covers %s, not the alias %s (or make it a single label, served over plain HTTP only)", x.Name, strings.Join(info.Names, ", "), a)
	}
	return nil
}

// uncovered is the first full-name alias the certificate doesn't cover;
// single labels are served over plain HTTP only.
func uncovered(info certInfo, aliases []string) string {
	for _, a := range aliases {
		if strings.Contains(a, ".") && !covers(info, a) {
			return a
		}
	}
	return ""
}

func (s *Server) deleteSite(w http.ResponseWriter, r *http.Request, se *session) {
	name := agentcfg.Name(r.PathValue("name"))
	_, err := s.change(r.Context(), func(tx *store.Tx) error {
		if err := s.uiSite(name); err != nil {
			return err
		}
		return tx.DeleteSite(r.Context(), name)
	}, nil, live.Sites)
	if err != nil {
		changeError(w, err)
		return
	}
	s.cfg.Logger.Info("site removed", "user", se.user, "site", name)
	w.WriteHeader(http.StatusNoContent)
}

// --- overview

type checkJSON struct {
	State  string `json:"state"`
	Detail string `json:"detail"`
}

type groupJSON struct {
	Subject string      `json:"subject"`
	Kind    string      `json:"kind"` // agent, site, forwarder (a DNS server)
	State   string      `json:"state"`
	Checks  []checkJSON `json:"checks"`
}

type overviewJSON struct {
	Version      string      `json:"version"`
	Problems     int         `json:"problems"`
	Groups       []groupJSON `json:"groups"`
	Info         []string    `json:"info"`
	Sites        int         `json:"sites"`
	HTTPS        int         `json:"https"`
	Certificates int         `json:"certificates"`
	NextExpiry   *certJSON   `json:"next_expiry"`
	DNS          *struct {
		Listen     []string `json:"listen"`
		Forwarders int      `json:"forwarders"` // the number of DNS servers
	} `json:"dns"`
	CheckedAt time.Time `json:"checked_at"`
	Error     string    `json:"error,omitempty"`
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request, _ *session) {
	_, _, c, ok := s.load(w, r)
	if !ok {
		return
	}
	out := overviewJSON{Version: s.cfg.Version, Sites: len(c.Sites), Certificates: len(c.Certificates), Groups: []groupJSON{}, Info: []string{}}
	for _, x := range c.Sites {
		if x.HTTPS() {
			out.HTTPS++
		}
	}
	for _, ci := range s.certInfos(c) {
		if ci.Error == "" && (out.NextExpiry == nil || ci.NotAfter.Before(*out.NextExpiry.NotAfter)) {
			j := s.certJSON(ci)
			out.NextExpiry = &j
		}
	}
	if c.DNS != nil {
		out.DNS = &struct {
			Listen     []string `json:"listen"`
			Forwarders int      `json:"forwarders"`
		}{c.DNS.Listen, len(c.DNS.Servers)}
	}
	// The last report, at once; ?fresh=1 waits for a new one.
	rep, at, err := s.checks.get(r.Context(), r.URL.Query().Get("fresh") == "1")
	out.CheckedAt = at
	if err != nil {
		out.Error = err.Error()
		writeJSON(w, http.StatusOK, out)
		return
	}
	if rep.Version != "" {
		out.Version = rep.Version
	}
	out.Problems = rep.Problems
	index := map[string]int{}
	for _, x := range rep.Checks {
		if x.State == agentcmd.Info && !strings.Contains(x.Subject, ".") {
			out.Info = append(out.Info, x.Subject+": "+x.Detail)
			continue
		}
		i, ok := index[x.Subject]
		if !ok {
			i = len(out.Groups)
			index[x.Subject] = i
			kind := "agent"
			switch {
			case strings.HasPrefix(x.Subject, "server "):
				kind = "forwarder"
			case c.Site(x.Subject) != nil:
				kind = "site"
			}
			out.Groups = append(out.Groups, groupJSON{Subject: x.Subject, Kind: kind, State: agentcmd.OK})
		}
		g := &out.Groups[i]
		g.Checks = append(g.Checks, checkJSON{State: x.State, Detail: x.Detail})
		if x.State == agentcmd.Fail {
			g.State = agentcmd.Fail
		}
	}
	sort.SliceStable(out.Groups, func(i, j int) bool {
		return out.Groups[i].State == agentcmd.Fail && out.Groups[j].State != agentcmd.Fail
	})
	writeJSON(w, http.StatusOK, out)
}

// --- settings outside DNS

type settingsJSON struct {
	ProxyProtocol []string `json:"proxy_protocol"`
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request, _ *session) {
	_, d, _, ok := s.load(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, settingsJSON{ProxyProtocol: list(d.ProxyProtocol)})
}

// putSettings replaces the PROXY protocol sources.
func (s *Server) putSettings(w http.ResponseWriter, r *http.Request, se *session) {
	var in settingsJSON
	if !readJSON(w, r, &in) {
		return
	}
	pp := clean(in.ProxyProtocol, strings.TrimSpace)
	_, err := s.change(r.Context(), func(tx *store.Tx) error {
		return tx.SetProxyProtocol(r.Context(), pp)
	}, nil)
	if err != nil {
		changeError(w, err)
		return
	}
	s.cfg.Logger.Info("settings saved", "user", se.user)
	writeJSON(w, http.StatusOK, settingsJSON{ProxyProtocol: list(pp)})
}

// list is v, never null in JSON.
func list(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// clean applies f to each entry and drops the empty ones.
func clean(v []string, f func(string) string) []string {
	var out []string
	for _, x := range v {
		if x = f(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}
