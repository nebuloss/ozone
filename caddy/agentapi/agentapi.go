// Package agentapi adds the agent's own endpoints to Caddy's admin API,
// under /ozone/. The controller calls them over the mTLS admin endpoint,
// so checking an agent needs no other port or firewall rule:
//
//	GET /ozone/stats                     zonedns counters
//	GET /ozone/runtime                   the agent process: uptime, memory,
//	                                     the resolver's counters and cache,
//	                                     the request log's fill
//	GET /ozone/lookup?name=N&type=A      resolve N through the agent's DNS
//	GET /ozone/lookup?name=N&type=A&server=S
//	                                     ask DNS server S (by name) directly
//	GET /ozone/lookup?name=N&type=A&server=S&upstream=udp://IP:53
//	                                     ask that one upstream of S
//	GET /ozone/certwatch                 certificate reloads and the last
//	                                     error (404 without certificates)
//	GET /ozone/dial?addr=HOST:PORT       can the agent open TCP to an upstream
//	GET /ozone/certificate?sni=NAME&addr=IP:443
//	                                     the certificate the agent serves for NAME
//	GET /ozone/logs?after=SEQ&limit=N&wait=DURATION&host=H
//	                                     recent HTTP requests and DNS queries
//	                                     (caddy/accesslog), long-polled; with
//	                                     tail=N instead of limit, the newest N;
//	                                     each entry without its detail
//	GET /ozone/logs/{id}                 one entry, with its detail (headers,
//	                                     upstream, DNS answer); 404 once gone
package agentapi

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"codeberg.org/miekg/dns"
	"github.com/caddyserver/caddy/v2"

	"github.com/nebuloss/ozone/caddy/accesslog"
	"github.com/nebuloss/ozone/caddy/certwatch"
	"github.com/nebuloss/ozone/caddy/zonedns"
)

func init() {
	caddy.RegisterModule(API{})
}

const timeout = 5 * time.Second

// API is the admin.api.ozone module.
type API struct{}

// CaddyModule returns the Caddy module information.
func (API) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "admin.api.ozone",
		New: func() caddy.Module { return new(API) },
	}
}

// Routes returns the /ozone/ routes.
func (API) Routes() []caddy.AdminRoute {
	return []caddy.AdminRoute{
		{Pattern: "/ozone/stats", Handler: get(stats)},
		{Pattern: "/ozone/runtime", Handler: get(runtimeStats)},
		{Pattern: "/ozone/lookup", Handler: get(lookup)},
		{Pattern: "/ozone/dial", Handler: get(dial)},
		{Pattern: "/ozone/certificate", Handler: get(certificate)},
		{Pattern: "/ozone/logs", Handler: get(logs)},
		{Pattern: "/ozone/logs/", Handler: get(logEntry)},
		{Pattern: "/ozone/certwatch", Handler: get(certWatch)},
	}
}

func get(f func(r *http.Request) (any, error)) caddy.AdminHandler {
	return caddy.AdminHandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
		if r.Method != http.MethodGet {
			return caddy.APIError{HTTPStatus: http.StatusMethodNotAllowed, Err: errors.New("GET only")}
		}
		v, err := f(r)
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(v)
	})
}

func badRequest(format string, args ...any) error {
	return caddy.APIError{HTTPStatus: http.StatusBadRequest, Err: fmt.Errorf(format, args...)}
}

// dnsApp returns the running zonedns app, or a 404 when the agent serves
// no DNS.
func dnsApp() (*zonedns.App, error) {
	app, err := caddy.ActiveContext().AppIfConfigured("zonedns")
	if err != nil {
		return nil, caddy.APIError{HTTPStatus: http.StatusNotFound, Err: errors.New("this agent serves no DNS")}
	}
	return app.(*zonedns.App), nil
}

func stats(*http.Request) (any, error) {
	app, err := dnsApp()
	if err != nil {
		return nil, err
	}
	return app.Stats(), nil
}

// started is when the agent process loaded this module: its start, near
// enough.
var started = time.Now()

// Runtime is /ozone/runtime: the agent process, for the UI's diagnostics.
type Runtime struct {
	Started    time.Time       `json:"started"`
	GoVersion  string          `json:"go_version"`
	Goroutines int             `json:"goroutines"`
	HeapBytes  uint64          `json:"heap_bytes"`
	SysBytes   uint64          `json:"sys_bytes"`
	GCRuns     uint32          `json:"gc_runs"`
	DNS        *RuntimeDNS     `json:"dns"` // nil when the agent serves no DNS
	Log        accesslog.Stats `json:"log"`
}

// RuntimeDNS is the resolver's side of Runtime.
type RuntimeDNS struct {
	zonedns.Snapshot
	CacheEntries int `json:"cache_entries"`
}

func runtimeStats(*http.Request) (any, error) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	out := Runtime{
		Started:    started,
		GoVersion:  runtime.Version(),
		Goroutines: runtime.NumGoroutine(),
		HeapBytes:  m.HeapAlloc,
		SysBytes:   m.Sys,
		GCRuns:     m.NumGC,
		Log:        accesslog.Snapshot(),
	}
	if app, err := dnsApp(); err == nil {
		out.DNS = &RuntimeDNS{Snapshot: app.Stats(), CacheEntries: app.CacheEntries()}
	}
	return out, nil
}

func lookup(r *http.Request) (any, error) {
	name := r.URL.Query().Get("name")
	if name == "" {
		return nil, badRequest("name is required")
	}
	typ := strings.ToUpper(r.URL.Query().Get("type"))
	if typ == "" {
		typ = "A"
	}
	qtype, ok := dns.StringToType[typ]
	if !ok {
		return nil, badRequest("unknown type %q", typ)
	}
	app, err := dnsApp()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	if server := r.URL.Query().Get("server"); server != "" {
		var ans zonedns.Answer
		var err error
		if upstream := r.URL.Query().Get("upstream"); upstream != "" {
			ans, err = app.LookupUpstream(ctx, server, upstream, name, qtype)
		} else {
			ans, err = app.LookupServer(ctx, server, name, qtype)
		}
		if errors.Is(err, zonedns.ErrUnknownServer) || errors.Is(err, zonedns.ErrUnknownUpstream) {
			return nil, caddy.APIError{HTTPStatus: http.StatusNotFound, Err: err}
		}
		return ans, err
	}
	return app.Lookup(ctx, name, qtype)
}

// CertWatch is /ozone/certwatch: what the certwatch app watches, and
// its reloads since the agent started.
type CertWatch struct {
	Files int `json:"files"` // the paths it watches
	certwatch.Status
}

// certWatch answers 404 when the running config has no certwatch app (no
// certificate loaded): nothing to report.
func certWatch(*http.Request) (any, error) {
	app, err := caddy.ActiveContext().AppIfConfigured("certwatch")
	if err != nil {
		return nil, caddy.APIError{HTTPStatus: http.StatusNotFound, Err: errors.New("this agent watches no certificates")}
	}
	return CertWatch{Files: len(app.(*certwatch.App).Paths), Status: certwatch.CurrentStatus()}, nil
}

// DialResult is the outcome of /ozone/dial.
type DialResult struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Ms    int64  `json:"ms"`
}

// dial only opens and closes a TCP connection: nothing is sent, so the
// endpoint can't be used to talk to anything.
func dial(r *http.Request) (any, error) {
	addr := r.URL.Query().Get("addr")
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return nil, badRequest("addr must be host:port")
	}
	start := time.Now()
	conn, err := (&net.Dialer{Timeout: timeout}).DialContext(r.Context(), "tcp", addr)
	res := DialResult{Ms: time.Since(start).Milliseconds()}
	if err != nil {
		res.Error = err.Error()
		return res, nil
	}
	_ = conn.Close()
	res.OK = true
	return res, nil
}

// CertificateResult describes the certificate served for a name.
type CertificateResult struct {
	Subject  string    `json:"subject"`
	Issuer   string    `json:"issuer"`
	DNSNames []string  `json:"dns_names"`
	NotAfter time.Time `json:"not_after"`
	// Covers reports whether the certificate is valid for the name asked.
	Covers bool   `json:"covers"`
	Error  string `json:"error,omitempty"`
}

// certificate connects to the agent's HTTPS listener (addr, default
// 127.0.0.1:443) with the given SNI and reports what it serves, without
// trusting it: this is the certificate a client would see.
func certificate(r *http.Request) (any, error) {
	sni := r.URL.Query().Get("sni")
	if sni == "" {
		return nil, badRequest("sni is required")
	}
	addr := r.URL.Query().Get("addr")
	if addr == "" {
		addr = "127.0.0.1:443"
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return nil, badRequest("addr must be host:port")
	}
	d := &tls.Dialer{
		NetDialer: &net.Dialer{Timeout: timeout},
		Config:    &tls.Config{ServerName: sni, InsecureSkipVerify: true}, //nolint:gosec // reading, not trusting
	}
	conn, err := d.DialContext(r.Context(), "tcp", addr)
	if err != nil {
		return CertificateResult{Error: err.Error()}, nil
	}
	defer conn.Close()
	certs := conn.(*tls.Conn).ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return CertificateResult{Error: "no certificate"}, nil
	}
	leaf := certs[0]
	return CertificateResult{
		Subject:  leaf.Subject.String(),
		Issuer:   leaf.Issuer.String(),
		DNSNames: leaf.DNSNames,
		NotAfter: leaf.NotAfter,
		Covers:   leaf.VerifyHostname(sni) == nil,
	}, nil
}

// Limits of /ozone/logs.
const (
	logsLimit    = 500
	logsMaxLimit = 2000
	logsMaxWait  = 30 * time.Second
)

// logs returns the live log entries after Seq after (default 0), at most
// limit (default 500, at most 2000); with tail=N instead, the newest N.
// With host, only that name's entries count. With wait (a Go duration, at
// most 30s) and nothing new, it holds the request until an entry arrives.
func logs(r *http.Request) (any, error) {
	q := r.URL.Query()
	var after uint64
	if v := q.Get("after"); v != "" {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			return nil, badRequest("after must be a sequence number")
		}
		after = n
	}
	count := func(name string) (int, error) {
		n, err := strconv.Atoi(q.Get(name))
		if err != nil || n < 1 {
			return 0, badRequest("%s must be a positive number", name)
		}
		return min(n, logsMaxLimit), nil
	}
	read := accesslog.Query{After: after, Limit: logsLimit, Host: q.Get("host")}
	if q.Has("limit") && q.Has("tail") {
		return nil, badRequest("limit and tail don't go together")
	}
	if q.Has("limit") {
		n, err := count("limit")
		if err != nil {
			return nil, err
		}
		read.Limit = n
	}
	if q.Has("tail") {
		n, err := count("tail")
		if err != nil {
			return nil, err
		}
		read.Limit, read.Newest = n, true
	}
	if v := q.Get("wait"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return nil, badRequest("wait must be a duration such as 25s")
		}
		read.Wait = min(d, logsMaxWait)
	}
	return accesslog.Read(r.Context(), read), nil
}

// logEntry returns the entry /ozone/logs/{id} names, detail included, or
// 404 when the ring no longer holds it.
func logEntry(r *http.Request) (any, error) {
	id := strings.TrimPrefix(r.URL.Path, "/ozone/logs/")
	if e, ok := accesslog.Get(id); ok {
		return e, nil
	}
	return nil, caddy.APIError{
		HTTPStatus: http.StatusNotFound,
		Err:        fmt.Errorf("no such log entry: the agent keeps the last %d, and forgets them when it restarts", accesslog.Capacity),
	}
}

// Interface guards.
var _ caddy.AdminRouter = (*API)(nil)
