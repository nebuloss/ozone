// Package agentcmd implements the agent's own commands, added to Caddy's
// command line in cmd/ozone:
//
//	ozone check   validate the configuration and render it
//	ozone apply   validate, render and load it into the running agent
//	ozone status  check what the agent actually serves
//
// The configuration is config.yaml (locked) merged with managed.yaml (the
// web UI's). Caddy is reached through its local admin endpoint only.
package agentcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/render"
	"github.com/nebuloss/ozone/internal/version"
)

// DefaultAdminListen is Caddy's admin endpoint before any config is loaded.
const DefaultAdminListen = "localhost:2019"

// ExpiryWarning is how close to expiry a certificate is reported.
const ExpiryWarning = 14 * 24 * time.Hour

// Check validates the configuration and renders it.
func Check(p agentcfg.Paths, out io.Writer) error {
	c, err := agentcfg.Load(p)
	if err != nil {
		return err
	}
	if _, err := render.Agent(c); err != nil {
		return err
	}
	dns := "no DNS"
	if c.DNS != nil {
		dns = fmt.Sprintf("DNS on %s, %d forwarder(s)", strings.Join(c.DNS.Listen, ", "), len(c.DNS.Forwarders))
	}
	fmt.Fprintf(out, "%s: agent %s at %s, %d zone(s), %d site(s), %d certificate(s), %s: valid\n", p.Config, c.Name, c.Address, len(c.Zones), len(c.Sites), len(c.Certificates), dns)
	return nil
}

// Apply validates the configuration, renders it and loads it into the
// running agent. Caddy applies it whole or keeps the running config.
func Apply(ctx context.Context, p agentcfg.Paths, out io.Writer) error {
	c, err := agentcfg.Load(p)
	if err != nil {
		return err
	}
	return ApplyConfig(ctx, c, out)
}

// ApplyConfig renders c and loads it into the running agent.
func ApplyConfig(ctx context.Context, c *agentcfg.Config, out io.Writer) error {
	cfg, err := render.Agent(c)
	if err != nil {
		return err
	}
	a := newAdmin(c.AdminListen)
	running, err := a.get(ctx, "/config/")
	if err != nil && c.AdminListen != DefaultAdminListen {
		// A freshly installed agent has no config yet and listens on
		// Caddy's default endpoint; the loaded config moves it.
		if r, err2 := newAdmin(DefaultAdminListen).get(ctx, "/config/"); err2 == nil {
			a, running, err = newAdmin(DefaultAdminListen), r, nil
		}
	}
	if err == nil {
		if same, _ := sameJSON(running, cfg); same {
			fmt.Fprintf(out, "agent %s: already running this configuration\n", c.Name)
			return nil
		}
	}
	if err := a.post(ctx, "/load", cfg); err != nil {
		return fmt.Errorf("loading the config: %w", err)
	}
	fmt.Fprintf(out, "agent %s: applied (%d site(s))\n", c.Name, len(c.Sites))
	return nil
}

// Status runs the agent's checks and prints one line per check. It
// returns the number of problems.
func Status(ctx context.Context, p agentcfg.Paths, out io.Writer, now time.Time) (int, error) {
	c, err := agentcfg.Load(p)
	if err != nil {
		return 0, err
	}
	want, err := render.Agent(c)
	if err != nil {
		return 0, err
	}
	a := newAdmin(c.AdminListen)
	fmt.Fprintf(out, "     ozone %s\n", version.String())
	problems := 0
	line := func(okay bool, format string, args ...any) {
		mark := "ok  "
		if !okay {
			mark = "FAIL"
			problems++
		}
		fmt.Fprintf(out, "%s %s\n", mark, fmt.Sprintf(format, args...))
	}

	running, err := a.get(ctx, "/config/")
	if err != nil {
		line(false, "agent %s: not running or admin endpoint unreachable: %v", c.Name, err)
		return problems, nil
	}
	if same, _ := sameJSON(running, want); same {
		line(true, "agent %s: running its configuration", c.Name)
	} else {
		line(false, "agent %s: configuration changed and isn't applied (run ozone apply)", c.Name)
	}

	qtype := "A"
	if netip.MustParseAddr(c.Address).Is6() {
		qtype = "AAAA"
	}
	https := net.JoinHostPort(c.Address, "443")
	for _, s := range c.Sites {
		if z, _ := c.ZoneOf(s.Name); z.DNS != agentcfg.DNSNone {
			var ans struct {
				Rcode  string   `json:"rcode"`
				Values []string `json:"values"`
			}
			switch err := a.getJSON(ctx, "/ozone/lookup?"+url.Values{"name": {s.Name}, "type": {qtype}}.Encode(), &ans); {
			case err != nil:
				line(false, "%s: DNS: %v", s.Name, err)
			case contains(ans.Values, c.Address):
				line(true, "%s: DNS answers %s", s.Name, c.Address)
			default:
				line(false, "%s: DNS answers %s %v, want %s", s.Name, ans.Rcode, ans.Values, c.Address)
			}
		}

		if !s.HTTPS() {
			fmt.Fprintf(out, "     %s: plain HTTP, no certificate\n", s.Name)
		} else {
			siteCert(ctx, a, line, s, https, now)
		}

		for _, u := range []string{s.Upstream, s.WebsocketUpstream} {
			if u != "" {
				dial(ctx, a, line, s.Name+": upstream", render.HostPort(u))
			}
		}
	}
	return finish(ctx, a, c, line, out, &problems)
}

// siteCert checks the certificate served for the site.
func siteCert(ctx context.Context, a *admin, line func(bool, string, ...any), s *agentcfg.Site, https string, now time.Time) {
	var cert struct {
		DNSNames []string  `json:"dns_names"`
		NotAfter time.Time `json:"not_after"`
		Covers   bool      `json:"covers"`
		Error    string    `json:"error"`
	}
	switch err := a.getJSON(ctx, "/ozone/certificate?"+url.Values{"sni": {s.Name}, "addr": {https}}.Encode(), &cert); {
	case err != nil:
		line(false, "%s: certificate: %v", s.Name, err)
	case cert.Error != "":
		line(false, "%s: certificate not served: %s", s.Name, cert.Error)
	case !cert.Covers:
		line(false, "%s: certificate doesn't cover it (covers %v)", s.Name, cert.DNSNames)
	case cert.NotAfter.Before(now):
		line(false, "%s: certificate expired on %s", s.Name, cert.NotAfter.Format(time.DateOnly))
	case cert.NotAfter.Sub(now) < ExpiryWarning:
		line(false, "%s: certificate expires on %s", s.Name, cert.NotAfter.Format(time.DateOnly))
	default:
		line(true, "%s: certificate %s valid until %s", s.Name, s.Certificate, cert.NotAfter.Format(time.DateOnly))
	}
}

func finish(ctx context.Context, a *admin, c *agentcfg.Config, line func(bool, string, ...any), out io.Writer, problems *int) (int, error) {
	if c.DNS != nil {
		for _, f := range c.DNS.Forwarders {
			for _, u := range f.Upstreams {
				dial(ctx, a, line, "forwarder "+f.Suffix, dnsTCPAddr(u))
			}
		}
		var st struct {
			Results []struct {
				Key   string
				Value uint64
			} `json:"results"`
			UpstreamFailures []struct {
				Key   string
				Value uint64
			} `json:"upstream_failures"`
		}
		if err := a.getJSON(ctx, "/ozone/stats", &st); err == nil {
			var parts []string
			for _, r := range st.Results {
				parts = append(parts, fmt.Sprintf("%s %d", r.Key, r.Value))
			}
			for _, r := range st.UpstreamFailures {
				parts = append(parts, fmt.Sprintf("failures %s %d", r.Key, r.Value))
			}
			if len(parts) == 0 {
				parts = []string{"none yet"}
			}
			fmt.Fprintf(out, "     DNS queries since start: %s\n", strings.Join(parts, ", "))
		}
	}
	fmt.Fprintf(out, "%d problem(s)\n", *problems)
	return *problems, nil
}

func dial(ctx context.Context, a *admin, line func(bool, string, ...any), what, addr string) {
	var d struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		Ms    int64  `json:"ms"`
	}
	switch err := a.getJSON(ctx, "/ozone/dial?"+url.Values{"addr": {addr}}.Encode(), &d); {
	case err != nil:
		line(false, "%s %s: %v", what, addr, err)
	case !d.OK:
		line(false, "%s %s unreachable: %s", what, addr, d.Error)
	default:
		line(true, "%s %s reachable (%d ms)", what, addr, d.Ms)
	}
}

// dnsTCPAddr is the TCP address of a DNS upstream, port 53 (853 for tls)
// unless given.
func dnsTCPAddr(u agentcfg.Upstream) string {
	if _, _, err := net.SplitHostPort(u.Addr); err == nil {
		return u.Addr
	}
	port := "53"
	if strings.EqualFold(u.Proto, "tls") {
		port = "853"
	}
	return net.JoinHostPort(strings.Trim(u.Addr, "[]"), port)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func sameJSON(a, b []byte) (bool, error) {
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		return false, err
	}
	return reflect.DeepEqual(va, vb), nil
}

// admin talks to Caddy's local admin endpoint.
type admin struct {
	base   string
	client *http.Client
}

func newAdmin(listen string) *admin {
	return &admin{base: "http://" + listen, client: &http.Client{Timeout: 30 * time.Second}}
}

func (a *admin) do(req *http.Request) ([]byte, error) {
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(body))
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return nil, errors.New(msg)
	}
	return body, nil
}

func (a *admin) get(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.base+path, nil)
	if err != nil {
		return nil, err
	}
	return a.do(req)
}

func (a *admin) getJSON(ctx context.Context, path string, out any) error {
	body, err := a.get(ctx, path)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, out)
}

func (a *admin) post(ctx context.Context, path string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	_, err = a.do(req)
	return err
}
