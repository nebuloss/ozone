// Package render turns an agent's configuration into its Caddy JSON
// config: the http app (sites, websockets, short-name redirects), the tls
// app (each named certificate, chosen per site by SNI), zonedns and
// certwatch, and the logging that feeds HTTP access logs to
// caddy/accesslog.
//
// The output is deterministic: the same configuration always renders to
// the same bytes.
package render

import (
	"encoding/json"
	"net"
	"net/netip"
	"net/url"
	"sort"
	"strings"

	"github.com/nebuloss/ozone/internal/agentcfg"
)

type obj = map[string]any

// Agent renders the full Caddy config of the agent c describes.
func Agent(c *agentcfg.Config) ([]byte, error) {
	apps := obj{}
	certs := append([]*agentcfg.Certificate(nil), c.Certificates...)
	sort.Slice(certs, func(i, j int) bool { return certs[i].Name < certs[j].Name })
	if len(certs) > 0 {
		var files []obj
		var paths []string
		for _, x := range certs {
			files = append(files, obj{"certificate": x.Cert, "key": x.Key, "tags": []string{tag(x.Name)}})
			paths = append(paths, x.Cert, x.Key)
		}
		apps["tls"] = obj{"certificates": obj{"load_files": files}}
		apps["certwatch"] = obj{"paths": paths}
	}
	sites := append([]*agentcfg.Site(nil), c.Sites...)
	sort.Slice(sites, func(i, j int) bool { return sites[i].Name < sites[j].Name })
	if len(sites) > 0 {
		apps["http"] = httpApp(c, certs, sites)
	}
	if c.DNS != nil {
		apps["zonedns"] = dnsApp(c)
	}
	cfg := obj{
		// Local only. certwatch and `run --resume` reload from the
		// autosaved config, so it must persist. Its own address is the one
		// allowed Host, so a non-default admin_listen is reachable too.
		"admin": obj{"listen": c.AdminListen, "origins": []string{c.AdminListen}, "config": obj{"persist": true}},
		"apps":  apps,
	}
	if apps["http"] != nil {
		cfg["logging"] = logging()
	}
	return json.MarshalIndent(cfg, "", "  ")
}

// accessLogger is the logger every server's access log is emitted by:
// http.log.access.<name>.
const accessLogger = "ozone"

// logging sends the access log (accessLogger) to caddy/accesslog's
// writer, for the web UI's live view, and only there.
//
// "default" is spelled out only to exclude the access log from it, so
// requests don't flood the journal. Caddy (v2.11 logging.go) provisions a
// user-defined default log like its built-in one: no writer means stderr,
// no encoder means the same production encoder (console on a terminal,
// JSON otherwise), no level means INFO. Caddy's own logs and the DNS query
// log therefore still reach stderr as before.
func logging() obj {
	name := "http.log.access." + accessLogger
	return obj{"logs": obj{
		"ozone_access": obj{
			"writer":  obj{"output": "ozone"},
			"encoder": obj{"format": "json"},
			"include": []string{name},
		},
		"default": obj{"exclude": []string{name}},
	}}
}

// tag is the Caddy certificate tag of a named certificate.
func tag(name string) string { return "ozone:" + name }

func httpApp(c *agentcfg.Config, certs []*agentcfg.Certificate, sites []*agentcfg.Site) obj {
	var httpsRoutes, httpRoutes []obj
	var toHTTPS []string
	bySNI := map[string][]string{} // certificate -> its sites
	for _, s := range sites {
		route := obj{
			"match":    []obj{{"host": []string{s.Name}}},
			"handle":   []obj{{"handler": "subroute", "routes": siteRoutes(s)}},
			"terminal": true,
		}
		scheme := "http"
		if s.HTTPS() {
			scheme = "https"
			httpsRoutes = append(httpsRoutes, route)
			toHTTPS = append(toHTTPS, s.Name)
			bySNI[s.Certificate] = append(bySNI[s.Certificate], s.Name)
		} else {
			httpRoutes = append(httpRoutes, route)
		}
		if s.ShortName {
			short, _, _ := strings.Cut(s.Name, ".")
			httpRoutes = append(httpRoutes, redirect([]string{short}, scheme+"://"+s.Name+"{http.request.uri}"))
		}
	}
	// Plain HTTP: HTTPS sites redirect there; HTTP-only sites are served.
	if len(toHTTPS) > 0 {
		httpRoutes = append(httpRoutes, redirect(toHTTPS, "https://{http.request.host}{http.request.uri}"))
	}
	servers := obj{}
	if len(httpRoutes) > 0 {
		// Bound to the agent's address: an agent with a second address
		// (adm-agent takes over adm-dns's) serves sites on the first only.
		servers["http"] = obj{
			"listen":          []string{net.JoinHostPort(c.Address, "80")},
			"routes":          httpRoutes,
			"automatic_https": obj{"disable": true},
			"logs":            obj{"default_logger_name": accessLogger},
		}
	}
	if len(httpsRoutes) > 0 {
		// Each site gets the certificate it names, by SNI.
		var policies []obj
		for _, x := range certs {
			if names := bySNI[x.Name]; len(names) > 0 {
				policies = append(policies, obj{
					"match":                 obj{"sni": names},
					"certificate_selection": obj{"any_tag": []string{tag(x.Name)}},
				})
			}
		}
		https := obj{
			"listen":                  []string{net.JoinHostPort(c.Address, "443")},
			"routes":                  httpsRoutes,
			"automatic_https":         obj{"disable": true},
			"tls_connection_policies": policies,
			"logs":                    obj{"default_logger_name": accessLogger},
		}
		if len(c.ProxyProtocol) > 0 {
			https["listener_wrappers"] = []obj{
				{"wrapper": "proxy_protocol", "timeout": "5s", "allow": prefixes(c.ProxyProtocol), "fallback_policy": "REJECT"},
				{"wrapper": "tls"},
			}
		}
		servers["https"] = https
	}
	return obj{"servers": servers}
}

func prefixes(in []string) []string {
	out := make([]string, len(in))
	for i, p := range in {
		out[i] = agentcfg.Prefix(p)
	}
	return out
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
	// Sites and records zones alike: zonedns answers the names it owns in
	// both, and the mode decides for the others.
	var zones []obj
	for _, z := range c.Zones {
		if z.DNS != agentcfg.DNSNone {
			zones = append(zones, obj{"name": z.Suffix, "mode": z.DNS})
		}
	}
	sort.Slice(zones, func(i, j int) bool { return zones[i]["name"].(string) < zones[j]["name"].(string) })

	app := obj{"listen": listen, "allow": prefixes(d.Allow), "zones": zones}
	if ip := netip.MustParseAddr(c.Address); ip.Is4() {
		app["answer_ipv4"] = ip.String()
	} else {
		app["answer_ipv6"] = ip.String()
	}

	// In position order: the defaults are tried in it.
	if len(d.Servers) > 0 {
		servers := append([]agentcfg.Server(nil), d.Servers...)
		sort.SliceStable(servers, func(i, j int) bool { return servers[i].Position < servers[j].Position })
		var out []obj
		for _, s := range servers {
			o := obj{"name": s.Name, "upstreams": upstreams(s.Upstreams)}
			if len(s.Names) > 0 {
				o["names"] = s.Names
			}
			if len(s.Except) > 0 {
				o["except"] = s.Except
			}
			if len(s.Reject) > 0 {
				o["reject"] = prefixes(s.Reject)
			}
			if s.NoFallback {
				o["no_fallback"] = true
			}
			out = append(out, o)
		}
		app["servers"] = out
	}
	// Static records, each in a records zone (rendered as a zone above).
	if len(c.Records) > 0 {
		recs := make([]obj, len(c.Records))
		for i, r := range c.Records {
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
