package agentcfg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var examples = []string{"adm", "dmz-adm", "dmz", "dev", "srv"}

func load(t *testing.T, name string) *Config {
	t.Helper()
	c, err := Load(Paths{Config: filepath.Join("../../deploy/agents", name+".yaml")})
	if err != nil {
		t.Fatalf("example %s does not validate:\n%v", name, err)
	}
	return c
}

func TestExamplesParse(t *testing.T) {
	for _, n := range examples {
		c := load(t, n)
		if c.AdminListen != "localhost:2019" || len(c.Certificates) != 1 || !c.Certificates[0].Locked || !c.Sites[0].Locked || !c.Sites[0].HTTPS() {
			t.Errorf("%s: %+v", n, c)
		}
	}
	adm := load(t, "adm")
	if adm.DNS.Listen[0] != "10.0.0.9" || len(adm.DNS.Forwarders) != 5 {
		t.Errorf("adm dns: %+v", adm.DNS)
	}
	if srv := load(t, "srv"); srv.DNS.Listen[0] != "10.0.10.1" {
		t.Errorf("srv listen defaults to its address: %v", srv.DNS.Listen)
	}
	if dmz := load(t, "dmz"); dmz.DNS != nil || dmz.ServesDNS() {
		t.Error("dmz agent serves DNS")
	}
}

func TestRoundTrip(t *testing.T) {
	for _, n := range examples {
		c := load(t, n)
		out, err := Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		again, err := Parse(strings.NewReader(string(out)))
		if err != nil {
			t.Fatalf("%s: marshalled file does not parse:\n%v\n%s", n, err, out)
		}
		out2, _ := Marshal(again)
		if string(out) != string(out2) {
			t.Errorf("%s: marshal is not stable", n)
		}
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
	c := load(t, example)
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
		}, "already exists"},
		{"unknown certificate", "srv", func(c *Config) { c.Sites[0].Certificate = "nope" }, `unknown certificate "nope"`},
		{"no zones", "srv", func(c *Config) { c.Zones = nil }, "no zones"},
		{"duplicate zone", "srv", func(c *Config) { c.Zones = append(c.Zones, Zone{Suffix: "Patapouf.Club."}) }, "listed twice"},
		{"bad dns mode", "srv", func(c *Config) { c.Zones[0].DNS = "open" }, `dns "open"`},
		{"dns zone without dns section", "dmz", func(c *Config) { c.Zones[0].DNS = DNSExplicit }, "no dns section"},
		{"site outside the zones", "dev", func(c *Config) { c.Sites[0].Name = "vault.patapouf.club" }, "not under any of this agent's zones"},
		{"duplicate site", "srv", func(c *Config) {
			c.Sites = append(c.Sites, &Site{Name: "VAULT.patapouf.club", Upstream: "http://10.0.10.8"})
		}, "already exists (maybe locked in config.yaml)"},
		{"wildcard site", "srv", func(c *Config) { c.Sites[0].Name = "*.patapouf.club" }, "is not a host name"},
		{"bad scheme", "dev", func(c *Config) { c.Sites[0].Upstream = "ftp://10.0.50.7" }, "scheme must be http or https"},
		{"upstream path", "dev", func(c *Config) { c.Sites[0].Upstream = "http://10.0.50.7/app" }, "only scheme, host and port"},
		{"missing upstream", "dev", func(c *Config) { c.Sites[0].Upstream = "" }, "upstream: required"},
		{"insecure on http", "dev", func(c *Config) { c.Sites[0].TLSInsecureUpstream = true }, "needs an https upstream"},
		{"bad websocket", "dmz", func(c *Config) { c.Sites[1].WebsocketUpstream = "ws://x" }, "websocket_upstream"},
		{"bad proxy_protocol", "dmz", func(c *Config) { c.ProxyProtocol = []string{"haproxy"} }, "proxy_protocol"},
		{"bad listen", "adm", func(c *Config) { c.DNS.Listen = []string{"adm"} }, "dns.listen"},
		{"empty allow", "srv", func(c *Config) { c.DNS.Allow = nil }, "nobody could query it"},
		{"bad allow", "srv", func(c *Config) { c.DNS.Allow = []string{"lan"} }, `"lan" is not an address or CIDR`},
		{"forwarder inside own zone", "dev", func(c *Config) {
			c.DNS.Forwarders = append(c.DNS.Forwarders, Forwarder{Suffix: "x.dev.patapouf.club", Upstreams: []Upstream{{Addr: "10.0.0.1"}}})
		}, "inside this agent's authoritative zone"},
		{"duplicate forwarder", "dev", func(c *Config) { c.DNS.Forwarders = append(c.DNS.Forwarders, c.DNS.Forwarders[0]) }, "listed twice"},
		{"forwarder without upstreams", "dev", func(c *Config) { c.DNS.Forwarders[0].Upstreams = nil }, "no upstreams"},
		{"bad proto", "srv", func(c *Config) { c.DNS.Upstreams[0].Proto = "doh" }, `proto "doh"`},
		{"record type", "srv", func(c *Config) { c.DNS.Records = []Record{{Name: "gw.patapouf.club", Type: "TXT", Value: "x"}} }, `type "TXT"`},
		{"record value", "srv", func(c *Config) { c.DNS.Records = []Record{{Name: "gw.patapouf.club", Type: "A", Value: "2001:db8::1"}} }, "is not an A value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := mutate(t, tt.example, tt.f)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %v, want it to contain %q", err, tt.want)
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

func TestParseStrict(t *testing.T) {
	_, err := Parse(strings.NewReader("name: x\naddress: 10.0.0.1\nadress: typo\nzones: [{suffix: x.test}]\n"))
	if err == nil || !strings.Contains(err.Error(), "adress") {
		t.Errorf("typo not caught: %v", err)
	}
	if _, err := Parse(strings.NewReader("")); err == nil {
		t.Error("empty file accepted")
	}
}

func TestPrefix(t *testing.T) {
	for in, want := range map[string]string{"10.0.0.4": "10.0.0.4/32", "10.0.20.7/16": "10.0.0.0/16", "2001:db8::1": "2001:db8::1/128"} {
		if got := Prefix(in); got != want {
			t.Errorf("Prefix(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestLockedAndManaged(t *testing.T) {
	dir := t.TempDir()
	managed := filepath.Join(dir, "managed.yaml")
	p := Paths{Config: "../../deploy/agents/srv.yaml", Managed: managed}

	// No managed file yet: only the locked entries.
	c, err := Load(p)
	if err != nil || len(c.Sites) != 1 {
		t.Fatalf("without managed.yaml: %v %d", err, len(c.Sites))
	}

	m := &Managed{
		Certificates: []*Certificate{{Name: "imported", Cert: "/etc/ssl/imported/fullchain.pem", Key: "/etc/ssl/imported/privkey.pem"}},
		Sites: []*Site{
			{Name: "wiki.patapouf.club", Upstream: "http://10.0.10.20:3000", Certificate: "imported"},
			{Name: "plain.patapouf.club", Upstream: "http://10.0.10.21"},
			{Name: "photos.patapouf.club", Upstream: "http://10.0.10.22", Certificate: "home"}, // a locked certificate
		},
	}
	data, _ := Marshal(m)
	if err := os.WriteFile(managed, data, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err = Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Sites) != 4 || len(c.Certificates) != 2 {
		t.Fatalf("merged: %d sites, %d certificates", len(c.Sites), len(c.Certificates))
	}
	if !c.Site("vault.patapouf.club").Locked || c.Site("wiki.patapouf.club").Locked || !c.Certificate("home").Locked || c.Certificate("imported").Locked {
		t.Error("locked flags wrong")
	}
	if c.Site("plain.patapouf.club").HTTPS() {
		t.Error("site without certificate served over HTTPS")
	}
	// Managed() gives back exactly the UI's entries.
	back := c.Managed()
	if len(back.Sites) != 3 || len(back.Certificates) != 1 || back.Certificates[0].Name != "imported" {
		t.Errorf("Managed(): %+v", back)
	}

	// The UI can't shadow a locked entry.
	m.Sites = append(m.Sites, &Site{Name: "vault.patapouf.club", Upstream: "http://10.0.10.9"})
	data, _ = Marshal(m)
	_ = os.WriteFile(managed, data, 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "maybe locked in config.yaml") {
		t.Errorf("shadowing a locked site: %v", err)
	}

	// A broken managed file is reported, not ignored.
	_ = os.WriteFile(managed, []byte("sites: [{name: x, typo: 1}]\n"), 0o600)
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "managed.yaml") {
		t.Errorf("broken managed.yaml: %v", err)
	}
	// managed.yaml can't carry agent-level settings.
	_ = os.WriteFile(managed, []byte("address: 10.0.0.1\n"), 0o600)
	if _, err := Load(p); err == nil {
		t.Error("managed.yaml set the address")
	}
}

func TestUISection(t *testing.T) {
	base, err := os.ReadFile("../../deploy/agents/srv.yaml")
	if err != nil {
		t.Fatal(err)
	}
	write := func(extra string) Paths {
		p := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(p, append(append([]byte{}, base...), extra...), 0o600); err != nil {
			t.Fatal(err)
		}
		return Paths{Config: p}
	}

	c, err := Load(write(""))
	if err != nil {
		t.Fatal(err)
	}
	if c.UIListen() != UIOpenListen || c.UIURL() != "http://10.0.10.1:2080/" {
		t.Errorf("without ui: %s %s", c.UIListen(), c.UIURL())
	}

	c, err = Load(write("ui: {name: Proxy.patapouf.club, certificate: home}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.UIListen() != UILocalListen || c.UIURL() != "https://proxy.patapouf.club/" {
		t.Errorf("with ui: %s %s", c.UIListen(), c.UIURL())
	}
	s := c.Site("proxy.patapouf.club")
	if s == nil || !s.Locked || s.Upstream != "http://127.0.0.1:2080" || s.Certificate != "home" {
		t.Fatalf("ui site: %+v", s)
	}
	if len(c.Managed().Sites) != 0 {
		t.Error("the ui site leaks into managed.yaml")
	}

	for extra, want := range map[string]string{
		"ui: {name: proxy.patapouf.club}\n":                          "a certificate is required",
		"ui: {name: proxy.example.org, certificate: home}\n":         "not under any of this agent's zones",
		"ui: {name: vault.patapouf.club, certificate: home}\n":       "listed twice",
		"ui: {name: proxy.patapouf.club, certificate: nope}\n":       `unknown certificate "nope"`,
		"ui: {name: proxy.patapouf.club, certificate: home, x: 1}\n": "field x not found",
	} {
		if _, err := Load(write(extra)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: error %v, want %q", strings.TrimSpace(extra), err, want)
		}
	}
}
