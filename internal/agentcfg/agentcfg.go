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
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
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
type Upstream struct {
	Proto      string `yaml:"proto,omitempty"`
	Addr       string `yaml:"addr"`
	ServerName string `yaml:"server_name,omitempty"`
}

// Record is a static A, AAAA or CNAME record.
type Record struct {
	ID int64 `yaml:"-"`
	// Group is the name of the group it is filed in (the database's).
	Group string `yaml:"-"`
	Name  string `yaml:"name"`
	Type  string `yaml:"type"`
	Value string `yaml:"value"`
}

// Site is one name served by the agent.
type Site struct {
	Name     string `yaml:"name"`
	Upstream string `yaml:"upstream"`
	// Certificate names the certificate for HTTPS. Empty: the site is
	// served over plain HTTP only.
	Certificate string `yaml:"certificate,omitempty"`
	// TLSInsecureUpstream skips verifying an https upstream's certificate.
	TLSInsecureUpstream bool `yaml:"tls_insecure_upstream,omitempty"`
	// WebsocketUpstream receives the requests that upgrade to a websocket.
	WebsocketUpstream string `yaml:"websocket_upstream,omitempty"`
	// Aliases are other names of the site, each redirected (308) to it:
	// a single label, answered over plain HTTP (http://pdf/, through the
	// clients' search domain), or a name under one of the agent's zones,
	// which gets its DNS record and, on an HTTPS site, is answered over
	// HTTPS too (the site's certificate must cover it).
	Aliases []string `yaml:"aliases,omitempty"`
	// ShortName is the setting aliases replaced: `ozone import` turns it
	// into the alias of the name's first label. Ignored otherwise.
	ShortName bool `yaml:"short_name,omitempty"`
	// BlockExploits refuses requests that look like exploit probes (SQL
	// or file injection in the query, known attack tools), as NPM did.
	BlockExploits bool `yaml:"block_exploits,omitempty"`
	// MaxBodyMB caps a request's body, in MiB; 0 is no limit.
	MaxBodyMB int `yaml:"max_body_mb,omitempty"`
	// Redirects send exact paths elsewhere before the upstream is asked.
	Redirects []store.Redirect `yaml:"redirects,omitempty"`
	// WebsocketFallback: when the websocket upstream answers an error,
	// the main upstream's page is sent instead, as a 404, so a tunnel
	// behind it shows nothing but the site.
	WebsocketFallback bool `yaml:"websocket_fallback,omitempty"`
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
			for _, u := range x.Upstreams {
				srv.Upstreams = append(srv.Upstreams, Upstream{Proto: u.Proto, Addr: u.Addr, ServerName: u.ServerName})
			}
			c.DNS.Servers = append(c.DNS.Servers, srv)
		}
	}
	for _, x := range d.Sites {
		c.Sites = append(c.Sites, &Site{
			Name: x.Name, Upstream: x.Upstream, Certificate: x.Certificate,
			WebsocketUpstream: x.WebsocketUpstream, TLSInsecureUpstream: x.TLSInsecureUpstream, Aliases: append([]string(nil), x.Aliases...),
			BlockExploits: x.BlockExploits, MaxBodyMB: x.MaxBodyMB, Redirects: x.Redirects, WebsocketFallback: x.WebsocketFallback,
		})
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
		Name:        c.UI.Name,
		Upstream:    "http://" + c.uiUpstream(),
		Certificate: c.UI.Certificate,
		ui:          true,
		allow:       c.UI.Allow,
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
		if c.Zones[i].DNS == "" {
			c.Zones[i].DNS = DNSAuthoritative
		}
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
				x.Upstreams[j].Proto = strings.ToLower(x.Upstreams[j].Proto)
				if x.Upstreams[j].Proto == "" {
					x.Upstreams[j].Proto = "udp"
				}
			}
		}
	}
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

// Validate checks everything that can be checked without the network. All
// problems are reported, one per line.
func (c *Config) Validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if c.Name == "" {
		bad("name is required")
	}
	if ip, err := netip.ParseAddr(c.Address); err != nil || ip.Zone() != "" {
		bad("address %q is not an IP address", c.Address)
	}
	if c.UIPublished() && c.UI.Certificate == "" {
		bad("ui: a certificate is required with a name (the UI takes a password)")
	}
	if c.UI != nil && !c.UIPublished() {
		if c.UI.Certificate != "" {
			bad("ui: a certificate without a name publishes nothing; add ui.name or remove ui.certificate")
		}
		if len(c.UI.Allow) > 0 {
			bad("ui: allow applies to the published UI; add ui.name or remove ui.allow")
		}
	}
	if c.UI != nil && c.UI.Listen != "" {
		host, port, err := net.SplitHostPort(c.UI.Listen)
		ip, ipErr := netip.ParseAddr(host)
		if n, perr := strconv.Atoi(port); err != nil || ipErr != nil || ip.Zone() != "" || perr != nil || n < 1 || n > 65535 {
			bad("ui listen %q is not an address and a port (e.g. 127.0.0.1:2080)", c.UI.Listen)
		} else if c.UIPublished() && (n == 80 || n == 443) && (ip.IsUnspecified() || ip.String() == c.Address) {
			bad("ui listen %q collides with the agent's own HTTP and HTTPS ports", c.UI.Listen)
		}
	}
	if c.UI != nil {
		for _, a := range c.UI.Allow {
			if !validPrefix(a) {
				bad("ui allow %q is not an address or a CIDR", a)
			}
		}
	}
	certs := map[string]bool{}
	for i, x := range c.Certificates {
		if x == nil {
			bad("certificates[%d]: empty", i)
			continue
		}
		if !validCertName(x.Name) {
			bad("certificate %q: name must be letters, digits, '-' or '.'", x.Name)
		}
		if certs[x.Name] {
			bad("certificate %s: listed twice", x.Name)
		}
		certs[x.Name] = true
		if !strings.HasPrefix(x.Cert, "/") || !strings.HasPrefix(x.Key, "/") {
			bad("certificate %s: cert and key must be absolute paths", x.Name)
		}
	}
	for _, p := range c.ProxyProtocol {
		if !validPrefix(p) {
			bad("proxy_protocol %q is not an address or CIDR", p)
		}
	}

	if len(c.Zones) == 0 {
		bad("no zones")
	}
	seen := map[string]bool{}
	for _, z := range c.Zones {
		if !validName(z.Suffix) {
			bad("zone %q is not a domain name", z.Suffix)
		}
		if seen[z.Suffix] {
			bad("zone %s: listed twice", z.Suffix)
		}
		seen[z.Suffix] = true
		switch z.DNS {
		case DNSAuthoritative, DNSExplicit, DNSNone:
		default:
			bad("zone %s: mode %q (want %s, %s or %s)", z.Suffix, z.DNS, DNSAuthoritative, DNSExplicit, DNSNone)
		}
	}
	if c.DNS != nil {
		c.validateDNS(bad)
	}
	c.validateRecords(bad)

	names := map[string]bool{}
	for i, s := range c.Sites {
		if s == nil {
			bad("sites[%d]: empty", i)
			continue
		}
		where := "site " + s.Name
		if s.Name == "" {
			where = fmt.Sprintf("sites[%d]", i)
		}
		if s.ui {
			where += " (config.yaml's ui section)"
		}
		if !validName(s.Name) || strings.Contains(s.Name, "*") {
			bad("%s: %q is not a host name", where, s.Name)
			continue
		}
		if names[s.Name] {
			bad("%s: listed twice", where)
		}
		names[s.Name] = true
		if _, ok := c.ZoneOf(s.Name); !ok {
			bad("%s: not under any of this agent's zones", where)
		}
		if err := checkUpstream(s.Upstream); err != nil {
			bad("%s: upstream: %v", where, err)
		}
		if s.WebsocketUpstream != "" {
			if err := checkUpstream(s.WebsocketUpstream); err != nil {
				bad("%s: websocket_upstream: %v", where, err)
			}
		}
		if s.Certificate != "" && !certs[s.Certificate] {
			bad("%s: unknown certificate %q", where, s.Certificate)
		}
		if s.TLSInsecureUpstream && !strings.HasPrefix(s.Upstream, "https://") {
			bad("%s: tls_insecure_upstream needs an https upstream", where)
		}
		if s.WebsocketFallback && s.WebsocketUpstream == "" {
			bad("%s: websocket_fallback needs a websocket_upstream", where)
		}
		if s.MaxBodyMB < 0 || s.MaxBodyMB > 1<<20 {
			bad("%s: max_body_mb must be between 0 (no limit) and %d", where, 1<<20)
		}
		for _, a := range s.Aliases {
			switch {
			case !validHost(a):
				bad("%s: alias %q is not a host name", where, a)
			case a == s.Name:
				bad("%s: alias %s is the site's own name", where, a)
			case strings.Contains(a, "."):
				if _, ok := c.ZoneOf(a); !ok {
					bad("%s: alias %s is not under any of this agent's zones (a single label, like %s, needs no zone)", where, a, FirstLabel(s.Name))
				}
			}
		}
		paths := map[string]bool{}
		for _, r := range s.Redirects {
			switch {
			case !strings.HasPrefix(r.Path, "/") || strings.ContainsAny(r.Path, " ?#*"):
				bad("%s: redirect %q: the path must start with / and be exact (no query, no wildcard)", where, r.Path)
			case paths[r.Path]:
				bad("%s: redirect %q: listed twice", where, r.Path)
			case !validRedirectTarget(r.To):
				bad("%s: redirect %s: %q is neither a path starting with / nor an http(s) URL", where, r.Path, r.To)
			case r.Code != 0 && r.Code != 301 && r.Code != 302 && r.Code != 307 && r.Code != 308:
				bad("%s: redirect %s: code %d is not 301, 302, 307 or 308", where, r.Path, r.Code)
			case r.To == r.Path:
				bad("%s: redirect %s: redirects to itself", where, r.Path)
			}
			paths[r.Path] = true
		}
	}
	// Each name, a site's or an alias, belongs to one site.
	owner := map[string]string{} // name -> its site
	for _, s := range c.Sites {
		if s != nil {
			owner[s.Name] = s.Name
		}
	}
	for _, s := range c.Sites {
		if s == nil {
			continue
		}
		for _, a := range s.Aliases {
			o, taken := owner[a]
			switch {
			case a == s.Name: // reported above
			case !taken:
				owner[a] = s.Name
			case o == s.Name:
				bad("site %s: alias %s listed twice", s.Name, a)
			case o == a:
				bad("site %s: alias %s is the name of site %s", s.Name, a, a)
			default:
				bad("site %s: alias %s is site %s's alias too", s.Name, a, o)
			}
		}
	}
	return errors.Join(errs...)
}

// FirstLabel is the first label of a host name: pdf for pdf.example.com.
func FirstLabel(name string) string {
	l, _, _ := strings.Cut(name, ".")
	return l
}

// Names is every name the site answers: its own, then its aliases.
func (s *Site) Names() []string { return append([]string{s.Name}, s.Aliases...) }

// validRedirectTarget: a path on the same site, or an http(s) URL.
func validRedirectTarget(to string) bool {
	if strings.ContainsAny(to, " \t\n") || to == "" {
		return false
	}
	if strings.HasPrefix(to, "/") && !strings.HasPrefix(to, "//") {
		return true
	}
	u, err := url.Parse(to)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (c *Config) validateDNS(bad func(string, ...any)) {
	d := c.DNS
	for _, l := range d.Listen {
		if _, err := netip.ParseAddr(l); err != nil {
			bad("dns listen %q is not an IP address", l)
		}
	}
	if len(d.Allow) == 0 {
		bad("dns allow is empty, nobody could query it")
	}
	for _, s := range d.Allow {
		if !validPrefix(s) {
			bad("dns allow %q is not an address or CIDR", s)
		}
	}
	servers := map[string]bool{}
	owner := map[string]string{} // name -> the server listing it
	for _, x := range d.Servers {
		where := "DNS server " + x.Name
		if x.Name == "" {
			bad("a DNS server has no name")
			where = "a DNS server"
		}
		if servers[strings.ToLower(x.Name)] {
			bad("%s: listed twice", where)
		}
		servers[strings.ToLower(x.Name)] = true
		if len(x.Upstreams) == 0 {
			bad("%s: no upstreams", where)
		}
		for j, u := range x.Upstreams {
			if err := checkDNSUpstream(u); err != nil {
				bad("%s: upstream %d: %v", where, j+1, err)
			}
		}
		for _, n := range x.Names {
			if !validName(n) {
				bad("%s: %q is not a domain name", where, n)
				continue
			}
			if o, ok := owner[n]; ok && o != x.Name {
				bad("%s: %s is DNS server %s's too", where, n, o)
			}
			owner[n] = x.Name
			// A server inside an authoritative zone would never be asked.
			if z, ok := c.ZoneOf(n); ok && z.DNS == DNSAuthoritative {
				bad("%s: %s is inside this agent's authoritative zone %s", where, n, z.Suffix)
			}
		}
		for _, n := range x.Except {
			if !validName(n) {
				bad("%s: except %q is not a domain name", where, n)
				continue
			}
			under := len(x.Names) == 0
			for _, m := range x.Names {
				under = under || Under(n, m)
			}
			if !under {
				bad("%s: except %s is not under any of its names", where, n)
			}
		}
		for _, p := range x.Reject {
			if !validPrefix(p) {
				bad("%s: reject %q is not an address or CIDR", where, p)
			}
		}
	}
}

// validateRecords checks the static records: each a valid A, AAAA or
// CNAME, under any name but a site's (the site's own answer would be
// lost).
func (c *Config) validateRecords(bad func(string, ...any)) {
	sites := map[string]string{} // name -> the site answering it
	for _, x := range c.Sites {
		if x != nil {
			for _, n := range x.Names() {
				sites[Name(n)] = x.Name
			}
		}
	}
	for _, r := range c.Records {
		where := "record " + r.Name
		if !validName(strings.TrimPrefix(r.Name, "*.")) {
			bad("record %q: not a name", r.Name)
			continue
		}
		if s, ok := sites[r.Name]; ok && s == r.Name {
			bad("%s: %s is the name of site %s, which answers it", where, r.Name, s)
		} else if ok {
			bad("%s: %s is an alias of site %s, which answers it", where, r.Name, s)
		}
		switch r.Type {
		case "A", "AAAA":
			ip, err := netip.ParseAddr(r.Value)
			if err != nil || (r.Type == "A") != ip.Is4() {
				bad("%s: %q is not an %s value", where, r.Value, r.Type)
			}
		case "CNAME":
			if !validName(Name(r.Value)) {
				bad("%s: %q is not a name", where, r.Value)
			}
		default:
			bad("%s: type %q (want A, AAAA or CNAME)", where, r.Type)
		}
	}
}

func validCertName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '.' || r == '_') {
			return false
		}
	}
	return !strings.Contains(s, "..")
}

func checkUpstream(s string) error {
	if s == "" {
		return errors.New("required")
	}
	u, err := url.Parse(s)
	if err != nil {
		return err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%q: scheme must be http or https", s)
	}
	if u.Hostname() == "" {
		return fmt.Errorf("%q: no host", s)
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%q: only scheme, host and port are allowed", s)
	}
	return nil
}

func checkDNSUpstream(u Upstream) error {
	switch strings.ToLower(u.Proto) {
	case "", "udp", "tcp", "tls":
	default:
		return fmt.Errorf("proto %q (want udp, tcp or tls)", u.Proto)
	}
	if u.Addr == "" {
		return errors.New("addr is required")
	}
	host := u.Addr
	if h, _, err := net.SplitHostPort(u.Addr); err == nil {
		host = h
	}
	if strings.EqualFold(u.Proto, "tls") && u.ServerName == "" && net.ParseIP(strings.Trim(host, "[]")) != nil {
		return errors.New("server_name is required for tls to an IP address")
	}
	return nil
}

// validHost: a host name a browser can ask for, letters, digits and
// hyphens in labels of at most 63 characters.
func validHost(s string) bool {
	if !validName(s) {
		return false
	}
	for _, l := range strings.Split(s, ".") {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for _, r := range l {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}

func validName(s string) bool {
	return s != "" && dnsutil.IsName(dnsutil.Fqdn(s)) && !strings.Contains(s, "..")
}

func validPrefix(s string) bool {
	if _, err := netip.ParsePrefix(s); err == nil {
		return true
	}
	_, err := netip.ParseAddr(s)
	return err == nil
}

// Prefix returns s as a CIDR, a single address becoming a /32 or /128.
// s must have passed validation.
func Prefix(s string) string {
	if p, err := netip.ParsePrefix(s); err == nil {
		return p.Masked().String()
	}
	ip := netip.MustParseAddr(s)
	return netip.PrefixFrom(ip, ip.BitLen()).String()
}
