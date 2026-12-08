package agentcfg

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nebuloss/ozone/internal/store"
)

var examples = []string{"adm", "dmz-adm", "dmz", "dev", "srv"}

func seed(t *testing.T, name string) *Config {
	t.Helper()
	c, err := Seed(filepath.Join("../../deploy/agents", name+".yaml"))
	if err != nil {
		t.Fatalf("example %s does not validate:\n%v", name, err)
	}
	return c
}

func TestExamplesSeed(t *testing.T) {
	for _, n := range examples {
		c := seed(t, n)
		if c.AdminListen != "localhost:2019" || len(c.Certificates) != 1 || !c.Sites[0].HTTPS() || c.Database != store.DefaultPath {
			t.Errorf("%s: %+v", n, c)
		}
	}
	adm := seed(t, "adm")
	var names []string
	for _, s := range adm.DNS.Servers {
		names = append(names, s.Name+"="+strings.Join(s.Names, "+"))
	}
	if adm.DNS.Listen[0] != "10.0.0.9" || strings.Join(names, " ") != "cloudflare-dns.com= dns.quad9.net= 10.0.60.5=dmz.patapouf.club 10.0.50.1=dev.patapouf.club 10.0.10.1=patapouf.club 192.168.200.19=zeetim.com+insia.net" {
		t.Errorf("adm dns: %+v\n%s", adm.DNS, names)
	}
	if !adm.DNS.Servers[5].NoFallback || adm.DNS.Servers[4].NoFallback || !adm.DNS.Servers[0].Default() || adm.DNS.Servers[2].Default() {
		t.Errorf("adm servers: %+v", adm.DNS.Servers)
	}
	if srv := seed(t, "srv"); srv.DNS.Listen[0] != "10.0.10.1" {
		t.Errorf("srv listen defaults to its address: %v", srv.DNS.Listen)
	}
	if len(adm.Zones) != 1 || len(adm.Records) != 1 || adm.Records[0].Group != "insia.net" || adm.Records[0].Name != "hermes.insia.net" {
		t.Errorf("adm's record: %+v %+v", adm.Zones, adm.Records)
	}
	if dmz := seed(t, "dmz"); dmz.DNS != nil || dmz.ServesDNS() || dmz.ProxyProtocol[0] != "10.0.60.1" {
		t.Error("dmz agent serves DNS")
	}
}

func TestLegacyData(t *testing.T) {
	f, err := ParseFile([]byte(`name: x
address: 10.0.0.1
zones: [{suffix: X.Test.}, {suffix: a.test, dns: none}]
dns:
  allow: [10.0.0.0/8]
  forwarders:
    - {suffix: b.test, upstreams: [{addr: 10.1.0.1}, {addr: 10.1.0.2}]}
    - {suffix: c.test, upstreams: [{addr: 10.1.0.1}], no_fallback: true}
    - {suffix: d.test, upstreams: [{addr: 10.1.0.1}, {addr: 10.1.0.2}]}
  upstreams:
    - {proto: tls, addr: "1.1.1.1:853", server_name: cloudflare-dns.com}
    - {proto: TLS, addr: "1.0.0.1:853", server_name: cloudflare-dns.com}
    - {addr: 10.1.0.1}
  records:
    - {name: R.b.test, type: a, value: 192.0.2.1}
sites:
  - {name: www.x.test, upstream: "http://10.0.0.2"}
  - {name: old.x.test, upstream: "http://10.0.0.3", short_name: true, aliases: [Was.X.Test]}
  - {name: new.x.test, upstream: "http://10.0.0.4", short_name: true, aliases: [new]}
`))
	if err != nil {
		t.Fatal(err)
	}
	d := f.Legacy.Data()
	// short_name becomes the first label's alias, once.
	if len(d.Sites) != 3 || !reflect.DeepEqual(d.Sites[0].Aliases, []string{"new"}) || !reflect.DeepEqual(d.Sites[1].Aliases, []string{"old", "was.x.test"}) || d.Sites[2].Aliases != nil {
		t.Errorf("aliases: %+v", d.Sites)
	}
	if len(d.Zones) != 2 || d.Zones[0] != (store.Zone{Suffix: "a.test", Mode: "none"}) || d.Zones[1] != (store.Zone{Suffix: "x.test", Mode: "authoritative"}) {
		t.Errorf("zones: %+v", d.Zones)
	}
	var got []string
	for i, s := range d.Servers {
		var ups []string
		for _, u := range s.Upstreams {
			ups = append(ups, u.Proto+"://"+u.Addr)
		}
		if s.Position != i {
			t.Errorf("server %s at %d", s.Name, s.Position)
		}
		got = append(got, s.Name+"["+strings.Join(s.Names, ",")+"]"+strings.Join(ups, ","))
	}
	want := "cloudflare-dns.com[]tls://1.1.1.1:853,tls://1.0.0.1:853 " +
		"10.1.0.1[]udp://10.1.0.1 " +
		"10.1.0.1 (2)[b.test,d.test]udp://10.1.0.1,udp://10.1.0.2 " +
		"10.1.0.1 (3)[c.test]udp://10.1.0.1"
	if strings.Join(got, " ") != want {
		t.Errorf("servers:\n%s\nwant\n%s", strings.Join(got, " "), want)
	}
	if !d.Servers[3].NoFallback || d.Servers[2].NoFallback {
		t.Errorf("no_fallback: %+v", d.Servers)
	}
	// r.b.test goes in a group for its parent domain.
	if len(d.Groups) != 1 || d.Groups[0].Name != "b.test" || d.Records[0] != (store.Record{GroupID: d.Groups[0].ID, Name: "r.b.test", Type: "A", Value: "192.0.2.1"}) || !d.DNS.Enabled || d.Sites[2].Name != "www.x.test" {
		t.Errorf("data: %+v", d)
	}
	if strings.Join(f.Legacy.Sections(), ",") != "zones,dns,sites" {
		t.Errorf("sections: %v", f.Legacy.Sections())
	}
}

func TestZoneOf(t *testing.T) {
	c := &Config{Zones: []Zone{{Suffix: "patapouf.club"}, {Suffix: "dev.patapouf.club"}}}
	for name, want := range map[string]string{
		"x.dev.patapouf.club": "dev.patapouf.club",
		"vault.patapouf.club": "patapouf.club",
		"patapouf.club":       "patapouf.club",
		"devpatapouf.club":    "",
		"example.org":         "",
	} {
		z, ok := c.ZoneOf(name)
		if got := z.Suffix; ok != (want != "") || got != want {
			t.Errorf("ZoneOf(%s) = %q %v, want %q", name, got, ok, want)
		}
	}
}

func mutate(t *testing.T, example string, f func(c *Config)) error {
	t.Helper()
	c := seed(t, example)
	f(c)
	c.normalize()
	return c.Validate()
}

func TestValidationErrors(t *testing.T) {
	tests := []struct {
		name, example string
		f             func(c *Config)
		want          string
	}{
		{"no name", "srv", func(c *Config) { c.Name = "" }, "name is required"},
		{"bad address", "srv", func(c *Config) { c.Address = "srv-agent" }, "is not an IP address"},
		{"relative certificate dir", "srv", func(c *Config) { c.Certificates[0].Key = "privkey.pem" }, "must be absolute paths"},
		{"bad certificate name", "srv", func(c *Config) { c.Certificates[0].Name = "a b" }, "name must be"},
		{"duplicate certificate", "srv", func(c *Config) {
			c.Certificates = append(c.Certificates, &Certificate{Name: "home", Cert: "/x/c.pem", Key: "/x/k.pem"})
		}, "certificate home: listed twice"},
		{"unknown certificate", "srv", func(c *Config) { c.Sites[0].Certificate = "nope" }, `unknown certificate "nope"`},
		{"no zones", "srv", func(c *Config) { c.Zones = nil }, "no zones"},
		{"duplicate zone", "srv", func(c *Config) { c.Zones = append(c.Zones, Zone{Suffix: "Patapouf.Club."}) }, "listed twice"},
		{"bad dns mode", "srv", func(c *Config) { c.Zones[0].DNS = "open" }, `mode "open"`},
		{"site outside the zones", "dev", func(c *Config) { c.Sites[0].Name = "vault.patapouf.club" }, "not under any of this agent's zones"},
		{"duplicate site", "srv", func(c *Config) {
			c.Sites = append(c.Sites, &Site{Site: store.Site{Name: "VAULT.patapouf.club", Upstream: "http://10.0.10.8"}})
		}, "site vault.patapouf.club: listed twice"},
		{"wildcard site", "srv", func(c *Config) { c.Sites[0].Name = "*.patapouf.club" }, "is not a host name"},
		{"alias outside the zones", "srv", func(c *Config) { c.Sites[0].Aliases = []string{"vault.example.com"} }, "alias vault.example.com is not under any of this agent's zones"},
		{"alias is the site", "srv", func(c *Config) { c.Sites[0].Aliases = []string{c.Sites[0].Name} }, "the site's own name"},
		{"bad alias", "srv", func(c *Config) { c.Sites[0].Aliases = []string{"a b"} }, `alias "a b" is not a host name`},
		{"alias listed twice", "srv", func(c *Config) { c.Sites[0].Aliases = []string{"v", "V"} }, "alias v listed twice"},
		{"alias of two sites", "srv", func(c *Config) {
			c.Sites[0].Aliases = []string{"v"}
			c.Sites = append(c.Sites, &Site{Site: store.Site{Name: "v2.patapouf.club", Upstream: "http://10.0.10.8", Aliases: []string{"v"}}})
		}, "alias v is site "},
		{"alias is a site", "srv", func(c *Config) {
			c.Sites = append(c.Sites, &Site{Site: store.Site{Name: "v2.patapouf.club", Upstream: "http://10.0.10.8", Aliases: []string{c.Sites[0].Name}}})
		}, "is the name of site"},
		{"record on an alias", "srv", func(c *Config) {
			c.Sites[0].Aliases = []string{"old.patapouf.club"}
			c.Records = append(c.Records, Record{Name: "old.patapouf.club", Type: "A", Value: "192.0.2.1"})
		}, "is an alias of site"},
		{"bad scheme", "dev", func(c *Config) { c.Sites[0].Upstream = "ftp://10.0.50.7" }, "scheme must be http or https"},
		{"upstream path", "dev", func(c *Config) { c.Sites[0].Upstream = "http://10.0.50.7/app" }, "only scheme, host and port"},
		{"missing upstream", "dev", func(c *Config) { c.Sites[0].Upstream = "" }, "upstream: required"},
		{"insecure on http", "dev", func(c *Config) { c.Sites[0].TLSInsecureUpstream = true }, "needs an https upstream"},
		{"bad websocket", "dmz", func(c *Config) { c.Sites[1].WebsocketUpstream = "ws://x" }, "websocket_upstream"},
		{"bad proxy_protocol", "dmz", func(c *Config) { c.ProxyProtocol = []string{"haproxy"} }, "proxy_protocol"},
		{"bad listen", "adm", func(c *Config) { c.DNS.Listen = []string{"adm"} }, "dns listen"},
		{"empty allow", "srv", func(c *Config) { c.DNS.Allow = nil }, "nobody could query it"},
		{"bad allow", "srv", func(c *Config) { c.DNS.Allow = []string{"lan"} }, `"lan" is not an address or CIDR`},
		{"bad trusted proxy", "dmz", func(c *Config) { c.UI = &UI{TrustedProxies: []string{"10.0.60.5", "adm"}} }, `trusted_proxies "adm"`},
		{"server inside own zone", "dev", func(c *Config) {
			c.DNS.Servers = append(c.DNS.Servers, Server{Name: "x", Names: []string{"x.dev.patapouf.club"}, Upstreams: []Upstream{{Addr: "10.0.0.1"}}})
		}, "inside this agent's authoritative zone"},
		{"duplicate server", "dev", func(c *Config) {
			x := c.DNS.Servers[0]
			x.Names = nil
			c.DNS.Servers = append(c.DNS.Servers, x)
		}, "listed twice"},
		{"server without name", "dev", func(c *Config) { c.DNS.Servers[0].Name = "" }, "has no name"},
		{"name in two servers", "dev", func(c *Config) {
			c.DNS.Servers = append(c.DNS.Servers, Server{Name: "other", Names: []string{"zeetim.com"}, Upstreams: []Upstream{{Addr: "10.0.0.1"}}, Position: 99})
		}, "zeetim.com is DNS server 192.168.200.19's too"},
		{"server without upstreams", "dev", func(c *Config) { c.DNS.Servers[0].Upstreams = nil }, "no upstreams"},
		{"bad proto", "srv", func(c *Config) { c.DNS.Servers[0].Upstreams[0].Proto = "doh" }, `proto "doh"`},
		{"tls to an IP without server_name", "srv", func(c *Config) { c.DNS.Servers[0].Upstreams[0].ServerName = "" }, "server_name is required"},
		{"bad server name", "dev", func(c *Config) { c.DNS.Servers[2].Names = []string{"a..b"} }, "is not a domain name"},
		{"except outside names", "dev", func(c *Config) { c.DNS.Servers[3].Except = []string{"example.org"} }, "except example.org is not under any of its names"},
		{"bad reject", "dev", func(c *Config) { c.DNS.Servers[3].Reject = []string{"lan"} }, `reject "lan"`},
		{"record type", "dev", func(c *Config) { c.Records[0].Type = "TXT" }, `type "TXT"`},
		{"record value", "dev", func(c *Config) { c.Records[0].Value = "2001:db8::1" }, "is not an A value"},
		{"record with a site's name", "dev", func(c *Config) {
			c.Records = append(c.Records, Record{Name: "Forgejo.dev.patapouf.club", Type: "A", Value: "192.0.2.1"})
		}, "record forgejo.dev.patapouf.club: forgejo.dev.patapouf.club is the name of site forgejo.dev.patapouf.club"},
		{"record with the UI site's name", "dev", func(c *Config) {
			c.Records = append(c.Records, Record{Name: "ozone.dev.patapouf.club", Type: "CNAME", Value: "x.example.org"})
		}, "is the name of site ozone.dev.patapouf.club"},
		{"record name", "dev", func(c *Config) { c.Records[0].Name = "a..b" }, `record "a..b": not a name`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := mutate(t, tt.example, tt.f)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %v, want it to contain %q", err, tt.want)
			}
		})
	}
	// Valid: except under a name, reject as CIDR or address, zones'
	// DNS modes with DNS off.
	if err := mutate(t, "dev", func(c *Config) {
		c.DNS.Servers[3].Except = []string{"hermes.insia.net"}
		c.DNS.Servers[3].Reject = []string{"192.168.1.0/24", "10.9.9.9"}
	}); err != nil {
		t.Errorf("valid servers refused: %v", err)
	}
	// Records under any name but a site's: in a sites zone, under a
	// server's names, anywhere, wildcards included.
	if err := mutate(t, "dev", func(c *Config) {
		c.Records = append(c.Records,
			Record{Name: "nas.dev.patapouf.club", Type: "A", Value: "10.0.50.30"},
			Record{Name: "*.lab.dev.patapouf.club", Type: "A", Value: "10.0.50.31"},
			Record{Name: "www.zeetim.com", Type: "CNAME", Value: "hermes.insia.net"},
			Record{Name: "localhost.lan", Type: "AAAA", Value: "::1"})
	}); err != nil {
		t.Errorf("records refused: %v", err)
	}
	if err := mutate(t, "dev", func(c *Config) { c.DNS = nil }); err != nil {
		t.Errorf("DNS off with an authoritative zone refused: %v", err)
	}
}

// Legacy records are filed in one group per parent domain.
func TestLegacyRecordGroups(t *testing.T) {
	f, err := ParseFile([]byte(`name: x
address: 10.0.0.1
zones: [{suffix: dev.test}]
dns:
  allow: [10.0.0.0/8]
  records:
    - {name: hermes.insia.net, type: A, value: 192.0.2.1}
    - {name: www.insia.net, type: A, value: 192.0.2.2}
    - {name: deep.hermes.insia.net, type: A, value: 192.0.2.3}
    - {name: nas.dev.test, type: A, value: 10.0.0.5}
    - {name: "*.lab.example.org", type: A, value: 10.0.0.8}
    - {name: localhost.lan, type: A, value: 127.0.0.1}
`))
	if err != nil {
		t.Fatal(err)
	}
	d := f.Legacy.Data()
	names := map[int64]string{}
	var groups []string
	for _, g := range d.Groups {
		names[g.ID] = g.Name
		groups = append(groups, g.Name)
	}
	if strings.Join(groups, " ") != "dev.test hermes.insia.net insia.net lab.example.org localhost.lan" || len(d.Zones) != 1 {
		t.Errorf("groups: %v, zones %+v", groups, d.Zones)
	}
	var got []string
	for _, r := range d.Records {
		got = append(got, r.Name+"@"+names[r.GroupID])
	}
	want := "hermes.insia.net@insia.net www.insia.net@insia.net deep.hermes.insia.net@hermes.insia.net nas.dev.test@dev.test *.lab.example.org@lab.example.org localhost.lan@localhost.lan"
	if strings.Join(got, " ") != want {
		t.Errorf("records:\n%s\nwant\n%s", strings.Join(got, " "), want)
	}
	if err := Merge(f, d).Validate(); err != nil {
		t.Errorf("imported records don't validate: %v", err)
	}
	// Imported twice, the same data.
	if !SameData(d, f.Legacy.Data()) {
		t.Error("import isn't stable")
	}
}

// TestPlaceholdersRefused: a brace in any value rendered into the Caddy
// config is refused, each with its own message, since Caddy would replace
// {file.*} or {env.*} there.
func TestPlaceholdersRefused(t *testing.T) {
	const p = "{file./etc/shadow}"
	tests := []struct {
		name, example string
		f             func(c *Config)
		want          string
	}{
		{"redirect target", "srv", func(c *Config) {
			c.Sites[0].Redirects = []store.Redirect{{Path: "/a", To: "/b" + p}}
		}, "redirect target"},
		{"redirect target URL", "srv", func(c *Config) {
			c.Sites[0].Redirects = []store.Redirect{{Path: "/a", To: "https://example.org/" + p}}
		}, "redirect target"},
		{"redirect path", "srv", func(c *Config) {
			c.Sites[0].Redirects = []store.Redirect{{Path: "/a" + p, To: "/b"}}
		}, "redirect path"},
		{"upstream", "srv", func(c *Config) { c.Sites[0].Upstream = "http://" + p }, "upstream"},
		{"upstream port", "srv", func(c *Config) { c.Sites[0].Upstream = "http://10.0.10.7:{env.PORT}" }, "upstream"},
		{"websocket upstream", "dmz", func(c *Config) { c.Sites[1].WebsocketUpstream = "http://10.0.60.4:{env.PORT}" }, "websocket_upstream"},
		{"site name", "srv", func(c *Config) { c.Sites[0].Name = "x{env.HOME}.patapouf.club" }, "name"},
		{"alias", "srv", func(c *Config) { c.Sites[0].Aliases = []string{"{env.HOME}"} }, "alias"},
		{"certificate path", "srv", func(c *Config) { c.Certificates[0].Key = "/certs/{env.HOME}/privkey.pem" }, "key"},
		{"admin_listen", "srv", func(c *Config) { c.AdminListen = "{env.ADMIN}" }, "admin_listen"},
		{"zone", "srv", func(c *Config) { c.Zones = append(c.Zones, Zone{Suffix: "{env.X}.example", DNS: DNSExplicit}) }, "zone"},
		{"DNS server name", "dev", func(c *Config) { c.DNS.Servers[0].Name = "Zeetim {primary}" }, "DNS server"},
		{"DNS server names", "dev", func(c *Config) { c.DNS.Servers[0].Names = append(c.DNS.Servers[0].Names, "{x}.example") }, "DNS server"},
		{"DNS upstream", "dev", func(c *Config) { c.DNS.Servers[0].Upstreams[0].Addr = "{env.DNS}" }, "upstream"},
		{"record name", "dev", func(c *Config) { c.Records[0].Name = "{x}.insia.net" }, "record"},
		{"CNAME value", "dev", func(c *Config) { c.Records[0].Type, c.Records[0].Value = "CNAME", "{x}.insia.net" }, "record"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := mutate(t, tt.example, tt.f)
			if err == nil || !strings.Contains(err.Error(), "contains { or }, which Caddy would read as a placeholder") ||
				!strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %v, want the placeholder refusal for %s", err, tt.want)
			}
		})
	}
}

func TestAllErrorsReported(t *testing.T) {
	err := mutate(t, "srv", func(c *Config) { c.Name = ""; c.Sites[0].Upstream = "" })
	if err == nil || !strings.Contains(err.Error(), "name is required") || !strings.Contains(err.Error(), "upstream: required") {
		t.Errorf("want both errors, got %v", err)
	}
}

func TestParseFileStrict(t *testing.T) {
	_, err := ParseFile([]byte("name: x\naddress: 10.0.0.1\nadress: typo\n"))
	if err == nil || !strings.Contains(err.Error(), "adress") {
		t.Errorf("typo not caught: %v", err)
	}
	if _, err := ParseFile(nil); err == nil {
		t.Error("empty file accepted")
	}
	if _, err := ParseFile([]byte("name: x\ncertificates: [{name: a, cert: /a, key: /b, locked: true}]\n")); err == nil {
		t.Error("locked accepted")
	}
}

func TestPrefix(t *testing.T) {
	for in, want := range map[string]string{"10.0.0.4": "10.0.0.4/32", "10.0.20.7/16": "10.0.0.0/16", "2001:db8::1": "2001:db8::1/128"} {
		if got := Prefix(in); got != want {
			t.Errorf("Prefix(%s) = %s, want %s", in, got, want)
		}
	}
}

// agent writes config.yaml and opens the database next to it.
func agent(t *testing.T, file string) (string, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(file), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), filepath.Join(dir, "ozone.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return path, s
}

const srvFile = `name: srv
address: 10.0.10.1
database: ozone.db
certificates:
  - {name: home, cert: /certs/home/fullchain.pem, key: /certs/home/privkey.pem}
`

// srvData is what the srv example's legacy sections import as.
func srvData(t *testing.T) *store.Data {
	t.Helper()
	f, err := LoadFile("../../deploy/agents/srv.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return f.Legacy.Data()
}

func TestLoad(t *testing.T) {
	ctx := context.Background()
	path, s := agent(t, srvFile)
	// No configuration in the database yet: invalid, with a hint.
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "no zones") || !strings.Contains(err.Error(), "ozone import") {
		t.Fatalf("empty database: %v", err)
	}
	if err := s.Update(ctx, func(tx *store.Tx) error { return tx.Import(ctx, srvData(t)) }); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Database != filepath.Join(filepath.Dir(path), "ozone.db") || c.Site("vault.patapouf.club") == nil || len(c.DNS.Servers) != 2 || c.DNS.Servers[0].ID == 0 {
		t.Fatalf("loaded: %+v", c)
	}

	// A missing database is an empty one, never created by a reader.
	path2, _ := agent(t, strings.Replace(srvFile, "database: ozone.db", "database: none/ozone.db", 1))
	if _, err := Load(path2); err == nil || !strings.Contains(err.Error(), "no zones") {
		t.Fatalf("missing database: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path2), "none")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a reader created the database")
	}
}

func TestLegacySectionsRefused(t *testing.T) {
	ctx := context.Background()
	legacy := srvFile + "zones: [{suffix: patapouf.club, dns: explicit}]\nsites:\n  - {name: vault.patapouf.club, upstream: \"http://10.0.10.7\"}\n"
	path, s := agent(t, legacy)
	_, err := Load(path)
	if !errors.Is(err, ErrImport) || !strings.Contains(err.Error(), "still has zones, sites") {
		t.Fatalf("legacy file, empty database: %v", err)
	}
	if err := s.Update(ctx, func(tx *store.Tx) error { return tx.Import(ctx, srvData(t)) }); err != nil {
		t.Fatal(err)
	}
	_, err = Load(path)
	if !errors.Is(err, ErrImport) || !strings.Contains(err.Error(), "in both: zone patapouf.club, site vault.patapouf.club") {
		t.Fatalf("legacy file and database: %v", err)
	}
}

func TestUISection(t *testing.T) {
	ctx := context.Background()
	load := func(extra string) (*Config, error) {
		path, s := agent(t, srvFile+extra)
		if err := s.Update(ctx, func(tx *store.Tx) error { return tx.Import(ctx, srvData(t)) }); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	c, err := load("")
	if err != nil {
		t.Fatal(err)
	}
	if c.UIListen() != UIOpenListen || c.UIURL() != "http://10.0.10.1:2080/" {
		t.Errorf("without ui: %s %s", c.UIListen(), c.UIURL())
	}

	c, err = load("ui: {name: Proxy.patapouf.club, certificate: home}\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.UIListen() != UILocalListen || c.UIURL() != "https://proxy.patapouf.club/" {
		t.Errorf("with ui: %s %s", c.UIListen(), c.UIURL())
	}
	s := c.Site("proxy.patapouf.club")
	if s == nil || !s.UISite() || s.Upstream != "http://127.0.0.1:2080" || s.Certificate != "home" {
		t.Fatalf("ui site: %+v", s)
	}
	if c.UIOpen() {
		t.Error("published with the default listen: open")
	}

	// The stages of ui.listen: console only, then published while the
	// direct port stays open, on another port.
	for _, x := range []struct {
		extra, listen, url, upstream string
		open                         bool
	}{
		{"ui: {listen: 127.0.0.1:2080}\n", "127.0.0.1:2080", "http://127.0.0.1:2080/", "", false},
		{"ui: {listen: 0.0.0.0:8081}\n", "0.0.0.0:8081", "http://10.0.10.1:8081/", "", true},
		{"ui: {name: ozone.patapouf.club, certificate: home, listen: 0.0.0.0:2080}\n", "0.0.0.0:2080", "https://ozone.patapouf.club/", "http://127.0.0.1:2080", true},
		{"ui: {name: ozone.patapouf.club, certificate: home, listen: 127.0.0.1:9000}\n", "127.0.0.1:9000", "https://ozone.patapouf.club/", "http://127.0.0.1:9000", false},
		{"ui: {name: ozone.patapouf.club, certificate: home, listen: \"[::1]:2080\"}\n", "[::1]:2080", "https://ozone.patapouf.club/", "http://[::1]:2080", false},
	} {
		c, err := load(x.extra)
		if err != nil {
			t.Fatalf("%s: %v", x.extra, err)
		}
		if c.UIListen() != x.listen || c.UIURL() != x.url || c.UIOpen() != x.open {
			t.Errorf("%s: listen %s url %s open %v", x.extra, c.UIListen(), c.UIURL(), c.UIOpen())
		}
		s := c.Site("ozone.patapouf.club")
		if x.upstream == "" {
			if s != nil {
				t.Errorf("%s: published without a name", x.extra)
			}
		} else if s == nil || s.Upstream != x.upstream {
			t.Errorf("%s: ui site %+v", x.extra, s)
		}
	}
	for extra, want := range map[string]string{
		"ui: {listen: 2080}\n":                                                      "is not an address and a port",
		"ui: {listen: \"localhost:2080\"}\n":                                        "is not an address and a port",
		"ui: {listen: 127.0.0.1:0}\n":                                               "is not an address and a port",
		"ui: {certificate: home}\n":                                                 "a certificate without a name",
		"ui: {listen: 0.0.0.0:2080, allow: [10.0.0.0/24]}\n":                        "allow applies to the published UI",
		"ui: {name: ozone.patapouf.club, listen: 127.0.0.1:2080}\n":                 "a certificate is required with a name",
		"ui: {name: ozone.patapouf.club, certificate: home, listen: 0.0.0.0:443}\n": "collides with the agent",
	} {
		if _, err := load(extra); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", extra, err, want)
		}
	}

	for extra, want := range map[string]string{
		"ui: {name: proxy.patapouf.club}\n":                          "a certificate is required",
		"ui: {name: proxy.example.org, certificate: home}\n":         "not under any of this agent's zones",
		"ui: {name: vault.patapouf.club, certificate: home}\n":       "listed twice",
		"ui: {name: proxy.patapouf.club, certificate: nope}\n":       `unknown certificate "nope"`,
		"ui: {name: proxy.patapouf.club, certificate: home, x: 1}\n": "field x not found",
	} {
		if _, err := load(extra); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", strings.TrimSpace(extra), err, want)
		}
	}
}

func TestSameData(t *testing.T) {
	a := srvData(t)
	b := srvData(t)
	b.Servers[0].ID = 7
	if !SameData(a, b) {
		t.Error("ids count")
	}
	b.Sites[0].Aliases = append(b.Sites[0].Aliases, "other.patapouf.club")
	if SameData(a, b) {
		t.Error("a change is not seen")
	}
	// Records: by group name, ids aside; a record moved to another group
	// is a change.
	g := func(id int64, name string) store.Group { return store.Group{ID: id, Name: name} }
	r := func(gid int64, name string) store.Record {
		return store.Record{GroupID: gid, Name: name, Type: "A", Value: "192.0.2.1"}
	}
	x := &store.Data{Groups: []store.Group{g(1, "a"), g(2, "b")}, Records: []store.Record{r(1, "x.test"), r(2, "y.test")}}
	y := &store.Data{Groups: []store.Group{g(9, "b"), g(8, "a")}, Records: []store.Record{r(9, "y.test"), r(8, "x.test")}}
	z := &store.Data{Groups: []store.Group{g(9, "b"), g(8, "a")}, Records: []store.Record{r(9, "y.test"), r(9, "x.test")}}
	if !SameData(x, y) || SameData(x, z) {
		t.Error("records compared wrong")
	}
}
