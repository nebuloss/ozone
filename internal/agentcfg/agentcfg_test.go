package agentcfg

import (
	"path/filepath"
	"strings"
	"testing"
)

var examples = []string{"adm", "dmz-adm", "dmz", "dev", "srv"}

func load(t *testing.T, name string) *Config {
	t.Helper()
	c, err := Load(filepath.Join("../../deploy/agents", name+".yaml"))
	if err != nil {
		t.Fatalf("example %s does not validate:\n%v", name, err)
	}
	return c
}

func TestExamplesParse(t *testing.T) {
	for _, n := range examples {
		c := load(t, n)
		if c.Certs != "/certs" || c.AdminListen != "localhost:2019" {
			t.Errorf("%s defaults: %q %q", n, c.Certs, c.AdminListen)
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
		out, err := c.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		again, err := Parse(strings.NewReader(string(out)))
		if err != nil {
			t.Fatalf("%s: marshalled file does not parse:\n%v\n%s", n, err, out)
		}
		out2, _ := again.Marshal()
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
		{"relative certs", "srv", func(c *Config) { c.Certs = "certs" }, "absolute path"},
		{"no zones", "srv", func(c *Config) { c.Zones = nil }, "no zones"},
		{"duplicate zone", "srv", func(c *Config) { c.Zones = append(c.Zones, Zone{Suffix: "Patapouf.Club."}) }, "listed twice"},
		{"bad dns mode", "srv", func(c *Config) { c.Zones[0].DNS = "open" }, `dns "open"`},
		{"dns zone without dns section", "dmz", func(c *Config) { c.Zones[0].DNS = DNSExplicit }, "no dns section"},
		{"site outside the zones", "dev", func(c *Config) { c.Sites[0].Name = "vault.patapouf.club" }, "not under any of this agent's zones"},
		{"duplicate site", "srv", func(c *Config) {
			c.Sites = append(c.Sites, &Site{Name: "VAULT.patapouf.club", Upstream: "http://10.0.10.8"})
		}, "listed twice"},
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
