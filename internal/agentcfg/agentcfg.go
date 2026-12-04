// Package agentcfg holds an agent's own configuration, agent.yaml: the
// zones it serves, its DNS and its sites, parsed strictly and validated
// before anything is rendered.
package agentcfg

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"strings"

	"codeberg.org/miekg/dns/dnsutil"
	"go.yaml.in/yaml/v3"
)

// DefaultPath is where the agent reads its configuration.
const DefaultPath = "/etc/ozone/agent.yaml"

// DNS modes of a zone.
const (
	DNSAuthoritative = "authoritative" // owned names answered, others NXDOMAIN
	DNSExplicit      = "explicit"      // owned names answered, others forwarded
	DNSNone          = "none"          // no DNS for the zone
)

// Config is agent.yaml.
type Config struct {
	// Name identifies the agent in logs and status output.
	Name string `yaml:"name"`
	// Address is where the sites are served, and the address their DNS
	// names resolve to.
	Address string `yaml:"address"`
	// Certs holds fullchain.pem and privkey.pem. Default /certs.
	Certs string `yaml:"certs,omitempty"`
	// AdminListen is Caddy's local admin endpoint. Default
	// localhost:2019. It is never exposed.
	AdminListen string `yaml:"admin_listen,omitempty"`
	// ProxyProtocol lists the load balancers (address or CIDR) allowed to
	// send a PROXY header on :443. Others sending one are rejected.
	ProxyProtocol []string `yaml:"proxy_protocol,omitempty"`
	Zones         []Zone   `yaml:"zones"`
	// DNS configures the resolver; absent when the agent serves no DNS.
	DNS   *DNS    `yaml:"dns,omitempty"`
	Sites []*Site `yaml:"sites"`
}

// Zone is a suffix the agent serves.
type Zone struct {
	Suffix string `yaml:"suffix"`
	// DNS is "authoritative" (default), "explicit" or "none".
	DNS string `yaml:"dns,omitempty"`
}

// DNS is the agent's resolver.
type DNS struct {
	// Listen holds the addresses DNS is served on (UDP and TCP, port 53).
	// Default: the agent's address.
	Listen []string `yaml:"listen,omitempty"`
	// Allow lists the clients (address or CIDR) that may query.
	Allow []string `yaml:"allow"`
	// Forwarders send names under a suffix to other servers: other agents
	// (only where the firewall already lets this zone reach them) or
	// private servers such as Zeetim's.
	Forwarders []Forwarder `yaml:"forwarders,omitempty"`
	// Upstreams receive every other name. Their answers are cached.
	Upstreams []Upstream `yaml:"upstreams,omitempty"`
	// Records are static names added to the site names.
	Records []Record `yaml:"records,omitempty"`
}

// Forwarder sends names under Suffix to Upstreams.
type Forwarder struct {
	Suffix    string     `yaml:"suffix"`
	Upstreams []Upstream `yaml:"upstreams"`
	// NoFallback keeps these names away from the default upstreams when
	// every forwarder upstream fails.
	NoFallback bool `yaml:"no_fallback,omitempty"`
}

// Upstream is a DNS server: "udp" (default), "tcp" or "tls".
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

// Site is one name served by the agent.
type Site struct {
	Name     string `yaml:"name"`
	Upstream string `yaml:"upstream"`
	// TLSInsecureUpstream skips verifying an https upstream's certificate.
	TLSInsecureUpstream bool `yaml:"tls_insecure_upstream,omitempty"`
	// WebsocketUpstream receives the requests that upgrade to a websocket.
	WebsocketUpstream string `yaml:"websocket_upstream,omitempty"`
	// ShortName also answers http://<first label>/ with a redirect.
	ShortName bool `yaml:"short_name,omitempty"`
}

// Load reads and validates the file at path.
func Load(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	c, err := Parse(f)
	if err != nil {
		return nil, fmt.Errorf("%s:\n%w", path, err)
	}
	return c, nil
}

// Parse reads agent.yaml strictly (unknown fields are errors), applies the
// defaults and validates the result.
func Parse(r io.Reader) (*Config, error) {
	dec := yaml.NewDecoder(r)
	dec.KnownFields(true)
	var c Config
	if err := dec.Decode(&c); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("empty file")
		}
		return nil, err
	}
	c.normalize()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

// Marshal writes c as YAML.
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

func (c *Config) normalize() {
	if c.Certs == "" {
		c.Certs = "/certs"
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
	for _, s := range c.Sites {
		if s != nil {
			s.Name = Name(s.Name)
		}
	}
	if c.DNS != nil {
		if len(c.DNS.Listen) == 0 && c.Address != "" {
			c.DNS.Listen = []string{c.Address}
		}
		for i := range c.DNS.Forwarders {
			c.DNS.Forwarders[i].Suffix = Name(c.DNS.Forwarders[i].Suffix)
		}
		for i := range c.DNS.Records {
			c.DNS.Records[i].Name = Name(c.DNS.Records[i].Name)
			c.DNS.Records[i].Type = strings.ToUpper(c.DNS.Records[i].Type)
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

// ServesDNS reports whether any zone has DNS.
func (c *Config) ServesDNS() bool {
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
	if !strings.HasPrefix(c.Certs, "/") {
		bad("certs %q must be an absolute path", c.Certs)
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
	for i, z := range c.Zones {
		if !validName(z.Suffix) {
			bad("zones[%d]: suffix %q is not a domain name", i, z.Suffix)
		}
		if seen[z.Suffix] {
			bad("zones[%d]: suffix %s listed twice", i, z.Suffix)
		}
		seen[z.Suffix] = true
		switch z.DNS {
		case DNSAuthoritative, DNSExplicit, DNSNone:
		default:
			bad("zones[%d]: dns %q (want %s, %s or %s)", i, z.DNS, DNSAuthoritative, DNSExplicit, DNSNone)
		}
	}
	switch {
	case c.ServesDNS() && c.DNS == nil:
		bad("a zone serves DNS but there is no dns section")
	case c.DNS != nil:
		c.validateDNS(bad)
	}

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
		if s.TLSInsecureUpstream && !strings.HasPrefix(s.Upstream, "https://") {
			bad("%s: tls_insecure_upstream needs an https upstream", where)
		}
	}
	return errors.Join(errs...)
}

func (c *Config) validateDNS(bad func(string, ...any)) {
	d := c.DNS
	for _, l := range d.Listen {
		if _, err := netip.ParseAddr(l); err != nil {
			bad("dns.listen %q is not an IP address", l)
		}
	}
	if len(d.Allow) == 0 {
		bad("dns.allow is empty, nobody could query it")
	}
	for _, s := range d.Allow {
		if !validPrefix(s) {
			bad("dns.allow %q is not an address or CIDR", s)
		}
	}
	seen := map[string]bool{}
	for i, f := range d.Forwarders {
		if !validName(f.Suffix) {
			bad("dns.forwarders[%d]: suffix %q is not a domain name", i, f.Suffix)
			continue
		}
		if seen[f.Suffix] {
			bad("dns.forwarders[%d]: suffix %s listed twice", i, f.Suffix)
		}
		seen[f.Suffix] = true
		// A forwarder inside an authoritative zone would never be asked.
		if z, ok := c.ZoneOf(f.Suffix); ok && z.DNS == DNSAuthoritative {
			bad("dns.forwarders[%d]: %s is inside this agent's authoritative zone %s", i, f.Suffix, z.Suffix)
		}
		if len(f.Upstreams) == 0 {
			bad("dns.forwarders[%d]: no upstreams", i)
		}
		for j, u := range f.Upstreams {
			if err := checkDNSUpstream(u); err != nil {
				bad("dns.forwarders[%d].upstreams[%d]: %v", i, j, err)
			}
		}
	}
	for i, u := range d.Upstreams {
		if err := checkDNSUpstream(u); err != nil {
			bad("dns.upstreams[%d]: %v", i, err)
		}
	}
	for i, r := range d.Records {
		if !validName(strings.TrimPrefix(r.Name, "*.")) {
			bad("dns.records[%d]: %q is not a name", i, r.Name)
		}
		switch r.Type {
		case "A", "AAAA":
			ip, err := netip.ParseAddr(r.Value)
			if err != nil || (r.Type == "A") != ip.Is4() {
				bad("dns.records[%d]: %q is not an %s value", i, r.Value, r.Type)
			}
		case "CNAME":
			if !validName(Name(r.Value)) {
				bad("dns.records[%d]: %q is not a name", i, r.Value)
			}
		default:
			bad("dns.records[%d]: type %q (want A, AAAA or CNAME)", i, r.Type)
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
	return nil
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
