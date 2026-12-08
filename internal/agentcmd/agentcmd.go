// Package agentcmd implements the agent's own commands, added to Caddy's
// command line in cmd/ozone:
//
//	ozone check   validate the configuration and render it
//	ozone apply   validate, render and load it into the running agent
//	ozone status  check what the agent actually serves
//	ozone import  move config.yaml's zones, dns and sites into the database
//
// The configuration is config.yaml (what provisioning owns) and the
// database the web UI edits; check, apply and status only read them.
// Caddy is reached through its local admin endpoint only.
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
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/render"
	"github.com/nebuloss/ozone/internal/store"
	"github.com/nebuloss/ozone/internal/version"
)

// DefaultAdminListen is Caddy's admin endpoint before any config is loaded.
const DefaultAdminListen = "localhost:2019"

// ExpiryWarning is how close to expiry a certificate is reported.
const ExpiryWarning = 14 * 24 * time.Hour

// Check validates the configuration and renders it.
func Check(path string, out io.Writer) error {
	c, err := agentcfg.Load(path)
	if err != nil {
		return err
	}
	if _, err := render.Agent(c); err != nil {
		return err
	}
	dns := "no DNS"
	if c.DNS != nil {
		dns = fmt.Sprintf("DNS on %s, %d DNS server(s), %d record(s)", strings.Join(c.DNS.Listen, ", "), len(c.DNS.Servers), len(c.Records))
	}
	fmt.Fprintf(out, "%s + %s: agent %s at %s, %d zone(s), %d site(s), %d certificate(s), %s: valid\n",
		path, c.Database, c.Name, c.Address, len(c.Zones), len(c.Sites), len(c.Certificates), dns)
	return nil
}

// Apply validates the configuration, renders it and loads it into the
// running agent. Caddy applies it whole or keeps the running config.
func Apply(ctx context.Context, path string, out io.Writer) error {
	c, err := agentcfg.Load(path)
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

// Import moves config.yaml's legacy sections (zones, dns, sites,
// proxy_protocol) into the database it names, then removes them from the
// file, keeping the rest of it as written. The database must hold no
// configuration yet, or exactly that one (an import cut short is run
// again). Nothing is written unless the merged configuration validates.
func Import(ctx context.Context, path string, out io.Writer) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	f, err := agentcfg.LoadFile(path)
	if err != nil {
		return err
	}
	sections := f.Legacy.Sections()
	if len(sections) == 0 {
		fmt.Fprintf(out, "%s has no zones, dns, sites or proxy_protocol: nothing to import\n", path)
		return importAccount(ctx, f, out)
	}
	d := f.Legacy.Data()
	if err := agentcfg.Merge(f, d).Validate(); err != nil {
		return fmt.Errorf("%s doesn't validate, nothing imported:\n%w", path, err)
	}
	s, err := store.Open(ctx, f.DatabasePath())
	if err != nil {
		return err
	}
	defer s.Close()
	cur, err := s.Data(ctx)
	if err != nil {
		return err
	}
	switch {
	case cur.Empty():
		if err := s.Update(ctx, func(tx *store.Tx) error { return tx.Import(ctx, d) }); err != nil {
			return fmt.Errorf("importing into %s: %w", s.Path(), err)
		}
		fmt.Fprintf(out, "imported into %s: %d zone(s), %d DNS server(s), %d record(s) in %d group(s), %d site(s)\n",
			s.Path(), len(d.Zones), len(d.Servers), len(d.Records), len(d.Groups), len(d.Sites))
		for _, x := range d.Servers {
			what := "default, position " + strconv.Itoa(x.Position+1)
			if len(x.Names) > 0 {
				what = strings.Join(x.Names, ", ")
			}
			fmt.Fprintf(out, "  DNS server %q: %s (rename it in the web UI)\n", x.Name, what)
		}
	case agentcfg.SameData(cur, d):
		fmt.Fprintf(out, "%s already holds this configuration\n", s.Path())
	default:
		return fmt.Errorf("%s already holds a different configuration: nothing imported (remove %s from %s by hand if the database is right)",
			s.Path(), strings.Join(sections, ", "), path)
	}
	stripped, err := agentcfg.StripLegacy(raw)
	if err != nil {
		return err
	}
	if err := agentcfg.WriteFile(path, stripped); err != nil {
		return fmt.Errorf("the database has the configuration, but %s can't be rewritten (remove %s from it by hand): %w", path, strings.Join(sections, ", "), err)
	}
	fmt.Fprintf(out, "removed %s from %s; next: ozone apply\n", strings.Join(sections, ", "), path)
	return importAccount(ctx, f, out)
}

// PasswordFile is where the web UI's account was before the database:
// ui.passwd next to config.yaml, "user:argon2id-hash".
const PasswordFile = "ui.passwd"

// importAccount moves ui.passwd into the database, when the database has
// no account yet: the same argon2id hash, so the same password. The file
// is removed once the database has it.
func importAccount(ctx context.Context, f *agentcfg.File, out io.Writer) error {
	path := filepath.Join(filepath.Dir(f.Path()), PasswordFile)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	user, hash, ok := strings.Cut(strings.TrimSpace(string(data)), ":")
	if !ok || !strings.HasPrefix(hash, "$argon2id$") {
		return fmt.Errorf("%s: want user:argon2id-hash", path)
	}
	s, err := store.Open(ctx, f.DatabasePath())
	if err != nil {
		return err
	}
	defer s.Close()
	switch err := s.CreateAdmin(ctx, user, hash); {
	case errors.Is(err, store.ErrAdminExists):
		fmt.Fprintf(out, "the database has an account already: %s not imported\n", path)
		return nil
	case err != nil:
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	fmt.Fprintf(out, "web UI account %s moved from %s into %s\n", user, path, s.Path())
	return nil
}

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
	want, err := render.Agent(c)
	if err != nil {
		return nil, err
	}
	a := newAdmin(c.AdminListen)
	r := &Report{Version: version.String()}
	agent := "agent " + c.Name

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
	var jobs []func(*Report)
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
			if !s.HTTPS() {
				r.add(Info, s.Name, "plain HTTP, no certificate")
			} else {
				siteCert(ctx, a, r, s, s.Name, https, now)
			}
			// Full-name aliases: their record, and their certificate on an
			// HTTPS site. A single label has neither.
			for _, al := range s.Aliases {
				if !strings.Contains(al, ".") {
					r.add(Info, al, "alias of %s, http://%s/ only", s.Name, al)
					continue
				}
				lookup(al)
				if s.HTTPS() {
					siteCert(ctx, a, r, s, al, https, now)
				}
			}
			for _, u := range []string{s.Upstream, s.WebsocketUpstream} {
				if u != "" {
					dial(ctx, a, r, s.Name, "upstream ", render.HostPort(u))
				}
			}
		})
	}
	if c.DNS != nil {
		for _, x := range c.DNS.Servers {
			for _, u := range x.Upstreams {
				jobs = append(jobs, func(r *Report) {
					dial(ctx, a, r, ServerSubject(x.Name), "", dnsTCPAddr(u))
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
	// Status opens a connection per check at once; keep them for reuse.
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConnsPerHost = 16
	return &admin{base: "http://" + listen, client: &http.Client{Timeout: 30 * time.Second, Transport: t}}
}

// HTTPError is an error status from the agent's admin endpoint.
type HTTPError struct {
	Status int
	Msg    string
}

func (e *HTTPError) Error() string { return e.Msg }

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
		return nil, &HTTPError{Status: resp.StatusCode, Msg: msg}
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

// Answer is what the agent's resolver, or one of its DNS servers,
// answers for a name.
type Answer struct {
	Rcode  string   `json:"rcode"`
	Result string   `json:"result"` // local, forwarded, cache, nxdomain, rejected, ...
	Server string   `json:"server,omitempty"`
	Values []string `json:"values"`
	// Rejected: asked directly, the server answered with an address in
	// its reject list.
	Rejected bool `json:"rejected,omitempty"`
}

// ErrUnknownServer is a DNS server the running agent doesn't have.
var ErrUnknownServer = errors.New("the running agent has no such DNS server")

// Lookup asks the running agent's resolver, as a client on loopback
// would be answered. With server, that DNS server (by name) is asked
// directly instead, from the agent.
func Lookup(ctx context.Context, c *agentcfg.Config, server, name, qtype string) (*Answer, error) {
	q := url.Values{"name": {name}, "type": {qtype}}
	if server != "" {
		q.Set("server", server)
	}
	var ans Answer
	if err := newAdmin(c.AdminListen).getJSON(ctx, "/ozone/lookup?"+q.Encode(), &ans); err != nil {
		var he *HTTPError
		if server != "" && errors.As(err, &he) && he.Status == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s", ErrUnknownServer, err)
		}
		return nil, err
	}
	return &ans, nil
}

// LogEntry and LogPage mirror caddy/accesslog's JSON (agentcmd doesn't
// import Caddy modules).
type LogEntry struct {
	Seq        uint64    `json:"seq"`
	Time       time.Time `json:"time"`
	Kind       string    `json:"kind"`   // "http" or "dns"
	Client     string    `json:"client"` // client IP (no port)
	Host       string    `json:"host"`   // HTTP Host (no port), or the DNS name asked (no trailing dot, lowercase)
	Method     string    `json:"method,omitempty"`
	URI        string    `json:"uri,omitempty"`
	Proto      string    `json:"proto,omitempty"`
	TLS        bool      `json:"tls,omitempty"`
	Status     int       `json:"status,omitempty"` // HTTP status
	Size       int64     `json:"size,omitempty"`   // response bytes
	DurationMs float64   `json:"duration_ms"`
	UserAgent  string    `json:"user_agent,omitempty"`
	Referer    string    `json:"referer,omitempty"`
	QType      string    `json:"qtype,omitempty"`  // DNS
	Result     string    `json:"result,omitempty"` // DNS: zonedns result label (local, nxdomain, nodata, cache, forwarded, servfail, refused, ratelimit, formerr)
	Rcode      string    `json:"rcode,omitempty"`  // DNS
	Server     string    `json:"server,omitempty"` // DNS: the DNS server that answered, when forwarded
	Error      string    `json:"error,omitempty"`
}

// LogPage is a page of the agent's live log.
type LogPage struct {
	Boot    string     `json:"boot"`
	Entries []LogEntry `json:"entries"`
	Last    uint64     `json:"last"` // the newest Seq in the agent's ring (0 if empty)
}

// logsClient long-polls /ozone/logs. The admin client's 30s timeout would
// cut a 30s wait short, so each call gets its own deadline instead; the
// transport is shared so repeated polls reuse their connection.
var logsClient = &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone()}

// Logs returns the running agent's live log entries after Seq after,
// oldest first, at most limit (0: the agent's default, 500). When there
// is none yet it waits up to wait (at most 30s) for one. A Boot different from the previous page's
// means the agent restarted and Seq started over.
func Logs(ctx context.Context, c *agentcfg.Config, after uint64, limit int, wait time.Duration) (*LogPage, error) {
	ctx, cancel := context.WithTimeout(ctx, wait+5*time.Second)
	defer cancel()
	a := &admin{base: "http://" + c.AdminListen, client: logsClient}
	q := url.Values{"after": {strconv.FormatUint(after, 10)}}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	if wait > 0 {
		q.Set("wait", wait.String())
	}
	var p LogPage
	if err := a.getJSON(ctx, "/ozone/logs?"+q.Encode(), &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// Count is a named counter, as the agent reports it.
type Count struct {
	Key   string `json:"key"`
	Value uint64 `json:"value"`
}

// Runtime mirrors the agent's /ozone/runtime: the process, its resolver
// and its request log.
type Runtime struct {
	Started    time.Time `json:"started"`
	GoVersion  string    `json:"go_version"`
	Goroutines int       `json:"goroutines"`
	HeapBytes  uint64    `json:"heap_bytes"`
	SysBytes   uint64    `json:"sys_bytes"`
	GCRuns     uint32    `json:"gc_runs"`
	DNS        *struct {
		Results          []Count `json:"results"`
		UpstreamFailures []Count `json:"upstream_failures"`
		CacheEntries     int     `json:"cache_entries"`
	} `json:"dns"`
	Log struct {
		Held     int       `json:"held"`
		Capacity int       `json:"capacity"`
		Total    uint64    `json:"total"`
		Oldest   time.Time `json:"oldest,omitzero"`
	} `json:"log"`
}

// AgentRuntime reads the running agent's process figures.
func AgentRuntime(ctx context.Context, c *agentcfg.Config) (*Runtime, error) {
	var r Runtime
	if err := newAdmin(c.AdminListen).getJSON(ctx, "/ozone/runtime", &r); err != nil {
		return nil, err
	}
	return &r, nil
}
