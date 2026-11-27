package model

import (
	"os"
	"strings"
	"testing"
)

func loadExample(t *testing.T) *Config {
	t.Helper()
	f, err := os.Open("../../deploy/sites.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, err := Parse(f)
	if err != nil {
		t.Fatalf("example does not validate:\n%v", err)
	}
	return c
}

func TestExampleParses(t *testing.T) {
	c := loadExample(t)
	if len(c.Zones) != 4 || len(c.Agents) != 4 || len(c.Sites) != 5 {
		t.Fatalf("counts: %d zones, %d agents, %d sites", len(c.Zones), len(c.Agents), len(c.Sites))
	}
	if c.Zones["admin"].DNS != DNSAuthoritative || c.Zones["public"].DNS != DNSNone {
		t.Error("dns modes not read")
	}
	if c.Agents["dmz"].Certs != "/certs" || c.Agents["dmz"].DNS != nil {
		t.Errorf("dmz agent: %+v", c.Agents["dmz"])
	}
	if f := c.Agents["dev"].DNS.Forwarders[0]; f.Suffix != "zeetim.com" || !f.NoFallback {
		t.Errorf("dev forwarder: %+v", f)
	}
}

func TestRoundTrip(t *testing.T) {
	c := loadExample(t)
	out, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	again, err := Parse(strings.NewReader(string(out)))
	if err != nil {
		t.Fatalf("marshalled config does not parse:\n%v\n%s", err, out)
	}
	out2, _ := again.Marshal()
	if string(out) != string(out2) {
		t.Errorf("marshal is not stable:\n%s\n---\n%s", out, out2)
	}
}

func TestZoneFor(t *testing.T) {
	c := loadExample(t)
	for name, want := range map[string]string{
		"x.dev.patapouf.club":   "dev",
		"dev.patapouf.club":     "dev",
		"vault.patapouf.club":   "home", // home and public tie; first by name
		"a.dmz.patapouf.club":   "admin",
		"patapouf.club":         "home",
		"example.org":           "",
		"devpatapouf.club":      "",
		"x.admin.patapouf.club": "admin",
	} {
		if got, _ := c.ZoneFor(name); got != want {
			t.Errorf("ZoneFor(%s) = %q, want %q", name, got, want)
		}
	}
}

// mutate parses the example, applies f and validates again.
func mutate(t *testing.T, f func(c *Config)) error {
	t.Helper()
	c := loadExample(t)
	f(c)
	c.normalize()
	return c.Validate()
}

func TestValidationErrors(t *testing.T) {
	tests := []struct {
		name string
		f    func(c *Config)
		want string
	}{
		{"site outside its zone", func(c *Config) { c.Sites[1].Zone = "admin" }, "not under any suffix of zone admin"},
		{"site in a less specific zone", func(c *Config) {
			c.Sites = append(c.Sites, &Site{Name: "x.dev.patapouf.club", Zone: "home", Upstream: "http://10.0.0.1"})
		}, "belongs to zone dev"},
		{"duplicate site", func(c *Config) {
			c.Sites = append(c.Sites, &Site{Name: "VAULT.patapouf.club.", Zone: "public", Upstream: "http://10.0.0.1"})
		}, "listed twice"},
		{"wildcard site", func(c *Config) { c.Sites[0].Name = "*.patapouf.club" }, "is not a host name"},
		{"unknown zone", func(c *Config) { c.Sites[0].Zone = "nope" }, `unknown zone "nope"`},
		{"bad upstream scheme", func(c *Config) { c.Sites[0].Upstream = "ftp://10.0.0.1" }, "scheme must be http or https"},
		{"upstream with a path", func(c *Config) { c.Sites[1].Upstream = "http://10.0.0.1/app" }, "only scheme, host and port"},
		{"missing upstream", func(c *Config) { c.Sites[1].Upstream = "" }, "upstream: required"},
		{"insecure on http", func(c *Config) { c.Sites[1].TLSInsecureUpstream = true }, "needs an https upstream"},
		{"bad websocket upstream", func(c *Config) { c.Sites[4].WebsocketUpstream = "ws://x" }, "websocket_upstream"},
		{"zone with unknown agent", func(c *Config) { c.Zones["dev"].Agent = "ghost" }, `unknown agent "ghost"`},
		{"two zones serving the same suffix", func(c *Config) {
			c.Zones["public"].DNS = DNSExplicit
			c.Agents["dmz"].DNS = &AgentDNS{Allow: []string{"10.0.60.0/24"}}
		}, "both serve DNS for patapouf.club"},
		{"dns zone on an agent without dns", func(c *Config) { c.Zones["public"].DNS = DNSAuthoritative }, "agent dmz has no dns section"},
		{"bad dns mode", func(c *Config) { c.Zones["dev"].DNS = "open" }, `dns "open"`},
		{"agent address", func(c *Config) { c.Agents["dev"].Address = "dev-agent" }, "is not an IP address"},
		{"admin api over http", func(c *Config) { c.Agents["dev"].AdminAPI = "http://10.0.50.1:2021" }, "must be https://<address>:<port>"},
		{"admin api without port", func(c *Config) { c.Agents["dev"].AdminAPI = "https://10.0.50.1" }, "must be https://<address>:<port>"},
		{"admin api elsewhere", func(c *Config) { c.Agents["dev"].AdminAPI = "https://10.0.50.2:2021" }, "must be the agent's address 10.0.50.1"},
		{"relative pki", func(c *Config) { c.Agents["dev"].PKI = "pki" }, "pki \"pki\" must be an absolute path"},
		{"empty allow", func(c *Config) { c.Agents["srv"].DNS.Allow = nil }, "nobody could query it"},
		{"bad allow", func(c *Config) { c.Agents["srv"].DNS.Allow = []string{"lan"} }, `"lan" is not an address or CIDR`},
		{"forward own zone", func(c *Config) { c.Agents["dev"].DNS.ForwardZones = []string{"dev"} }, "zone dev is its own"},
		{"forward zone without dns", func(c *Config) { c.Agents["dev"].DNS.ForwardZones = []string{"public"} }, "zone public serves no DNS"},
		{"forwarder without upstreams", func(c *Config) { c.Agents["dev"].DNS.Forwarders[0].Upstreams = nil }, "no upstreams"},
		{"bad upstream proto", func(c *Config) { c.Agents["srv"].DNS.Upstreams[0].Proto = "doh" }, `proto "doh"`},
		{"record type", func(c *Config) {
			c.Agents["srv"].DNS.Records = []Record{{Name: "gw.patapouf.club", Type: "TXT", Value: "x"}}
		}, `type "TXT"`},
		{"record value", func(c *Config) {
			c.Agents["srv"].DNS.Records = []Record{{Name: "gw.patapouf.club", Type: "A", Value: "2001:db8::1"}}
		}, "is not an A value"},
		{"no agents", func(c *Config) { c.Agents = nil }, "no agents"},
		{"bad proxy_protocol", func(c *Config) { c.Agents["dmz"].ProxyProtocol = []string{"haproxy"} }, "proxy_protocol"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := mutate(t, tt.f)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestAllErrorsReported(t *testing.T) {
	err := mutate(t, func(c *Config) {
		c.Sites[0].Upstream = ""
		c.Sites[1].Upstream = ""
	})
	if err == nil || strings.Count(err.Error(), "upstream: required") != 2 {
		t.Errorf("want both errors, got %v", err)
	}
}

func TestParseRejectsUnknownFields(t *testing.T) {
	_, err := Parse(strings.NewReader("agents: {a: {address: 10.0.0.1, admin_api: 'https://x', adress: typo}}\n"))
	if err == nil || !strings.Contains(err.Error(), "adress") {
		t.Errorf("typo not caught: %v", err)
	}
	if _, err := Parse(strings.NewReader("")); err == nil {
		t.Error("empty file accepted")
	}
}

func TestName(t *testing.T) {
	if got := Name(" Vault.Patapouf.Club. "); got != "vault.patapouf.club" {
		t.Errorf("Name = %q", got)
	}
}
