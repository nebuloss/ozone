package zonedns

import (
	"context"
	"encoding/json"
	"net"
	"strconv"
	"testing"

	"codeberg.org/miekg/dns"
	"github.com/caddyserver/caddy/v2"

	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/reverseproxy"
	_ "github.com/caddyserver/caddy/v2/modules/caddyhttp/standard"
)

// freePort returns a port free on 127.0.0.1 for both UDP and TCP.
func freePort(t *testing.T) int {
	t.Helper()
	for range 20 {
		tl, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := tl.Addr().(*net.TCPAddr).Port
		ul, err := net.ListenPacket("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		_ = tl.Close()
		if err == nil {
			_ = ul.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

func TestAppEndToEnd(t *testing.T) {
	dnsAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(freePort(t)))
	httpAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(freePort(t)))

	cfg := map[string]any{
		"admin":   map[string]any{"disabled": true},
		"logging": map[string]any{"logs": map[string]any{"default": map[string]any{"level": "ERROR"}}},
		"apps": map[string]any{
			"http": map[string]any{
				"servers": map[string]any{
					"main": map[string]any{
						"listen":          []string{httpAddr},
						"automatic_https": map[string]any{"disable": true},
						"routes": []any{
							map[string]any{
								"match":  []any{map[string]any{"host": []string{"Vault.Example", "other.org"}}},
								"handle": []any{map[string]any{"handler": "static_response", "body": "ok"}},
							},
							map[string]any{
								"handle": []any{map[string]any{
									"handler": "subroute",
									"routes": []any{map[string]any{
										"match":  []any{map[string]any{"host": []string{"nested.example", "{http.request.host}"}}},
										"handle": []any{map[string]any{"handler": "static_response", "body": "ok"}},
									}},
								}},
							},
						},
					},
				},
			},
			"zonedns": map[string]any{
				"listen":      []string{"udp/" + dnsAddr, "tcp/" + dnsAddr},
				"zones":       []any{map[string]any{"name": "example"}},
				"answer_ipv4": "10.0.10.1",
				"records":     []any{map[string]any{"name": "static.example", "type": "A", "value": "10.0.10.9"}},
			},
		},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := caddy.Load(raw, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = caddy.Stop() })

	for _, network := range []string{"udp", "tcp"} {
		c := dns.NewClient()
		exchange := func(m *dns.Msg, addr string) (*dns.Msg, error) {
			r, _, err := c.Exchange(context.Background(), m, network, addr)
			return r, err
		}
		for name, want := range map[string]string{
			"vault.example.":  "10.0.10.1",
			"nested.example.": "10.0.10.1",
			"static.example.": "10.0.10.9",
		} {
			resp, err := exchange(query(name, dns.TypeA), dnsAddr)
			if err != nil {
				t.Fatalf("%s %s: %v", network, name, err)
			}
			if len(resp.Answer) != 1 || resp.Answer[0].(*dns.A).Addr.String() != want {
				t.Errorf("%s %s: %v, want %s", network, name, resp.Answer, want)
			}
		}
		resp, err := exchange(query("missing.example.", dns.TypeA), dnsAddr)
		if err != nil {
			t.Fatal(err)
		}
		if resp.Rcode != dns.RcodeNameError {
			t.Errorf("%s missing.example.: %s", network, dns.RcodeToString[resp.Rcode])
		}
		// other.org is a site outside every zone and nothing forwards it.
		resp, err = exchange(query("other.org.", dns.TypeA), dnsAddr)
		if err != nil {
			t.Fatal(err)
		}
		if resp.Rcode != dns.RcodeRefused {
			t.Errorf("%s other.org.: %s", network, dns.RcodeToString[resp.Rcode])
		}
	}
}

func TestAppValidate(t *testing.T) {
	for _, l := range []string{"udp/127.0.0.1:53", "tcp/[::1]:53"} {
		if err := (&App{Listen: []string{l}}).Validate(); err != nil {
			t.Errorf("Validate(%q): %v", l, err)
		}
	}
	for _, l := range []string{"unix//tmp/dns.sock", "udp/127.0.0.1:53-54", "127.0.0.1:53", "udp/127.0.0.1"} {
		if err := (&App{Listen: []string{l}}).Validate(); err == nil {
			t.Errorf("Validate(%q) accepted", l)
		}
	}
}

func TestAppStatsBeforeProvision(t *testing.T) {
	if s := new(App).Stats(); s.Results != nil || s.UpstreamFailures != nil {
		t.Errorf("unprovisioned stats: %+v", s)
	}
}
