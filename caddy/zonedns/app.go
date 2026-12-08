// Package zonedns is a Caddy app that serves DNS for the zones an agent owns.
//
// The names it answers come from the agent's own HTTP sites: every host
// matcher of the "http" app that falls inside one of the configured zones
// becomes a record pointing at the agent's address. Static records can be
// added on top. Names it doesn't own are forwarded to a DNS server: the
// one with the most specific matching name (unless the name is one of its
// exceptions: then the next most specific), else the default servers, in
// order. An answer carrying an address a server must never give (its
// reject list) counts as that server failing.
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
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"sync"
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

	// Records are static records added to the derived ones, anywhere:
	// they are answered before zones and servers, for their own name and
	// types only (another type of the name goes on as if there were no
	// record, but under an authoritative zone, where it gets NODATA).
	Records []Record `json:"records,omitempty"`

	// Servers receive the names the agent doesn't own. A server with
	// names answers them and everything below (the most specific match
	// wins); one without is a default, asked in list order for every
	// other name, and as the fallback when a server with names fails.
	// Without defaults, unclaimed names get REFUSED.
	Servers []Server `json:"servers,omitempty"`

	// Forwarders and DefaultUpstreams are the config written before
	// servers existed. They are still read, as servers, so an agent's
	// autosaved config loads after an upgrade.
	Forwarders       []Forwarder `json:"forwarders,omitempty"`
	DefaultUpstreams []Upstream  `json:"default_upstreams,omitempty"`

	// UpstreamTimeout is the time allowed to each upstream. Default 2s.
	UpstreamTimeout caddy.Duration `json:"upstream_timeout,omitempty"`

	// CacheSize is the number of answers from the default servers kept
	// (servers with names are never cached). Default 4096;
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
	leases   []lease
	peerKeys []string // one per acquirePeer, released by Cleanup
	cacheID  string   // what the cache's answers depend on, see sharedCache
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

// Server is a DNS server names are forwarded to.
type Server struct {
	// Name identifies it in the query log and the counters.
	Name      string     `json:"name"`
	Upstreams []Upstream `json:"upstreams"`
	// Names are the names it answers, each with everything below it.
	// None: a default server.
	Names []string `json:"names,omitempty"`
	// Except are names (and all below) it must not be asked: the next
	// most specific server is, or the defaults.
	Except []string `json:"except,omitempty"`
	// Reject lists networks (CIDR or address): an answer with an A or
	// AAAA record in one counts as the server failing, like SERVFAIL.
	Reject []string `json:"reject,omitempty"`
	// NoFallback keeps its names off the default servers when it fails:
	// the client gets SERVFAIL. Use it for private names a public
	// resolver must not see.
	NoFallback bool `json:"no_fallback,omitempty"`
}

// Forwarder sends every name under Suffix to Upstreams. Superseded by
// Server.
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

// Provision builds the resolver: the record table, zones, servers,
// cache, access list and counters. The cache and the upstreams' state
// (kept connections, health) carry over from the running config.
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
				table.addSite(h, newA(h, ttl, ip4))
			}
			if ip6.IsValid() {
				table.addSite(h, newAAAA(h, ttl, ip6))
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

	serverConf := append(append([]Server(nil), a.Servers...), legacyServers(a.Forwarders, a.DefaultUpstreams)...)
	servers, err := buildServers(serverConf)
	if err != nil {
		return err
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

	// The cache holds forwarded answers only (resolver.forward), never the
	// agent's own records, zones or names a server claims: those are
	// answered before the cache is looked at. So it only depends on its
	// size and on the servers, and a reload that keeps both keeps it.
	cacheID, err := json.Marshal(struct {
		Size    int      `json:"size"`
		Servers []Server `json:"servers"`
	}{cacheSize, serverConf})
	if err != nil {
		return err
	}
	a.cacheID = string(cacheID)

	// Last, as nothing below fails: Cleanup releases what was acquired.
	for _, set := range [][]*dnsServer{servers.named, servers.defaults} {
		for _, s := range set {
			for i := range s.upstreams {
				p, err := acquirePeer(s.upstreams[i])
				if err != nil {
					return err
				}
				a.peerKeys = append(a.peerKeys, peerKey(s.upstreams[i]))
				s.upstreams[i].peer = p
			}
		}
	}

	a.resolver = &resolver{
		table:      table,
		zones:      zones,
		servers:    servers,
		exchanger:  &netExchanger{timeout: timeout},
		cache:      sharedCache.reuse(a.cacheID, cacheSize),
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

// Start attaches this config's resolver to the DNS sockets, opening the
// ones no running config holds. A reload therefore never closes a socket
// that stays in use, and DNS keeps answering while a new config loads.
func (a *App) Start() error {
	for _, l := range a.Listen {
		na, err := caddy.ParseNetworkAddress(l)
		if err != nil {
			return err
		}
		ls, err := acquire(na, a.resolver)
		if err != nil {
			a.stopServers()
			return err
		}
		a.leases = append(a.leases, ls)
		a.logger.Info("dns listening", zap.String("listen", l))
	}
	sharedCache.keep(a.cacheID, a.resolver.cache)
	return nil
}

// Stop detaches this config, closing the sockets nothing else uses.
func (a *App) Stop() error {
	a.stopServers()
	return nil
}

// Cleanup releases this config's hold on its upstreams: the connections
// kept to an upstream the next config doesn't use are closed.
func (a *App) Cleanup() error {
	for _, k := range a.peerKeys {
		releasePeer(k)
	}
	a.peerKeys = nil
	return nil
}

// sharedCache is the answer cache of the running config. A reload reuses
// it when the new config's cacheID is the same (same size, same servers),
// so a reload, which the UI does on every change, doesn't empty it.
// Another cacheID starts a new cache: answers from servers no longer
// configured, or for names now sent elsewhere, must not be served.
var sharedCache cacheSlot

type cacheSlot struct {
	mu sync.Mutex
	id string
	c  *cache
}

// reuse returns the running config's cache if id matches, else a new one.
func (s *cacheSlot) reuse(id string, size int) *cache {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.c != nil && s.id == id {
		return s.c
	}
	return newCache(size)
}

// keep records c as the running config's, once that config has started:
// a config only provisioned (a check, or a reload that fails) leaves the
// running one's cache in place.
func (s *cacheSlot) keep(id string, c *cache) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.id, s.c = id, c
}

// Answer is the outcome of a Lookup.
type Answer struct {
	Rcode  string   `json:"rcode"`
	Result string   `json:"result"`           // local, nxdomain, forwarded, ...
	Server string   `json:"server,omitempty"` // the DNS server that answered, if forwarded
	Values []string `json:"values"`           // rdata of the answer records of the asked type
	// Rejected is set by LookupServer when the answer has an address in
	// the server's reject list (Result is then "rejected").
	Rejected bool `json:"rejected,omitempty"`
	// Set by LookupUpstream: the upstream asked, how long it took, and
	// why it gave no answer (Rcode is then empty).
	Upstream string `json:"upstream,omitempty"`
	Ms       int64  `json:"ms,omitempty"`
	Error    string `json:"error,omitempty"`
}

// ErrUnknownServer is LookupServer asked for a server the app doesn't
// have.
var ErrUnknownServer = errors.New("no such DNS server")

// LookupServer asks one DNS server directly, through its upstreams in
// order, bypassing the owned names, the zones, the cache and the choice
// of server (names, except): what that server answers, from the agent's
// network position. An answer with an address in the server's reject list
// is returned with Rejected set and Result "rejected"; when every
// upstream fails, the answer is SERVFAIL.
func (a *App) LookupServer(ctx context.Context, server, name string, qtype uint16) (Answer, error) {
	if a.resolver == nil {
		return Answer{}, errors.New("zonedns is not provisioned")
	}
	s := a.resolver.servers.byName(server)
	if s == nil {
		return Answer{}, fmt.Errorf("%w: %q", ErrUnknownServer, server)
	}
	req := dnsutil.SetQuestion(new(dns.Msg), dnsutil.Fqdn(name), qtype)
	if req == nil {
		return Answer{}, fmt.Errorf("unknown type %d", qtype)
	}
	req.RecursionDesired = true
	out := Answer{Server: s.name, Values: []string{}}
	resp, err := ask(ctx, a.resolver.exchanger, s, req)
	if err != nil {
		out.Rcode, out.Result = dnsutil.RcodeToString(dns.RcodeServerFailure), resultUpstream
		return out, nil
	}
	out.Rcode, out.Result = dnsutil.RcodeToString(resp.Rcode), resultForwarded
	if s.rejects(resp) {
		out.Rejected, out.Result = true, resultRejected
	}
	for _, rr := range resp.Answer {
		if dns.RRToType(rr) == qtype {
			out.Values = append(out.Values, rr.Data().String())
		}
	}
	return out, nil
}

// ErrUnknownUpstream is LookupUpstream asked for an upstream the server
// doesn't have.
var ErrUnknownUpstream = errors.New("no such upstream")

// LookupUpstream asks one upstream of one DNS server, named as
// proto://host:port (udp://10.0.0.1:53, tls://1.1.1.1:853), over its own
// protocol and kept connections: the check of that one upstream, where
// LookupServer stops at the first that answers. Every answer is returned
// as it is, SERVFAIL and REFUSED included; an upstream that gives none
// has Error set and no Rcode. Its health, which orders the upstreams of
// real queries, is left alone.
func (a *App) LookupUpstream(ctx context.Context, server, upstreamURL, name string, qtype uint16) (Answer, error) {
	if a.resolver == nil {
		return Answer{}, errors.New("zonedns is not provisioned")
	}
	s := a.resolver.servers.byName(server)
	if s == nil {
		return Answer{}, fmt.Errorf("%w: %q", ErrUnknownServer, server)
	}
	i := slices.IndexFunc(s.upstreams, func(u upstream) bool { return u.String() == upstreamURL })
	if i < 0 {
		return Answer{}, fmt.Errorf("%w: server %q has no upstream %s", ErrUnknownUpstream, server, upstreamURL)
	}
	u := s.upstreams[i]
	req := dnsutil.SetQuestion(new(dns.Msg), dnsutil.Fqdn(name), qtype)
	if req == nil {
		return Answer{}, fmt.Errorf("unknown type %d", qtype)
	}
	req.RecursionDesired = true
	out := Answer{Server: s.name, Upstream: u.String(), Values: []string{}}
	start := time.Now()
	resp, err := a.resolver.exchanger.exchange(ctx, u, upstreamQuery(req))
	out.Ms = time.Since(start).Milliseconds()
	if err != nil {
		out.Result, out.Error = resultUpstream, err.Error()
		return out, nil
	}
	out.Rcode, out.Result = dnsutil.RcodeToString(resp.Rcode), resultForwarded
	if s.rejects(resp) {
		out.Rejected, out.Result = true, resultRejected
	}
	for _, rr := range resp.Answer {
		if dns.RRToType(rr) == qtype {
			out.Values = append(out.Values, rr.Data().String())
		}
	}
	return out, nil
}

// Lookup resolves name for qtype exactly as a client on loopback would be
// answered: owned names, zones, servers and cache included. It lets the
// controller test an agent's DNS through the agent's admin endpoint.
func (a *App) Lookup(ctx context.Context, name string, qtype uint16) (Answer, error) {
	if a.resolver == nil {
		return Answer{}, errors.New("zonedns is not provisioned")
	}
	req := dnsutil.SetQuestion(new(dns.Msg), dnsutil.Fqdn(name), qtype)
	if req == nil {
		return Answer{}, fmt.Errorf("unknown type %d", qtype)
	}
	resp, result, server := a.resolver.resolve(ctx, netip.MustParseAddr("127.0.0.1"), req)
	out := Answer{Rcode: dnsutil.RcodeToString(resp.Rcode), Result: result, Server: server, Values: []string{}}
	for _, rr := range resp.Answer {
		if dns.RRToType(rr) == qtype {
			out.Values = append(out.Values, rr.Data().String())
		}
	}
	return out, nil
}

// Stats returns a copy of the query counters since the app was provisioned.
func (a *App) Stats() Snapshot {
	if a.resolver == nil {
		return Snapshot{}
	}
	return a.resolver.stats.snapshot()
}

// CacheEntries is how many answers the resolver keeps now.
func (a *App) CacheEntries() int {
	if a.resolver == nil {
		return 0
	}
	return a.resolver.cache.len()
}

func (a *App) stopServers() {
	for _, l := range a.leases {
		l.release(a.resolver)
	}
	a.leases = nil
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
	_ caddy.App          = (*App)(nil)
	_ caddy.Provisioner  = (*App)(nil)
	_ caddy.Validator    = (*App)(nil)
	_ caddy.CleanerUpper = (*App)(nil)
)
