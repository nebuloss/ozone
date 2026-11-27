// Package render turns sites.yaml into the Caddy JSON config of each agent:
// the http app (sites, websockets, short-name redirects), the tls app
// (Certimate's files), zonedns and certwatch.
//
// The output is deterministic, so a config that didn't change renders to
// the same bytes and the controller can tell which agents need a push.
package render

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"path"
	"sort"
	"strings"

	"github.com/nebuloss/ozone/internal/model"
	"github.com/nebuloss/ozone/internal/pki"
)

// Options are what the controller adds to the rendering.
type Options struct {
	// ControllerCert is the controller's client certificate (DER). When
	// set, the agent opens its remote admin endpoint (mTLS, this
	// certificate only) with a server certificate from its own
	// intermediate CA. Without it, only the local endpoint is rendered.
	ControllerCert []byte
}

// pkiCA is the name of the agent's CA in Caddy's pki app.
const pkiCA = "ozone"

type obj = map[string]any

// Agent renders the full Caddy config of the named agent.
func Agent(c *model.Config, name string, opts Options) ([]byte, error) {
	a, ok := c.Agents[name]
	if !ok {
		return nil, fmt.Errorf("unknown agent %q", name)
	}
	sites := sitesOf(c, name)

	apps := obj{
		"tls": obj{
			"certificates": obj{
				"load_files": []obj{{
					"certificate": path.Join(a.Certs, "fullchain.pem"),
					"key":         path.Join(a.Certs, "privkey.pem"),
				}},
			},
		},
		"certwatch": obj{"paths": []string{a.Certs}},
	}
	if len(sites) > 0 {
		apps["http"] = httpApp(c, a, sites)
	}
	if a.DNS != nil {
		dns, err := dnsApp(c, name, a)
		if err != nil {
			return nil, err
		}
		apps["zonedns"] = dns
	}

	admin := obj{
		"listen": "localhost:2019",
		// certwatch and --resume reload from the autosave.
		"config": obj{"persist": true},
	}
	if len(opts.ControllerCert) > 0 {
		remoteAdmin(admin, apps, a, opts.ControllerCert)
	}
	return json.MarshalIndent(obj{"admin": admin, "apps": apps}, "", "  ")
}

// remoteAdmin opens the mTLS admin endpoint on the agent's address. Only
// the controller's certificate is accepted, and only for loading a config
// and reading the running one, plus the agent's read-only checks.
func remoteAdmin(admin, apps obj, a *model.Agent, controller []byte) {
	u, _ := url.Parse(a.AdminAPI) // validated by the model
	admin["identity"] = obj{
		"identifiers": []string{a.Address},
		"issuers":     []obj{{"module": "internal", "ca": pkiCA}},
	}
	admin["remote"] = obj{
		"listen": net.JoinHostPort(a.Address, u.Port()),
		"access_control": []obj{{
			"public_keys": []string{base64.StdEncoding.EncodeToString(controller)},
			"permissions": []obj{
				{"paths": []string{"/load"}, "methods": []string{"POST"}},
				{"paths": []string{"/config/"}, "methods": []string{"GET"}},
				// The agent's checks (DNS lookups, stats, served certificate,
				// TCP reachability of upstreams), read-only.
				{"paths": []string{"/ozone/"}, "methods": []string{"GET"}},
			},
		}},
	}
	apps["pki"] = obj{
		"certificate_authorities": obj{
			pkiCA: obj{
				"name": "ozone agent",
				// The root's key stays with the controller; the agent signs
				// with its intermediate, limited to its own address.
				"root":          obj{"certificate": path.Join(a.PKI, pki.AgentRootFile)},
				"intermediate":  obj{"certificate": path.Join(a.PKI, pki.AgentIntermediateFile), "private_key": path.Join(a.PKI, pki.AgentIntermediateKeyFile)},
				"install_trust": false,
			},
		},
	}
}

// sitesOf returns the sites the agent serves, sorted by name.
func sitesOf(c *model.Config, agent string) []*model.Site {
	var out []*model.Site
	for _, s := range c.Sites {
		if z := c.Zones[s.Zone]; z != nil && z.Agent == agent {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func httpApp(c *model.Config, a *model.Agent, sites []*model.Site) obj {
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

	https := obj{
		"listen":          []string{":443"},
		"routes":          routes,
		"automatic_https": obj{"disable": true},
	}
	if len(a.ProxyProtocol) > 0 {
		allow := make([]string, len(a.ProxyProtocol))
		for i, p := range a.ProxyProtocol {
			allow[i] = model.Prefix(p)
		}
		https["listener_wrappers"] = []obj{
			{"wrapper": "proxy_protocol", "timeout": "5s", "allow": allow, "fallback_policy": "REJECT"},
			{"wrapper": "tls"},
		}
	}
	// The tls app holds one certificate; Caddy picks it by SNI.
	https["tls_connection_policies"] = []obj{{}}

	return obj{
		"servers": obj{
			"https": https,
			"http": obj{
				"listen":          []string{":80"},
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
func siteRoutes(s *model.Site) []obj {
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
	u, _ := url.Parse(upstream) // validated by the model
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	h := obj{
		"handler":   "reverse_proxy",
		"upstreams": []obj{{"dial": net.JoinHostPort(u.Hostname(), port)}},
	}
	if u.Scheme == "https" {
		t := obj{}
		if insecure {
			t["insecure_skip_verify"] = true
		}
		h["transport"] = obj{"protocol": "http", "tls": t}
	}
	return h
}

func dnsApp(c *model.Config, name string, a *model.Agent) (obj, error) {
	ip := netip.MustParseAddr(a.Address)
	addr := net.JoinHostPort(ip.String(), "53")

	var zones []obj
	for _, zn := range sortedKeys(c.Zones) {
		z := c.Zones[zn]
		if z.Agent != name || z.DNS == model.DNSNone {
			continue
		}
		for _, s := range z.Suffixes {
			zones = append(zones, obj{"name": s, "mode": z.DNS})
		}
	}

	var forwarders []obj
	for _, zn := range a.DNS.ForwardZones {
		z := c.Zones[zn]
		owner := c.Agents[z.Agent]
		for _, s := range z.Suffixes {
			forwarders = append(forwarders, obj{
				"suffix":    s,
				"upstreams": []obj{{"addr": net.JoinHostPort(owner.Address, "53")}},
				// An authoritative zone holds only private names: if its agent
				// is down, a public resolver must not be asked. An explicit
				// zone shares its suffix with public names, which the
				// defaults can still answer.
				"no_fallback": z.DNS == model.DNSAuthoritative,
			})
		}
	}
	for _, f := range a.DNS.Forwarders {
		forwarders = append(forwarders, obj{
			"suffix":      model.Name(f.Suffix),
			"upstreams":   upstreams(f.Upstreams),
			"no_fallback": f.NoFallback,
		})
	}
	seen := map[string]bool{}
	for _, f := range forwarders {
		s := f["suffix"].(string)
		if seen[s] {
			return nil, fmt.Errorf("agent %s: suffix %s forwarded twice", name, s)
		}
		seen[s] = true
	}
	sort.SliceStable(forwarders, func(i, j int) bool {
		return forwarders[i]["suffix"].(string) < forwarders[j]["suffix"].(string)
	})

	allow := make([]string, len(a.DNS.Allow))
	for i, s := range a.DNS.Allow {
		allow[i] = model.Prefix(s)
	}

	app := obj{
		"listen": []string{"udp/" + addr, "tcp/" + addr},
		"allow":  allow,
		"zones":  zones,
	}
	if ip.Is4() {
		app["answer_ipv4"] = ip.String()
	} else {
		app["answer_ipv6"] = ip.String()
	}
	if len(forwarders) > 0 {
		app["forwarders"] = forwarders
	}
	if len(a.DNS.Upstreams) > 0 {
		app["default_upstreams"] = upstreams(a.DNS.Upstreams)
	}
	if len(a.DNS.Records) > 0 {
		var recs []obj
		for _, r := range a.DNS.Records {
			recs = append(recs, obj{"name": model.Name(r.Name), "type": strings.ToUpper(r.Type), "value": r.Value})
		}
		app["records"] = recs
	}
	return app, nil
}

func upstreams(in []model.Upstream) []obj {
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

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
