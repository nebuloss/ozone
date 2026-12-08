package render

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/caddyserver/caddy/v2"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/store"
)

// placeholder finds what Caddy could take for a placeholder.
var placeholder = regexp.MustCompile(`\{[^{}]*\}`)

// ownPlaceholders are the placeholders render writes itself. Regular
// expression counts ({0,2}) are in patterns, which Caddy doesn't replace.
var ownPlaceholders = map[string]bool{"{http.request.uri}": true, "{http.request.host}": true, "{http.request.uri.query}": true}

// foreignPlaceholders lists every {...} of the rendered config that render
// didn't write itself, in keys and values alike.
func foreignPlaceholders(raw []byte) []string {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		panic(err)
	}
	var out []string
	check := func(s string) {
		for _, m := range placeholder.FindAllString(s, -1) {
			if !ownPlaceholders[m] && !regexp.MustCompile(`^\{\d+(,\d*)?\}$`).MatchString(m) {
				out = append(out, m)
			}
		}
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case string:
			check(v)
		case []any:
			for _, x := range v {
				walk(x)
			}
		case map[string]any:
			for k, x := range v {
				check(k)
				walk(x)
			}
		}
	}
	walk(v)
	return out
}

// TestNoForeignPlaceholders: every value an operator types (redirects,
// upstreams, names, aliases, certificate paths, DNS) reaches the Caddy
// config, and Caddy replaces placeholders in many of those fields
// ({file.*} in a Location header sends the file). Validation refuses a
// brace in them, so a configuration that validates renders only render's
// own placeholders.
func TestNoForeignPlaceholders(t *testing.T) {
	full := func(t *testing.T) *agentcfg.Config {
		c := load(t, "dmz")
		c.Sites[0].Aliases = []string{"short"}
		c.Sites[0].Redirects = []store.Redirect{{Path: "/old", To: "https://example.org/new?a=1"}, {Path: "/x", To: "/y", Code: 308}}
		c.Sites[0].BlockExploits = true
		return c
	}
	for _, name := range examples {
		raw, err := Agent(load(t, name))
		if err != nil {
			t.Fatal(err)
		}
		if got := foreignPlaceholders(raw); len(got) > 0 {
			t.Errorf("%s renders placeholders it didn't mean: %v", name, got)
		}
	}
	c := full(t)
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	raw, err := Agent(c)
	if err != nil {
		t.Fatal(err)
	}
	if got := foreignPlaceholders(raw); len(got) > 0 {
		t.Errorf("renders placeholders it didn't mean: %v", got)
	}

	// Each injection is refused before it is rendered; those a URL parser
	// doesn't stop would reach the rendered config.
	for _, x := range []struct {
		what    string
		renders bool // the value reaches the Caddy config as it is
		inject  func(c *agentcfg.Config)
	}{
		{"redirect target", true, func(c *agentcfg.Config) { c.Sites[0].Redirects[0].To = "/{file./etc/shadow}" }},
		{"redirect URL", true, func(c *agentcfg.Config) { c.Sites[0].Redirects[0].To = "https://example.org/{env.HOME}" }},
		{"redirect path", true, func(c *agentcfg.Config) { c.Sites[0].Redirects[0].Path = "/{env.HOME}" }},
		{"certificate", true, func(c *agentcfg.Config) { c.Certificates[0].Key = "/certs/{env.X}.pem" }},
		// An upstream is parsed as a URL, which refuses a brace in a
		// host or port; refused by name all the same.
		{"upstream", false, func(c *agentcfg.Config) { c.Sites[0].Upstream = "http://10.0.60.4:{env.PORT}" }},
		{"websocket upstream", false, func(c *agentcfg.Config) { c.Sites[1].WebsocketUpstream = "http://{env.HOST}:80" }},
	} {
		c := full(t)
		x.inject(c)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "placeholder") {
			t.Errorf("%s: validation lets the placeholder through: %v", x.what, err)
		}
		if !x.renders {
			continue
		}
		raw, err := Agent(c)
		if err != nil {
			t.Fatal(err)
		}
		if len(foreignPlaceholders(raw)) == 0 {
			t.Errorf("%s: the injection doesn't reach the rendered config; the test misses it", x.what)
		}
	}
}

// TestSkippedCertificate: a certificate whose files can't be loaded is
// left out, with the HTTPS side of its sites; everything else, DNS
// included, renders as before, and Caddy accepts the result.
func TestSkippedCertificate(t *testing.T) {
	certs := t.TempDir()
	writeCertPair(t, certs)
	c := load(t, "srv")
	for _, x := range c.Certificates {
		x.Cert, x.Key = filepath.Join(certs, "fullchain.pem"), filepath.Join(certs, "privkey.pem")
	}
	c.Certificates = append(c.Certificates, &agentcfg.Certificate{Name: "gone", Cert: "/nonexistent/fullchain.pem", Key: "/nonexistent/privkey.pem"})
	c.Sites = append(c.Sites, &agentcfg.Site{Site: store.Site{
		Name: "wiki.patapouf.club", Upstream: "http://10.0.10.20", Certificate: "gone",
		Aliases: []string{"wiki", "old-wiki.patapouf.club"},
	}})
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	full, _ := Agent(c)
	raw, err := AgentWithout(c, map[string]bool{"gone": true})
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if strings.Contains(s, "/nonexistent/") || strings.Contains(s, "ozone:gone") {
		t.Error("the skipped certificate is still loaded or watched")
	}
	var m map[string]any
	json.Unmarshal(raw, &m)
	servers := m["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)
	hosts := func(server string) map[string]string { // host -> handler of its route
		out := map[string]string{}
		for _, r := range servers[server].(map[string]any)["routes"].([]any) {
			r := r.(map[string]any)
			h := r["handle"].([]any)[0].(map[string]any)["handler"].(string)
			for _, n := range r["match"].([]any)[0].(map[string]any)["host"].([]any) {
				out[n.(string)] = h
			}
		}
		return out
	}
	https, plain := hosts("https"), hosts("http")
	if _, ok := https["wiki.patapouf.club"]; ok {
		t.Error("a site without its certificate is still routed on :443")
	}
	if _, ok := https["old-wiki.patapouf.club"]; ok {
		t.Error("an alias without its certificate is still routed on :443")
	}
	// Never served in clear: :80 only redirects it, which also keeps its
	// DNS name (zonedns answers the http app's hosts).
	if plain["wiki.patapouf.club"] != "static_response" || plain["old-wiki.patapouf.club"] != "static_response" || plain["wiki"] != "static_response" {
		t.Errorf("plain HTTP for the skipped site: %v", plain)
	}
	if !strings.Contains(s, `"https://wiki.patapouf.club{http.request.uri}"`) {
		t.Error("the aliases no longer redirect to https")
	}
	if https["vault.patapouf.club"] != "subroute" {
		t.Errorf("the other sites lost HTTPS: %v", https)
	}
	if m["apps"].(map[string]any)["zonedns"] == nil {
		t.Error("DNS left out")
	}
	// Without the skip, the same configuration loads the missing files.
	if !strings.Contains(string(full), "/nonexistent/privkey.pem") {
		t.Error("Agent skips by itself")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var cfg caddy.Config
	if err := dec.Decode(&cfg); err != nil {
		t.Fatal(err)
	}
	if err := caddy.Validate(&cfg); err != nil {
		t.Fatalf("caddy rejects the config: %v", err)
	}

	// Every certificate skipped: no tls app, no :443 at all (a server
	// without TLS policies would serve HTTPS sites in clear on 443).
	all := map[string]bool{}
	for _, x := range c.Certificates {
		all[x.Name] = true
	}
	raw, _ = AgentWithout(c, all)
	json.Unmarshal(raw, &m)
	apps := m["apps"].(map[string]any)
	if apps["tls"] != nil || apps["certwatch"] != nil {
		t.Error("tls or certwatch without certificates")
	}
	if _, ok := apps["http"].(map[string]any)["servers"].(map[string]any)["https"]; ok {
		t.Error("an https server without certificates")
	}
}
