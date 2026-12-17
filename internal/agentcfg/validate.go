package agentcfg

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"codeberg.org/miekg/dns/dnsutil"
)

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
		for _, a := range c.UI.TrustedProxies {
			if !validPrefix(a) {
				bad("ui trusted_proxies %q is not an address or a CIDR", a)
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

	c.validateSites(certs, bad)
	c.validatePlaceholders(bad)
	return errors.Join(errs...)
}

// validatePlaceholders refuses a brace in every value rendered into the
// Caddy config. Caddy replaces {...} placeholders in many of its fields: a
// static response's headers (where a redirect's target and an alias's
// Location go), host and path matchers, an upstream's dial address, a
// certificate's file names. A redirect to /x{file./etc/ozone/ozone.db}
// would then send that file to whoever follows it, and {env.*} would leak
// the agent's environment. No host name, path or URL ozone takes needs a
// brace; render writes its own placeholders where it means them.
func (c *Config) validatePlaceholders(bad func(string, ...any)) {
	check := func(where, what, v string) {
		if strings.ContainsAny(v, "{}") {
			bad("%s: %s %q contains { or }, which Caddy would read as a placeholder", where, what, v)
		}
	}
	check("config.yaml", "admin_listen", c.AdminListen)
	for _, x := range c.Certificates {
		if x != nil {
			check("certificate "+x.Name, "cert", x.Cert)
			check("certificate "+x.Name, "key", x.Key)
		}
	}
	for _, z := range c.Zones {
		check("zone "+z.Suffix, "name", z.Suffix)
	}
	for _, s := range c.Sites {
		if s == nil {
			continue
		}
		where := "site " + s.Name
		check(where, "name", s.Name)
		check(where, "upstream", s.Upstream)
		check(where, "websocket_upstream", s.WebsocketUpstream)
		for _, a := range s.Aliases {
			check(where, "alias", a)
		}
		for _, r := range s.Redirects {
			check(where, "redirect path", r.Path)
			check(where, "redirect target", r.To)
		}
	}
	if c.DNS != nil {
		for _, x := range c.DNS.Servers {
			where := "DNS server " + x.Name
			check(where, "name", x.Name)
			for _, n := range x.Names {
				check(where, "name", n)
			}
			for _, n := range x.Except {
				check(where, "except", n)
			}
			for _, u := range x.Upstreams {
				check(where, "upstream", u.Addr)
				check(where, "server_name", u.ServerName)
			}
		}
	}
	for _, r := range c.Records {
		check("record "+r.Name, "name", r.Name)
		check("record "+r.Name, "value", r.Value)
	}
}

// MaxHealthChecks is the most checks a site has: each runs twice in every
// change.
const MaxHealthChecks = 10

// validateSites checks each site (certs are the certificates' names),
// then that each name, a site's or an alias, belongs to one site.
func (c *Config) validateSites(certs map[string]bool, bad func(string, ...any)) {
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
			case !IsLabel(a):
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
		if len(s.HealthChecks) > MaxHealthChecks {
			bad("%s: %d health checks, at most %d", where, len(s.HealthChecks), MaxHealthChecks)
		}
		checked := map[string]bool{}
		for _, k := range s.HealthChecks {
			switch {
			case !strings.HasPrefix(k.Path, "/") || strings.ContainsAny(k.Path, " #\t\n"):
				bad("%s: health check %q: the path must start with / (a query is allowed, no spaces)", where, k.Path)
			case checked[k.Path]:
				bad("%s: health check %s: listed twice", where, k.Path)
			case k.Status != 0 && (k.Status < 100 || k.Status > 599):
				bad("%s: health check %s: status %d is not an HTTP status (100 to 599; empty for any answer below 500)", where, k.Path, k.Status)
			}
			checked[k.Path] = true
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
}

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
