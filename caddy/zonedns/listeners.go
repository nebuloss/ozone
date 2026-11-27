package zonedns

import (
	"context"
	"fmt"
	"net"
	"sync"
	"sync/atomic"

	"codeberg.org/miekg/dns"
	"github.com/caddyserver/caddy/v2"
)

// listeners holds the DNS sockets across config reloads. On Linux, Caddy's
// own Listen opens a new SO_REUSEPORT socket for each config: during a
// reload the kernel spreads queries over the old and the new socket, and
// whatever is queued in the old one when it closes is lost. Here one
// socket and one server live as long as some config uses the address, and
// a reload only swaps the resolver they answer with.
var listeners = caddy.NewUsagePool()

// sharedServer is one listening address, answered by the resolver of the
// most recently started config that uses it.
type sharedServer struct {
	srv *dns.Server

	mu      sync.Mutex
	owners  []*resolver // in start order; the last one answers
	current atomic.Pointer[resolver]
}

// ServeDNS hands the query to the current resolver.
func (s *sharedServer) ServeDNS(ctx context.Context, w dns.ResponseWriter, req *dns.Msg) {
	r := s.current.Load()
	if r == nil {
		resp := reply(req, dns.RcodeRefused)
		if err := resp.Pack(); err == nil {
			_, _ = resp.WriteTo(w)
		}
		return
	}
	r.ServeDNS(ctx, w, req)
}

func (s *sharedServer) attach(r *resolver) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.owners = append(s.owners, r)
	s.current.Store(r)
}

// detach removes r. If r was answering, the previous owner takes over: a
// config that fails to start hands the address back to the running one.
func (s *sharedServer) detach(r *resolver) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, o := range s.owners {
		if o == r {
			s.owners = append(s.owners[:i], s.owners[i+1:]...)
			break
		}
	}
	if n := len(s.owners); n > 0 {
		s.current.Store(s.owners[n-1])
	} else {
		s.current.Store(nil)
	}
}

// Destruct closes the socket once no config uses it.
func (s *sharedServer) Destruct() error {
	s.srv.Shutdown(context.Background())
	return nil
}

// openShared opens the socket for na and starts its server.
func openShared(na caddy.NetworkAddress) (*sharedServer, error) {
	s := &sharedServer{}
	srv := &dns.Server{Handler: s, UDPSize: dns.DefaultMsgSize}
	addr := na.JoinHostPort(0)
	switch na.Network {
	case "udp", "udp4", "udp6":
		pc, err := net.ListenPacket(na.Network, addr)
		if err != nil {
			return nil, err
		}
		srv.PacketConn, srv.Net = pc, "udp"
	default:
		ln, err := net.Listen(na.Network, addr)
		if err != nil {
			return nil, err
		}
		srv.Listener, srv.Net = ln, "tcp"
	}
	// Shutdown is only safe once the server has started, so wait for it.
	started := make(chan struct{})
	srv.NotifyStartedFunc = func(context.Context) { close(started) }
	failed := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil {
			failed <- err
		}
	}()
	select {
	case <-started:
	case err := <-failed:
		if srv.PacketConn != nil {
			_ = srv.PacketConn.Close()
		}
		if srv.Listener != nil {
			_ = srv.Listener.Close()
		}
		return nil, err
	}
	s.srv = srv
	return s, nil
}

// lease is one config's use of a shared server.
type lease struct {
	key    string
	server *sharedServer
}

// acquire attaches r to the server for na, opening it if needed.
func acquire(na caddy.NetworkAddress, r *resolver) (lease, error) {
	key := na.Network + "/" + na.JoinHostPort(0)
	val, _, err := listeners.LoadOrNew(key, func() (caddy.Destructor, error) {
		return openShared(na)
	})
	if err != nil {
		return lease{}, fmt.Errorf("listen %s: %w", key, err)
	}
	s := val.(*sharedServer)
	s.attach(r)
	return lease{key: key, server: s}, nil
}

// release detaches r, closing the server if r was its last user.
func (l lease) release(r *resolver) {
	l.server.detach(r)
	_, _ = listeners.Delete(l.key)
}
