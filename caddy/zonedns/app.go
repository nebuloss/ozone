// Package zonedns is a Caddy app that serves DNS for the zones an agent owns.
//
// The names it answers come from the agent's own HTTP sites: every host
// matcher of the "http" app that falls inside one of the configured zones
// becomes a record pointing at the agent's address. Static records can be
// added on top. Names it doesn't own are forwarded by suffix (the longest
// matching forwarder wins), then to the default upstreams.
//
// Zones have two modes:
//
//   - authoritative: a name under the zone without a site or record gets
//     NXDOMAIN (with the zone's SOA, so the answer is cached correctly).
//   - explicit: only the names the agent owns are answered; every other name
//     under the zone is forwarded like any other name. This lets an agent
//     own a few names of a zone whose other names live in public DNS.
//
// Only clients from the allow list are served; everyone else is refused, so
// an agent is never an open resolver.
package zonedns

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"codeberg.org/miekg/dns"
	"codeberg.org/miekg/dns/dnsutil"
	"codeberg.org/miekg/dns/rdata"
	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"
	"go.uber.org/zap"
)

func init() {
	caddy.RegisterModule(App{})
}

// Zone modes.
const (
	ModeAuthoritative = "authoritative"
	ModeExplicit      = "explicit"
)

// Defaults.
const (
	defaultTTL             = 60
	defaultNegativeTTL     = 60
	defaultCacheSize       = 4096
	defaultRateLimit       = 200
	defaultUpstreamTimeout = 2 * time.Second
	maxCacheTTL            = time.Hour
)

// App is the "zonedns" Caddy app.
type App struct {
	// Listen holds Caddy network addresses, such as "udp/10.0.10.1:53" and
	// "tcp/10.0.10.1:53". Both networks are needed for a working resolver.
	Listen []string `json:"listen,omitempty"`

	// Allow lists the client networks (CIDR or single addresses) that may
	// query this server. Loopback is always allowed. Everyone else gets
	// REFUSED.
	Allow []string `json:"allow,omitempty"`

	// Zones this agent owns.
	Zones []Zone `json:"zones,omitempty"`

	// AnswerIPv4 and AnswerIPv6 are the addresses returned for the names
	// derived from the HTTP sites (normally the agent's own address).
	AnswerIPv4 string `json:"answer_ipv4,omitempty"`
	AnswerIPv6 string `json:"answer_ipv6,omitempty"`

	// TTL, in seconds, of the answers for owned names. Default 60.
	TTL int `json:"ttl,omitempty"`

	// SkipSiteNames disables deriving records from the "http" app.
	SkipSiteNames bool `json:"skip_site_names,omitempty"`

	// Records are static records added to the derived ones.
	Records []Record `json:"records,omitempty"`

	// Forwarders send names under a suffix to specific upstreams.
	Forwarders []Forwarder `json:"forwarders,omitempty"`

	// DefaultUpstreams receive every name no zone or forwarder claims, and
	// act as the fallback when a forwarder's upstreams all fail. Without
	// them, such names get REFUSED.
	DefaultUpstreams []Upstream `json:"default_upstreams,omitempty"`

	// UpstreamTimeout is the time allowed to each upstream. Default 2s.
	UpstreamTimeout caddy.Duration `json:"upstream_timeout,omitempty"`

	// CacheSize is the number of forwarded answers kept. Default 4096;
	// a negative value disables the cache.
	CacheSize int `json:"cache_size,omitempty"`

	// RateLimit is the number of queries per second allowed per client
	// address, with a burst of twice that. Default 200; a negative value
	// disables the limit.
	RateLimit float64 `json:"rate_limit,omitempty"`

	// LogQueries logs every query at info level.
	LogQueries bool `json:"log_queries,omitempty"`

	ctx      caddy.Context
	resolver *resolver
	servers  []*dns.Server
	closers  []func() error
	logger   *zap.Logger
}

// Zone is a DNS zone the agent owns.
type Zone struct {
	Name string `json:"name"`
	// Mode is "authoritative" (default) or "explicit".
	Mode string `json:"mode,omitempty"`
}

// Record is a static record. Type is A, AAAA or CNAME. A leading "*." makes
// it a wildcard for exactly one label.
type Record struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Value string `json:"value"`
	TTL   int    `json:"ttl,omitempty"`
}

// Forwarder sends every name under Suffix to Upstreams.
type Forwarder struct {
	Suffix    string     `json:"suffix"`
	Upstreams []Upstream `json:"upstreams"`
	// NoFallback keeps the names under Suffix off the default upstreams
	// when every forwarder upstream fails: the client gets SERVFAIL
	// instead. Use it for private names a public resolver must not see.
	NoFallback bool `json:"no_fallback,omitempty"`
}

// Upstream is a DNS server to forward to.
type Upstream struct {
	// Proto is "udp" (default, with a TCP retry when truncated), "tcp" or
	// "tls" (DNS over TLS).
	Proto string `json:"proto,omitempty"`
	// Addr is "host:port"; the port defaults to 53, or 853 for tls.
	Addr string `json:"addr"`
	// ServerName is checked against the certificate for tls.
	ServerName string `json:"server_name,omitempty"`
}

// CaddyModule returns the Caddy module information.
func (App) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "zonedns",
		New: func() caddy.Module { return new(App) },
	}
}

// Provision builds the resolver: the record table, zones, forwarders,
// cache, access list and counters.
func (a *App) Provision(ctx caddy.Context) error {
	a.ctx = ctx
	a.logger = ctx.Logger()

	ttl := uint32(defaultTTL)
	if a.TTL > 0 {
		ttl = uint32(a.TTL)
	}

	zones, err := buildZones(a.Zones)
	if err != nil {
		return err
	}

	var ip4, ip6 netip.Addr
	if a.AnswerIPv4 != "" {
		if ip4, err = netip.ParseAddr(a.AnswerIPv4); err != nil || !ip4.Is4() {
			return fmt.Errorf("answer_ipv4: %q is not an IPv4 address", a.AnswerIPv4)
		}
	}
	if a.AnswerIPv6 != "" {
		if ip6, err = netip.ParseAddr(a.AnswerIPv6); err != nil || !ip6.Is6() || ip6.Is4In6() {
			return fmt.Errorf("answer_ipv6: %q is not an IPv6 address", a.AnswerIPv6)
		}
	}

	table := newTable()
	if !a.SkipSiteNames {
		hosts, err := siteHosts(ctx)
		if err != nil {
			return err
		}
		for _, h := range hosts {
			if zones.find(h) == nil {
				continue
			}
			if !ip4.IsValid() && !ip6.IsValid() {
				return fmt.Errorf("site %q is in a zone but neither answer_ipv4 nor answer_ipv6 is set", h)
			}
			if ip4.IsValid() {
				table.add(h, newA(h, ttl, ip4))
			}
			if ip6.IsValid() {
				table.add(h, newAAAA(h, ttl, ip6))
			}
		}
	}
	for i, r := range a.Records {
		rr, err := r.toRR(ttl)
		if err != nil {
			return fmt.Errorf("records[%d]: %w", i, err)
		}
		table.add(r.Name, rr)
	}

	fwd, err := buildForwarders(a.Forwarders)
	if err != nil {
		return err
	}
	def, err := buildUpstreams(a.DefaultUpstreams)
	if err != nil {
		return fmt.Errorf("default_upstreams: %w", err)
	}

	acl, err := newACL(a.Allow)
	if err != nil {
		return err
	}

	timeout := defaultUpstreamTimeout
	if a.UpstreamTimeout > 0 {
		timeout = time.Duration(a.UpstreamTimeout)
	}
	cacheSize := defaultCacheSize
	if a.CacheSize != 0 {
		cacheSize = a.CacheSize
	}
	rate := float64(defaultRateLimit)
	if a.RateLimit != 0 {
		rate = a.RateLimit
	}

	a.resolver = &resolver{
		table:      table,
		zones:      zones,
		forwarders: fwd,
		defaults:   def,
		exchanger:  &netExchanger{timeout: timeout},
		cache:      newCache(cacheSize),
		acl:        acl,
		limiter:    newLimiter(rate),
		stats:      newStats(),
		logger:     a.logger,
		logQueries: a.LogQueries,
		serial:     uint32(time.Now().Unix()),
	}
	return nil
}

// Validate checks the listen addresses. The network must be spelled out,
// since Caddy would otherwise default to TCP alone.
func (a *App) Validate() error {
	for _, l := range a.Listen {
		if !strings.Contains(l, "/") {
			return fmt.Errorf("listen %q: network prefix required, such as udp/ or tcp/", l)
		}
		na, err := caddy.ParseNetworkAddress(l)
		if err != nil {
			return fmt.Errorf("listen %q: %w", l, err)
		}
		switch na.Network {
		case "udp", "udp4", "udp6", "tcp", "tcp4", "tcp6":
		default:
			return fmt.Errorf("listen %q: network must be udp or tcp", l)
		}
		if na.PortRangeSize() != 1 || na.StartPort == 0 {
			return fmt.Errorf("listen %q: a single, non-zero port is required", l)
		}
	}
	return nil
}

// Start opens the listeners through Caddy, so sockets are reused across
// config reloads and DNS keeps answering while a new config loads.
func (a *App) Start() error {
	for _, l := range a.Listen {
		na, err := caddy.ParseNetworkAddress(l)
		if err != nil {
			return err
		}
		ln, err := na.Listen(a.ctx, 0, net.ListenConfig{})
		if err != nil {
			a.stopServers()
			return fmt.Errorf("listen %q: %w", l, err)
		}
		srv := &dns.Server{Handler: a.resolver, UDPSize: dns.DefaultMsgSize}
		switch v := ln.(type) {
		case net.PacketConn:
			udp, ok := unwrapUDP(v)
			if !ok {
				_ = v.Close()
				a.stopServers()
				return fmt.Errorf("listen %q: %T is not a UDP socket", l, v)
			}
			srv.PacketConn = udp
			srv.Net = "udp"
			a.closers = append(a.closers, v.Close)
		case net.Listener:
			srv.Listener = v
			srv.Net = "tcp"
			a.closers = append(a.closers, v.Close)
		default:
			a.stopServers()
			return fmt.Errorf("listen %q: unexpected listener type %T", l, ln)
		}
		// Shutdown is only safe once the server has started, so wait for it.
		started := make(chan struct{})
		srv.NotifyStartedFunc = func(context.Context) { close(started) }
		failed := make(chan error, 1)
		go func(s *dns.Server, addr string) {
			if err := s.ListenAndServe(); err != nil {
				failed <- err
			}
		}(srv, l)
		select {
		case <-started:
		case err := <-failed:
			a.stopServers()
			return fmt.Errorf("listen %q: %w", l, err)
		}
		a.servers = append(a.servers, srv)
		a.logger.Info("dns listening", zap.String("listen", l))
	}
	return nil
}

// Stop shuts the servers down and releases the listeners.
func (a *App) Stop() error {
	a.stopServers()
	return nil
}

// Stats returns a copy of the query counters since the app was provisioned.
func (a *App) Stats() Snapshot {
	if a.resolver == nil {
		return Snapshot{}
	}
	return a.resolver.stats.snapshot()
}

func (a *App) stopServers() {
	for _, s := range a.servers {
		s.Shutdown(context.Background())
	}
	for _, c := range a.closers {
		_ = c()
	}
	a.servers, a.closers = nil, nil
}

// unwrapUDP finds the *net.UDPConn under Caddy's listener wrappers; the dns
// server needs the socket itself.
func unwrapUDP(pc net.PacketConn) (*net.UDPConn, bool) {
	for range 8 {
		switch v := pc.(type) {
		case *net.UDPConn:
			return v, true
		case interface{ Unwrap() net.PacketConn }:
			pc = v.Unwrap()
		default:
			return nil, false
		}
	}
	return nil, false
}

// siteHosts returns every literal host name of the "http" app's routes,
// including routes nested in subroutes. Host patterns with placeholders are
// skipped. A missing http app yields no names.
func siteHosts(ctx caddy.Context) ([]string, error) {
	appIface, err := ctx.AppIfConfigured("http")
	if errors.Is(err, caddy.ErrNotConfigured) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("loading http app: %w", err)
	}
	httpApp, ok := appIface.(*caddyhttp.App)
	if !ok {
		return nil, fmt.Errorf("http app has unexpected type %T", appIface)
	}
	seen := map[string]bool{}
	var out []string
	var walk func(routes caddyhttp.RouteList)
	walk = func(routes caddyhttp.RouteList) {
		for _, r := range routes {
			for _, set := range r.MatcherSets {
				for _, m := range set {
					hosts, ok := m.(caddyhttp.MatchHost)
					if !ok {
						if hp, ok := m.(*caddyhttp.MatchHost); ok && hp != nil {
							hosts = *hp
						} else {
							continue
						}
					}
					for _, h := range hosts {
						h = normalize(h)
						if h == "." || strings.ContainsAny(h, "{}") || seen[h] {
							continue
						}
						seen[h] = true
						out = append(out, h)
					}
				}
			}
			for _, h := range r.Handlers {
				if sr, ok := h.(*caddyhttp.Subroute); ok {
					walk(sr.Routes)
				}
			}
		}
	}
	for _, srv := range httpApp.Servers {
		walk(srv.Routes)
	}
	return out, nil
}

func (r Record) toRR(defTTL uint32) (dns.RR, error) {
	ttl := defTTL
	if r.TTL > 0 {
		ttl = uint32(r.TTL)
	}
	name := normalize(r.Name)
	if name == "." {
		return nil, errors.New("name is required")
	}
	switch strings.ToUpper(r.Type) {
	case "A":
		ip, err := netip.ParseAddr(r.Value)
		if err != nil || !ip.Is4() {
			return nil, fmt.Errorf("%q is not an IPv4 address", r.Value)
		}
		return newA(name, ttl, ip), nil
	case "AAAA":
		ip, err := netip.ParseAddr(r.Value)
		if err != nil || !ip.Is6() || ip.Is4In6() {
			return nil, fmt.Errorf("%q is not an IPv6 address", r.Value)
		}
		return newAAAA(name, ttl, ip), nil
	case "CNAME":
		target := normalize(r.Value)
		if target == "." {
			return nil, errors.New("CNAME needs a target")
		}
		return &dns.CNAME{Hdr: hdr(name, ttl), CNAME: rdata.CNAME{Target: target}}, nil
	default:
		return nil, fmt.Errorf("type %q not supported (A, AAAA, CNAME)", r.Type)
	}
}

func hdr(name string, ttl uint32) dns.Header {
	return dns.Header{Name: normalize(name), Class: dns.ClassINET, TTL: ttl}
}

func newA(name string, ttl uint32, ip netip.Addr) *dns.A {
	return &dns.A{Hdr: hdr(name, ttl), A: rdata.A{Addr: ip}}
}

func newAAAA(name string, ttl uint32, ip netip.Addr) *dns.AAAA {
	return &dns.AAAA{Hdr: hdr(name, ttl), AAAA: rdata.AAAA{Addr: ip}}
}

// normalize lowercases a name and makes it fully qualified.
func normalize(name string) string {
	return dnsutil.Fqdn(strings.ToLower(strings.TrimSpace(name)))
}

// Interface guards.
var (
	_ caddy.App         = (*App)(nil)
	_ caddy.Provisioner = (*App)(nil)
	_ caddy.Validator   = (*App)(nil)
)
