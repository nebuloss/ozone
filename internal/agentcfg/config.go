// Package agentcfg is an agent's configuration, from two sources:
//
//   - /etc/ozone/config.yaml (File), what provisioning owns: the agent's
//     name and address, its admin endpoint, the certificate files, how the
//     web UI is reached and where the database is.
//   - the database (internal/store), everything the web UI edits: zones
//     (where the sites are named), PROXY protocol sources, DNS settings,
//     DNS servers, static records (in named groups) and sites.
//
// Merge puts them together into a Config, the one model the rest of ozone
// renders, applies and checks, and Validate checks it whole. Load does
// both for the commands that only read (check, apply, status).
//
// config.yaml once held everything; such a file's zones, dns, sites and
// proxy_protocol sections (Legacy) are moved into the database by
// `ozone import` (see Seed), and refused anywhere else.
package agentcfg

import (
	"net"
	"net/netip"
	"sort"
	"strings"

	"codeberg.org/miekg/dns/dnsutil"

	"github.com/nebuloss/ozone/internal/store"
)

// DefaultConfig is the file ozone.service and the UI use.
const DefaultConfig = "/etc/ozone/config.yaml"

// DNS modes of a zone.
const (
	DNSAuthoritative = "authoritative" // owned names answered, others NXDOMAIN
	DNSExplicit      = "explicit"      // owned names answered, others forwarded
	DNSNone          = "none"          // no DNS for the zone
)

// Config is an agent's whole configuration: config.yaml and the database
// merged.
type Config struct {
	// From config.yaml.

	// Name identifies the agent in logs and status output.
	Name string
	// Address is where the sites are served, and the address their DNS
	// names resolve to.
	Address string
	// AdminListen is Caddy's local admin endpoint. Default
	// localhost:2019. It is never exposed.
	AdminListen string
	// Database is the database's path.
	Database string
	// Certificates the sites can use.
	Certificates []*Certificate
	// UI publishes the web UI as one of the agent's sites. Absent, the UI
	// listens on every address, port 2080, over plain HTTP.
	UI *UI

	// From the database.

	// ProxyProtocol lists the load balancers (address or CIDR) allowed to
	// send a PROXY header on :443. Others sending one are rejected.
	ProxyProtocol []string
	Zones         []Zone
	// DNS configures the resolver; nil when DNS is off.
	DNS *DNS
	// Records are the static records, each answered by its exact name
	// before anything else. Served only when DNS is on, but always
	// validated.
	Records []Record
	Sites   []*Site
}

// UI is how the web UI is reached. It goes through two stages, each set
// here rather than guessed:
//
//   - not published (no name): `ozone ui` listens on Listen, by default
//     0.0.0.0:2080 over plain HTTP, like NPM's port 81. Set Listen to
//     127.0.0.1:2080 to keep it to the console (an SSH tunnel);
//   - published (name and certificate): the agent serves it as its own
//     HTTPS site, e.g. ozone.patapouf.club, and Listen defaults to
//     127.0.0.1:2080 so the agent is the only way in. During the move,
//     `listen: 0.0.0.0:2080` keeps the direct port open as well; remove
//     it once the name works.
//
// `ozone ui` reads Listen when it starts: restart ozone-ui after a change.
type UI struct {
	// Name is the UI's own site, e.g. ozone.patapouf.club. Empty: not
	// published by the agent.
	Name string `yaml:"name,omitempty"`
	// Certificate serves it over HTTPS; required with a name, the UI
	// takes a password.
	Certificate string `yaml:"certificate,omitempty"`
	// Listen is the address and port `ozone ui` listens on. Default
	// 127.0.0.1:2080 with a name, 0.0.0.0:2080 without.
	Listen string `yaml:"listen,omitempty"`
	// Allow lists the clients (address or CIDR) that may reach it; others
	// get 403 before the login page. Empty: every client the firewall lets
	// through. An agent whose sites USER reaches lists ADMIN and VPN here.
	Allow []string `yaml:"allow,omitempty"`
	// TrustedProxies lists the reverse proxies (address or CIDR), besides
	// the agent itself on loopback, whose X-Forwarded-For and
	// X-Forwarded-Proto the UI believes: another agent publishing this
	// one's UI (dmz-adm-agent for dmz-agent). Without it, every client of
	// such a UI looks like the proxy, one login lockout for all, and the
	// session cookie isn't marked Secure. Read when `ozone ui` starts.
	TrustedProxies []string `yaml:"trusted_proxies,omitempty"`
}

// UI listen addresses by default: behind the agent when it publishes the
// UI, on every address otherwise.
const (
	UILocalListen = "127.0.0.1:2080"
	UIOpenListen  = "0.0.0.0:2080"
)

// UIPublished says whether the agent serves the UI under its own name.
func (c *Config) UIPublished() bool { return c.UI != nil && c.UI.Name != "" }

// UIListen is where `ozone ui` listens: ui.listen, or the default for the
// stage the ui section is in.
func (c *Config) UIListen() string {
	switch {
	case c.UI != nil && c.UI.Listen != "":
		return c.UI.Listen
	case c.UIPublished():
		return UILocalListen
	}
	return UIOpenListen
}

// uiUpstream is where the agent reaches `ozone ui` for the published
// site: its listen address, through loopback when it listens on every
// address or on loopback.
func (c *Config) uiUpstream() string {
	host, port, err := net.SplitHostPort(c.UIListen())
	if err != nil {
		return UILocalListen
	}
	if ip, err := netip.ParseAddr(host); err != nil || ip.IsUnspecified() || ip.IsLoopback() {
		if err == nil && ip.Is6() && !ip.Is4In6() {
			return net.JoinHostPort("::1", port)
		}
		return net.JoinHostPort("127.0.0.1", port)
	}
	return net.JoinHostPort(host, port)
}

// UIOpen says whether `ozone ui` also answers directly, past the agent:
// it listens on an address other than loopback.
func (c *Config) UIOpen() bool {
	host, _, err := net.SplitHostPort(c.UIListen())
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err != nil || !ip.IsLoopback()
}

// UIURL is the address an operator opens.
func (c *Config) UIURL() string {
	if c.UIPublished() {
		return "https://" + c.UI.Name + "/"
	}
	host, port, err := net.SplitHostPort(c.UIListen())
	if err != nil {
		return "http://" + net.JoinHostPort(c.Address, "2080") + "/"
	}
	if ip, err := netip.ParseAddr(host); err != nil || ip.IsUnspecified() {
		host = c.Address
	}
	return "http://" + net.JoinHostPort(host, port) + "/"
}

// Certificate is a named pair of files on the agent: the certificate
// chain and its key (e.g. Certimate's fullchain.pem and privkey.pem).
type Certificate struct {
	Name string `yaml:"name"`
	Cert string `yaml:"cert"`
	Key  string `yaml:"key"`
}

// Zone is a suffix the sites are named under.
type Zone struct {
	Suffix string
	// DNS is "authoritative", "explicit" or "none".
	DNS string
}

// DNS is the agent's resolver.
type DNS struct {
	// Listen holds the addresses DNS is served on (UDP and TCP, port 53).
	// Default: the agent's address.
	Listen []string
	// Allow lists the clients (address or CIDR) that may query.
	Allow []string
	// RateLimit is the queries a second each client may send; 0 is no
	// limit.
	RateLimit int
	// Servers receive the names the agent doesn't own: by the most
	// specific of their names, else the defaults (no names) in order.
	Servers []Server
}

// Server is a DNS server names are forwarded to.
type Server struct {
	ID int64
	// Name is how the UI, the logs and the status report call it.
	Name      string
	Upstreams []Upstream
	// Names are the names it answers, each with everything below it.
	// None: it is a default server.
	Names []string
	// Except are names below Names it doesn't answer: they go to the
	// next most specific server, or the defaults.
	Except []string
	// Reject lists networks (CIDR or address): an answer with an A or
	// AAAA record in one counts as the server failing.
	Reject []string
	// NoFallback keeps its names away from the default servers when it
	// fails: the client gets SERVFAIL.
	NoFallback bool
	Position   int
}

// Default reports whether s is a default server.
func (s *Server) Default() bool { return len(s.Names) == 0 }

// Upstream is an address of a DNS server: "udp" (default), "tcp" or
// "tls".
type Upstream = store.Upstream

// Record is a static A, AAAA or CNAME record.
type Record struct {
	ID int64 `yaml:"-"`
	// Group is the name of the group it is filed in (the database's).
	Group string `yaml:"-"`
	Name  string `yaml:"name"`
	Type  string `yaml:"type"`
	Value string `yaml:"value"`
}

// Site is one name served by the agent: the database's site, or the web
// UI's own from config.yaml's ui section.
type Site struct {
	store.Site
	// ui is set on the site the ui section adds.
	ui bool
	// allow, when set, lists the only clients served (the UI's site).
	allow []string
}

// Allow is the list of the only clients the site serves; nil: all.
func (s *Site) Allow() []string { return s.allow }

// HTTPS reports whether the site is served over HTTPS.
func (s *Site) HTTPS() bool { return s.Certificate != "" }

// UISite reports whether the site is the web UI's own, from config.yaml's
// ui section: it isn't in the database.
func (s *Site) UISite() bool { return s.ui }

// Merge builds the configuration from config.yaml and the database, with
// the defaults applied. It doesn't validate: see Validate.
func Merge(f *File, d *store.Data) *Config {
	c := &Config{
		Name:        f.Name,
		Address:     f.Address,
		AdminListen: f.AdminListen,
		Database:    f.DatabasePath(),
	}
	for _, x := range f.Certificates {
		if x != nil {
			cp := *x
			x = &cp
		}
		c.Certificates = append(c.Certificates, x)
	}
	if f.UI != nil {
		ui := *f.UI
		c.UI = &ui
	}
	if d == nil {
		d = &store.Data{}
	}
	c.ProxyProtocol = append([]string(nil), d.ProxyProtocol...)
	for _, z := range d.Zones {
		c.Zones = append(c.Zones, Zone{Suffix: z.Suffix, DNS: z.Mode})
	}
	groups := map[int64]string{}
	for _, g := range d.Groups {
		groups[g.ID] = g.Name
	}
	for _, r := range d.Records {
		c.Records = append(c.Records, Record{ID: r.ID, Group: groups[r.GroupID], Name: r.Name, Type: r.Type, Value: r.Value})
	}
	if d.DNS.Enabled {
		c.DNS = &DNS{Listen: append([]string(nil), d.DNS.Listen...), Allow: append([]string(nil), d.DNS.Allow...), RateLimit: d.DNS.RateLimit}
		for _, x := range d.Servers {
			srv := Server{
				ID: x.ID, Name: x.Name, NoFallback: x.NoFallback, Position: x.Position,
				Names: append([]string(nil), x.Names...), Except: append([]string(nil), x.Except...), Reject: append([]string(nil), x.Reject...),
			}
			srv.Upstreams = append([]Upstream(nil), x.Upstreams...)
			c.DNS.Servers = append(c.DNS.Servers, srv)
		}
	}
	for _, x := range d.Sites {
		c.Sites = append(c.Sites, &Site{Site: x.Clone()})
	}
	c.normalize()
	c.addUISite()
	return c
}

// addUISite adds the UI's own site, so it is validated, resolved, served
// and checked like any other.
func (c *Config) addUISite() {
	if !c.UIPublished() {
		return
	}
	c.UI.Name = Name(c.UI.Name)
	c.Sites = append(c.Sites, &Site{
		Site: store.Site{
			Name:        c.UI.Name,
			Upstream:    "http://" + c.uiUpstream(),
			Certificate: c.UI.Certificate,
		},
		ui:    true,
		allow: c.UI.Allow,
	})
}

// Certificate returns the certificate called name.
func (c *Config) Certificate(name string) *Certificate {
	for _, x := range c.Certificates {
		if x != nil && x.Name == name {
			return x
		}
	}
	return nil
}

// Site returns the site called name.
func (c *Config) Site(name string) *Site {
	for _, x := range c.Sites {
		if x.Name == name {
			return x
		}
	}
	return nil
}

func (c *Config) normalize() {
	for _, x := range c.Certificates {
		if x != nil {
			x.Name = strings.TrimSpace(x.Name)
			x.Cert = strings.TrimSpace(x.Cert)
			x.Key = strings.TrimSpace(x.Key)
		}
	}
	if c.AdminListen == "" {
		c.AdminListen = "localhost:2019"
	}
	for i := range c.Zones {
		c.Zones[i].Suffix = Name(c.Zones[i].Suffix)
		c.Zones[i].DNS = zoneMode(c.Zones[i].DNS)
	}
	for i := range c.Records {
		c.Records[i].Name = Name(c.Records[i].Name)
		c.Records[i].Type = strings.ToUpper(c.Records[i].Type)
	}
	for _, s := range c.Sites {
		if s != nil {
			s.Name = Name(s.Name)
			for i := range s.Aliases {
				s.Aliases[i] = Name(s.Aliases[i])
			}
		}
	}
	if c.DNS != nil {
		if len(c.DNS.Listen) == 0 && c.Address != "" {
			c.DNS.Listen = []string{c.Address}
		}
		sort.SliceStable(c.DNS.Servers, func(i, j int) bool { return c.DNS.Servers[i].Position < c.DNS.Servers[j].Position })
		for i := range c.DNS.Servers {
			x := &c.DNS.Servers[i]
			x.Name = strings.TrimSpace(x.Name)
			for j := range x.Names {
				x.Names[j] = Name(x.Names[j])
			}
			for j := range x.Except {
				x.Except[j] = Name(x.Except[j])
			}
			for j := range x.Upstreams {
				x.Upstreams[j] = CleanUpstream(x.Upstreams[j])
			}
		}
	}
}

// CleanSite is a site as it is stored, from the web UI or an imported
// config.yaml: names in their canonical spelling, the rest trimmed, empty
// aliases and redirects dropped, and websocket_fallback only with a
// websocket upstream (without one there is nothing to hide).
func CleanSite(x store.Site) store.Site {
	out := x
	out.Name = Name(x.Name)
	out.Upstream = strings.TrimSpace(x.Upstream)
	out.Certificate = strings.TrimSpace(x.Certificate)
	out.WebsocketUpstream = strings.TrimSpace(x.WebsocketUpstream)
	out.Aliases = nil
	for _, a := range x.Aliases {
		if a = Name(a); a != "" {
			out.Aliases = append(out.Aliases, a)
		}
	}
	out.Redirects = nil
	for _, r := range x.Redirects {
		r.Path, r.To = strings.TrimSpace(r.Path), strings.TrimSpace(r.To)
		if r.Path != "" || r.To != "" {
			out.Redirects = append(out.Redirects, r)
		}
	}
	out.WebsocketFallback = x.WebsocketFallback && out.WebsocketUpstream != ""
	out.HealthChecks = nil
	for _, k := range x.HealthChecks {
		k.Path = strings.TrimSpace(k.Path)
		if k.Path == "" && k.Status == 0 {
			continue
		}
		if k.Path == "" {
			k.Path = "/"
		}
		out.HealthChecks = append(out.HealthChecks, k)
	}
	return out
}

// CleanZone is a zone as it is stored: its suffix's canonical spelling,
// its mode in lowercase, authoritative by default.
func CleanZone(z store.Zone) store.Zone {
	return store.Zone{Suffix: Name(z.Suffix), Mode: zoneMode(z.Mode)}
}

func zoneMode(m string) string {
	if m = strings.ToLower(strings.TrimSpace(m)); m == "" {
		return DNSAuthoritative
	}
	return m
}

// CleanUpstream is a DNS server's upstream as it is stored: trimmed, its
// proto in lowercase, udp by default.
func CleanUpstream(u Upstream) Upstream {
	p := strings.ToLower(strings.TrimSpace(u.Proto))
	if p == "" {
		p = "udp"
	}
	return Upstream{Proto: p, Addr: strings.TrimSpace(u.Addr), ServerName: strings.TrimSpace(u.ServerName)}
}

// Name is the canonical spelling of a host name: lowercase, no trailing
// dot.
func Name(s string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
}

// Under reports whether name is suffix or below it.
func Under(name, suffix string) bool {
	return dnsutil.IsBelow(dnsutil.Fqdn(suffix), dnsutil.Fqdn(name))
}

// ZoneOf returns the most specific zone containing name.
func (c *Config) ZoneOf(name string) (Zone, bool) {
	var best Zone
	found := false
	for _, z := range c.Zones {
		if Under(name, z.Suffix) && (!found || len(z.Suffix) > len(best.Suffix)) {
			best, found = z, true
		}
	}
	return best, found
}

// ServesDNS reports whether DNS is on and some zone has it.
func (c *Config) ServesDNS() bool {
	if c.DNS == nil {
		return false
	}
	for _, z := range c.Zones {
		if z.DNS != DNSNone {
			return true
		}
	}
	return false
}

// FirstLabel is the first label of a host name: pdf for pdf.example.com.
func FirstLabel(name string) string {
	l, _, _ := strings.Cut(name, ".")
	return l
}

// IsLabel reports whether an alias is a single label (pdf), answered
// over plain HTTP only, through the clients' search domain, rather than a
// full name under one of the zones, with its DNS record and, on an HTTPS
// site, the site's certificate.
func IsLabel(alias string) bool { return !strings.Contains(alias, ".") }

// Names is every name the site answers: its own, then its aliases.
func (s *Site) Names() []string { return append([]string{s.Name}, s.Aliases...) }

// FullAliases are the site's aliases that are full names, not single
// labels (see IsLabel).
func (s *Site) FullAliases() []string {
	var out []string
	for _, a := range s.Aliases {
		if !IsLabel(a) {
			out = append(out, a)
		}
	}
	return out
}
