package zonedns

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// acl decides which clients may query.
type acl struct {
	prefixes []netip.Prefix
}

func newACL(allow []string) (*acl, error) {
	a := &acl{}
	for i, s := range allow {
		s = strings.TrimSpace(s)
		var p netip.Prefix
		var err error
		if strings.Contains(s, "/") {
			p, err = netip.ParsePrefix(s)
		} else {
			var ip netip.Addr
			ip, err = netip.ParseAddr(s)
			if err == nil {
				p = netip.PrefixFrom(ip, ip.BitLen())
			}
		}
		if err != nil {
			return nil, fmt.Errorf("allow[%d]: %q is not an address or CIDR", i, s)
		}
		a.prefixes = append(a.prefixes, p.Masked())
	}
	return a, nil
}

// allowed reports whether addr may query. Loopback always may.
func (a *acl) allowed(addr netip.Addr) bool {
	addr = addr.Unmap()
	if addr.IsLoopback() {
		return true
	}
	for _, p := range a.prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// clientAddr extracts the IP of a DNS client.
func clientAddr(a net.Addr) netip.Addr {
	switch v := a.(type) {
	case *net.UDPAddr:
		ip, _ := netip.AddrFromSlice(v.IP)
		return ip.Unmap()
	case *net.TCPAddr:
		ip, _ := netip.AddrFromSlice(v.IP)
		return ip.Unmap()
	}
	if ap, err := netip.ParseAddrPort(a.String()); err == nil {
		return ap.Addr().Unmap()
	}
	return netip.Addr{}
}

// limiter applies a per-client token bucket. Idle buckets are dropped.
type limiter struct {
	mu      sync.Mutex
	rate    rate.Limit
	burst   int
	clients map[netip.Addr]*clientBucket
	sweep   time.Time
	now     func() time.Time
}

type clientBucket struct {
	l    *rate.Limiter
	seen time.Time
}

// newLimiter returns nil (no limit) for a non-positive rate.
func newLimiter(perSecond float64) *limiter {
	if perSecond <= 0 {
		return nil
	}
	burst := max(int(perSecond*2), 1)
	return &limiter{rate: rate.Limit(perSecond), burst: burst, clients: map[netip.Addr]*clientBucket{}, now: time.Now}
}

func (l *limiter) allow(addr netip.Addr) bool {
	if l == nil {
		return true
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.sweep) > time.Minute {
		for k, b := range l.clients {
			if now.Sub(b.seen) > time.Minute {
				delete(l.clients, k)
			}
		}
		l.sweep = now
	}
	b, ok := l.clients[addr]
	if !ok {
		b = &clientBucket{l: rate.NewLimiter(l.rate, l.burst)}
		l.clients[addr] = b
	}
	b.seen = now
	return b.l.AllowN(now, 1)
}
