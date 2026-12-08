package ui

import (
	"net/http"
	"os"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/store"
)

// The configuration as the agent runs it, one setting per row, each with
// where its value comes from: claudication's configuration view.
// Read-only: each row links to the page that edits it, if one does.

type settingJSON struct {
	Group string `json:"group"`
	Key   string `json:"key"`
	Value string `json:"value"`
	// "file": written in config.yaml; "database": set in the UI (or
	// imported); "default"; "running": from the UI itself.
	Origin string `json:"origin"`
	Doc    string `json:"doc"`
	Href   string `json:"href,omitempty"` // the page that shows it, if one does
}

type configViewJSON struct {
	Settings []settingJSON `json:"settings"`
	Path     string        `json:"path"`     // config.yaml
	Database string        `json:"database"` // the database
	Error    string        `json:"error"`    // why the configuration doesn't validate, if it doesn't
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
	raw := map[string]any{}
	_ = yaml.Unmarshal(cb, &raw)
	file := func(key string) string {
		if set(raw, key) {
			return "file"
		}
		return "default"
	}
	db := func(empty bool) string {
		if empty {
			return "default"
		}
		return "database"
	}
	add := func(group, key, value, org, doc, href string) {
		out.Settings = append(out.Settings, settingJSON{Group: group, Key: key, Value: value, Origin: org, Doc: doc, Href: href})
	}
	join := func(v []string) string { return strings.Join(v, ", ") }

	add("Agent", "name", c.Name, file("name"), "Identifies the agent in logs, status output and this UI.", "")
	add("Agent", "address", c.Address, file("address"), "Where the sites are served, and the address their DNS names resolve to.", "")
	add("Agent", "admin_listen", c.AdminListen, file("admin_listen"), "Caddy's local admin endpoint, which ozone and this UI talk to. Never exposed.", "")
	add("Agent", "database", s.cfg.Store.Path(), file("database"), "The database this UI edits: zones, DNS, sites and the account.", "")
	add("Agent", "proxy_protocol", join(c.ProxyProtocol), db(len(d.ProxyProtocol) == 0), "Load balancers allowed to send a PROXY header on :443; others sending one are rejected.", "/settings")

	for _, z := range d.Zones {
		add("Zones", z.Suffix, z.Mode, "database",
			"The sites are named under it. authoritative: its sites answered, other names NXDOMAIN. explicit: its sites answered, other names forwarded. none: no DNS for the zone.", "/dns")
	}

	enabled := "off"
	if d.DNS.Enabled {
		enabled = "on"
	}
	add("DNS", "enabled", enabled, db(!d.DNS.Enabled), "Whether the agent serves DNS at all.", "/settings/dns")
	listen := d.DNS.Listen
	if len(listen) == 0 {
		listen = []string{c.Address}
	}
	add("DNS", "listen", join(listen), db(len(d.DNS.Listen) == 0), "Addresses DNS is served on, UDP and TCP port 53. Default: the agent's address.", "/settings/dns")
	add("DNS", "allow", join(d.DNS.Allow), db(len(d.DNS.Allow) == 0), "Clients (address or CIDR) that may query.", "/settings/dns")
	rl := "no limit"
	if d.DNS.RateLimit > 0 {
		rl = strconv.Itoa(d.DNS.RateLimit) + " queries/s per client"
	}
	add("DNS", "rate_limit", rl, db(d.DNS.RateLimit == store.DefaultDNSRateLimit), "Queries a second each client may send, with a burst of twice that; past it, REFUSED. A forwarding agent asks for a whole zone.", "/settings/dns")

	for _, x := range d.Servers {
		add("DNS servers", x.Name, serverSummary(x), "database",
			"Names (and all below) go to the server with the most specific match, unless excepted; servers without names are the defaults, tried in order. An answer in a reject network counts as a failure.", "/dns/servers")
	}
	groups := map[int64]string{}
	for _, g := range d.Groups {
		groups[g.ID] = g.Name
	}
	for _, rec := range d.Records {
		add("Records", rec.Name, rec.Type+" "+rec.Value+" · "+groups[rec.GroupID], "database",
			"A static record, answered for its exact name and type before anything else; the group only files it.", "/dns")
	}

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

	for _, x := range c.Certificates {
		if x != nil {
			add("Certificates", x.Name, x.Cert+" · "+x.Key, "file", "A named pair of files, written by Certimate; ozone only reads them and reloads them when they change.", "/certificates/"+x.Name)
		}
	}
	for _, x := range c.Sites {
		v := x.Upstream
		if x.Certificate != "" {
			v += " · HTTPS with " + x.Certificate
		} else {
			v += " · plain HTTP"
		}
		org := "database"
		if x.UISite() {
			org = "file"
		}
		add("Sites", x.Name, v, org, "A name, with its DNS record, forwarded to an upstream.", "/sites/"+x.Name)
	}

	writeJSON(w, http.StatusOK, out)
}

// serverSummary is a DNS server on one line.
func serverSummary(x store.Server) string {
	var ups []string
	for _, u := range x.Upstreams {
		p := u.Addr
		if u.Proto != "" && u.Proto != "udp" {
			p = u.Proto + "://" + p
		}
		if u.ServerName != "" {
			p += " (" + u.ServerName + ")"
		}
		ups = append(ups, p)
	}
	v := strings.Join(ups, ", ")
	if len(x.Names) == 0 {
		v += " · default"
	} else {
		v += " · for " + strings.Join(x.Names, ", ")
	}
	if len(x.Except) > 0 {
		v += " · except " + strings.Join(x.Except, ", ")
	}
	if len(x.Reject) > 0 {
		v += " · rejects " + strings.Join(x.Reject, ", ")
	}
	if x.NoFallback {
		v += " · no fallback"
	}
	return v
}
