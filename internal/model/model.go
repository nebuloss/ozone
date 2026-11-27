// Package model holds sites.yaml: the zones, the agents serving them and
// the sites, parsed strictly and validated before anything is rendered or
// pushed.
package model

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"sort"
	"strings"

	"codeberg.org/miekg/dns/dnsutil"
	"go.yaml.in/yaml/v3"
)

// DNS modes of a zone.
const (
	DNSAuthoritative = "authoritative" // owned names answered, others NXDOMAIN
	DNSExplicit      = "explicit"      // owned names answered, others forwarded
	DNSNone          = "none"          // the agent serves no DNS for the zone
)

// Config is the content of sites.yaml.
type Config struct {
	Zones  map[string]*Zone  `yaml:"zones"`
	Agents map[string]*Agent `yaml:"agents"`
	Sites  []*Site           `yaml:"sites"`
}

// Zone is a set of names served by one agent.
type Zone struct {
	Agent    string   `yaml:"agent"`
	Suffixes []string `yaml:"suffixes"`
	// DNS is "authoritative" (default), "explicit" or "none".
	DNS string `yaml:"dns,omitempty"`
}

// Agent is one ozone instance.
type Agent struct {
	// Address is where the agent serves its sites and DNS, and the address
	// its DNS names resolve to.
	Address string `yaml:"address"`
	// AdminAPI is the agent's remote admin endpoint, reached over mTLS.
	AdminAPI string `yaml:"admin_api"`
	// Certs is the directory holding fullchain.pem and privkey.pem.
	// Default /certs.
	Certs string `yaml:"certs,omitempty"`
	// PKI is the directory holding the agent's intermediate CA, written by
	// `ozonectl enroll`. Default /etc/ozone/pki.
	PKI string `yaml:"pki,omitempty"`
	// ProxyProtocol lists the load balancers (CIDR or address) allowed to
	// send a PROXY protocol header on port 443, so the agent sees the real
	// client address. Others sending one are rejected; plain connections
	// are still served.
	ProxyProtocol []string `yaml:"proxy_protocol,omitempty"`
	// DNS configures the agent's resolver; nil when it serves no DNS.
	DNS *AgentDNS `yaml:"dns,omitempty"`
}

// AgentDNS is an agent's resolver: who may ask, and where names it doesn't
// own go.
type AgentDNS struct {
	// Allow lists the client networks (CIDR or address) that may query.
	Allow []string `yaml:"allow"`
	// ForwardZones names zones served by other agents; their suffixes are
	// forwarded to those agents. This is how a more trusted zone sees the
	// names of a less trusted one, never the other way round.
	ForwardZones []string `yaml:"forward_zones,omitempty"`
	// Forwarders send other suffixes to fixed servers.
	Forwarders []Forwarder `yaml:"forwarders,omitempty"`
	// Upstreams receive every other name.
	Upstreams []Upstream `yaml:"upstreams,omitempty"`
	// Records are static names, e.g. the gateway, added to the site names.
	Records []Record `yaml:"records,omitempty"`
}

// Forwarder sends names under Suffix to Upstreams.
type Forwarder struct {
	Suffix    string     `yaml:"suffix"`
	Upstreams []Upstream `yaml:"upstreams"`
	// NoFallback keeps these names away from the default upstreams.
	NoFallback bool `yaml:"no_fallback,omitempty"`
}

// Upstream is a DNS server: "udp", "tcp" or "tls" (DNS over TLS).
type Upstream struct {
	Proto      string `yaml:"proto,omitempty"`
	Addr       string `yaml:"addr"`
	ServerName string `yaml:"server_name,omitempty"`
}

// Record is a static A, AAAA or CNAME record.
type Record struct {
	Name  string `yaml:"name"`
	Type  string `yaml:"type"`
	Value string `yaml:"value"`
}

// Site is one name served by its zone's agent.
type Site struct {
	Name     string `yaml:"name"`
	Zone     string `yaml:"zone"`
	Upstream string `yaml:"upstream"`
	// TLSInsecureUpstream skips verifying an https upstream's certificate
	// (self-signed backends).
	TLSInsecureUpstream bool `yaml:"tls_insecure_upstream,omitempty"`
	// WebsocketUpstream, when set, receives the requests that upgrade to
	// a websocket.
	WebsocketUpstream string `yaml:"websocket_upstream,omitempty"`
	// ShortName also answers http://<first label>/ with a redirect to the
	// site, for clients whose search domain completes the name.
	ShortName bool `yaml:"short_name,omitempty"`
}

// Parse reads sites.yaml strictly (unknown fields are errors), applies the
// defaults and validates the result.
func Parse(r io.Reader) (*Config, error) {
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	var c Config
	if err := dec.Decode(&c); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("sites.yaml is empty")
		}
		return nil, fmt.Errorf("sites.yaml: %w", err)
	}
	c.normalize()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Marshal writes c back as YAML.
func (c *Config) Marshal() ([]byte, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(c); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// normalize lowercases names, strips trailing dots and applies defaults.
func (c *Config) normalize() {
	for _, z := range c.Zones {
		if z == nil {
			continue
		}
		for i, s := range z.Suffixes {
			z.Suffixes[i] = Name(s)
		}
		if z.DNS == "" {
			z.DNS = DNSAuthoritative
		}
	}
	for _, a := range c.Agents {
		if a != nil && a.Certs == "" {
			a.Certs = "/certs"
		}
		if a != nil && a.PKI == "" {
			a.PKI = "/etc/ozone/pki"
		}
	}
	for _, s := range c.Sites {
		if s != nil {
			s.Name = Name(s.Name)
		}
	}
}

// Name is the canonical spelling of a host name: lowercase, no trailing
// dot.
func Name(s string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
}

// under reports whether name is suffix or below it.
func under(name, suffix string) bool {
	return dnsutil.IsBelow(dnsutil.Fqdn(suffix), dnsutil.Fqdn(name))
}

// ZoneFor returns the zone with the longest suffix containing name, and
// that suffix. Zones with the same suffix tie; the first by name wins.
func (c *Config) ZoneFor(name string) (string, string) {
	var best, bestSuffix string
	for _, zn := range sortedKeys(c.Zones) {
		for _, s := range c.Zones[zn].Suffixes {
			if under(name, s) && len(s) > len(bestSuffix) {
				best, bestSuffix = zn, s
			}
		}
	}
	return best, bestSuffix
}

// Validate checks everything that can be checked without the network.
// All problems are reported, one per line.
func (c *Config) Validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if len(c.Agents) == 0 {
		bad("no agents")
	}
	for _, an := range sortedKeys(c.Agents) {
		a := c.Agents[an]
		if a == nil {
			bad("agent %s: empty", an)
			continue
		}
		if _, err := netip.ParseAddr(a.Address); err != nil {
			bad("agent %s: address %q is not an IP address", an, a.Address)
		}
		if u, err := url.Parse(a.AdminAPI); err != nil || u.Scheme != "https" || u.Port() == "" || (u.Path != "" && u.Path != "/") {
			bad("agent %s: admin_api %q must be https://<address>:<port>", an, a.AdminAPI)
		} else if ip, err := netip.ParseAddr(u.Hostname()); err != nil || ip.String() != a.Address {
			// The agent's admin certificate names its address only.
			bad("agent %s: admin_api host %q must be the agent's address %s", an, u.Hostname(), a.Address)
		}
		if !strings.HasPrefix(a.Certs, "/") {
			bad("agent %s: certs %q must be an absolute path", an, a.Certs)
		}
		if !strings.HasPrefix(a.PKI, "/") {
			bad("agent %s: pki %q must be an absolute path", an, a.PKI)
		}
		for _, s := range a.ProxyProtocol {
			if !validPrefix(s) {
				bad("agent %s: proxy_protocol %q is not an address or CIDR", an, s)
			}
		}
		if a.DNS != nil {
			c.validateDNS(an, a.DNS, bad)
		}
	}

	suffixOwner := map[string]string{} // suffix -> zone, among zones serving DNS
	for _, zn := range sortedKeys(c.Zones) {
		z := c.Zones[zn]
		if z == nil {
			bad("zone %s: empty", zn)
			continue
		}
		a, ok := c.Agents[z.Agent]
		if !ok {
			bad("zone %s: unknown agent %q", zn, z.Agent)
		}
		switch z.DNS {
		case DNSAuthoritative, DNSExplicit:
			if ok && a != nil && a.DNS == nil {
				bad("zone %s: dns %s, but agent %s has no dns section", zn, z.DNS, z.Agent)
			}
		case DNSNone:
		default:
			bad("zone %s: dns %q (want %s, %s or %s)", zn, z.DNS, DNSAuthoritative, DNSExplicit, DNSNone)
		}
		if len(z.Suffixes) == 0 {
			bad("zone %s: no suffixes", zn)
		}
		for _, s := range z.Suffixes {
			if !validName(s) {
				bad("zone %s: suffix %q is not a domain name", zn, s)
				continue
			}
			if z.DNS == DNSNone {
				continue
			}
			if other, dup := suffixOwner[s]; dup {
				bad("zones %s and %s both serve DNS for %s", other, zn, s)
			}
			suffixOwner[s] = zn
		}
	}

	seen := map[string]bool{}
	for i, s := range c.Sites {
		if s == nil {
			bad("sites[%d]: empty", i)
			continue
		}
		where := fmt.Sprintf("site %s", s.Name)
		if s.Name == "" {
			where = fmt.Sprintf("sites[%d]", i)
		}
		if !validName(s.Name) || strings.Contains(s.Name, "*") {
			bad("%s: %q is not a host name", where, s.Name)
			continue
		}
		if seen[s.Name] {
			bad("%s: listed twice", where)
		}
		seen[s.Name] = true
		z, ok := c.Zones[s.Zone]
		if !ok || z == nil {
			bad("%s: unknown zone %q", where, s.Zone)
			continue
		}
		suffix := ""
		for _, sf := range z.Suffixes {
			if under(s.Name, sf) && len(sf) > len(suffix) {
				suffix = sf
			}
		}
		if suffix == "" {
			bad("%s: not under any suffix of zone %s (%s)", where, s.Zone, strings.Join(z.Suffixes, ", "))
			continue
		}
		// A name under a more specific zone belongs there: x.dev.example
		// can't be a site of the zone owning example.
		if best, bestSuffix := c.ZoneFor(s.Name); len(bestSuffix) > len(suffix) {
			bad("%s: belongs to zone %s (%s), not %s", where, best, bestSuffix, s.Zone)
		}
		if err := checkUpstream(s.Upstream); err != nil {
			bad("%s: upstream: %v", where, err)
		}
		if s.WebsocketUpstream != "" {
			if err := checkUpstream(s.WebsocketUpstream); err != nil {
				bad("%s: websocket_upstream: %v", where, err)
			}
		}
		if s.TLSInsecureUpstream && !strings.HasPrefix(s.Upstream, "https://") {
			bad("%s: tls_insecure_upstream needs an https upstream", where)
		}
		if s.ShortName && !strings.Contains(s.Name, ".") {
			bad("%s: short_name on a name that is already short", where)
		}
	}
	return errors.Join(errs...)
}

func (c *Config) validateDNS(an string, d *AgentDNS, bad func(string, ...any)) {
	if len(d.Allow) == 0 {
		bad("agent %s: dns.allow is empty, nobody could query it", an)
	}
	for _, s := range d.Allow {
		if !validPrefix(s) {
			bad("agent %s: dns.allow %q is not an address or CIDR", an, s)
		}
	}
	for _, zn := range d.ForwardZones {
		z, ok := c.Zones[zn]
		switch {
		case !ok || z == nil:
			bad("agent %s: dns.forward_zones: unknown zone %q", an, zn)
		case z.Agent == an:
			bad("agent %s: dns.forward_zones: zone %s is its own", an, zn)
		case z.DNS == DNSNone:
			bad("agent %s: dns.forward_zones: zone %s serves no DNS", an, zn)
		}
	}
	for i, f := range d.Forwarders {
		if !validName(Name(f.Suffix)) {
			bad("agent %s: dns.forwarders[%d]: suffix %q is not a domain name", an, i, f.Suffix)
		}
		if len(f.Upstreams) == 0 {
			bad("agent %s: dns.forwarders[%d]: no upstreams", an, i)
		}
		for j, u := range f.Upstreams {
			if err := checkDNSUpstream(u); err != nil {
				bad("agent %s: dns.forwarders[%d].upstreams[%d]: %v", an, i, j, err)
			}
		}
	}
	for i, u := range d.Upstreams {
		if err := checkDNSUpstream(u); err != nil {
			bad("agent %s: dns.upstreams[%d]: %v", an, i, err)
		}
	}
	for i, r := range d.Records {
		if !validName(Name(strings.TrimPrefix(r.Name, "*."))) {
			bad("agent %s: dns.records[%d]: %q is not a name", an, i, r.Name)
		}
		switch strings.ToUpper(r.Type) {
		case "A", "AAAA":
			ip, err := netip.ParseAddr(r.Value)
			if err != nil || (strings.ToUpper(r.Type) == "A") != ip.Is4() {
				bad("agent %s: dns.records[%d]: %q is not an %s value", an, i, r.Value, strings.ToUpper(r.Type))
			}
		case "CNAME":
			if !validName(Name(r.Value)) {
				bad("agent %s: dns.records[%d]: %q is not a name", an, i, r.Value)
			}
		default:
			bad("agent %s: dns.records[%d]: type %q (want A, AAAA or CNAME)", an, i, r.Type)
		}
	}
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
	if u.Host == "" || u.Hostname() == "" {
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
	return nil
}

// validPrefix reports whether s is a CIDR or a single address.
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

// validName reports whether s (no trailing dot) is a domain name with at
// least one label.
func validName(s string) bool {
	return s != "" && dnsutil.IsName(dnsutil.Fqdn(s)) && !strings.Contains(s, "..")
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
