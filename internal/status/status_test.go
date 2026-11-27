package status

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nebuloss/ozone/internal/model"
	"github.com/nebuloss/ozone/internal/push"
)

// fakeAgents answers like a healthy network, except where told otherwise.
type fakeAgents struct {
	c            *model.Config
	down         map[string]bool   // admin API -> unreachable
	wrongAnswer  map[string]string // "adminAPI name" -> address answered
	deadUpstream map[string]bool   // host:port
	certNames    []string
	certExpiry   time.Time
}

func (f *fakeAgents) agentFor(api string) string {
	for n, a := range f.c.Agents {
		if a.AdminAPI == api {
			return n
		}
	}
	return ""
}

func (f *fakeAgents) Running(_ context.Context, api string) ([]byte, error) {
	if f.down[api] {
		return nil, errors.New("connection refused")
	}
	return []byte(`{"agent":"` + f.agentFor(api) + `"}`), nil
}

func (f *fakeAgents) LookupName(_ context.Context, api, name, _ string) (push.Lookup, error) {
	if f.down[api] {
		return push.Lookup{}, errors.New("connection refused")
	}
	if v, ok := f.wrongAnswer[api+" "+name]; ok {
		if v == "" {
			return push.Lookup{Rcode: "NXDOMAIN", Values: []string{}}, nil
		}
		return push.Lookup{Rcode: "NOERROR", Values: []string{v}}, nil
	}
	zone, _ := f.c.ZoneFor(name)
	return push.Lookup{Rcode: "NOERROR", Values: []string{f.c.Agents[f.c.Zones[zone].Agent].Address}}, nil
}

func (f *fakeAgents) DialFrom(_ context.Context, _ string, addr string) (push.Dial, error) {
	if f.deadUpstream[addr] {
		return push.Dial{Error: "connection refused"}, nil
	}
	return push.Dial{OK: true, Ms: 1}, nil
}

func (f *fakeAgents) ServedCertificate(_ context.Context, _ string, sni string) (push.Certificate, error) {
	covers := false
	for _, n := range f.certNames {
		if n == sni || (strings.HasPrefix(n, "*.") && strings.HasSuffix(sni, n[1:]) && !strings.Contains(strings.TrimSuffix(sni, n[1:]), ".")) {
			covers = true
		}
	}
	return push.Certificate{DNSNames: f.certNames, NotAfter: f.certExpiry, Covers: covers}, nil
}

func (f *fakeAgents) DNSStats(context.Context, string) (push.Stats, error) {
	return push.Stats{Results: []push.Count{{Key: "local", Value: 3}}}, nil
}

var now = time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)

func setup(t *testing.T) (*model.Config, *fakeAgents, *Checker) {
	t.Helper()
	f, err := os.Open("../../deploy/sites.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, err := model.Parse(f)
	if err != nil {
		t.Fatal(err)
	}
	fa := &fakeAgents{
		c:            c,
		down:         map[string]bool{},
		wrongAnswer:  map[string]string{},
		deadUpstream: map[string]bool{},
		certNames:    []string{"*.patapouf.club", "*.dev.patapouf.club", "*.dmz.patapouf.club"},
		certExpiry:   now.Add(60 * 24 * time.Hour),
	}
	k := &Checker{
		Agents: fa,
		Render: func(agent string) ([]byte, error) { return []byte(`{"agent": "` + agent + `"}`), nil },
		Public: func(_ context.Context, name string) ([]string, error) {
			if name == "cafard.patapouf.club" {
				return []string{"203.0.113.1"}, nil
			}
			return nil, errors.New("no such host")
		},
		Now: func() time.Time { return now },
	}
	return c, fa, k
}

func site(r *Report, name string) Site {
	for _, s := range r.Sites {
		if s.Name == name {
			return s
		}
	}
	return Site{}
}

func TestHealthyNetwork(t *testing.T) {
	c, _, k := setup(t)
	r := k.Run(context.Background(), c)
	// The only problem: cdn has no public record in this fake.
	if p := r.Problems(); p != 1 {
		t.Errorf("%d problems, want 1: %+v", p, r)
	}
	for _, a := range r.Agents {
		if !a.InSync || !a.Config.OK {
			t.Errorf("agent %s: %+v", a.Name, a)
		}
	}
	// The dev site is checked on dev-agent and on adm-agent, which
	// forwards the dev zone.
	fj := site(r, "forgejo.dev.patapouf.club")
	if len(fj.DNS) != 2 || !strings.HasPrefix(fj.DNS[0].Detail, "dev answers 10.0.50.1") || !strings.HasPrefix(fj.DNS[1].Detail, "adm answers 10.0.50.1") {
		t.Errorf("forgejo DNS: %+v", fj.DNS)
	}
	// vault: owner srv, seen by adm and dev.
	if v := site(r, "vault.patapouf.club"); len(v.DNS) != 3 {
		t.Errorf("vault DNS: %+v", v.DNS)
	}
	// Public sites: no agent DNS, a public record check instead.
	cf := site(r, "cafard.patapouf.club")
	if len(cf.DNS) != 0 || cf.PublicDNS == nil || !cf.PublicDNS.OK {
		t.Errorf("cafard: %+v", cf)
	}
	if cdn := site(r, "cdn.patapouf.club"); cdn.PublicDNS == nil || cdn.PublicDNS.OK || len(cdn.Upstreams) != 2 {
		t.Errorf("cdn: %+v", cdn)
	}
}

func TestProblemsReported(t *testing.T) {
	c, fa, k := setup(t)
	fa.down[c.Agents["dev"].AdminAPI] = true
	fa.wrongAnswer[c.Agents["adm"].AdminAPI+" vault.patapouf.club"] = ""
	fa.deadUpstream["10.0.10.7:8000"] = true
	fa.certNames = []string{"*.patapouf.club"}
	k.Render = func(agent string) ([]byte, error) {
		if agent == "srv" {
			return []byte(`{"agent":"srv","new":true}`), nil
		}
		return []byte(`{"agent":"` + agent + `"}`), nil
	}
	r := k.Run(context.Background(), c)

	for _, a := range r.Agents {
		switch a.Name {
		case "dev":
			if a.Config.OK || !strings.Contains(a.Config.Detail, "unreachable") {
				t.Errorf("dev: %+v", a)
			}
		case "srv":
			if a.InSync || !a.Config.OK || a.Config.Detail != "changes not pushed yet" {
				t.Errorf("srv: %+v", a)
			}
		}
	}
	v := site(r, "vault.patapouf.club")
	var advice []string
	for _, d := range v.DNS {
		if !d.OK {
			advice = append(advice, d.Detail)
		}
	}
	if strings.Join(advice, "|") != "adm: NXDOMAIN, no address (want 10.0.10.1)|dev: connection refused" {
		t.Errorf("vault DNS problems: %q", advice)
	}
	if v.Upstreams[0].OK || !strings.Contains(v.Upstreams[0].Detail, "unreachable from srv") {
		t.Errorf("vault upstream: %+v", v.Upstreams)
	}
	if fj := site(r, "forgejo.dev.patapouf.club"); fj.Certificate.OK || !strings.Contains(fj.Certificate.Detail, "doesn't cover") {
		t.Errorf("forgejo certificate: %+v", fj.Certificate)
	}
}

func TestCertificateExpiry(t *testing.T) {
	c, fa, k := setup(t)
	fa.certExpiry = now.Add(3 * 24 * time.Hour)
	r := k.Run(context.Background(), c)
	if cert := site(r, "vault.patapouf.club").Certificate; cert.OK || !strings.Contains(cert.Detail, "expires on 2026-11-30") {
		t.Errorf("soon: %+v", cert)
	}
	fa.certExpiry = now.Add(-time.Hour)
	r = k.Run(context.Background(), c)
	if cert := site(r, "vault.patapouf.club").Certificate; cert.OK || !strings.Contains(cert.Detail, "expired") {
		t.Errorf("expired: %+v", cert)
	}
}
