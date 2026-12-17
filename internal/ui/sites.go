package ui

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/live"
	"github.com/nebuloss/ozone/internal/store"
)

// --- sites

// siteJSON is a site as the API shows it: the database's site, and what
// its certificate says.
type siteJSON struct {
	store.Site
	HTTPS   bool      `json:"https"`
	Cert    *certJSON `json:"cert,omitempty"`
	Problem string    `json:"problem,omitempty"`
}

func (s *Server) sitesJSON(c *agentcfg.Config) []siteJSON {
	infos := map[string]certInfo{}
	for _, ci := range s.certInfos(c) {
		infos[ci.Name] = ci
	}
	out := []siteJSON{}
	for _, x := range c.Sites {
		j := siteJSON{Site: x.Site, HTTPS: x.HTTPS()}
		// Lists are never null in the API.
		if j.Redirects == nil {
			j.Redirects = []store.Redirect{}
		}
		if j.Aliases == nil {
			j.Aliases = []string{}
		}
		if j.HealthChecks == nil {
			j.HealthChecks = []store.HealthCheck{}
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

// siteDetail is one site as its page shows it: the site, the zones its
// name and aliases may be under, and its checks from the last report
// (null before the first one), so the page needs no other read.
type siteDetail struct {
	siteJSON
	Zones     []string   `json:"zones"`
	Checks    *groupJSON `json:"checks"`
	CheckedAt time.Time  `json:"checked_at,omitzero"`
}

func (s *Server) getSite(w http.ResponseWriter, r *http.Request, _ *session) {
	_, _, c, ok := s.load(w, r)
	if !ok {
		return
	}
	name := agentcfg.Name(r.PathValue("name"))
	sites := s.sitesJSON(c)
	i := slices.IndexFunc(sites, func(j siteJSON) bool { return j.Name == name })
	if i < 0 {
		writeError(w, http.StatusNotFound, "no such site")
		return
	}
	out := siteDetail{siteJSON: sites[i], Zones: []string{}}
	for _, z := range c.Zones {
		out.Zones = append(out.Zones, z.Suffix)
	}
	// The last report, at once (the overview's).
	if rep, at, err := s.checks.get(r.Context(), false); err == nil && rep != nil {
		out.CheckedAt = at
		groups, _ := groupChecks(rep, c)
		for k := range groups {
			if groups[k].Subject == name {
				out.Checks = &groups[k]
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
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
	var in store.Site
	if !readJSON(w, r, &in) {
		return
	}
	site := agentcfg.CleanSite(in)
	c, ok := s.commit(w, r, func(tx *store.Tx) error {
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
	if !ok {
		return
	}
	s.logChange(r, se, "site saved", "site", site.Name, "was", orig, "upstream", site.Upstream, "certificate", site.Certificate, "aliases", site.Aliases)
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

func (s *Server) deleteSite(w http.ResponseWriter, r *http.Request, se *session) {
	name := agentcfg.Name(r.PathValue("name"))
	if _, ok := s.commit(w, r, func(tx *store.Tx) error {
		if err := s.uiSite(name); err != nil {
			return err
		}
		return tx.DeleteSite(r.Context(), name)
	}, nil, live.Sites); !ok {
		return
	}
	s.logChange(r, se, "site removed", "site", name)
	w.WriteHeader(http.StatusNoContent)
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
	if _, ok := s.commit(w, r, func(tx *store.Tx) error {
		return tx.SetProxyProtocol(r.Context(), pp)
	}, nil); !ok {
		return
	}
	s.logChange(r, se, "settings saved", "proxy_protocol", pp)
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
