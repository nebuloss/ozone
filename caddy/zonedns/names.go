package zonedns

import (
	"fmt"
	"sort"
	"strings"

	"codeberg.org/miekg/dns"
	"codeberg.org/miekg/dns/dnsutil"
)

// table holds the owned records, by exact name and by one-label wildcard.
type table struct {
	exact    map[string][]dns.RR
	wildcard map[string][]dns.RR // key: the parent of "*.", e.g. "dev.example." for "*.dev.example."
}

func newTable() *table {
	return &table{exact: map[string][]dns.RR{}, wildcard: map[string][]dns.RR{}}
}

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

// forwarder is a provisioned Forwarder.
type forwarder struct {
	suffix    string
	upstreams []upstream
	fallback  bool
}

type forwarderSet []forwarder // sorted, longest suffix first

func buildForwarders(in []Forwarder) (forwarderSet, error) {
	seen := map[string]bool{}
	var out forwarderSet
	for i, f := range in {
		suffix := normalize(f.Suffix)
		if seen[suffix] {
			return nil, fmt.Errorf("forwarders[%d]: suffix %q is listed twice", i, f.Suffix)
		}
		seen[suffix] = true
		if len(f.Upstreams) == 0 {
			return nil, fmt.Errorf("forwarders[%d]: at least one upstream is required", i)
		}
		ups, err := buildUpstreams(f.Upstreams)
		if err != nil {
			return nil, fmt.Errorf("forwarders[%d]: %w", i, err)
		}
		out = append(out, forwarder{suffix: suffix, upstreams: ups, fallback: !f.NoFallback})
	}
	sort.SliceStable(out, func(i, j int) bool { return dnsutil.Labels(out[i].suffix) > dnsutil.Labels(out[j].suffix) })
	return out, nil
}

// find returns the forwarder with the longest suffix containing name, or nil.
func (fs forwarderSet) find(name string) *forwarder {
	for i := range fs {
		if dnsutil.IsBelow(fs[i].suffix, name) {
			return &fs[i]
		}
	}
	return nil
}
