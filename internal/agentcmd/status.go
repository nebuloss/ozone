package agentcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/render"
	"github.com/nebuloss/ozone/internal/store"
	"github.com/nebuloss/ozone/internal/version"
)

// ExpiryWarning is how close to expiry a certificate is reported.
const ExpiryWarning = 14 * 24 * time.Hour

// Check states.
const (
	OK   = "ok"
	Fail = "fail"
	Info = "info"
)

// Result is one line of the status report.
type Result struct {
	State   string // OK, Fail or Info
	Subject string // the agent, a site, "server <name>" (a DNS server), or "DNS"
	Detail  string
}

// ServerSubject is the subject of a DNS server's checks.
func ServerSubject(name string) string { return "server " + name }

// Line is the check as `ozone status` prints it.
func (c Result) Line() string {
	mark := map[string]string{OK: "ok  ", Fail: "FAIL", Info: "    "}[c.State]
	sep := ": "
	if strings.HasPrefix(c.Subject, "server ") {
		sep = " "
	}
	return mark + " " + c.Subject + sep + c.Detail
}

// Report is what the status checks found.
type Report struct {
	Version  string
	Checks   []Result
	Problems int
}

func (r *Report) add(state, subject, format string, args ...any) {
	r.Checks = append(r.Checks, Result{State: state, Subject: subject, Detail: fmt.Sprintf(format, args...)})
	if state == Fail {
		r.Problems++
	}
}

func (r *Report) check(okay bool, subject, format string, args ...any) {
	state := OK
	if !okay {
		state = Fail
	}
	r.add(state, subject, format, args...)
}

// Status runs the agent's checks and prints one line per check. It
// returns the number of problems.
func Status(ctx context.Context, path string, out io.Writer, now time.Time) (int, error) {
	r, err := StatusReport(ctx, path, now)
	if err != nil {
		return 0, err
	}
	fmt.Fprintf(out, "     ozone %s\n", r.Version)
	for _, c := range r.Checks {
		fmt.Fprintln(out, c.Line())
	}
	fmt.Fprintf(out, "%d problem(s)\n", r.Problems)
	return r.Problems, nil
}

// StatusReport loads the configuration and runs the agent's checks.
func StatusReport(ctx context.Context, path string, now time.Time) (*Report, error) {
	c, err := agentcfg.Load(path)
	if err != nil {
		return nil, err
	}
	return StatusConfig(ctx, c, now)
}

// StatusConfig runs the agent's checks against configuration c.
func StatusConfig(ctx context.Context, c *agentcfg.Config, now time.Time) (*Report, error) {
	want, skipped, err := Render(c)
	if err != nil {
		return nil, err
	}
	a := newAdmin(c.AdminListen)
	r := &Report{Version: version.String()}
	agent := "agent " + c.Name
	// A certificate left out of the config: said once, with the sites it
	// takes HTTPS from, before the agent is even asked.
	for _, x := range c.Certificates {
		if err, ok := skipped[x.Name]; ok {
			r.check(false, "certificate "+x.Name, "%s; not loaded, so HTTPS is off for %s (restore the files, then run ozone apply)", err, sitesOf(c, x.Name))
		}
	}

	// What doesn't need the agent: its database, and the web UI.
	checkDatabase(ctx, r, c)
	checkUI(ctx, r, c)

	running, err := a.get(ctx, "/config/")
	if err != nil {
		r.check(false, agent, "not running or admin endpoint unreachable: %v", err)
		return r, nil
	}
	if same, _ := sameJSON(running, want); same {
		r.check(true, agent, "running its configuration")
	} else {
		r.check(false, agent, "configuration changed and isn't applied (run ozone apply)")
	}

	qtype := "A"
	if netip.MustParseAddr(c.Address).Is6() {
		qtype = "AAAA"
	}
	https := net.JoinHostPort(c.Address, "443")

	// One job per site and per DNS server upstream, run at once: a dead
	// upstream costs its timeout once, not once per line. The results are
	// merged in the configuration's order, so the report reads the same
	// every time.
	jobs := []func(*Report){func(r *Report) { checkCertWatch(ctx, a, r) }}
	for _, s := range c.Sites {
		jobs = append(jobs, func(r *Report) {
			lookup := func(name string) {
				if z, _ := c.ZoneOf(name); c.DNS == nil || z.DNS == agentcfg.DNSNone {
					return
				}
				var ans struct {
					Rcode  string   `json:"rcode"`
					Values []string `json:"values"`
				}
				switch err := a.getJSON(ctx, "/ozone/lookup?"+url.Values{"name": {name}, "type": {qtype}}.Encode(), &ans); {
				case err != nil:
					r.check(false, name, "DNS: %v", err)
				case contains(ans.Values, c.Address):
					r.check(true, name, "DNS answers %s", c.Address)
				default:
					r.check(false, name, "DNS answers %s %v, want %s", ans.Rcode, ans.Values, c.Address)
				}
			}
			lookup(s.Name)
			_, unloaded := skipped[s.Certificate]
			switch {
			case !s.HTTPS():
				r.add(Info, s.Name, "plain HTTP, no certificate")
			case unloaded:
				r.check(false, s.Name, "certificate %s can't be loaded: not served over HTTPS", s.Certificate)
			default:
				siteCert(ctx, a, r, s, s.Name, https, now)
			}
			// Full-name aliases: their record, and their certificate on an
			// HTTPS site. A single label has neither.
			for _, al := range s.Aliases {
				if agentcfg.IsLabel(al) {
					r.add(Info, s.Name, "alias http://%s/ (plain HTTP only)", al)
					continue
				}
				lookup(al)
				if s.HTTPS() && !unloaded {
					siteCert(ctx, a, r, s, al, https, now)
				}
			}
			for _, u := range []string{s.Upstream, s.WebsocketUpstream} {
				if u != "" {
					dial(ctx, a, r, s.Name, "upstream ", render.HostPort(u))
				}
			}
			for _, k := range s.HealthChecks {
				status, err := Probe(ctx, c, s, k.Path)
				r.check(CheckPassed(k, status, err), s.Name, "health check %s", CheckLine(k, status, err))
			}
		})
	}
	if c.DNS != nil {
		for _, x := range c.DNS.Servers {
			for _, u := range x.Upstreams {
				jobs = append(jobs, func(r *Report) {
					askUpstream(ctx, a, r, x, u)
				})
			}
		}
	}
	parts := make([]Report, len(jobs))
	var wg sync.WaitGroup
	limit := make(chan struct{}, 16)
	for i, job := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			limit <- struct{}{}
			defer func() { <-limit }()
			job(&parts[i])
		}()
	}
	wg.Wait()
	for _, part := range parts {
		r.Checks = append(r.Checks, part.Checks...)
		r.Problems += part.Problems
	}

	if c.DNS != nil {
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
			for _, x := range st.Results {
				parts = append(parts, fmt.Sprintf("%s %d", x.Key, x.Value))
			}
			for _, x := range st.UpstreamFailures {
				parts = append(parts, fmt.Sprintf("failures %s %d", x.Key, x.Value))
			}
			if len(parts) == 0 {
				parts = []string{"none yet"}
			}
			r.add(Info, "DNS queries since start", "%s", strings.Join(parts, ", "))
		}
	}
	return r, nil
}

// siteCert checks the certificate served for name, the site's or an
// alias.
func siteCert(ctx context.Context, a *admin, r *Report, s *agentcfg.Site, name, https string, now time.Time) {
	var cert struct {
		DNSNames []string  `json:"dns_names"`
		NotAfter time.Time `json:"not_after"`
		Covers   bool      `json:"covers"`
		Error    string    `json:"error"`
	}
	switch err := a.getJSON(ctx, "/ozone/certificate?"+url.Values{"sni": {name}, "addr": {https}}.Encode(), &cert); {
	case err != nil:
		r.check(false, name, "certificate: %v", err)
	case cert.Error != "":
		r.check(false, name, "certificate not served: %s", cert.Error)
	case !cert.Covers:
		r.check(false, name, "certificate doesn't cover it (covers %v)", cert.DNSNames)
	case cert.NotAfter.Before(now):
		r.check(false, name, "certificate expired on %s", cert.NotAfter.Format(time.DateOnly))
	case cert.NotAfter.Sub(now) < ExpiryWarning:
		r.check(false, name, "certificate expires on %s", cert.NotAfter.Format(time.DateOnly))
	default:
		r.check(true, name, "certificate %s valid until %s", s.Certificate, cert.NotAfter.Format(time.DateOnly))
	}
}

func dial(ctx context.Context, a *admin, r *Report, subject, what, addr string) {
	var d struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		Ms    int64  `json:"ms"`
	}
	switch err := a.getJSON(ctx, "/ozone/dial?"+url.Values{"addr": {addr}}.Encode(), &d); {
	case err != nil:
		r.check(false, subject, "%s%s: %v", what, addr, err)
	case !d.OK:
		r.check(false, subject, "%s%s unreachable: %s", what, addr, d.Error)
	default:
		r.check(true, subject, "%s%s reachable (%d ms)", what, addr, d.Ms)
	}
}

// askUpstream asks one upstream of DNS server x a real query, from the
// agent, over the upstream's own protocol (UDP, TCP or TLS). Opening a TCP
// connection said nothing of a UDP-only server, nor of one that refuses
// the agent's queries.
func askUpstream(ctx context.Context, a *admin, r *Report, x agentcfg.Server, u agentcfg.Upstream) {
	subject, up := ServerSubject(x.Name), upstreamURL(u)
	name, qtype := probeQuestion(x)
	var ans Answer
	q := url.Values{"server": {x.Name}, "upstream": {up}, "name": {name}, "type": {qtype}}
	switch err := a.getJSON(ctx, "/ozone/lookup?"+q.Encode(), &ans); {
	case err != nil:
		r.check(false, subject, "%s: %v", up, err)
	case ans.Error != "":
		r.check(false, subject, "%s doesn't answer %s %s: %s", up, name, qtype, ans.Error)
	default:
		// NXDOMAIN is still the server answering; SERVFAIL and REFUSED
		// are what makes the agent try the next one.
		okay := ans.Rcode == "NOERROR" || ans.Rcode == "NXDOMAIN"
		r.check(okay, subject, "%s answers %s for %s %s (%d ms)", up, ans.Rcode, name, qtype, ans.Ms)
	}
}

// probeQuestion is what a DNS server's check asks: the SOA of its first
// name, since a server for private names may refuse any other, or, for a
// default server, the root's NS, which every resolver answers.
func probeQuestion(x agentcfg.Server) (name, qtype string) {
	if len(x.Names) > 0 {
		return x.Names[0], "SOA"
	}
	return ".", "NS"
}

// upstreamURL names a DNS upstream as zonedns does: proto://host:port,
// port 53 (853 for tls) unless given, udp unless said.
func upstreamURL(u agentcfg.Upstream) string {
	proto := strings.ToLower(u.Proto)
	if proto == "" {
		proto = "udp"
	}
	addr := u.Addr
	if _, _, err := net.SplitHostPort(addr); err != nil {
		port := "53"
		if proto == "tls" {
			port = "853"
		}
		addr = net.JoinHostPort(strings.Trim(addr, "[]"), port)
	}
	return proto + "://" + addr
}

// checkDatabase opens the database as check and apply do (read-only, at
// this build's schema) and has SQLite check its pages.
func checkDatabase(ctx context.Context, r *Report, c *agentcfg.Config) {
	s, err := store.OpenReadOnly(ctx, c.Database)
	switch {
	case errors.Is(err, store.ErrNoDatabase):
		r.add(Info, "database", "%s doesn't exist yet (ozone import or the web UI creates it)", c.Database)
		return
	case err != nil:
		r.check(false, "database", "%v", err)
		return
	}
	defer s.Close()
	if err := s.QuickCheck(ctx); err != nil {
		r.check(false, "database", "%s: %v", c.Database, err)
		return
	}
	r.check(true, "database", "%s, schema %d, quick_check ok", c.Database, store.SchemaVersion())
}

// uiTimeout bounds the web UI's check.
const uiTimeout = 5 * time.Second

// checkUI asks the web UI for its session where it listens (ui.listen,
// or the default for its stage): any answer of its own, logged in or
// not, says it is up. Without a ui section it isn't checked.
func checkUI(ctx context.Context, r *Report, c *agentcfg.Config) {
	if c.UI == nil {
		r.add(Info, "web UI", "no ui section in config.yaml: not checked")
		return
	}
	addr := uiProbeAddr(c.UIListen())
	ctx, cancel := context.WithTimeout(ctx, uiTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/api/session", nil)
	if err != nil {
		r.check(false, "web UI", "%v", err)
		return
	}
	start := time.Now()
	resp, err := (&http.Client{Transport: transportFor(addr)}).Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		r.check(false, "web UI", "%s doesn't answer: %v", addr, err)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	ms := time.Since(start).Milliseconds()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusUnauthorized:
		r.check(true, "web UI", "answers on %s (%d ms)", addr, ms)
	default:
		r.check(false, "web UI", "%s answers HTTP %d", addr, resp.StatusCode)
	}
}

// uiProbeAddr is where to reach a UI listening on listen: through
// loopback when it listens on every address.
func uiProbeAddr(listen string) string {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	ip, err := netip.ParseAddr(host)
	switch {
	case host == "" || (err == nil && ip.IsUnspecified() && ip.Is4()):
		host = "127.0.0.1"
	case err == nil && ip.IsUnspecified():
		host = "::1"
	}
	return net.JoinHostPort(host, port)
}

// checkCertWatch reports certwatch's last reload, and the error that
// keeps a renewed certificate from being served. An agent without
// certificates has no certwatch (404): nothing to say.
func checkCertWatch(ctx context.Context, a *admin, r *Report) {
	var w struct {
		Files      int       `json:"files"`
		Reloads    int       `json:"reloads"`
		LastReload time.Time `json:"last_reload"`
		Error      string    `json:"error"`
		ErrorAt    time.Time `json:"error_at"`
	}
	err := a.getJSON(ctx, "/ozone/certwatch", &w)
	var he *HTTPError
	switch {
	case errors.As(err, &he) && he.Status == http.StatusNotFound:
	case err != nil:
		r.check(false, "certwatch", "%v", err)
	case w.Error != "":
		r.check(false, "certwatch", "renewed certificates not served since %s: %s (tried again every minute)", w.ErrorAt.UTC().Format(timeUTC), w.Error)
	case w.Reloads > 0:
		r.check(true, "certwatch", "watching %d file(s), %d reload(s) after a renewal, the last at %s", w.Files, w.Reloads, w.LastReload.UTC().Format(timeUTC))
	default:
		r.check(true, "certwatch", "watching %d file(s), no renewal since the agent started", w.Files)
	}
}

const timeUTC = "2006-01-02 15:04 UTC"

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
