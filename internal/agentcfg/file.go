package agentcfg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/nebuloss/ozone/internal/store"
)

// File is config.yaml: what provisioning owns. The web UI shows it and
// never writes it.
type File struct {
	// Name identifies the agent in logs and status output.
	Name string `yaml:"name"`
	// Address is where the sites are served, and the address their DNS
	// names resolve to.
	Address string `yaml:"address"`
	// AdminListen is Caddy's local admin endpoint. Default
	// localhost:2019.
	AdminListen string `yaml:"admin_listen,omitempty"`
	// Database is the database's path, relative to this file's
	// directory unless absolute. Default /var/lib/ozone/ozone.db.
	Database string `yaml:"database,omitempty"`
	// Certificates the sites can use: files written by Certimate,
	// bind-mounted by provisioning.
	Certificates []*Certificate `yaml:"certificates,omitempty"`
	// UI publishes the web UI as one of the agent's sites.
	UI *UI `yaml:"ui,omitempty"`

	// The sections config.yaml held before the database: ozone import
	// moves them there.
	Legacy `yaml:",inline"`

	path string
}

// Legacy is what config.yaml held before the database: `ozone import`
// moves it there and removes it from the file. It is also how an agent is
// provisioned: write config.yaml with these sections, then import it.
type Legacy struct {
	ProxyProtocol []string      `yaml:"proxy_protocol,omitempty"`
	Zones         []LegacyZone  `yaml:"zones,omitempty"`
	DNS           *LegacyDNS    `yaml:"dns,omitempty"`
	Sites         []*LegacySite `yaml:"sites,omitempty"`
}

// LegacyZone is a zone as config.yaml wrote it.
type LegacyZone struct {
	Suffix string `yaml:"suffix"`
	DNS    string `yaml:"dns,omitempty"`
}

// LegacyDNS is the dns section as config.yaml wrote it: forwarders by
// suffix, then default upstreams.
type LegacyDNS struct {
	Listen     []string          `yaml:"listen,omitempty"`
	Allow      []string          `yaml:"allow"`
	Forwarders []LegacyForwarder `yaml:"forwarders,omitempty"`
	Upstreams  []Upstream        `yaml:"upstreams,omitempty"`
	Records    []Record          `yaml:"records,omitempty"`
}

// LegacyForwarder sent the names under Suffix to Upstreams.
type LegacyForwarder struct {
	Suffix     string     `yaml:"suffix"`
	Upstreams  []Upstream `yaml:"upstreams"`
	NoFallback bool       `yaml:"no_fallback,omitempty"`
}

// LegacySite is a site as config.yaml wrote it.
type LegacySite = Site

// LegacyKeys are the top-level keys `ozone import` moves.
var LegacyKeys = []string{"proxy_protocol", "zones", "dns", "sites"}

// Sections lists the legacy sections the file has.
func (l *Legacy) Sections() []string {
	var out []string
	if len(l.ProxyProtocol) > 0 {
		out = append(out, "proxy_protocol")
	}
	if len(l.Zones) > 0 {
		out = append(out, "zones")
	}
	if l.DNS != nil {
		out = append(out, "dns")
	}
	if len(l.Sites) > 0 {
		out = append(out, "sites")
	}
	return out
}

// Path is the file's path ("" when parsed from bytes).
func (f *File) Path() string { return f.path }

// DatabasePath is where the database is.
func (f *File) DatabasePath() string {
	p := f.Database
	if p == "" {
		return store.DefaultPath
	}
	if !filepath.IsAbs(p) && f.path != "" {
		p = filepath.Join(filepath.Dir(f.path), p)
	}
	return p
}

// LoadFile reads config.yaml strictly.
func LoadFile(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	f, err := ParseFile(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	f.path = path
	return f, nil
}

// ParseFile reads config.yaml strictly: an unknown key is an error.
func ParseFile(data []byte) (*File, error) {
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, errors.New("empty file")
		}
		return nil, err
	}
	return &f, nil
}

// Data is the legacy sections as the database holds them: what
// `ozone import` writes.
//
// Forwarders and default upstreams become DNS servers. Forwarders sending
// to the same upstreams (with the same no_fallback) become one server,
// named after its first upstream's address, whose names are their
// suffixes. The default upstreams become one default server per
// server_name (or address when there is none), named after it, in the
// order they were listed. The operator renames them later.
//
// Static records go into groups, one per parent domain (see groupOf),
// named after it.
func (l *Legacy) Data() *store.Data {
	d := &store.Data{ProxyProtocol: nonEmpty(l.ProxyProtocol)}
	for _, z := range l.Zones {
		mode := strings.ToLower(strings.TrimSpace(z.DNS))
		if mode == "" {
			mode = DNSAuthoritative
		}
		d.Zones = append(d.Zones, store.Zone{Suffix: Name(z.Suffix), Mode: mode})
	}
	if l.DNS != nil {
		d.DNS = store.DNSSettings{Enabled: true, Listen: nonEmpty(l.DNS.Listen), Allow: nonEmpty(l.DNS.Allow), RateLimit: store.DefaultDNSRateLimit}
		used := map[string]bool{}
		unique := func(name string) string {
			n := name
			for i := 2; used[strings.ToLower(n)]; i++ {
				n = fmt.Sprintf("%s (%d)", name, i)
			}
			used[strings.ToLower(n)] = true
			return n
		}
		// Default servers first, in order: their position is their order.
		var groups []string
		byKey := map[string][]store.Upstream{}
		for _, u := range l.DNS.Upstreams {
			key := u.ServerName
			if key == "" {
				key = u.Addr
			}
			if _, ok := byKey[key]; !ok {
				groups = append(groups, key)
			}
			byKey[key] = append(byKey[key], storeUpstream(u))
		}
		for _, key := range groups {
			d.Servers = append(d.Servers, store.Server{Name: unique(key), Upstreams: byKey[key]})
		}
		// Then the forwarders, those with the same upstreams together.
		var merged []*store.Server
		index := map[string]*store.Server{}
		for _, f := range l.DNS.Forwarders {
			ups := make([]store.Upstream, len(f.Upstreams))
			for i, u := range f.Upstreams {
				ups[i] = storeUpstream(u)
			}
			key := fmt.Sprintf("%v/%v", ups, f.NoFallback)
			if x, ok := index[key]; ok {
				x.Names = append(x.Names, Name(f.Suffix))
				continue
			}
			name := "forwarder"
			if len(f.Upstreams) > 0 {
				name = f.Upstreams[0].Addr
			}
			x := &store.Server{Name: name, Upstreams: ups, Names: []string{Name(f.Suffix)}, NoFallback: f.NoFallback}
			index[key] = x
			merged = append(merged, x)
		}
		for _, x := range merged {
			x.Name = unique(x.Name)
			d.Servers = append(d.Servers, *x)
		}
		for i := range d.Servers {
			d.Servers[i].Position = i
		}
		byGroup := map[string]int64{}
		for _, r := range l.DNS.Records {
			rec := store.Record{Name: Name(r.Name), Type: strings.ToUpper(strings.TrimSpace(r.Type)), Value: strings.TrimSpace(r.Value)}
			g := groupOf(rec.Name)
			if _, ok := byGroup[g]; !ok {
				byGroup[g] = int64(len(d.Groups) + 1)
				d.Groups = append(d.Groups, store.Group{ID: byGroup[g], Name: g})
			}
			rec.GroupID = byGroup[g]
			d.Records = append(d.Records, rec)
		}
		sort.Slice(d.Groups, func(i, j int) bool { return d.Groups[i].Name < d.Groups[j].Name })
	}
	sort.Slice(d.Zones, func(i, j int) bool { return d.Zones[i].Suffix < d.Zones[j].Suffix })
	for _, s := range l.Sites {
		if s == nil {
			continue
		}
		var aliases []string
		for _, a := range s.Aliases {
			aliases = append(aliases, Name(a))
		}
		// short_name, before aliases: the first label's alias.
		if short := FirstLabel(Name(s.Name)); s.ShortName && short != Name(s.Name) && !slices.Contains(aliases, short) {
			aliases = append([]string{short}, aliases...)
		}
		d.Sites = append(d.Sites, store.Site{
			Name: Name(s.Name), Upstream: strings.TrimSpace(s.Upstream), Certificate: strings.TrimSpace(s.Certificate),
			WebsocketUpstream: strings.TrimSpace(s.WebsocketUpstream), TLSInsecureUpstream: s.TLSInsecureUpstream, Aliases: aliases,
			BlockExploits: s.BlockExploits, MaxBodyMB: s.MaxBodyMB, Redirects: s.Redirects, WebsocketFallback: s.WebsocketFallback,
		})
	}
	sort.Slice(d.Sites, func(i, j int) bool { return d.Sites[i].Name < d.Sites[j].Name })
	return d
}

// groupOf is the group a legacy record is filed in: its parent domain,
// the name without its first label (the wildcard's "*" for a wildcard),
// or the name itself (without "*.") when that would leave a single label.
func groupOf(name string) string {
	if _, parent, ok := strings.Cut(name, "."); ok && strings.Contains(parent, ".") {
		return parent
	}
	return strings.TrimPrefix(name, "*.")
}

func storeUpstream(u Upstream) store.Upstream {
	p := strings.ToLower(strings.TrimSpace(u.Proto))
	if p == "" {
		p = "udp"
	}
	return store.Upstream{Proto: p, Addr: strings.TrimSpace(u.Addr), ServerName: strings.TrimSpace(u.ServerName)}
}

func nonEmpty(v []string) []string {
	if len(v) == 0 {
		return nil
	}
	return append([]string(nil), v...)
}

// SameData reports whether a and b hold the same configuration, ids and
// order of records aside.
func SameData(a, b *store.Data) bool {
	return reflect.DeepEqual(canon(a), canon(b)) && reflect.DeepEqual(recordKeys(a), recordKeys(b))
}

// recordKeys are d's records as "group name type value", sorted.
func recordKeys(d *store.Data) []string {
	names := map[int64]string{}
	for _, g := range d.Groups {
		names[g.ID] = g.Name
	}
	var out []string
	for _, r := range d.Records {
		out = append(out, strings.Join([]string{names[r.GroupID], r.Name, r.Type, r.Value}, " "))
	}
	sort.Strings(out)
	return out
}

func canon(d *store.Data) *store.Data {
	c := *d
	c.Servers = nil
	for _, x := range d.Servers {
		x.ID = 0
		x.Names, x.Except, x.Reject = nonEmpty(x.Names), nonEmpty(x.Except), nonEmpty(x.Reject)
		c.Servers = append(c.Servers, x)
	}
	// Groups and records by name: ids differ from one database to another.
	c.Groups, c.Records = nil, nil
	for _, g := range d.Groups {
		c.Groups = append(c.Groups, store.Group{Name: g.Name})
	}
	sort.Slice(c.Groups, func(i, j int) bool { return c.Groups[i].Name < c.Groups[j].Name })
	c.ProxyProtocol = nonEmpty(d.ProxyProtocol)
	c.DNS.Listen, c.DNS.Allow = nonEmpty(d.DNS.Listen), nonEmpty(d.DNS.Allow)
	if len(c.Zones) == 0 {
		c.Zones = nil
	}
	if len(c.Sites) == 0 {
		c.Sites = nil
	}
	return &c
}

// ErrImport is the file still having sections the database now holds.
var ErrImport = errors.New("run `ozone import`")

// CheckSources refuses a config.yaml that still has the sections the
// database now holds: with an empty database, `ozone import` moves them;
// with both, the duplicates are named.
func CheckSources(f *File, d *store.Data) error {
	sections := f.Legacy.Sections()
	if len(sections) == 0 {
		return nil
	}
	path := f.path
	if path == "" {
		path = "config.yaml"
	}
	if d == nil || d.Empty() {
		return fmt.Errorf("%s still has %s, which now live in the database: %w to move them into %s", path, strings.Join(sections, ", "), ErrImport, f.DatabasePath())
	}
	var dups []string
	if len(f.ProxyProtocol) > 0 && len(d.ProxyProtocol) > 0 {
		dups = append(dups, "proxy_protocol")
	}
	zones := map[string]bool{}
	for _, z := range d.Zones {
		zones[z.Suffix] = true
	}
	for _, z := range f.Zones {
		if zones[Name(z.Suffix)] {
			dups = append(dups, "zone "+Name(z.Suffix))
		}
	}
	if f.DNS != nil && (d.DNS.Enabled || len(d.Servers) > 0 || len(d.Groups) > 0 || len(d.Records) > 0) {
		dups = append(dups, "dns")
	}
	sites := map[string]bool{}
	for _, s := range d.Sites {
		sites[s.Name] = true
	}
	for _, s := range f.Sites {
		if s != nil && sites[Name(s.Name)] {
			dups = append(dups, "site "+Name(s.Name))
		}
	}
	if len(dups) == 0 {
		dups = sections
	}
	return fmt.Errorf("%s still has %s, and the database %s holds a configuration too (in both: %s): remove those sections from %s, or %w, which removes them when they match the database",
		path, strings.Join(sections, ", "), f.DatabasePath(), strings.Join(dups, ", "), path, ErrImport)
}

// ReadData reads the database at path, read-only. No database yet is an
// empty one.
func ReadData(ctx context.Context, path string) (*store.Data, error) {
	s, err := store.OpenReadOnly(ctx, path)
	if errors.Is(err, store.ErrNoDatabase) {
		return &store.Data{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer s.Close()
	return s.Data(ctx)
}

// Load reads config.yaml and the database it names (read-only), merges
// and validates them: the configuration `ozone check`, `apply` and
// `status` work on.
func Load(path string) (*Config, error) {
	f, err := LoadFile(path)
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	d, err := ReadData(ctx, f.DatabasePath())
	if err != nil {
		return nil, err
	}
	return Build(f, d)
}

// Build merges config.yaml and the database's data and validates the
// result.
func Build(f *File, d *store.Data) (*Config, error) {
	if err := CheckSources(f, d); err != nil {
		return nil, err
	}
	c := Merge(f, d)
	if err := c.Validate(); err != nil {
		if d.Empty() {
			err = fmt.Errorf("%w\n(the database %s holds no configuration yet: run `ozone import`, or set the agent up in the web UI)", err, f.DatabasePath())
		}
		return nil, err
	}
	return c, nil
}

// Seed is the configuration a config.yaml with its legacy sections
// describes, as `ozone import` would put it in the database: the
// examples in deploy/agents are such files.
func Seed(path string) (*Config, error) {
	f, err := LoadFile(path)
	if err != nil {
		return nil, err
	}
	c := Merge(f, f.Legacy.Data())
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}
