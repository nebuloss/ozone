package zonedns

import (
	"context"
	"encoding/json"
	"net"
	"strconv"
	"testing"

	"codeberg.org/miekg/dns"
	"github.com/caddyserver/caddy/v2"
)

// TestReloadKeepsConnectionsAndCache reloads Caddy with changes of every
// kind and checks what each one keeps: the answer cache survives a change
// of records, never serving a stale record; the connection to an upstream
// survives as long as the upstream is configured; health too.
func TestReloadKeepsConnectionsAndCache(t *testing.T) {
	up1 := startFakeUpstream(t, true, "192.0.2.1")
	up2 := startFakeUpstream(t, false, "192.0.2.2")
	dnsAddr := net.JoinHostPort("127.0.0.1", strconv.Itoa(freePort(t)))
	tlsUp := upstream{proto: "tls", addr: up1.addr, serverName: "dns.test"}

	// Hold the TLS upstream's peer first, to make it trust up1's
	// certificate; the configs below then share it.
	p, err := acquirePeer(tlsUp)
	if err != nil {
		t.Fatal(err)
	}
	p.tlsConf.RootCAs = up1.roots
	held := true
	release := func() {
		if held {
			releasePeer(peerKey(tlsUp))
			held = false
		}
	}
	t.Cleanup(release)

	load := func(record string, cacheSize int, ups ...map[string]any) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{
			"admin":   map[string]any{"disabled": true},
			"logging": map[string]any{"logs": map[string]any{"default": map[string]any{"level": "ERROR"}}},
			"apps": map[string]any{"zonedns": map[string]any{
				"listen":          []string{"udp/" + dnsAddr},
				"zones":           []any{map[string]any{"name": "example"}},
				"skip_site_names": true,
				"records":         []any{map[string]any{"name": "r.example", "type": "A", "value": record}},
				"servers":         []any{map[string]any{"name": "public", "upstreams": ups}},
				"cache_size":      cacheSize,
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := caddy.Load(raw, true); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(name string) string {
		t.Helper()
		resp, _, err := dns.NewClient().Exchange(context.Background(), query(name, dns.TypeA), "udp", dnsAddr)
		if err != nil || len(resp.Answer) != 1 {
			t.Fatalf("%s: %v %v", name, resp, err)
		}
		return resp.Answer[0].(*dns.A).Addr.String()
	}
	tlsConf := map[string]any{"proto": "tls", "addr": up1.addr, "server_name": "dns.test"}
	tcpConf := map[string]any{"proto": "tcp", "addr": up2.addr}

	load("10.0.0.1", 100, tlsConf)
	t.Cleanup(func() { _ = caddy.Stop() })
	if got := ask("www.test."); got != "192.0.2.1" {
		t.Fatalf("www.test.: %s", got)
	}
	if got := ask("r.example."); got != "10.0.0.1" {
		t.Fatalf("r.example.: %s", got)
	}

	// A new record: answered at once; www.test. still from the cache.
	load("10.0.0.2", 100, tlsConf)
	if got := ask("r.example."); got != "10.0.0.2" {
		t.Errorf("r.example. after the change: %s", got)
	}
	ask("www.test.")
	if _, _, queries, _ := up1.counts(); queries != 1 {
		t.Errorf("www.test. asked upstream %d times across a records-only reload, want 1", queries)
	}

	// Another cache size: a new cache, but the same upstream and its
	// kept connection.
	load("10.0.0.2", 200, tlsConf)
	ask("www.test.")
	if conns, _, queries, _ := up1.counts(); queries != 2 || conns != 1 {
		t.Errorf("after a cache size change: %d queries, %d handshakes; want 2, 1", queries, conns)
	}

	// A second upstream: the servers changed, so the cache starts
	// fresh; the first upstream, still configured, keeps its connection.
	load("10.0.0.2", 200, tlsConf, tcpConf)
	ask("www.test.")
	if conns, _, queries, _ := up1.counts(); queries != 3 || conns != 1 {
		t.Errorf("after a servers change: %d queries, %d handshakes; want 3, 1", queries, conns)
	}

	// The TLS upstream removed: once nothing holds it, its connection
	// closes.
	load("10.0.0.2", 200, tcpConf)
	if got := ask("www.test."); got != "192.0.2.2" {
		t.Errorf("www.test. from the remaining upstream: %s", got)
	}
	release()
	up1.waitOpen(t, 0)
	if _, ok := peers.References(peerKey(tlsUp)); ok {
		t.Error("a removed upstream's state is still held")
	}

	// Stopping Caddy closes the rest.
	if err := caddy.Stop(); err != nil {
		t.Fatal(err)
	}
	up2.waitOpen(t, 0)
}
