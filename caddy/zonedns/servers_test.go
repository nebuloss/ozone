package zonedns

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"codeberg.org/miekg/dns"
	"go.uber.org/zap"

	"github.com/nebuloss/ozone/caddy/accesslog"
)

// serversResolver forwards insia.net to "zeetim" except hermes.insia.net,
// which "office" answers when not excepted further; "office" also owns
// lab.insia.net with a reject list; "public" is a default that excepts
// secret.test; "backup" is the second default.
func serversResolver(t *testing.T, ex *fakeExchanger) *resolver {
	t.Helper()
	r := newTestResolver(t, ex)
	servers, err := buildServers([]Server{
		{Name: "public", Upstreams: []Upstream{{Addr: "9.9.9.9"}}, Except: []string{"secret.test."}},
		{Name: "backup", Upstreams: []Upstream{{Addr: "1.1.1.1"}}},
		{Name: "zeetim", Names: []string{"insia.net."}, Except: []string{"hermes.insia.net."}, Upstreams: []Upstream{{Addr: "192.168.200.19"}}, NoFallback: true},
		{Name: "office", Names: []string{"net.", "lab.insia.net."}, Except: []string{"deep.lab.insia.net."}, Reject: []string{"192.168.1.0/24"}, Upstreams: []Upstream{{Addr: "10.2.0.1"}, {Addr: "10.2.0.2"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.servers = servers
	return r
}

func TestServerChoice(t *testing.T) {
	r := serversResolver(t, &fakeExchanger{})
	for name, want := range map[string]string{
		"insia.net.":                "zeetim",
		"www.insia.net.":            "zeetim",
		"hermes.insia.net.":         "office", // excepted by zeetim: the next most specific, net.
		"x.hermes.insia.net.":       "office",
		"a.lab.insia.net.":          "office", // the most specific: lab.insia.net beats insia.net
		"x.deep.lab.insia.net.":     "zeetim", // office excepts it: the next, insia.net
		"example.net.":              "office",
		"example.org.":              "",
		"secret.test.":              "",
		"winsia.net.":               "office",
		"hermes.insia.net.example.": "",
	} {
		s := r.servers.find(name)
		got := ""
		if s != nil {
			got = s.name
		}
		if got != want {
			t.Errorf("%s: server %q, want %q", name, got, want)
		}
	}
	var defs []string
	for _, s := range r.servers.defaultsFor("a.secret.test.") {
		defs = append(defs, s.name)
	}
	if strings.Join(defs, ",") != "backup" {
		t.Errorf("defaults for an excepted name: %v", defs)
	}
}

func TestResolveServers(t *testing.T) {
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){
		"192.168.200.19:53": upstreamA("10.20.0.1"),
		"10.2.0.1:53":       upstreamA("10.30.0.1"),
		"9.9.9.9:53":        upstreamA("192.0.2.1"),
		"1.1.1.1:53":        upstreamA("192.0.2.2"),
	}}
	r := serversResolver(t, ex)
	ctx := context.Background()
	for _, tt := range []struct{ name, server, answer, calls string }{
		{"www.insia.net.", "zeetim", "10.20.0.1", "192.168.200.19:53"},
		{"hermes.insia.net.", "office", "10.30.0.1", "10.2.0.1:53"},
		{"example.org.", "public", "192.0.2.1", "9.9.9.9:53"},
		{"a.secret.test.", "backup", "192.0.2.2", "1.1.1.1:53"},
	} {
		ex.calls = nil
		resp, result, server := r.resolve(ctx, lan, query(tt.name, dns.TypeA))
		if result != resultForwarded || server != tt.server || len(resp.Answer) != 1 || !strings.HasSuffix(resp.Answer[0].String(), tt.answer) || strings.Join(ex.calls, ",") != tt.calls {
			t.Errorf("%s: %s by %q %v after %v, want %s by %s after %s", tt.name, result, server, answers(resp), ex.calls, tt.answer, tt.server, tt.calls)
		}
	}
	// Defaults are cached, and the cache remembers who answered.
	ex.calls = nil
	if _, result, server := r.resolve(ctx, lan, query("example.org.", dns.TypeA)); result != resultCache || server != "public" || len(ex.calls) != 0 {
		t.Errorf("cached: %s %q %v", result, server, ex.calls)
	}
}

func TestResolveReject(t *testing.T) {
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){
		"10.2.0.1:53": upstreamA("192.168.1.20"), // a captive answer: rejected
		"10.2.0.2:53": upstreamA("192.168.1.21"),
		"9.9.9.9:53":  upstreamA("203.0.113.7"),
	}}
	r := serversResolver(t, ex)
	ctx := context.Background()
	// office's upstreams both answer with a rejected address: office
	// failed, the defaults answer.
	resp, result, server := r.resolve(ctx, lan, query("example.net.", dns.TypeA))
	if result != resultForwarded || server != "public" || strings.Join(answers(resp), "") != "example.net. A 203.0.113.7" {
		t.Fatalf("rejected answer: %s by %q %v", result, server, answers(resp))
	}
	if got := strings.Join(ex.calls, ","); got != "10.2.0.1:53,10.2.0.2:53,9.9.9.9:53" {
		t.Errorf("calls %s", got)
	}
	if countOf(r.stats.snapshot().UpstreamFailures, "office") != 1 {
		t.Errorf("failure not counted: %+v", r.stats.snapshot().UpstreamFailures)
	}
	// An address outside the reject list is fine.
	ex.answers["10.2.0.1:53"] = upstreamA("10.30.0.1")
	if _, result, server := r.resolve(ctx, lan, query("example.net.", dns.TypeA)); result != resultForwarded || server != "office" {
		t.Errorf("accepted answer: %s by %q", result, server)
	}
	// A rejected answer from a no_fallback server: SERVFAIL, nothing else
	// asked.
	r2 := serversResolver(t, ex)
	r2.servers.named[0].reject = r.servers.named[1].reject // zeetim rejects 192.168.1.0/24 too
	ex.answers["192.168.200.19:53"] = upstreamA("192.168.1.5")
	ex.calls = nil
	resp, result, _ = r2.resolve(ctx, lan, query("www.insia.net.", dns.TypeA))
	if result != resultUpstream || resp.Rcode != dns.RcodeServerFailure || strings.Join(ex.calls, ",") != "192.168.200.19:53" {
		t.Errorf("no fallback: %s %s after %v", result, dns.RcodeToString[resp.Rcode], ex.calls)
	}
}

func TestResolveFallbackOrder(t *testing.T) {
	// office fails, and so does the first default: the second answers.
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){
		"9.9.9.9:53": upstreamRcode(dns.RcodeServerFailure),
		"1.1.1.1:53": upstreamA("192.0.2.2"),
	}}
	r := serversResolver(t, ex)
	_, result, server := r.resolve(context.Background(), lan, query("example.net.", dns.TypeA))
	if result != resultForwarded || server != "backup" || strings.Join(ex.calls, ",") != "10.2.0.1:53,10.2.0.2:53,9.9.9.9:53,1.1.1.1:53" {
		t.Errorf("%s by %q after %v", result, server, ex.calls)
	}
	// Answers that fell back aren't cached: the name is office's.
	ex.calls = nil
	if _, result, _ := r.resolve(context.Background(), lan, query("example.net.", dns.TypeA)); result == resultCache {
		t.Error("a named server's name was cached")
	}
}

func TestServerInLiveLogAndLookup(t *testing.T) {
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){"192.168.200.19:53": upstreamA("10.20.0.1")}}
	r := serversResolver(t, ex)
	r.logger = zap.NewNop()
	before := accesslog.Since(context.Background(), 0, 0, 0).Last
	w := &recorder{local: &net.TCPAddr{IP: net.ParseIP("10.0.10.1"), Port: 53}, remote: &net.TCPAddr{IP: net.ParseIP("10.0.10.6"), Port: 5353}}
	r.ServeDNS(context.Background(), w, query("www.insia.net.", dns.TypeA))
	var got []accesslog.Entry
	for _, e := range accesslog.Since(context.Background(), before, 0, 0).Entries {
		if e.Client == "10.0.10.6" {
			got = append(got, e)
		}
	}
	if len(got) != 1 || got[0].Server != "zeetim" || got[0].Result != resultForwarded {
		t.Fatalf("live entries: %+v", got)
	}
	a := &App{resolver: r}
	ans, err := a.Lookup(context.Background(), "www.insia.net", dns.TypeA)
	if err != nil || ans.Server != "zeetim" || ans.Values[0] != "10.20.0.1" {
		t.Errorf("lookup: %+v %v", ans, err)
	}
	if ans, _ := a.Lookup(context.Background(), "vault.example", dns.TypeA); ans.Server != "" {
		t.Errorf("owned name has a server: %+v", ans)
	}
}

func TestLookupServer(t *testing.T) {
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){
		"10.2.0.2:53": upstreamA("192.168.1.20"),
		"9.9.9.9:53":  upstreamA("192.0.2.1"),
	}}
	a := &App{resolver: serversResolver(t, ex)}
	ctx := context.Background()
	// Directly, whatever the names: office isn't the server for
	// example.org, and vault.example is owned, yet office is asked; its
	// first upstream is down, the second answers with a rejected address.
	for _, name := range []string{"example.org", "vault.example"} {
		ex.calls = nil
		ans, err := a.LookupServer(ctx, "office", name, dns.TypeA)
		if err != nil || ans.Server != "office" || !ans.Rejected || ans.Result != resultRejected || ans.Rcode != "NOERROR" || ans.Values[0] != "192.168.1.20" ||
			strings.Join(ex.calls, ",") != "10.2.0.1:53,10.2.0.2:53" {
			t.Errorf("%s: %+v %v after %v", name, ans, err, ex.calls)
		}
	}
	ans, err := a.LookupServer(ctx, "public", "secret.test", dns.TypeA)
	if err != nil || ans.Rejected || ans.Result != resultForwarded || ans.Values[0] != "192.0.2.1" {
		t.Errorf("public: %+v %v", ans, err)
	}
	if ans, _ := a.LookupServer(ctx, "zeetim", "www.insia.net", dns.TypeA); ans.Rcode != "SERVFAIL" || ans.Result != resultUpstream || len(ans.Values) != 0 {
		t.Errorf("unreachable: %+v", ans)
	}
	if _, err := a.LookupServer(ctx, "nope", "x.test", dns.TypeA); !errors.Is(err, ErrUnknownServer) {
		t.Errorf("unknown server: %v", err)
	}
	// Nothing was cached or counted as a query.
	if r := a.resolver; r.cache.len() != 0 || len(r.stats.snapshot().Results) != 0 {
		t.Errorf("a direct lookup left traces: cache %d, %+v", r.cache.len(), r.stats.snapshot())
	}
}

// A static record overrides one name of a domain a DNS server answers,
// with no zone: hermes.insia.net is answered by the agent (filed in the
// UI's group "Zeetim overrides", which zonedns never sees), every other
// name of insia.net goes to server Z, and so does another type of
// hermes's own name. Under an authoritative zone, a record is answered
// too, and its name's other types get NODATA there.
func TestRecordOverride(t *testing.T) {
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){
		"192.168.200.19:53": upstreamA("10.20.0.1"),
		"9.9.9.9:53":        upstreamA("192.0.2.1"),
	}}
	zones, err := buildZones([]Zone{{Name: "lab.example", Mode: ModeAuthoritative}})
	if err != nil {
		t.Fatal(err)
	}
	servers, err := buildServers([]Server{
		{Name: "public", Upstreams: []Upstream{{Addr: "9.9.9.9"}}},
		{Name: "Z", Names: []string{"insia.net", "lab.example"}, Upstreams: []Upstream{{Addr: "192.168.200.19"}}, NoFallback: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	tb := newTable()
	for _, rec := range []Record{{Name: "hermes.insia.net", Type: "A", Value: "1.2.3.4"}, {Name: "nas.lab.example", Type: "A", Value: "10.0.0.5"}} {
		rr, err := rec.toRR(60)
		if err != nil {
			t.Fatal(err)
		}
		tb.add(rec.Name, rr)
	}
	r := newTestResolver(t, ex)
	r.zones, r.servers, r.table = zones, servers, tb
	ctx := context.Background()
	for _, tt := range []struct {
		name          string
		qtype         uint16
		rcode         uint16
		result, srv   string
		answer, calls string
	}{
		{"hermes.insia.net.", dns.TypeA, dns.RcodeSuccess, resultLocal, "", "hermes.insia.net. A 1.2.3.4", ""},
		{"HERMES.insia.net.", dns.TypeA, dns.RcodeSuccess, resultLocal, "", "HERMES.insia.net. A 1.2.3.4", ""},
		{"www.insia.net.", dns.TypeA, dns.RcodeSuccess, resultForwarded, "Z", "www.insia.net. A 10.20.0.1", "192.168.200.19:53"},
		{"insia.net.", dns.TypeA, dns.RcodeSuccess, resultForwarded, "Z", "insia.net. A 10.20.0.1", "192.168.200.19:53"},
		// Another type of the record's name: not the record's, on to Z.
		{"hermes.insia.net.", dns.TypeAAAA, dns.RcodeSuccess, resultForwarded, "Z", "hermes.insia.net. A 10.20.0.1", "192.168.200.19:53"},
		// Under an authoritative zone, Z or not.
		{"nas.lab.example.", dns.TypeA, dns.RcodeSuccess, resultLocal, "", "nas.lab.example. A 10.0.0.5", ""},
		{"nas.lab.example.", dns.TypeAAAA, dns.RcodeSuccess, resultNoData, "", "", ""},
		{"other.lab.example.", dns.TypeA, dns.RcodeNameError, resultNXDomain, "", "", ""},
		{"example.org.", dns.TypeA, dns.RcodeSuccess, resultForwarded, "public", "example.org. A 192.0.2.1", "9.9.9.9:53"},
	} {
		ex.calls = nil
		resp, result, server := r.resolve(ctx, lan, query(tt.name, tt.qtype))
		if resp.Rcode != tt.rcode || result != tt.result || server != tt.srv || strings.Join(answers(resp), "|") != tt.answer || strings.Join(ex.calls, ",") != tt.calls {
			t.Errorf("%s %s: %s %s by %q %v after %v; want %s %s by %q %q after %q", tt.name, dns.TypeToString[tt.qtype],
				dns.RcodeToString[resp.Rcode], result, server, answers(resp), ex.calls,
				dns.RcodeToString[tt.rcode], tt.result, tt.srv, tt.answer, tt.calls)
		}
	}
}

// A site's name is the agent's whole: another type gets NODATA, even
// where nothing is authoritative.
func TestSiteNameIsOwnedWhole(t *testing.T) {
	ex := &fakeExchanger{answers: map[string]func(*dns.Msg) (*dns.Msg, error){"9.9.9.9:53": upstreamA("192.0.2.1")}}
	r := newTestResolver(t, ex)
	tb := newTable()
	tb.addSite("www.pub.example.", newA("www.pub.example.", 60, lan))
	r.table = tb
	resp, result, _ := r.resolve(context.Background(), lan, query("www.pub.example.", dns.TypeAAAA))
	if result != resultNoData || len(ex.calls) != 0 || resp.Rcode != dns.RcodeSuccess {
		t.Errorf("site AAAA: %s after %v", result, ex.calls)
	}
}
