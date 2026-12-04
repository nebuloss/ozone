// Package render turns an agent's agent.yaml into its Caddy JSON config:
// the http app (sites, websockets, short-name redirects), the tls app
// (Certimate's files), zonedns and certwatch.
//
// The output is deterministic: the same file always renders to the same
// bytes.
package render

import (
	"encoding/json"
	"net"
	"net/netip"
	"net/url"
	"path"
	"sort"
	"strings"

	"github.com/nebuloss/ozone/internal/agentcfg"
)

type obj = map[string]any

// Agent renders the full Caddy config of the agent c describes.
func Agent(c *agentcfg.Config) ([]byte, error) {
	apps := obj{
		"tls": obj{
			"certificates": obj{
				"load_files": []obj{{
					"certificate": path.Join(c.Certs, "fullchain.pem"),
					"key":         path.Join(c.Certs, "privkey.pem"),
				}},
			},
		},
		"certwatch": obj{"paths": []string{c.Certs}},
	}
	sites := append([]*agentcfg.Site(nil), c.Sites...)
	sort.Slice(sites, func(i, j int) bool { return sites[i].Name < sites[j].Name })
	if len(sites) > 0 {
		apps["http"] = httpApp(c, sites)
	}
	if c.DNS != nil {
		apps["zonedns"] = dnsApp(c)
	}
	cfg := obj{
		// Local only. certwatch and `run --resume` reload from the
		// autosaved config, so it must persist.
		// Its own address is the one allowed Host, so a non-default
		// admin_listen is reachable too.
		"admin": obj{"listen": c.AdminListen, "origins": []string{c.AdminListen}, "config": obj{"persist": true}},
		"apps":  apps,
	}
	return json.MarshalIndent(cfg, "", "  ")
}

func httpApp(c *agentcfg.Config, sites []*agentcfg.Site) obj {
	var routes, redirects []obj
	names := make([]string, 0, len(sites))
	for _, s := range sites {
		names = append(names, s.Name)
		routes = append(routes, obj{
			"match":    []obj{{"host": []string{s.Name}}},
			"handle":   []obj{{"handler": "subroute", "routes": siteRoutes(s)}},
			"terminal": true,
		})
		if s.ShortName {
			short, _, _ := strings.Cut(s.Name, ".")
			redirects = append(redirects, redirect([]string{short}, "https://"+s.Name+"{http.request.uri}"))
		}
	}
	// Plain HTTP: short names go to their site, every site name to HTTPS.
	redirects = append(redirects, redirect(names, "https://{http.request.host}{http.request.uri}"))

	// Bound to the agent's address: an agent with a second address (adm-agent
	// takes over adm-dns's) serves the sites on the first one only.
	https := obj{
		"listen":          []string{net.JoinHostPort(c.Address, "443")},
		"routes":          routes,
		"automatic_https": obj{"disable": true},
		// The tls app holds one certificate; Caddy picks it by SNI.
		"tls_connection_policies": []obj{{}},
	}
	if len(c.ProxyProtocol) > 0 {
		allow := make([]string, len(c.ProxyProtocol))
		for i, p := range c.ProxyProtocol {
			allow[i] = agentcfg.Prefix(p)
		}
		https["listener_wrappers"] = []obj{
			{"wrapper": "proxy_protocol", "timeout": "5s", "allow": allow, "fallback_policy": "REJECT"},
			{"wrapper": "tls"},
		}
	}
	return obj{
		"servers": obj{
			"https": https,
			"http": obj{
				"listen":          []string{net.JoinHostPort(c.Address, "80")},
				"routes":          redirects,
				"automatic_https": obj{"disable": true},
			},
		},
	}
}

func redirect(hosts []string, location string) obj {
	return obj{
		"match": []obj{{"host": hosts}},
		"handle": []obj{{
			"handler":     "static_response",
			"status_code": 308,
			"headers":     obj{"Location": []string{location}},
		}},
		"terminal": true,
	}
}

// siteRoutes proxies to the site's upstream, websocket upgrades first when
// they go elsewhere.
func siteRoutes(s *agentcfg.Site) []obj {
	var out []obj
	if s.WebsocketUpstream != "" {
		out = append(out, obj{
			"match": []obj{{"header": obj{
				"Connection": []string{"*Upgrade*"},
				"Upgrade":    []string{"websocket"},
			}}},
			"handle": []obj{proxy(s.WebsocketUpstream, false)},
		})
	}
	return append(out, obj{"handle": []obj{proxy(s.Upstream, s.TLSInsecureUpstream)}})
}

func proxy(upstream string, insecure bool) obj {
	h := obj{
		"handler":   "reverse_proxy",
		"upstreams": []obj{{"dial": HostPort(upstream)}},
	}
	if strings.HasPrefix(upstream, "https://") {
		t := obj{}
		if insecure {
			t["insecure_skip_verify"] = true
		}
		h["transport"] = obj{"protocol": "http", "tls": t}
	}
	return h
}

// HostPort is the host:port an http(s) upstream URL dials. The URL must
// have passed validation.
func HostPort(upstream string) string {
	u, _ := url.Parse(upstream)
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}

func dnsApp(c *agentcfg.Config) obj {
	d := c.DNS
	var listen []string
	for _, l := range d.Listen {
		hp := net.JoinHostPort(l, "53")
		listen = append(listen, "udp/"+hp, "tcp/"+hp)
	}
	var zones []obj
	for _, z := range c.Zones {
		if z.DNS != agentcfg.DNSNone {
			zones = append(zones, obj{"name": z.Suffix, "mode": z.DNS})
		}
	}
	sort.Slice(zones, func(i, j int) bool { return zones[i]["name"].(string) < zones[j]["name"].(string) })

	allow := make([]string, len(d.Allow))
	for i, s := range d.Allow {
		allow[i] = agentcfg.Prefix(s)
	}
	app := obj{"listen": listen, "allow": allow, "zones": zones}
	if ip := netip.MustParseAddr(c.Address); ip.Is4() {
		app["answer_ipv4"] = ip.String()
	} else {
		app["answer_ipv6"] = ip.String()
	}

	if len(d.Forwarders) > 0 {
		fwd := make([]obj, len(d.Forwarders))
		for i, f := range d.Forwarders {
			fwd[i] = obj{"suffix": f.Suffix, "upstreams": upstreams(f.Upstreams), "no_fallback": f.NoFallback}
		}
		sort.SliceStable(fwd, func(i, j int) bool { return fwd[i]["suffix"].(string) < fwd[j]["suffix"].(string) })
		app["forwarders"] = fwd
	}
	if len(d.Upstreams) > 0 {
		app["default_upstreams"] = upstreams(d.Upstreams)
	}
	if len(d.Records) > 0 {
		recs := make([]obj, len(d.Records))
		for i, r := range d.Records {
			recs[i] = obj{"name": r.Name, "type": r.Type, "value": r.Value}
		}
		app["records"] = recs
	}
	return app
}

func upstreams(in []agentcfg.Upstream) []obj {
	out := make([]obj, len(in))
	for i, u := range in {
		o := obj{"addr": u.Addr}
		if u.Proto != "" {
			o["proto"] = strings.ToLower(u.Proto)
		}
		if u.ServerName != "" {
			o["server_name"] = u.ServerName
		}
		out[i] = o
	}
	return out
}
