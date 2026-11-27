// Package status checks every agent and site through the agents' admin
// endpoints: is the agent reachable and running the rendered config, do
// the DNS names resolve where they should, which certificate is served,
// can the agent reach each upstream. Public sites are also looked up in
// public DNS, the one thing the controller can't fix itself.
package status

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"sort"
	"sync"
	"time"

	"github.com/nebuloss/ozone/internal/model"
	"github.com/nebuloss/ozone/internal/push"
)

// ExpiryWarning is how close to expiry a certificate is reported.
const ExpiryWarning = 14 * 24 * time.Hour

// Agents is what the checks need from the agents. *push.Client is one.
type Agents interface {
	Running(ctx context.Context, adminAPI string) ([]byte, error)
	LookupName(ctx context.Context, adminAPI, name, qtype string) (push.Lookup, error)
	DialFrom(ctx context.Context, adminAPI, addr string) (push.Dial, error)
	ServedCertificate(ctx context.Context, adminAPI, sni string) (push.Certificate, error)
	DNSStats(ctx context.Context, adminAPI string) (push.Stats, error)
}

// PublicLookup resolves a name in public DNS.
type PublicLookup func(ctx context.Context, name string) ([]string, error)

// Checker runs the checks.
type Checker struct {
	Agents Agents
	// Render renders an agent's config, to compare with what it runs.
	Render func(agent string) ([]byte, error)
	Public PublicLookup
	Now    func() time.Time
}

// Check is one result: OK, or a problem worth showing.
type Check struct {
	OK     bool
	Detail string
}

func ok(format string, args ...any) Check {
	return Check{OK: true, Detail: fmt.Sprintf(format, args...)}
}
func bad(format string, args ...any) Check { return Check{Detail: fmt.Sprintf(format, args...)} }

// Agent is the state of one agent.
type Agent struct {
	Name    string
	Address string
	Config  Check // reachable, and running the rendered config
	InSync  bool
	Stats   *push.Stats
}

// Site is the state of one site.
type Site struct {
	Name, Zone, Agent string
	DNS               []Check // the owner's answer, then each agent forwarding the zone
	Certificate       Check
	Upstreams         []Check
	PublicDNS         *Check // public sites only
}

// Report is a full run.
type Report struct {
	At     time.Time
	Agents []Agent
	Sites  []Site
}

// Problems counts the failed checks.
func (r *Report) Problems() int {
	n := 0
	for _, a := range r.Agents {
		if !a.Config.OK {
			n++
		}
	}
	for _, s := range r.Sites {
		for _, c := range append(append(append([]Check{}, s.DNS...), s.Upstreams...), s.Certificate) {
			if !c.OK && c.Detail != "" {
				n++
			}
		}
		if s.PublicDNS != nil && !s.PublicDNS.OK {
			n++
		}
	}
	return n
}

// Run checks everything, in parallel, within ctx.
func (k *Checker) Run(ctx context.Context, c *model.Config) *Report {
	now := time.Now
	if k.Now != nil {
		now = k.Now
	}
	r := &Report{At: now()}

	names := make([]string, 0, len(c.Agents))
	for n := range c.Agents {
		names = append(names, n)
	}
	sort.Strings(names)
	r.Agents = make([]Agent, len(names))
	r.Sites = make([]Site, len(c.Sites))

	var wg sync.WaitGroup
	for i, n := range names {
		wg.Go(func() { r.Agents[i] = k.agent(ctx, c, n) })
	}
	for i, s := range c.Sites {
		wg.Go(func() { r.Sites[i] = k.site(ctx, c, s, now()) })
	}
	wg.Wait()
	sort.Slice(r.Sites, func(i, j int) bool { return r.Sites[i].Name < r.Sites[j].Name })
	return r
}

func (k *Checker) agent(ctx context.Context, c *model.Config, name string) Agent {
	a := c.Agents[name]
	out := Agent{Name: name, Address: a.Address}
	running, err := k.Agents.Running(ctx, a.AdminAPI)
	if err != nil {
		out.Config = bad("unreachable: %v", err)
		return out
	}
	want, err := k.Render(name)
	if err != nil {
		out.Config = bad("rendering: %v", err)
		return out
	}
	same, err := push.Same(running, want)
	switch {
	case err != nil:
		out.Config = bad("running config unreadable: %v", err)
	case same:
		out.InSync = true
		out.Config = ok("running the current config")
	default:
		// Reachable and healthy; a push is pending.
		out.Config = ok("changes not pushed yet")
	}
	if a.DNS != nil {
		if st, err := k.Agents.DNSStats(ctx, a.AdminAPI); err == nil {
			out.Stats = &st
		}
	}
	return out
}

func (k *Checker) site(ctx context.Context, c *model.Config, s *model.Site, now time.Time) Site {
	z := c.Zones[s.Zone]
	owner := c.Agents[z.Agent]
	out := Site{Name: s.Name, Zone: s.Zone, Agent: z.Agent}

	if z.DNS != model.DNSNone {
		out.DNS = append(out.DNS, k.lookup(ctx, z.Agent, owner.AdminAPI, s.Name, owner.Address))
		for _, an := range sortedAgents(c) {
			a := c.Agents[an]
			if a.DNS == nil || an == z.Agent || !contains(a.DNS.ForwardZones, s.Zone) {
				continue
			}
			out.DNS = append(out.DNS, k.lookup(ctx, an, a.AdminAPI, s.Name, owner.Address))
		}
	} else if k.Public != nil {
		var pc Check
		if addrs, err := k.Public(ctx, s.Name); err != nil || len(addrs) == 0 {
			pc = bad("no public DNS record (add it in Cloudflare)")
		} else {
			pc = ok("public DNS: %v", addrs)
		}
		out.PublicDNS = &pc
	}

	cert, err := k.Agents.ServedCertificate(ctx, owner.AdminAPI, s.Name)
	switch {
	case err != nil:
		out.Certificate = bad("checking: %v", err)
	case cert.Error != "":
		out.Certificate = bad("not served: %s", cert.Error)
	case !cert.Covers:
		out.Certificate = bad("certificate doesn't cover %s (covers %v)", s.Name, cert.DNSNames)
	case cert.NotAfter.Before(now):
		out.Certificate = bad("expired on %s", cert.NotAfter.Format(time.DateOnly))
	case cert.NotAfter.Sub(now) < ExpiryWarning:
		out.Certificate = bad("expires on %s", cert.NotAfter.Format(time.DateOnly))
	default:
		out.Certificate = ok("valid until %s", cert.NotAfter.Format(time.DateOnly))
	}

	for _, u := range []string{s.Upstream, s.WebsocketUpstream} {
		if u == "" {
			continue
		}
		addr := hostPort(u)
		d, err := k.Agents.DialFrom(ctx, owner.AdminAPI, addr)
		switch {
		case err != nil:
			out.Upstreams = append(out.Upstreams, bad("%s: checking: %v", addr, err))
		case !d.OK:
			out.Upstreams = append(out.Upstreams, bad("%s unreachable from %s: %s", addr, z.Agent, d.Error))
		default:
			out.Upstreams = append(out.Upstreams, ok("%s reachable (%d ms)", addr, d.Ms))
		}
	}
	return out
}

// lookup asks agent's DNS for name and expects want.
func (k *Checker) lookup(ctx context.Context, agent, adminAPI, name, want string) Check {
	qtype := "A"
	if ip, err := netip.ParseAddr(want); err == nil && ip.Is6() {
		qtype = "AAAA"
	}
	ans, err := k.Agents.LookupName(ctx, adminAPI, name, qtype)
	if err != nil {
		return bad("%s: %v", agent, err)
	}
	for _, v := range ans.Values {
		if v == want {
			return ok("%s answers %s", agent, want)
		}
	}
	if len(ans.Values) == 0 {
		return bad("%s: %s, no address (want %s)", agent, ans.Rcode, want)
	}
	return bad("%s answers %v, want %s", agent, ans.Values, want)
}

func hostPort(upstream string) string {
	u, _ := url.Parse(upstream) // validated by the model
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return net.JoinHostPort(u.Hostname(), port)
}

func sortedAgents(c *model.Config) []string {
	out := make([]string, 0, len(c.Agents))
	for n := range c.Agents {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// CloudflarePublic looks names up through 1.1.1.1, as the internet sees
// them.
func CloudflarePublic(ctx context.Context, name string) ([]string, error) {
	r := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, "1.1.1.1:53")
		},
	}
	return r.LookupHost(ctx, name)
}
