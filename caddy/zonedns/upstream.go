package zonedns

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"codeberg.org/miekg/dns"
	"codeberg.org/miekg/dns/dnsutil"
)

// upstream is a provisioned Upstream.
type upstream struct {
	proto      string // udp, tcp or tls
	addr       string // host:port
	serverName string
}

func (u upstream) String() string { return u.proto + "://" + u.addr }

func buildUpstreams(in []Upstream) ([]upstream, error) {
	out := make([]upstream, 0, len(in))
	for i, u := range in {
		proto := strings.ToLower(u.Proto)
		if proto == "" {
			proto = "udp"
		}
		port := "53"
		switch proto {
		case "udp", "tcp":
		case "tls":
			port = "853"
		default:
			return nil, fmt.Errorf("upstream %d: proto %q (want udp, tcp or tls)", i, u.Proto)
		}
		if u.Addr == "" {
			return nil, fmt.Errorf("upstream %d: addr is required", i)
		}
		addr := u.Addr
		if _, _, err := net.SplitHostPort(addr); err != nil {
			addr = net.JoinHostPort(strings.Trim(addr, "[]"), port)
		}
		host, _, _ := net.SplitHostPort(addr)
		sn := u.ServerName
		if proto == "tls" && sn == "" {
			if net.ParseIP(host) != nil {
				return nil, fmt.Errorf("upstream %d: server_name is required for tls to an IP address", i)
			}
			sn = host
		}
		out = append(out, upstream{proto: proto, addr: addr, serverName: sn})
	}
	return out, nil
}

// exchanger sends one query to one upstream. Tests replace it.
type exchanger interface {
	exchange(ctx context.Context, u upstream, req *dns.Msg) (*dns.Msg, error)
}

type netExchanger struct {
	timeout time.Duration
}

func (n *netExchanger) client(tlsConf *tls.Config) *dns.Client {
	return &dns.Client{Transport: &dns.Transport{
		Dialer:       &net.Dialer{Timeout: n.timeout, KeepAlive: -1},
		ReadTimeout:  n.timeout,
		WriteTimeout: n.timeout,
		TLSConfig:    tlsConf,
	}}
}

// exchange sends req to u, retrying over TCP when a UDP answer is
// truncated. req is packed by the client, so its Data must not be shared.
func (n *netExchanger) exchange(ctx context.Context, u upstream, req *dns.Msg) (*dns.Msg, error) {
	ctx, cancel := context.WithTimeout(ctx, n.timeout)
	defer cancel()
	switch u.proto {
	case "tls":
		c := n.client(&tls.Config{ServerName: u.serverName, MinVersion: tls.VersionTLS12})
		resp, _, err := c.Exchange(ctx, req, "tcp", u.addr)
		return resp, err
	case "tcp":
		resp, _, err := n.client(nil).Exchange(ctx, req, "tcp", u.addr)
		return resp, err
	}
	resp, _, err := n.client(nil).Exchange(ctx, req, "udp", u.addr)
	if err == nil && resp.Truncated {
		req.Data = nil
		resp, _, err = n.client(nil).Exchange(ctx, req, "tcp", u.addr)
	}
	return resp, err
}

var errNoUpstream = errors.New("no upstream answered")

// forward tries each upstream of server s in order and returns the first
// usable answer. SERVFAIL and REFUSED answers count as failures, so the
// next upstream is tried, and so does an answer with an address s must
// never give (its reject list); other answers (NXDOMAIN included) are
// final. The query sent upstream always advertises EDNS with ednsSize;
// the client's DO bit is kept.
func forward(ctx context.Context, ex exchanger, s *dnsServer, req *dns.Msg) (*dns.Msg, error) {
	return exchangeServer(ctx, ex, s, req, true)
}

// ask is forward without the reject list: the first usable answer, even
// one with a rejected address (LookupServer reports those).
func ask(ctx context.Context, ex exchanger, s *dnsServer, req *dns.Msg) (*dns.Msg, error) {
	return exchangeServer(ctx, ex, s, req, false)
}

func exchangeServer(ctx context.Context, ex exchanger, s *dnsServer, req *dns.Msg, reject bool) (*dns.Msg, error) {
	var lastErr error = errNoUpstream
	for _, u := range s.upstreams {
		q := upstreamQuery(req)
		resp, err := ex.exchange(ctx, u, q)
		if err != nil {
			lastErr = fmt.Errorf("%s: %w", u, err)
			continue
		}
		if resp.Rcode == dns.RcodeServerFailure || resp.Rcode == dns.RcodeRefused {
			lastErr = fmt.Errorf("%s: %s", u, dnsutil.RcodeToString(resp.Rcode))
			continue
		}
		if reject && s.rejects(resp) {
			lastErr = fmt.Errorf("%s: answered with a rejected address", u)
			continue
		}
		return resp, nil
	}
	return nil, lastErr
}

// upstreamQuery builds a fresh query for req's question: a new ID, its own
// buffer, and none of the client's EDNS options.
func upstreamQuery(req *dns.Msg) *dns.Msg {
	q := new(dns.Msg)
	q.ID = dns.ID()
	q.Opcode = dns.OpcodeQuery
	q.RecursionDesired = true
	q.CheckingDisabled = req.CheckingDisabled
	q.Security = req.Security
	q.UDPSize = ednsSize
	q.Question = []dns.RR{req.Question[0].Clone()}
	return q
}
