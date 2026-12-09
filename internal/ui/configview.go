package ui

import (
	"net"
	"net/http"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/nebuloss/ozone/internal/agentcfg"
)

// What config.yaml decides, as the agent runs it: one setting per row, each
// with whether the file writes it or the default applies, and the file
// itself. Read-only, and only the file's: what the UI edits (zones, DNS,
// sites, PROXY sources) is on its own pages.

type settingJSON struct {
	Group string `json:"group"`
	Key   string `json:"key"`
	Value string `json:"value"`
	// "file": written in config.yaml; "default"; "derived": worked out
	// from another setting (the ports from address); "running": from the
	// UI itself.
	Origin string `json:"origin"`
	Doc    string `json:"doc"`
	Href   string `json:"href,omitempty"` // the page that shows it, if one does
}

type configViewJSON struct {
	Settings []settingJSON `json:"settings"`
	Path     string        `json:"path"`     // config.yaml
	Database string        `json:"database"` // the database
	Error    string        `json:"error"`    // why the configuration doesn't validate, if it doesn't
	Content  string        `json:"content"`  // config.yaml as written
}

// set reports whether config.yaml writes key (a dotted path of mappings).
func set(raw map[string]any, key string) bool {
	var cur any = raw
	for _, part := range strings.Split(key, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		if cur, ok = m[part]; !ok {
			return false
		}
	}
	return true
}

func (s *Server) configView(w http.ResponseWriter, r *http.Request, _ *session) {
	out := configViewJSON{Settings: []settingJSON{}, Path: s.cfg.ConfigPath, Database: s.cfg.Store.Path()}
	f, d, c, err := s.stored(r.Context())
	if err != nil {
		out.Error = err.Error()
		writeJSON(w, http.StatusOK, out)
		return
	}
	if _, err := agentcfg.Build(f, d); err != nil {
		out.Error = err.Error()
	}
	cb, _ := os.ReadFile(s.cfg.ConfigPath)
	out.Content = string(cb)
	raw := map[string]any{}
	_ = yaml.Unmarshal(cb, &raw)
	file := func(key string) string {
		if set(raw, key) {
			return "file"
		}
		return "default"
	}
	add := func(group, key, value, org, doc, href string) {
		out.Settings = append(out.Settings, settingJSON{Group: group, Key: key, Value: value, Origin: org, Doc: doc, Href: href})
	}
	join := func(v []string) string { return strings.Join(v, ", ") }

	add("Agent", "name", c.Name, file("name"), "Identifies the agent in logs, status output and this UI.", "")
	add("Agent", "address", c.Address, file("address"), "Where the sites are served, and the address their DNS names resolve to.", "")
	add("Agent", "admin_listen", c.AdminListen, file("admin_listen"), "Caddy's local admin endpoint, which ozone and this UI talk to. Never exposed.", "")
	add("Agent", "database", s.cfg.Store.Path(), file("database"), "The database this UI edits: zones, DNS, sites and the account.", "")

	// The sites' ports aren't settings: both are the agent's address.
	http80, https443 := net.JoinHostPort(c.Address, "80"), net.JoinHostPort(c.Address, "443")
	add("Listening", "HTTP", http80, "derived", "Plain HTTP for every site: redirects to HTTPS, or serves the sites without a certificate. From address.", "")
	https := "Every site with a certificate."
	if len(c.ProxyProtocol) > 0 {
		https += " Takes a PROXY header from " + join(c.ProxyProtocol) + " (Settings)."
	}
	add("Listening", "HTTPS", https443, "derived", https+" From address.", "")

	add("Web UI", "address", c.UIURL(), "running", "Where this UI is reached.", "")
	add("Web UI", "version", s.cfg.Version, "running", "The build of ozone running the UI; the agent runs the same binary.", "")
	listenSrc := "default"
	if c.UI != nil && c.UI.Listen != "" {
		listenSrc = "file"
	}
	listenHelp := "Where the UI listens over plain HTTP. Published, it defaults to 127.0.0.1:2080 so the agent's HTTPS site is the only way in; set ui.listen to change it, then restart ozone-ui."
	if c.UIPublished() && c.UIOpen() {
		listenHelp = "Still answers directly, past the agent's HTTPS site: remove ui.listen from config.yaml once the name works, then restart ozone-ui."
	} else if !c.UIPublished() {
		listenHelp = "Not published by the agent: reached over plain HTTP on this address, like NPM's port 81. Set ui.name and ui.certificate to publish it over HTTPS."
	}
	add("Web UI", "ui.listen", c.UIListen(), listenSrc, listenHelp, "")
	if c.UIPublished() {
		add("Web UI", "ui.name", c.UI.Name, "file", "The UI's own site, published by the agent over HTTPS.", "/sites/"+c.UI.Name)
		add("Web UI", "ui.certificate", c.UI.Certificate, "file", "The certificate it is served with.", "/certificates/"+c.UI.Certificate)
		allow := join(c.UI.Allow)
		if allow == "" {
			allow = "every client the firewall lets through"
		}
		add("Web UI", "ui.allow", allow, file("ui.allow"), "The only clients that reach the UI; others get 403 before the login page.", "")
	}
	tp := "none"
	if c.UI != nil && len(c.UI.TrustedProxies) > 0 {
		tp = join(c.UI.TrustedProxies)
	}
	add("Web UI", "ui.trusted_proxies", tp, file("ui.trusted_proxies"), "Proxies in front of ui.listen whose X-Forwarded-For is believed, for the login limits and the logs.", "")

	for _, x := range c.Certificates {
		if x != nil {
			add("Certificates", x.Name, x.Cert+" · "+x.Key, "file", "A named pair of files, written by Certimate; ozone only reads them and reloads them when they change.", "/certificates/"+x.Name)
		}
	}
	writeJSON(w, http.StatusOK, out)
}
