package zonedns

import (
	"context"
	"crypto/tls"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"codeberg.org/miekg/dns"
	"github.com/caddyserver/caddy/v2"
)

const (
	// maxIdleConns is how many idle connections are kept per tcp or tls
	// upstream. A burst opens as many as it needs; only these stay.
	maxIdleConns = 4
	// idleTimeout closes a kept connection nobody has used for that long,
	// before most servers would close it themselves (unbound's default is
	// 30 s too), so a reused connection is rarely one the server dropped.
	idleTimeout = 30 * time.Second
	// downFor is how long an upstream that timed out or refused the
	// connection is tried after the others.
	downFor = 30 * time.Second
	// probeWait is how long the other queries keep an upstream last while
	// one query tries it again after downFor. Longer than the default
	// upstream timeout, so one probe at a time.
	probeWait = 5 * time.Second
)

// peers holds what is known of each upstream across config reloads: its
// idle connections, its TLS session cache and whether it is down. Like
// listeners, an entry lives as long as some config uses the upstream: a
// reload that keeps it keeps its warm connections and its health, and one
// that drops it closes them.
var peers = caddy.NewUsagePool()

// peerKey identifies an upstream: the same address over another protocol,
// or checked against another name, is another peer.
func peerKey(u upstream) string { return u.proto + "://" + u.addr + "#" + u.serverName }

// peer is the state of one upstream shared by every config that uses it.
type peer struct {
	proto   string
	addr    string
	tlsConf *tls.Config // tls only; one per peer so sessions resume

	mu     sync.Mutex
	idle   []*idleConn // most recently used last
	closed bool

	// failing is set by a timeout or a connection failure and cleared by
	// an answer. While now is before downUntil, the upstream is tried
	// after the others.
	failing   bool
	downUntil time.Time

	dials atomic.Uint64 // connections opened (handshakes, for tls)
}

type idleConn struct {
	conn  net.Conn
	timer *time.Timer
}

func newPeer(u upstream) *peer {
	p := &peer{proto: u.proto, addr: u.addr}
	if u.proto == "tls" {
		p.tlsConf = &tls.Config{
			ServerName:         u.serverName,
			MinVersion:         tls.VersionTLS12,
			ClientSessionCache: tls.NewLRUClientSessionCache(maxIdleConns),
		}
	}
	return p
}

// acquirePeer returns the shared peer for u, creating it if no config
// uses u yet. Each call must be paired with a releasePeer.
func acquirePeer(u upstream) (*peer, error) {
	val, _, err := peers.LoadOrNew(peerKey(u), func() (caddy.Destructor, error) {
		return newPeer(u), nil
	})
	if err != nil {
		return nil, err
	}
	return val.(*peer), nil
}

func releasePeer(key string) { _, _ = peers.Delete(key) }

// Destruct closes the idle connections once no config uses the upstream.
func (p *peer) Destruct() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	for _, ic := range p.idle {
		ic.timer.Stop()
		_ = ic.conn.Close()
	}
	p.idle = nil
	return nil
}

// get takes the most recently used idle connection, or nil.
func (p *peer) get() net.Conn {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := len(p.idle)
	if n == 0 {
		return nil
	}
	ic := p.idle[n-1]
	p.idle = p.idle[:n-1]
	ic.timer.Stop()
	return ic.conn
}

// put keeps conn for the next query, unless enough are kept already.
func (p *peer) put(conn net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed || len(p.idle) >= maxIdleConns {
		_ = conn.Close()
		return
	}
	ic := &idleConn{conn: conn}
	ic.timer = time.AfterFunc(idleTimeout, func() { p.expire(ic) })
	p.idle = append(p.idle, ic)
}

// expire closes ic if it is still idle; get may have taken it meanwhile.
func (p *peer) expire(ic *idleConn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, x := range p.idle {
		if x == ic {
			p.idle = append(p.idle[:i], p.idle[i+1:]...)
			_ = ic.conn.Close()
			return
		}
	}
}

func (p *peer) idleCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.idle)
}

// dial opens a connection to the upstream, TLS handshake included, within
// ctx's deadline.
func (p *peer) dial(ctx context.Context) (net.Conn, error) {
	p.dials.Add(1)
	d := &net.Dialer{KeepAlive: -1}
	if p.tlsConf != nil {
		return (&tls.Dialer{NetDialer: d, Config: p.tlsConf}).DialContext(ctx, "tcp", p.addr)
	}
	return d.DialContext(ctx, "tcp", p.addr)
}

// exchangeStream sends req over a kept connection when there is one, and
// keeps the connection for the next query when it answered. A kept
// connection the server closed meanwhile fails at once; the query is then
// sent once more, over a new connection, within the same deadline.
func (p *peer) exchangeStream(ctx context.Context, req *dns.Msg) (*dns.Msg, error) {
	if conn := p.get(); conn != nil {
		resp, err := p.roundTrip(ctx, conn, req)
		if err == nil || ctx.Err() != nil {
			return resp, err
		}
		req.Data = nil
	}
	conn, err := p.dial(ctx)
	if err != nil {
		return nil, err
	}
	return p.roundTrip(ctx, conn, req)
}

// roundTrip sends one query on conn and reads its answer. conn goes back
// to the idle list after an answer, and is closed after anything else: a
// late answer to a query given up on must never be read as the next one's.
func (p *peer) roundTrip(ctx context.Context, conn net.Conn, req *dns.Msg) (*dns.Msg, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(defaultUpstreamTimeout)
	}
	_ = conn.SetDeadline(deadline)
	// The client sets its own read deadline; this one makes a cancelled
	// ctx (the server shutting down) end the read early.
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	c := &dns.Client{Transport: &dns.Transport{ReadTimeout: time.Until(deadline)}}
	resp, _, err := c.ExchangeWithConn(ctx, req, conn)
	if !stop() || err != nil {
		_ = conn.Close()
		return resp, err
	}
	_ = conn.SetDeadline(time.Time{})
	p.put(conn)
	return resp, nil
}

// usable reports whether the upstream should be tried in its configured
// place. Once downFor has passed, one query is let through to try it
// again; the others keep it last until that query reports.
func (p *peer) usable(now time.Time) bool {
	if p == nil {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.failing {
		return true
	}
	if now.Before(p.downUntil) {
		return false
	}
	p.downUntil = now.Add(probeWait)
	return true
}

// report records the outcome of a query: any answer (SERVFAIL included:
// the upstream is reachable) clears a failure, a timeout or a connection
// error marks the upstream down for downFor.
func (p *peer) report(answered bool, now time.Time) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if answered {
		p.failing, p.downUntil = false, time.Time{}
		return
	}
	p.failing, p.downUntil = true, now.Add(downFor)
}
