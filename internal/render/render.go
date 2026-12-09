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
func Agent(c *agentcfg.Config) ([]byte, error) { return AgentWithout(c, nil) }

// AgentWithout renders c without the certificates named in skip: those
// whose files can't be loaded. Caddy refuses a whole config when one of
// its certificates doesn't load, DNS and every other site with it, so the
// agent runs without them instead.
//
// The sites using one are left out of HTTPS, not served over plain HTTP:
// their pages (the web UI's login among them) never cross the network in
// clear. Plain HTTP still redirects them to HTTPS, where the handshake
// fails for want of a certificate, and their names keep their DNS
// records (zonedns answers the http app's hosts), so a client sees a
// certificate error rather than a name that vanished, and nothing it
// caches outlives the repair.
func AgentWithout(c *agentcfg.Config, skip map[string]bool) ([]byte, error) {
	apps := obj{}
	var certs []*agentcfg.Certificate
	for _, x := range c.Certificates {
		if !skip[x.Name] {
			certs = append(certs, x)
		}
	}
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
		apps["http"] = httpApp(c, certs, sites, skip)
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
	cfg["logging"] = logging(apps["http"] != nil)
	return json.MarshalIndent(cfg, "", "  ")
}

// accessLogger is the logger every server's access log is emitted by:
// http.log.access.<name>.
const accessLogger = "ozone"

// logging keeps the journal for what an operator reads there.
//
// The access log (accessLogger) goes to caddy/accesslog's encoder, for
// the web UI's live view, and only there: requests don't flood the journal.
// The admin API's requests (the UI's checks and log follower, several a
// second while a page is open) are kept to warnings and errors.
//
// "default" is spelled out only to exclude those. Caddy (v2.11
// logging.go) provisions a user-defined default log like its built-in
// one: no writer means stderr, no encoder means the same production
// encoder (console on a terminal, JSON otherwise), no level means INFO.
// Caddy's own logs and the DNS query log therefore still reach stderr as
// before.
func logging(http bool) obj {
	logs := obj{
		"admin": obj{"include": []string{"admin.api"}, "level": "WARN"},
	}
	exclude := []string{"admin.api"}
	if http {
		name := "http.log.access." + accessLogger
		// The ozone encoder files each entry in the UI's ring itself and
		// leaves nothing to write. Not the discard writer: Caddy skips
		// the encoder of a log that discards.
		logs["ozone_access"] = obj{
			"writer":  obj{"output": "ozone"},
			"encoder": obj{"format": "ozone"},
			"include": []string{name},
		}
		exclude = append(exclude, name)
	}
	logs["default"] = obj{"exclude": exclude}
	return obj{"logs": logs}
}

// tag is the Caddy certificate tag of a named certificate.
func tag(name string) string { return "ozone:" + name }

func httpApp(c *agentcfg.Config, certs []*agentcfg.Certificate, sites []*agentcfg.Site, skip map[string]bool) obj {
	var httpsRoutes, httpRoutes []obj
	var toHTTPS []string
	bySNI := map[string][]string{} // certificate -> its sites
	for _, s := range sites {
		route := obj{
			"match":    []obj{{"host": []string{s.Name}}},
			"handle":   []obj{{"handler": "subroute", "routes": siteRoutes(s)}},
			"terminal": true,
		}
		// A site whose certificate is skipped keeps its redirect to HTTPS
		// and nothing else: never its pages over plain HTTP.
		served := s.HTTPS() && !skip[s.Certificate]
		scheme := "http"
		switch {
		case !s.HTTPS():
			httpRoutes = append(httpRoutes, route)
		case served:
			httpsRoutes = append(httpsRoutes, route)
			bySNI[s.Certificate] = append(bySNI[s.Certificate], s.Name)
			fallthrough
		default:
			scheme = "https"
			toHTTPS = append(toHTTPS, s.Name)
		}
		// Aliases redirect to the site's name, over plain HTTP straight to
		// its scheme. A full name on an HTTPS site is answered over HTTPS
		// too, with the site's certificate; a single label can't be.
		if len(s.Aliases) > 0 {
			to := scheme + "://" + s.Name + "{http.request.uri}"
			httpRoutes = append(httpRoutes, redirect(s.Aliases, to))
			full := s.FullAliases()
			if served && len(full) > 0 {
				httpsRoutes = append(httpsRoutes, redirect(full, to))
				bySNI[s.Certificate] = append(bySNI[s.Certificate], full...)
			}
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

// NPM's "Block common exploits" (its block-exploits.conf), as two
// patterns: requests whose query string or user agent match are refused
// with 403. The query is matched as sent, still URL-encoded, as nginx's
// $query_string is.
const (
	exploitQuery = `union.*select.*\(|union.*all.*select.*|concat.*\(` + // SQL injection
		`|[a-zA-Z0-9_]=http://|[a-zA-Z0-9_]=(\.\.//?)+|[a-zA-Z0-9_]=/([a-z0-9_.]//?)+` + // file injection
		`|(<|%3C).*script.*(>|%3E)|GLOBALS(=|\[|%[0-9A-Z]{0,2})|_REQUEST(=|\[|%[0-9A-Z]{0,2})` + // common exploits
		`|proc/self/environ|mosConfig_[a-zA-Z_]{1,21}(=|%3D)|base64_(en|de)code\(.*\)` +
		`|\b(ultram|unicauca|valium|viagra|vicodin|xanax|ypxaieo)\b` + // spam
		`|\b(erections|hoodia|huronriveracres|impotence|levitra|libido)\b` +
		`|\b(ambien|blue\spill|cialis|cocaine|ejaculation|erectile)\b` +
		`|\b(lipitor|phentermin|pro[sz]ac|sandyauer|tramadol|troyhamby)\b`
	exploitAgent = `Indy Library|libwww-perl|GetRight|GetWeb!|Go!Zilla|Download Demon|Go-Ahead-Got-It|TurnitinBot|GrabNet`
)

// siteRoutes is a site's handling, in order: exploit probes refused, the
// body capped, exact paths redirected, then the upstream, websocket
// upgrades first when they go elsewhere.
func siteRoutes(s *agentcfg.Site) []obj {
	var out []obj
	if allow := s.Allow(); len(allow) > 0 {
		out = append(out, obj{
			"match":    []obj{{"not": []obj{{"remote_ip": obj{"ranges": prefixes(allow)}}}}},
			"handle":   []obj{{"handler": "static_response", "status_code": 403, "body": "Not from here.\n"}},
			"terminal": true,
		})
	}
	// The web UI's own requests stay out of the access log: it is the
	// agent's console, not one of its sites, and its reads of the log
	// would each be one more entry in it.
	if s.UISite() {
		out = append(out, obj{"handle": []obj{{"handler": "vars", "log_skip": true}}})
	}
	if s.BlockExploits {
		out = append(out, obj{
			"match": []obj{
				{"vars_regexp": obj{"{http.request.uri.query}": obj{"name": "exploit", "pattern": exploitQuery}}},
				{"header_regexp": obj{"User-Agent": obj{"name": "agent", "pattern": exploitAgent}}},
			},
			"handle":   []obj{{"handler": "static_response", "status_code": 403}},
			"terminal": true,
		})
	}
	if s.MaxBodyMB > 0 {
		out = append(out, obj{"handle": []obj{{"handler": "request_body", "max_size": int64(s.MaxBodyMB) << 20}}})
	}
	for _, r := range s.Redirects {
		code := r.Code
		if code == 0 {
			code = 302
		}
		out = append(out, obj{
			"match": []obj{{"path": []string{r.Path}}},
			"handle": []obj{{
				"handler":     "static_response",
				"status_code": code,
				"headers":     obj{"Location": []string{r.To}},
			}},
			"terminal": true,
		})
	}
	if s.WebsocketUpstream != "" {
		out = append(out, obj{
			"match": []obj{{"header": obj{
				"Connection": []string{"*Upgrade*"},
				"Upgrade":    []string{"websocket"},
			}}},
			"handle": []obj{websocketProxy(s)},
		})
	}
	return append(out, obj{"handle": []obj{proxy(s.Upstream, s.TLSInsecureUpstream)}})
}

// websocketProxy proxies upgrades to the websocket upstream. With the
// fallback, an error from it (a tunnel refusing a stranger) is replaced by
// the main upstream's page, sent as 404: nginx's proxy_intercept_errors
// with error_page =404, as cdn had it behind NPM.
func websocketProxy(s *agentcfg.Site) obj {
	h := proxy(s.WebsocketUpstream, false)
	if s.WebsocketFallback {
		page := proxy(s.Upstream, s.TLSInsecureUpstream)
		page["handle_response"] = []obj{{"routes": []obj{{"handle": []obj{{"handler": "copy_response", "status_code": 404}}}}}}
		h["handle_response"] = []obj{{
			"match":  obj{"status_code": []int{4, 5}},
			"routes": []obj{{"handle": []obj{page}}},
		}}
	}
	return h
}

// upstreamIdle is how many idle connections to one upstream are kept for
// reuse. Caddy's default, 32, is below what a busy site has in flight:
// past it every request opens a connection and closes it, and under load
// the agent runs out of local ports (28,000 in TIME_WAIT, then 502s).
const upstreamIdle = 1024

func proxy(upstream string, insecure bool) obj {
	t := obj{"protocol": "http", "keep_alive": obj{"max_idle_conns_per_host": upstreamIdle}}
	h := obj{
		"handler":   "reverse_proxy",
		"upstreams": []obj{{"dial": HostPort(upstream)}},
		"transport": t,
	}
	if strings.HasPrefix(upstream, "https://") {
		tlsCfg := obj{}
		if insecure {
			tlsCfg["insecure_skip_verify"] = true
		}
		t["tls"] = tlsCfg
		// Caddy sends an HTTPS upstream its own address as Host
		// (10.0.0.3:11443). Apps that check the browser's Origin against
		// Host reject that: UniFi OS answers its WebSockets with 500, so
		// the console never updates. Keep the name the visitor asked for,
		// as plain HTTP upstreams get.
		h["headers"] = obj{"request": obj{"set": obj{"Host": []string{"{http.request.host}"}}}}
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
	// zonedns: 0 is its default (200), a negative value no limit.
	if d.RateLimit > 0 {
		app["rate_limit"] = d.RateLimit
	} else {
		app["rate_limit"] = -1
	}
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
