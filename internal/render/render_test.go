package render

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"flag"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	_ "github.com/caddyserver/caddy/v2/modules/standard"

	_ "github.com/nebuloss/ozone/caddy/accesslog"
	_ "github.com/nebuloss/ozone/caddy/agentapi"
	_ "github.com/nebuloss/ozone/caddy/certwatch"
	_ "github.com/nebuloss/ozone/caddy/zonedns"
	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/store"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/")

var examples = []string{"adm", "dmz-adm", "dmz", "dev", "srv"}

func load(t *testing.T, name string) *agentcfg.Config {
	t.Helper()
	c, err := agentcfg.Seed(filepath.Join("../../deploy/agents", name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func renderJSON(t *testing.T, c *agentcfg.Config) (string, map[string]any) {
	t.Helper()
	raw, err := Agent(c)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return string(raw), m
}

func TestGolden(t *testing.T) {
	for _, name := range examples {
		t.Run(name, func(t *testing.T) {
			got, err := Agent(load(t, name))
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, '\n')
			golden := filepath.Join("testdata", name+".json")
			if *update {
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("%v (run go test ./internal/render -update)", err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("%s differs from the rendered config; review, then rerun with -update\n%s", golden, got)
			}
		})
	}
}

func TestDeterministic(t *testing.T) {
	c := load(t, "adm")
	first, _ := Agent(c)
	for range 20 {
		again, _ := Agent(c)
		if !bytes.Equal(first, again) {
			t.Fatal("rendering is not deterministic")
		}
	}
}

// TestCaddyAcceptsConfigs provisions every rendered config with Caddy's
// own validation, against a real certificate pair.
func TestCaddyAcceptsConfigs(t *testing.T) {
	certs := t.TempDir()
	writeCertPair(t, certs)
	for _, name := range examples {
		t.Run(name, func(t *testing.T) {
			c := load(t, name)
			for _, x := range c.Certificates {
				x.Cert, x.Key = filepath.Join(certs, "fullchain.pem"), filepath.Join(certs, "privkey.pem")
			}
			raw, err := Agent(c)
			if err != nil {
				t.Fatal(err)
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
		})
	}
}

func TestContent(t *testing.T) {
	has := func(name, needle string) bool {
		raw, _ := renderJSON(t, load(t, name))
		return strings.Contains(raw, needle)
	}
	// Sites are served on the agent's own address only.
	if !has("adm", `"10.0.0.4:443"`) || has("adm", `":443"`+"\n") {
		t.Error("adm https not bound to its address")
	}
	// adm answers DNS on adm-dns's address, with its names pointing at 10.0.0.4.
	_, adm := renderJSON(t, load(t, "adm"))
	dns := adm["apps"].(map[string]any)["zonedns"].(map[string]any)
	if l := dns["listen"].([]any); len(l) != 2 || l[0] != "udp/10.0.0.9:53" || l[1] != "tcp/10.0.0.9:53" {
		t.Errorf("adm dns listen: %v", l)
	}
	if dns["answer_ipv4"] != "10.0.0.4" {
		t.Errorf("adm answers %v", dns["answer_ipv4"])
	}
	nf := map[string]bool{}
	var order []string
	for _, f := range dns["servers"].([]any) {
		f := f.(map[string]any)
		order = append(order, f["name"].(string))
		names, _ := f["names"].([]any)
		for _, n := range names {
			nf[n.(string)] = f["no_fallback"] == true
		}
	}
	if !nf["dev.patapouf.club"] || !nf["dmz.patapouf.club"] || nf["patapouf.club"] || !nf["zeetim.com"] || !nf["insia.net"] {
		t.Errorf("adm servers: %v", nf)
	}
	// The defaults first, in their order.
	if strings.Join(order[:2], ",") != "cloudflare-dns.com,dns.quad9.net" {
		t.Errorf("adm servers order: %v", order)
	}
	if !has("adm", `"hermes.insia.net"`) {
		t.Error("static record missing")
	}
	// dmz-agent: no DNS, PROXY headers from haproxy only.
	_, dmz := renderJSON(t, load(t, "dmz"))
	if _, ok := dmz["apps"].(map[string]any)["zonedns"]; ok {
		t.Error("dmz agent renders zonedns")
	}
	if !has("dmz", `"10.0.60.1/32"`) || !has("dmz", `"REJECT"`) {
		t.Error("dmz proxy_protocol missing")
	}
	if !has("dmz", `"10.0.60.4:8081"`) || !has("dmz", `"*Upgrade*"`) {
		t.Error("websocket route missing")
	}
	// srv: explicit zone, short name, self-signed upstream.
	if !has("srv", `"mode": "explicit"`) || !has("srv", `"https://vault.patapouf.club{http.request.uri}"`) ||
		!has("srv", `"insecure_skip_verify": true`) || !has("srv", `"10.0.10.7:8000"`) {
		t.Error("srv content wrong")
	}
	// dmz-adm answers only adm-agent's VPN peer and asks nobody.
	_, da := renderJSON(t, load(t, "dmz-adm"))
	dd := da["apps"].(map[string]any)["zonedns"].(map[string]any)
	if a := dd["allow"].([]any); len(a) != 1 || a[0] != "10.0.40.9/32" {
		t.Errorf("dmz-adm allow: %v", a)
	}
	if _, ok := dd["servers"]; ok {
		t.Error("dmz-adm forwards")
	}
	// The admin endpoint stays local.
	_, sm := renderJSON(t, load(t, "srv"))
	if adm := sm["admin"].(map[string]any); adm["listen"] != "localhost:2019" || adm["remote"] != nil {
		t.Errorf("admin endpoint not local only: %v", adm)
	}
}

func TestCertificatePerSite(t *testing.T) {
	c := load(t, "srv")
	c.Certificates = append(c.Certificates, &agentcfg.Certificate{Name: "imported", Cert: "/etc/ssl/imported/fullchain.pem", Key: "/etc/ssl/imported/privkey.pem"})
	c.Sites = append(c.Sites,
		&agentcfg.Site{Site: store.Site{Name: "wiki.patapouf.club", Upstream: "http://10.0.10.20", Certificate: "imported"}},
		&agentcfg.Site{Site: store.Site{Name: "plain.patapouf.club", Upstream: "http://10.0.10.21", Aliases: []string{"plain"}}},
	)
	raw, m := renderJSON(t, c)
	srv := m["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)
	pol := srv["https"].(map[string]any)["tls_connection_policies"].([]any)
	got := map[string]string{}
	for _, p := range pol {
		p := p.(map[string]any)
		tag := p["certificate_selection"].(map[string]any)["any_tag"].([]any)[0].(string)
		for _, n := range p["match"].(map[string]any)["sni"].([]any) {
			got[n.(string)] = tag
		}
	}
	if got["vault.patapouf.club"] != "ozone:home" || got["wiki.patapouf.club"] != "ozone:imported" || got["plain.patapouf.club"] != "" {
		t.Errorf("certificate per site: %v", got)
	}
	// The plain site is proxied on :80, not redirected; its alias
	// redirects to http.
	if !strings.Contains(raw, `"http://plain.patapouf.club{http.request.uri}"`) {
		t.Error("alias of a plain site doesn't redirect to http")
	}
	httpRoutes, _ := json.Marshal(srv["http"])
	if !strings.Contains(string(httpRoutes), `"dial":"10.0.10.21:80"`) {
		t.Error("plain site not proxied on :80")
	}
	if strings.Count(raw, `"tags"`) != 2 || !strings.Contains(raw, "/etc/ssl/imported/privkey.pem") {
		t.Error("certificates not loaded with tags")
	}
}

func TestAliases(t *testing.T) {
	c := load(t, "srv")
	c.Sites = append(c.Sites, &agentcfg.Site{Site: store.Site{
		Name: "pdf.patapouf.club", Upstream: "http://10.0.10.30", Certificate: "home",
		Aliases: []string{"pdf", "bentopdf.patapouf.club"},
	}})
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	_, m := renderJSON(t, c)
	srv := m["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)
	// redirects maps each host of a 308 route to its Location.
	redirects := func(server string) map[string]string {
		out := map[string]string{}
		for _, r := range srv[server].(map[string]any)["routes"].([]any) {
			r := r.(map[string]any)
			h := r["handle"].([]any)[0].(map[string]any)
			if h["handler"] != "static_response" {
				continue
			}
			loc := h["headers"].(map[string]any)["Location"].([]any)[0].(string)
			for _, n := range r["match"].([]any)[0].(map[string]any)["host"].([]any) {
				out[n.(string)] = loc
			}
		}
		return out
	}
	to := "https://pdf.patapouf.club{http.request.uri}"
	if h := redirects("http"); h["pdf"] != to || h["bentopdf.patapouf.club"] != to {
		t.Errorf("plain HTTP aliases: %v", h)
	}
	h := redirects("https")
	if h["bentopdf.patapouf.club"] != to {
		t.Errorf("full-name alias not answered over HTTPS: %v", h)
	}
	if _, ok := h["pdf"]; ok {
		t.Error("a single label is answered over HTTPS")
	}
	sni := map[string]bool{}
	for _, p := range srv["https"].(map[string]any)["tls_connection_policies"].([]any) {
		for _, n := range p.(map[string]any)["match"].(map[string]any)["sni"].([]any) {
			sni[n.(string)] = true
		}
	}
	if !sni["bentopdf.patapouf.club"] || sni["pdf"] {
		t.Errorf("aliases' SNI: %v", sni)
	}
}

func TestNothingHTTPS(t *testing.T) {
	c := load(t, "srv")
	c.UI = nil
	var sites []*agentcfg.Site
	for _, s := range c.Sites {
		if !s.UISite() {
			s.Certificate = ""
			sites = append(sites, s)
		}
	}
	c.Sites = sites
	c.Certificates = nil
	_, m := renderJSON(t, c)
	apps := m["apps"].(map[string]any)
	if _, ok := apps["tls"]; ok {
		t.Error("tls app without certificates")
	}
	if _, ok := apps["http"].(map[string]any)["servers"].(map[string]any)["https"]; ok {
		t.Error("https server without HTTPS sites")
	}
}

func TestHostPort(t *testing.T) {
	for in, want := range map[string]string{
		"http://10.0.0.1":       "10.0.0.1:80",
		"https://10.0.0.1":      "10.0.0.1:443",
		"http://10.0.0.1:3000/": "10.0.0.1:3000",
		"https://[2001:db8::1]": "[2001:db8::1]:443",
	} {
		if got := HostPort(in); got != want {
			t.Errorf("HostPort(%s) = %s, want %s", in, got, want)
		}
	}
}

func writeCertPair(t *testing.T, dir string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "*.patapouf.club"},
		DNSNames:     []string{"*.patapouf.club", "patapouf.club"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, typ string, b []byte) {
		if err := os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: b}), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("fullchain.pem", "CERTIFICATE", der)
	write("privkey.pem", "EC PRIVATE KEY", kder)
}

// TestAccessLog checks every server feeds the live access log, and that
// the logging section only comes with an http app.
func TestAccessLog(t *testing.T) {
	c := load(t, "srv")
	_, cfg := renderJSON(t, c)
	servers := cfg["apps"].(map[string]any)["http"].(map[string]any)["servers"].(map[string]any)
	for name, s := range servers {
		logs, _ := s.(map[string]any)["logs"].(map[string]any)
		if logs["default_logger_name"] != "ozone" {
			t.Errorf("server %s logs: %v", name, logs)
		}
	}
	if _, ok := cfg["logging"]; !ok {
		t.Error("no logging section")
	}
	c.Sites = nil
	_, cfg = renderJSON(t, c)
	logs := cfg["logging"].(map[string]any)["logs"].(map[string]any)
	if logs["ozone_access"] != nil || logs["admin"] == nil {
		t.Errorf("logging without an http app: %v", logs)
	}
}

func TestDNSRateLimit(t *testing.T) {
	c := load(t, "srv")
	for _, x := range []struct{ set, want int }{{200, 200}, {5000, 5000}, {0, -1}} {
		c.DNS.RateLimit = x.set
		_, cfg := renderJSON(t, c)
		got := cfg["apps"].(map[string]any)["zonedns"].(map[string]any)["rate_limit"]
		if got != float64(x.want) {
			t.Errorf("rate limit %d: rendered %v, want %d", x.set, got, x.want)
		}
	}
}
