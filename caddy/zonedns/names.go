package zonedns

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"codeberg.org/miekg/dns"
	"codeberg.org/miekg/dns/dnsutil"
)

// table holds the owned records, by exact name and by one-label wildcard.
type table struct {
	exact    map[string][]dns.RR
	wildcard map[string][]dns.RR // key: the parent of "*.", e.g. "dev.example." for "*.dev.example."
	// sites are the names derived from the HTTP sites: the agent owns
	// them whole. The other names hold static records, which answer their
	// own types only.
	sites map[string]bool
}

func newTable() *table {
	return &table{exact: map[string][]dns.RR{}, wildcard: map[string][]dns.RR{}, sites: map[string]bool{}}
}

// addSite adds a record of a site's name.
func (t *table) addSite(name string, rr dns.RR) {
	t.sites[normalize(name)] = true
	t.add(name, rr)
}

// site reports whether name is a site's.
func (t *table) site(name string) bool { return t.sites[name] }

func (t *table) add(name string, rr dns.RR) {
	name = normalize(name)
	if parent, ok := strings.CutPrefix(name, "*."); ok {
		t.wildcard[parent] = append(t.wildcard[parent], rr)
		return
	}
	t.exact[name] = append(t.exact[name], rr)
}

// lookup returns the records owned for name. An exact name wins over a
// wildcard, and a wildcard covers exactly one label. Records returned for a
// wildcard carry the queried name.
func (t *table) lookup(name string) ([]dns.RR, bool) {
	if rrs, ok := t.exact[name]; ok {
		return rrs, true
	}
	_, parent, found := strings.Cut(name, ".")
	if !found || parent == "" {
		return nil, false
	}
	rrs, ok := t.wildcard[parent]
	if !ok {
		return nil, false
	}
	out := make([]dns.RR, len(rrs))
	for i, rr := range rrs {
		c := rr.Clone()
		c.Header().Name = name
		out[i] = c
	}
	return out, true
}

// hasDescendant reports whether some owned name, wildcards included, sits
// strictly below name. Such a name exists (an empty non-terminal), so it
// gets NODATA rather than NXDOMAIN.
func (t *table) hasDescendant(name string) bool {
	below := func(n string) bool { return n != name && dnsutil.IsBelow(name, n) }
	for n := range t.exact {
		if below(n) {
			return true
		}
	}
	for parent := range t.wildcard {
		if parent == name || below(parent) {
			return true
		}
	}
	return false
}

// zone is a provisioned Zone.
type zone struct {
	name     string
	explicit bool
}

// zoneSet finds the most specific zone containing a name.
type zoneSet []zone // sorted, longest name first

func buildZones(in []Zone) (zoneSet, error) {
	seen := map[string]bool{}
	var out zoneSet
	for i, z := range in {
		name := normalize(z.Name)
		if name == "." {
			return nil, fmt.Errorf("zones[%d]: name is required", i)
		}
		if !dnsutil.IsName(name) {
			return nil, fmt.Errorf("zones[%d]: %q is not a domain name", i, z.Name)
		}
		if seen[name] {
			return nil, fmt.Errorf("zones[%d]: %q is listed twice", i, z.Name)
		}
		seen[name] = true
		var explicit bool
		switch z.Mode {
		case "", ModeAuthoritative:
		case ModeExplicit:
			explicit = true
		default:
			return nil, fmt.Errorf("zones[%d]: mode %q (want %q or %q)", i, z.Mode, ModeAuthoritative, ModeExplicit)
		}
		out = append(out, zone{name: name, explicit: explicit})
	}
	sort.SliceStable(out, func(i, j int) bool { return dnsutil.Labels(out[i].name) > dnsutil.Labels(out[j].name) })
	return out, nil
}

// find returns the most specific zone containing name, or nil.
func (zs zoneSet) find(name string) *zone {
	for i := range zs {
		if dnsutil.IsBelow(zs[i].name, name) {
			return &zs[i]
		}
	}
	return nil
}

// dnsServer is a provisioned Server.
type dnsServer struct {
	name      string
	upstreams []upstream
	names     []string // fully qualified, lowercase
	except    []string
	reject    []netip.Prefix
	fallback  bool
}

// isDefault reports whether the server takes every name no other claims.
func (s *dnsServer) isDefault() bool { return len(s.names) == 0 }

// excepts reports whether name is under one of the server's exceptions.
func (s *dnsServer) excepts(name string) bool {
	for _, e := range s.except {
		if dnsutil.IsBelow(e, name) {
			return true
		}
	}
	return false
}

// match is the number of labels of the most specific of the server's
// names containing name, or -1.
func (s *dnsServer) match(name string) int {
	best := -1
	for _, n := range s.names {
		if dnsutil.IsBelow(n, name) {
			best = max(best, dnsutil.Labels(n))
		}
	}
	return best
}

// rejects reports whether an answer carries an address the server must
// never give: such an answer counts as a failure.
func (s *dnsServer) rejects(m *dns.Msg) bool {
	if len(s.reject) == 0 {
		return false
	}
	for _, rr := range m.Answer {
		var ip netip.Addr
		switch r := rr.(type) {
		case *dns.A:
			ip = r.A.Addr
		case *dns.AAAA:
			ip = r.AAAA.Addr
		default:
			continue
		}
		for _, p := range s.reject {
			if p.Contains(ip.Unmap()) {
				return true
			}
		}
	}
	return false
}

// serverSet holds the servers: by name, and the defaults in order.
type serverSet struct {
	named    []*dnsServer
	defaults []*dnsServer
}

func buildServers(in []Server) (serverSet, error) {
	var out serverSet
	seen := map[string]bool{}
	owner := map[string]string{}
	for i, s := range in {
		where := fmt.Sprintf("servers[%d]", i)
		if s.Name == "" {
			return out, fmt.Errorf("%s: name is required", where)
		}
		where = fmt.Sprintf("server %q", s.Name)
		if seen[s.Name] {
			return out, fmt.Errorf("%s is listed twice", where)
		}
		seen[s.Name] = true
		if len(s.Upstreams) == 0 {
			return out, fmt.Errorf("%s: at least one upstream is required", where)
		}
		ups, err := buildUpstreams(s.Upstreams)
		if err != nil {
			return out, fmt.Errorf("%s: %w", where, err)
		}
		x := &dnsServer{name: s.Name, upstreams: ups, fallback: !s.NoFallback}
		for _, n := range s.Names {
			name := normalize(n)
			if name == "." || !dnsutil.IsName(name) {
				return out, fmt.Errorf("%s: %q is not a domain name", where, n)
			}
			if o, ok := owner[name]; ok {
				return out, fmt.Errorf("%s: %q is server %q's too", where, n, o)
			}
			owner[name] = s.Name
			x.names = append(x.names, name)
		}
		for _, n := range s.Except {
			name := normalize(n)
			if name == "." || !dnsutil.IsName(name) {
				return out, fmt.Errorf("%s: except %q is not a domain name", where, n)
			}
			x.except = append(x.except, name)
		}
		for _, r := range s.Reject {
			p, err := netip.ParsePrefix(r)
			if err != nil {
				ip, err2 := netip.ParseAddr(r)
				if err2 != nil {
					return out, fmt.Errorf("%s: reject %q is not a CIDR or an address", where, r)
				}
				p = netip.PrefixFrom(ip, ip.BitLen())
			}
			x.reject = append(x.reject, p.Masked())
		}
		if x.isDefault() {
			out.defaults = append(out.defaults, x)
		} else {
			out.named = append(out.named, x)
		}
	}
	return out, nil
}

// find returns the server for name: the one with the most specific
// matching name, unless the name is one of its exceptions, then the next
// most specific among the others; nil when none claims it (the defaults
// answer).
func (ss serverSet) find(name string) *dnsServer {
	type cand struct {
		s      *dnsServer
		labels int
	}
	var cands []cand
	for _, s := range ss.named {
		if m := s.match(name); m >= 0 {
			cands = append(cands, cand{s, m})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].labels > cands[j].labels })
	for _, c := range cands {
		if !c.s.excepts(name) {
			return c.s
		}
	}
	return nil
}

// byName returns the server called name, or nil.
func (ss serverSet) byName(name string) *dnsServer {
	for _, s := range append(append([]*dnsServer(nil), ss.named...), ss.defaults...) {
		if s.name == name {
			return s
		}
	}
	return nil
}

// defaultsFor are the default servers that may be asked for name, in
// order: those that don't except it.
func (ss serverSet) defaultsFor(name string) []*dnsServer {
	var out []*dnsServer
	for _, s := range ss.defaults {
		if !s.excepts(name) {
			out = append(out, s)
		}
	}
	return out
}

// legacyServers turns the forwarders and default upstreams of a config
// written before servers existed (an agent's autosaved config, loaded by
// `run --resume` after an upgrade) into servers.
func legacyServers(fwd []Forwarder, def []Upstream) []Server {
	var out []Server
	if len(def) > 0 {
		out = append(out, Server{Name: "default", Upstreams: def})
	}
	for _, f := range fwd {
		out = append(out, Server{Name: "forwarder " + strings.TrimSuffix(f.Suffix, "."), Upstreams: f.Upstreams, Names: []string{f.Suffix}, NoFallback: f.NoFallback})
	}
	return out
}
