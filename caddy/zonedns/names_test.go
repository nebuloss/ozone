package zonedns

import (
	"testing"

	"codeberg.org/miekg/dns"
)

func mustRR(t *testing.T, s string) dns.RR {
	t.Helper()
	rr, err := dns.New(s)
	if err != nil {
		t.Fatalf("parsing %q: %v", s, err)
	}
	return rr
}

func TestTableLookup(t *testing.T) {
	tb := newTable()
	tb.add("Vault.Example.", mustRR(t, "vault.example. 60 IN A 10.0.0.1"))
	tb.add("*.dev.example", mustRR(t, "*.dev.example. 60 IN A 10.0.0.2"))
	tb.add("exact.dev.example", mustRR(t, "exact.dev.example. 60 IN A 10.0.0.3"))

	tests := []struct {
		name string
		want string // A value, "" for no match
	}{
		{"vault.example.", "10.0.0.1"},
		{"a.dev.example.", "10.0.0.2"},
		{"exact.dev.example.", "10.0.0.3"},
		{"a.b.dev.example.", ""}, // a wildcard covers one label only
		{"dev.example.", ""},
		{"other.example.", ""},
		{".", ""},
	}
	for _, tt := range tests {
		rrs, ok := tb.lookup(tt.name)
		if tt.want == "" {
			if ok {
				t.Errorf("lookup(%q) = %v, want no match", tt.name, rrs)
			}
			continue
		}
		if !ok || len(rrs) != 1 {
			t.Fatalf("lookup(%q) = %v, %v", tt.name, rrs, ok)
		}
		a := rrs[0].(*dns.A)
		if a.Addr.String() != tt.want || a.Hdr.Name != tt.name {
			t.Errorf("lookup(%q) = %s %s, want %s %s", tt.name, a.Hdr.Name, a.Addr, tt.name, tt.want)
		}
	}

	// The wildcard's stored record keeps its own name.
	if got := tb.wildcard["dev.example."][0].Header().Name; got != "*.dev.example." {
		t.Errorf("wildcard record renamed in place: %q", got)
	}
}

func TestTableHasDescendant(t *testing.T) {
	tb := newTable()
	tb.add("a.b.example.", mustRR(t, "a.b.example. 60 IN A 10.0.0.1"))
	tb.add("*.w.example.", mustRR(t, "*.w.example. 60 IN A 10.0.0.2"))

	for name, want := range map[string]bool{
		"b.example.":   true,
		"example.":     true,
		"a.b.example.": false, // itself, not a descendant
		"c.example.":   false,
		"w.example.":   true, // the wildcard's parent has names below it
		"x.w.example.": false,
	} {
		if got := tb.hasDescendant(name); got != want {
			t.Errorf("hasDescendant(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestBuildZones(t *testing.T) {
	zs, err := buildZones([]Zone{
		{Name: "example."},
		{Name: "Dev.Example", Mode: ModeExplicit},
	})
	if err != nil {
		t.Fatal(err)
	}
	if z := zs.find("x.dev.example."); z == nil || z.name != "dev.example." || !z.explicit {
		t.Errorf("most specific zone not chosen: %+v", z)
	}
	if z := zs.find("x.example."); z == nil || z.name != "example." || z.explicit {
		t.Errorf("parent zone: %+v", z)
	}
	if z := zs.find("other."); z != nil {
		t.Errorf("unexpected zone %+v", z)
	}

	for _, bad := range [][]Zone{
		{{Name: ""}},
		{{Name: "a..b"}},
		{{Name: "a."}, {Name: "A"}},
		{{Name: "a.", Mode: "bogus"}},
	} {
		if _, err := buildZones(bad); err == nil {
			t.Errorf("buildZones(%+v) accepted", bad)
		}
	}
}

func TestBuildServers(t *testing.T) {
	ss, err := buildServers([]Server{
		{Name: "default", Upstreams: []Upstream{{Addr: "9.9.9.9"}}},
		{Name: "corp", Names: []string{"corp."}, Upstreams: []Upstream{{Addr: "10.1.0.1"}}},
		{Name: "lab", Names: []string{"Lab.Corp"}, Upstreams: []Upstream{{Addr: "10.1.0.2"}}, NoFallback: true, Reject: []string{"192.168.1.0/24", "10.9.9.9"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(ss.defaults) != 1 || ss.defaults[0].name != "default" || len(ss.named) != 2 {
		t.Fatalf("servers: %+v", ss)
	}
	s := ss.find("host.lab.corp.")
	if s == nil || s.name != "lab" || s.fallback || len(s.reject) != 2 || s.reject[1].String() != "10.9.9.9/32" {
		t.Errorf("longest name not chosen: %+v", s)
	}
	if s = ss.find("host.corp."); s == nil || s.name != "corp" || !s.fallback {
		t.Errorf("server for host.corp.: %+v", s)
	}
	if ss.find("example.") != nil {
		t.Error("unexpected server for example.")
	}

	for _, bad := range [][]Server{
		{{Name: "", Upstreams: []Upstream{{Addr: "1.1.1.1"}}}},
		{{Name: "a", Upstreams: nil}},
		{{Name: "a", Upstreams: []Upstream{{Addr: "1.1.1.1"}}}, {Name: "a", Upstreams: []Upstream{{Addr: "1.1.1.1"}}}},
		{{Name: "a", Names: []string{"x."}, Upstreams: []Upstream{{Addr: "1.1.1.1"}}}, {Name: "b", Names: []string{"X"}, Upstreams: []Upstream{{Addr: "1.1.1.1"}}}},
		{{Name: "a", Upstreams: []Upstream{{Proto: "doh", Addr: "1.1.1.1"}}}},
		{{Name: "a", Reject: []string{"lan"}, Upstreams: []Upstream{{Addr: "1.1.1.1"}}}},
	} {
		if _, err := buildServers(bad); err == nil {
			t.Errorf("buildServers(%+v) accepted", bad)
		}
	}
}

func TestLegacyServers(t *testing.T) {
	ss, err := buildServers(legacyServers(
		[]Forwarder{{Suffix: "corp.", Upstreams: []Upstream{{Addr: "10.1.0.1"}}, NoFallback: true}},
		[]Upstream{{Addr: "9.9.9.9"}, {Addr: "1.1.1.1"}},
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(ss.defaults) != 1 || len(ss.defaults[0].upstreams) != 2 || ss.find("x.corp.") == nil || ss.find("x.corp.").fallback {
		t.Fatalf("legacy servers: %+v", ss)
	}
}

func TestBuildUpstreams(t *testing.T) {
	ups, err := buildUpstreams([]Upstream{
		{Addr: "10.0.0.1"},
		{Proto: "TCP", Addr: "10.0.0.2:5353"},
		{Proto: "tls", Addr: "dns.example"},
		{Proto: "tls", Addr: "1.1.1.1", ServerName: "one.one.one.one"},
		{Addr: "[2001:db8::1]"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []upstream{
		{proto: "udp", addr: "10.0.0.1:53"},
		{proto: "tcp", addr: "10.0.0.2:5353"},
		{proto: "tls", addr: "dns.example:853", serverName: "dns.example"},
		{proto: "tls", addr: "1.1.1.1:853", serverName: "one.one.one.one"},
		{proto: "udp", addr: "[2001:db8::1]:53"},
	}
	for i := range want {
		if ups[i] != want[i] {
			t.Errorf("upstream %d = %+v, want %+v", i, ups[i], want[i])
		}
	}

	for _, bad := range []Upstream{
		{Addr: ""},
		{Proto: "https", Addr: "1.1.1.1"},
		{Proto: "tls", Addr: "1.1.1.1"},
	} {
		if _, err := buildUpstreams([]Upstream{bad}); err == nil {
			t.Errorf("buildUpstreams(%+v) accepted", bad)
		}
	}
}

func TestRecordToRR(t *testing.T) {
	good := []struct {
		rec  Record
		want string
	}{
		{Record{Name: "A.example", Type: "a", Value: "10.0.0.1"}, "a.example.\t60\tIN\tA\t10.0.0.1"},
		{Record{Name: "b.example.", Type: "AAAA", Value: "2001:db8::1", TTL: 30}, "b.example.\t30\tIN\tAAAA\t2001:db8::1"},
		{Record{Name: "c.example.", Type: "CNAME", Value: "A.Example"}, "c.example.\t60\tIN\tCNAME\ta.example."},
	}
	for _, tt := range good {
		rr, err := tt.rec.toRR(60)
		if err != nil {
			t.Errorf("%+v: %v", tt.rec, err)
			continue
		}
		if rr.String() != tt.want {
			t.Errorf("%+v = %q, want %q", tt.rec, rr.String(), tt.want)
		}
	}

	for _, bad := range []Record{
		{Name: "", Type: "A", Value: "10.0.0.1"},
		{Name: "a.", Type: "A", Value: "2001:db8::1"},
		{Name: "a.", Type: "AAAA", Value: "10.0.0.1"},
		{Name: "a.", Type: "AAAA", Value: "::ffff:10.0.0.1"},
		{Name: "a.", Type: "CNAME", Value: ""},
		{Name: "a.", Type: "TXT", Value: "x"},
	} {
		if _, err := bad.toRR(60); err == nil {
			t.Errorf("toRR(%+v) accepted", bad)
		}
	}
}
