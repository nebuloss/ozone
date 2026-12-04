package zonedns

import (
	"context"
	"net/netip"
	"strings"

	"codeberg.org/miekg/dns"
	"codeberg.org/miekg/dns/dnsutil"
	"go.uber.org/zap"
)

const (
	soaRefresh = 3600
	soaRetry   = 600
	soaExpire  = 86400
	ednsSize   = 1232 // the DNS flag day 2020 recommendation
)

// resolver answers queries: owned names from the table, owned zones with
// NXDOMAIN, everything else through forwarders and default upstreams.
type resolver struct {
	table      *table
	zones      zoneSet
	forwarders forwarderSet
	defaults   []upstream
	exchanger  exchanger
	cache      *cache
	acl        *acl
	limiter    *limiter
	stats      *stats
	logger     *zap.Logger
	logQueries bool
	serial     uint32
}

// ServeDNS implements dns.Handler. ctx is the server's, cancelled when it
// shuts down.
func (r *resolver) ServeDNS(ctx context.Context, w dns.ResponseWriter, req *dns.Msg) {
	client := clientAddr(w.RemoteAddr())
	resp, result := r.resolve(ctx, client, req)

	limit := dns.MaxMsgSize
	if la := w.LocalAddr(); la != nil && strings.HasPrefix(la.Network(), "udp") {
		limit = max(int(req.UDPSize), dns.MinMsgSize)
	}
	if err := pack(resp, limit); err != nil {
		r.logger.Debug("packing dns answer", zap.Error(err))
		resp = reply(req, dns.RcodeServerFailure)
		if err := resp.Pack(); err != nil {
			return
		}
	}
	if _, err := resp.WriteTo(w); err != nil {
		r.logger.Debug("writing dns answer", zap.Error(err))
	}

	r.stats.query(result)
	if r.logQueries {
		var name, qtype string
		if len(req.Question) == 1 {
			name, qtype = req.Question[0].Header().Name, dnsutil.TypeToString(dns.RRToType(req.Question[0]))
		}
		r.logger.Info("dns query",
			zap.String("client", client.String()),
			zap.String("name", name),
			zap.String("type", qtype),
			zap.String("result", result),
			zap.String("rcode", dnsutil.RcodeToString(resp.Rcode)))
	}
}

// pack encodes m, truncating it (TC set, records dropped) when it doesn't
// fit in limit bytes, so the client retries over TCP.
func pack(m *dns.Msg, limit int) error {
	m.Data = nil
	if err := m.Pack(); err != nil {
		return err
	}
	if len(m.Data) <= limit {
		return nil
	}
	dnsutil.Truncate(m)
	m.Data = nil
	return m.Pack()
}

// resolve computes the answer to req from client and the result label.
func (r *resolver) resolve(ctx context.Context, client netip.Addr, req *dns.Msg) (*dns.Msg, string) {
	if !r.acl.allowed(client) {
		return reply(req, dns.RcodeRefused), resultRefused
	}
	// The agent's own checks come from loopback; only network clients
	// are rate limited.
	if !client.IsLoopback() && !r.limiter.allow(client) {
		return reply(req, dns.RcodeRefused), resultLimited
	}
	if req.Opcode != dns.OpcodeQuery {
		return reply(req, dns.RcodeNotImplemented), resultBad
	}
	if len(req.Question) != 1 {
		return reply(req, dns.RcodeFormatError), resultBad
	}
	q := req.Question[0]
	if q.Header().Class != dns.ClassINET {
		return reply(req, dns.RcodeRefused), resultRefused
	}
	name := strings.ToLower(dnsutil.Fqdn(q.Header().Name))
	qtype := dns.RRToType(q)

	if rrs, ok := r.table.lookup(name); ok {
		return r.answerOwned(req, name, qtype, rrs)
	}
	if z := r.zones.find(name); z != nil && !z.explicit {
		return r.answerMissing(req, name, qtype, z)
	}
	return r.forward(ctx, req, name)
}

// answerOwned answers a name the agent owns.
func (r *resolver) answerOwned(req *dns.Msg, name string, qtype uint16, rrs []dns.RR) (*dns.Msg, string) {
	resp := r.local(req, dns.RcodeSuccess)
	asked := req.Question[0].Header().Name
	for _, rr := range rrs {
		t := dns.RRToType(rr)
		switch {
		case t == qtype || qtype == dns.TypeANY:
			resp.Answer = append(resp.Answer, retarget(rr, asked))
		case t == dns.TypeCNAME:
			resp.Answer = append(resp.Answer, retarget(rr, asked))
			if target, ok := r.table.lookup(rr.(*dns.CNAME).Target); ok {
				for _, trr := range target {
					if dns.RRToType(trr) == qtype {
						resp.Answer = append(resp.Answer, trr)
					}
				}
			}
		}
	}
	if len(resp.Answer) > 0 {
		return resp, resultLocal
	}
	if z := r.zones.find(name); z != nil {
		resp.Ns = []dns.RR{r.soa(z)}
	}
	return resp, resultNoData
}

// answerMissing answers a name under an authoritative zone that has no
// owned records: SOA at the apex, NODATA for names above owned names, and
// NXDOMAIN otherwise, always with the zone's SOA.
func (r *resolver) answerMissing(req *dns.Msg, name string, qtype uint16, z *zone) (*dns.Msg, string) {
	if name == z.name {
		resp := r.local(req, dns.RcodeSuccess)
		if qtype == dns.TypeSOA || qtype == dns.TypeANY {
			resp.Answer = []dns.RR{r.soa(z)}
			return resp, resultLocal
		}
		resp.Ns = []dns.RR{r.soa(z)}
		return resp, resultNoData
	}
	if r.table.hasDescendant(name) {
		resp := r.local(req, dns.RcodeSuccess)
		resp.Ns = []dns.RR{r.soa(z)}
		return resp, resultNoData
	}
	resp := r.local(req, dns.RcodeNameError)
	resp.Ns = []dns.RR{r.soa(z)}
	return resp, resultNXDomain
}

// forward sends a name the agent doesn't own to its forwarder, then to the
// default upstreams when the forwarder allows it. Only names no forwarder
// claims are cached: forwarders point at other agents and private
// servers, whose answers must be fresh so a change shows at once
// everywhere; the cache is for internet names.
func (r *resolver) forward(ctx context.Context, req *dns.Msg, name string) (*dns.Msg, string) {
	var chains [][]upstream
	f := r.forwarders.find(name)
	switch {
	case f != nil:
		chains = append(chains, f.upstreams)
		if f.fallback && len(r.defaults) > 0 {
			chains = append(chains, r.defaults)
		}
	case len(r.defaults) > 0:
		chains = append(chains, r.defaults)
	}
	if len(chains) == 0 {
		return reply(req, dns.RcodeRefused), resultRefused
	}

	cacheable := f == nil
	key := cacheKey(req.Question[0], req.Security)
	if cacheable {
		if cached := r.cache.get(key); cached != nil {
			return r.fromUpstream(req, cached), resultCache
		}
	}

	for _, ups := range chains {
		resp, _, err := forward(ctx, r.exchanger, ups, req)
		if err != nil {
			r.stats.upstreamFailure(upstreamsLabel(ups))
			r.logger.Debug("forwarding failed", zap.String("name", name), zap.Error(err))
			continue
		}
		if cacheable {
			r.cache.put(key, resp)
		}
		return r.fromUpstream(req, resp), resultForwarded
	}
	return reply(req, dns.RcodeServerFailure), resultUpstream
}

// fromUpstream adapts an upstream answer to the client's request: the
// client's ID and question, recursion flags, and EDNS only if the client
// used it. The upstream's own EDNS options are dropped.
func (r *resolver) fromUpstream(req, up *dns.Msg) *dns.Msg {
	resp := cloneMsg(up)
	resp.ID = req.ID
	resp.Question = req.Question
	resp.Response = true
	resp.Opcode = req.Opcode
	resp.RecursionDesired = req.RecursionDesired
	resp.CheckingDisabled = req.CheckingDisabled
	resp.RecursionAvailable = true
	resp.Authoritative = false
	setEDNS(resp, req)
	return resp
}

// local starts an authoritative answer.
func (r *resolver) local(req *dns.Msg, rcode uint16) *dns.Msg {
	resp := reply(req, rcode)
	resp.Authoritative = true
	return resp
}

// setEDNS gives resp an OPT record when req had one, with our buffer size
// and the client's DO bit, and none otherwise.
func setEDNS(resp, req *dns.Msg) {
	resp.Version, resp.Flags = 0, 0
	resp.CompactAnswers, resp.Delegation = false, false
	resp.Pseudo = nil
	if req.UDPSize == 0 {
		resp.UDPSize, resp.Security = 0, false
		return
	}
	resp.UDPSize, resp.Security = ednsSize, req.Security
}

func (r *resolver) soa(z *zone) *dns.SOA {
	soa := &dns.SOA{Hdr: dns.Header{Name: z.name, Class: dns.ClassINET, TTL: defaultNegativeTTL}}
	soa.Ns = "ns." + z.name
	soa.Mbox = "hostmaster." + z.name
	soa.Serial = r.serial
	soa.Refresh = soaRefresh
	soa.Retry = soaRetry
	soa.Expire = soaExpire
	soa.Minttl = defaultNegativeTTL
	return soa
}

// reply starts an answer to req with rcode, echoing its ID, opcode,
// question and RD/CD bits, and EDNS when req used it.
func reply(req *dns.Msg, rcode uint16) *dns.Msg {
	resp := new(dns.Msg)
	resp.ID = req.ID
	resp.Opcode = req.Opcode
	resp.Response = true
	resp.RecursionDesired = req.RecursionDesired
	resp.CheckingDisabled = req.CheckingDisabled
	resp.RecursionAvailable = true
	resp.Rcode = rcode
	if req.Opcode == dns.OpcodeQuery && len(req.Question) == 1 {
		resp.Question = req.Question
	}
	setEDNS(resp, req)
	return resp
}

// retarget returns rr with the owner name spelled as the client asked.
func retarget(rr dns.RR, name string) dns.RR {
	if rr.Header().Name == name {
		return rr
	}
	c := rr.Clone()
	c.Header().Name = name
	return c
}

func upstreamsLabel(ups []upstream) string {
	parts := make([]string, len(ups))
	for i, u := range ups {
		parts[i] = u.String()
	}
	return strings.Join(parts, ",")
}
