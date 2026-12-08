package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sub", "ozone.db")
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func update(t *testing.T, s *Store, f func(tx *Tx) error) error {
	t.Helper()
	return s.Update(context.Background(), f)
}

func TestOpenCreatesAndMigrates(t *testing.T) {
	s, path := open(t)
	st, err := os.Stat(path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", st, err)
	}
	var v int
	s.db.QueryRow("PRAGMA user_version").Scan(&v)
	if v != SchemaVersion() || v < 1 {
		t.Fatalf("user_version %d", v)
	}
	var mode string
	s.db.QueryRow("PRAGMA journal_mode").Scan(&mode)
	if mode != "wal" {
		t.Fatalf("journal_mode %s", mode)
	}
	d, err := s.Data(context.Background())
	if err != nil || !d.Empty() {
		t.Fatalf("fresh data: %+v %v", d, err)
	}
	s.Close()
	// Opening again changes nothing.
	s2, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	s2.Close()
}

func TestCRUD(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	err := update(t, s, func(tx *Tx) error {
		if err := tx.SetProxyProtocol(ctx, []string{"10.0.0.1"}); err != nil {
			return err
		}
		if err := tx.SetDNS(ctx, DNSSettings{Enabled: true, Allow: []string{"10.0.0.0/8"}}); err != nil {
			return err
		}
		if err := tx.AddZone(ctx, Zone{Suffix: "b.test", Mode: "authoritative"}); err != nil {
			return err
		}
		if err := tx.AddZone(ctx, Zone{Suffix: "a.test", Mode: "explicit"}); err != nil {
			return err
		}
		if _, err := tx.AddGroup(ctx, "Lab"); err != nil {
			return err
		}
		if _, err := tx.AddServer(ctx, Server{Name: "Cloudflare", Upstreams: []Upstream{{Proto: "tls", Addr: "1.1.1.1:853", ServerName: "cloudflare-dns.com"}, {Proto: "tls", Addr: "1.0.0.1:853", ServerName: "cloudflare-dns.com"}}}, -1); err != nil {
			return err
		}
		if _, err := tx.AddServer(ctx, Server{Name: "Corp", Upstreams: []Upstream{{Proto: "udp", Addr: "10.1.0.1"}}, Names: []string{"corp.test"}, Except: []string{"pub.corp.test"}, Reject: []string{"192.168.1.0/24"}, NoFallback: true}, 0); err != nil {
			return err
		}
		if _, err := tx.AddRecord(ctx, Record{GroupID: 1, Name: "x.a.test", Type: "A", Value: "192.0.2.1"}); err != nil {
			return err
		}
		return tx.AddSite(ctx, Site{Name: "www.b.test", Upstream: "http://10.0.0.5", Certificate: "b", Aliases: []string{"www", "w.b.test"}})
	})
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.Data(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := &Data{
		ProxyProtocol: []string{"10.0.0.1"},
		DNS:           DNSSettings{Enabled: true, Allow: []string{"10.0.0.0/8"}},
		Zones:         []Zone{{"a.test", "explicit"}, {"b.test", "authoritative"}},
		Servers: []Server{
			{ID: 2, Name: "Corp", Upstreams: []Upstream{{Proto: "udp", Addr: "10.1.0.1"}}, Names: []string{"corp.test"}, Except: []string{"pub.corp.test"}, Reject: []string{"192.168.1.0/24"}, NoFallback: true, Position: 0},
			{ID: 1, Name: "Cloudflare", Upstreams: []Upstream{{"tls", "1.1.1.1:853", "cloudflare-dns.com"}, {"tls", "1.0.0.1:853", "cloudflare-dns.com"}}, Position: 1},
		},
		Groups:  []Group{{ID: 1, Name: "Lab"}},
		Records: []Record{{ID: 1, GroupID: 1, Name: "x.a.test", Type: "A", Value: "192.0.2.1"}},
		Sites:   []Site{{Name: "www.b.test", Upstream: "http://10.0.0.5", Certificate: "b", Aliases: []string{"www", "w.b.test"}}},
	}
	if !reflect.DeepEqual(d, want) {
		t.Fatalf("data:\n%+v\nwant\n%+v", d, want)
	}

	// Duplicates and missing entries.
	for name, f := range map[string]func(tx *Tx) error{
		"zone":   func(tx *Tx) error { return tx.AddZone(ctx, Zone{Suffix: "a.test", Mode: "none"}) },
		"server": func(tx *Tx) error { _, err := tx.AddServer(ctx, Server{Name: "Corp"}, -1); return err },
		"record": func(tx *Tx) error {
			_, err := tx.AddRecord(ctx, Record{GroupID: 1, Name: "x.a.test", Type: "A", Value: "192.0.2.1"})
			return err
		},
		"site":         func(tx *Tx) error { return tx.AddSite(ctx, Site{Name: "www.b.test", Upstream: "http://x"}) },
		"renamed zone": func(tx *Tx) error { return tx.UpdateZone(ctx, "a.test", Zone{Suffix: "b.test", Mode: "none"}) },
	} {
		if err := update(t, s, f); !errors.Is(err, ErrDuplicate) {
			t.Errorf("%s: %v, want ErrDuplicate", name, err)
		}
	}
	if err := update(t, s, func(tx *Tx) error { return tx.AddZone(ctx, Zone{Suffix: "c.test", Mode: "bogus"}) }); err == nil {
		t.Error("a zone of no known mode")
	}
	for name, f := range map[string]func(tx *Tx) error{
		"zone":          func(tx *Tx) error { return tx.UpdateZone(ctx, "nope.test", Zone{Suffix: "nope.test", Mode: "none"}) },
		"zone delete":   func(tx *Tx) error { return tx.DeleteZone(ctx, "nope.test") },
		"server":        func(tx *Tx) error { return tx.UpdateServer(ctx, 99, Server{Name: "x"}, -1) },
		"server delete": func(tx *Tx) error { return tx.DeleteServer(ctx, 99) },
		"record": func(tx *Tx) error {
			return tx.UpdateRecord(ctx, 99, Record{GroupID: 1, Name: "y", Type: "A", Value: "192.0.2.2"})
		},
		"record's group": func(tx *Tx) error {
			_, err := tx.AddRecord(ctx, Record{GroupID: 99, Name: "y", Type: "A", Value: "192.0.2.2"})
			return err
		},
		"group":         func(tx *Tx) error { return tx.UpdateGroup(ctx, 99, "x") },
		"group delete":  func(tx *Tx) error { return tx.DeleteGroup(ctx, 99) },
		"record delete": func(tx *Tx) error { return tx.DeleteRecord(ctx, 99) },
		"site": func(tx *Tx) error {
			return tx.UpdateSite(ctx, "nope.b.test", Site{Name: "nope.b.test", Upstream: "http://x"})
		},
		"site delete": func(tx *Tx) error { return tx.DeleteSite(ctx, "nope.b.test") },
	} {
		if err := update(t, s, f); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v, want ErrNotFound", name, err)
		}
	}

	// Moving, editing and removing servers keeps positions 0..n-1.
	err = update(t, s, func(tx *Tx) error {
		if _, err := tx.AddServer(ctx, Server{Name: "Quad9", Upstreams: []Upstream{{Proto: "udp", Addr: "9.9.9.9"}}}, -1); err != nil {
			return err
		}
		if err := tx.UpdateServer(ctx, 1, Server{Name: "Cloudflare DNS", Upstreams: []Upstream{{Proto: "udp", Addr: "1.1.1.1"}}}, 0); err != nil {
			return err
		}
		return tx.DeleteServer(ctx, 2)
	})
	if err != nil {
		t.Fatal(err)
	}
	d, _ = s.Data(ctx)
	if len(d.Servers) != 2 || d.Servers[0].Name != "Cloudflare DNS" || d.Servers[0].Position != 0 || len(d.Servers[0].Upstreams) != 1 ||
		d.Servers[1].Name != "Quad9" || d.Servers[1].Position != 1 {
		t.Fatalf("servers: %+v", d.Servers)
	}
	var n int
	s.db.QueryRow("SELECT COUNT(*) FROM dns_upstreams WHERE server_id = 2").Scan(&n)
	if n != 0 {
		t.Fatal("a removed server's upstreams stayed")
	}
}

func TestRollback(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.AddZone(ctx, Zone{Suffix: "a.test", Mode: "none"}); err != nil {
		t.Fatal(err)
	}
	if d, _ := tx.Data(ctx); len(d.Zones) != 1 {
		t.Fatal("the transaction doesn't see its own change")
	}
	if d, _ := s.Data(ctx); len(d.Zones) != 0 {
		t.Fatal("an uncommitted change is visible")
	}
	tx.Rollback()
	if d, _ := s.Data(ctx); len(d.Zones) != 0 {
		t.Fatal("rolled back change kept")
	}
}

func TestReadOnly(t *testing.T) {
	ctx := context.Background()
	if _, err := OpenReadOnly(ctx, filepath.Join(t.TempDir(), "missing.db")); !errors.Is(err, ErrNoDatabase) {
		t.Fatalf("missing file: %v", err)
	}
	s, path := open(t)
	if err := update(t, s, func(tx *Tx) error { return tx.AddZone(ctx, Zone{Suffix: "a.test", Mode: "none"}) }); err != nil {
		t.Fatal(err)
	}
	// A writer holds a transaction open; the reader still reads the
	// last committed state, at once.
	tx, err := s.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.AddZone(ctx, Zone{Suffix: "b.test", Mode: "none"}); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	d, err := ro.Data(ctx)
	if err != nil || len(d.Zones) != 1 {
		t.Fatalf("reader: %+v %v", d, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if d, _ := ro.Data(ctx); len(d.Zones) != 2 {
		t.Fatalf("reader after commit: %+v", d.Zones)
	}
	if _, err := ro.Begin(ctx); err == nil {
		t.Fatal("a read-only store began a change")
	}
	if _, err := ro.db.Exec(`DELETE FROM zones`); err == nil {
		t.Fatal("mode=ro wrote")
	}
	// A database at another schema is refused by readers.
	s.db.Exec("PRAGMA user_version = 99")
	if _, err := OpenReadOnly(ctx, path); err == nil {
		t.Fatal("a newer schema was read")
	}
}

func TestAdmin(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	if _, err := s.Admin(ctx); !errors.Is(err, ErrNoAdmin) {
		t.Fatalf("fresh: %v", err)
	}
	if err := s.CreateAdmin(ctx, "admin", "h1"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateAdmin(ctx, "evil", "h2"); !errors.Is(err, ErrAdminExists) {
		t.Fatalf("second account: %v", err)
	}
	if a, _ := s.Admin(ctx); a.User != "admin" || a.Hash != "h1" || a.UpdatedAt.IsZero() {
		t.Fatalf("account: %+v", a)
	}
	if err := s.SetAdmin(ctx, "root", "h4"); err != nil {
		t.Fatal(err)
	}
	if a, _ := s.Admin(ctx); a.User != "root" || a.Hash != "h4" {
		t.Fatalf("after SetAdmin: %+v", a)
	}
}

func TestImport(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	d := &Data{
		DNS:     DNSSettings{Enabled: true, Listen: []string{"10.0.0.9"}, Allow: []string{"10.0.0.0/8"}},
		Zones:   []Zone{{"a.test", "authoritative"}},
		Servers: []Server{{Name: "b", Upstreams: []Upstream{{Proto: "udp", Addr: "10.0.0.2"}}}, {Name: "a", Upstreams: []Upstream{{Proto: "udp", Addr: "10.0.0.1"}}}},
		Groups:  []Group{{ID: 7, Name: "first"}, {ID: 3, Name: "second"}},
		Records: []Record{{GroupID: 3, Name: "x.a.test", Type: "A", Value: "192.0.2.1"}},
		Sites:   []Site{{Name: "www.a.test", Upstream: "http://10.0.0.5"}},
	}
	if err := update(t, s, func(tx *Tx) error { return tx.Import(ctx, d) }); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Data(ctx)
	if len(got.Servers) != 2 || got.Servers[0].Name != "b" || got.Servers[1].Position != 1 || len(got.Sites) != 1 || got.DNS.Listen[0] != "10.0.0.9" ||
		len(got.Groups) != 2 || got.Groups[1].Name != "second" || got.Records[0].GroupID != got.Groups[1].ID {
		t.Fatalf("imported: %+v", got)
	}
	if err := update(t, s, func(tx *Tx) error { return tx.Import(ctx, d) }); err == nil {
		t.Fatal("imported into a database holding a configuration")
	}
}

func TestURI(t *testing.T) {
	if got := uri("/a b/x?y#z%.db"); got != "file:/a b/x%3fy%23z%25.db" {
		t.Fatal(got)
	}
}

// atVersion makes a database at schema version v, then runs extra.
func atVersion(t *testing.T, v int, extra ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ozone.db")
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", uri(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var qs []string
	for _, m := range ms[:v] {
		qs = append(qs, m.sql)
	}
	qs = append(qs, fmt.Sprintf("PRAGMA user_version = %d", v))
	for _, q := range append(qs, extra...) {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return path
}

// A database from the first schema: every zone a sites zone.
func TestMigrationFromFirstSchema(t *testing.T) {
	ctx := context.Background()
	path := atVersion(t, 1,
		"INSERT INTO zones (suffix, mode) VALUES ('old.test', 'explicit')",
		"INSERT INTO dns_records (name, type, value) VALUES ('hermes.insia.net', 'A', '192.0.2.1')")
	if _, err := OpenReadOnly(ctx, path); err == nil {
		t.Fatal("a reader read an old schema")
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := s.mustData(t)
	if len(d.Zones) != 1 || d.Zones[0] != (Zone{"old.test", "explicit"}) || len(d.Groups) != 1 || d.Groups[0].Name != "insia.net" ||
		len(d.Records) != 1 || d.Records[0].GroupID != d.Groups[0].ID {
		t.Fatalf("migrated: %+v", d)
	}
}

// Records zones become groups named after them, holding their records;
// a record no records zone held goes to a group for its parent domain;
// the sites zones stay, without a kind.
func TestMigrationRecordsZonesToGroups(t *testing.T) {
	ctx := context.Background()
	path := atVersion(t, 2,
		"INSERT INTO zones (suffix, mode, kind) VALUES ('dev.test', 'authoritative', 'sites'), ('insia.net', 'explicit', 'records'), "+
			"('lan.dev.test', 'authoritative', 'records'), ('in.insia.net', 'explicit', 'records'), ('empty.test', 'explicit', 'records')",
		"INSERT INTO dns_records (id, name, type, value) VALUES "+
			"(1, 'hermes.insia.net', 'A', '192.0.2.1'), (2, 'insia.net', 'A', '192.0.2.2'), (3, '*.w.insia.net', 'A', '192.0.2.3'), "+
			"(4, 'x.in.insia.net', 'A', '192.0.2.4'), (5, 'nas.lan.dev.test', 'A', '10.0.0.5'), (6, 'gw.other.example', 'A', '10.0.0.6'), "+
			"(7, 'localhost.lan', 'A', '127.0.0.1'), (8, '*.lan', 'A', '127.0.0.2'), (9, 'xinsia.net', 'A', '192.0.2.9'), "+
			"(10, '*.lab.example.org', 'A', '10.0.0.10')")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := s.mustData(t)
	if len(d.Zones) != 1 || d.Zones[0] != (Zone{"dev.test", "authoritative"}) {
		t.Fatalf("zones: %+v", d.Zones)
	}
	groups := map[int64]string{}
	var names []string
	for _, g := range d.Groups {
		groups[g.ID] = g.Name
		names = append(names, g.Name)
	}
	if strings.Join(names, " ") != "empty.test in.insia.net insia.net lab.example.org lan lan.dev.test localhost.lan other.example xinsia.net" {
		t.Fatalf("groups: %v", names)
	}
	var got []string
	for _, r := range d.Records {
		got = append(got, fmt.Sprintf("%d:%s", r.ID, groups[r.GroupID]))
	}
	want := "1:insia.net 2:insia.net 3:insia.net 4:in.insia.net 5:lan.dev.test 6:other.example 7:localhost.lan 8:lan 9:xinsia.net 10:lab.example.org"
	if strings.Join(got, " ") != want {
		t.Fatalf("records:\n%s\nwant\n%s", strings.Join(got, " "), want)
	}
	// A group goes with its records.
	if err := update(t, s, func(tx *Tx) error { return tx.DeleteGroup(ctx, d.Records[0].GroupID) }); err != nil {
		t.Fatal(err)
	}
	if left := len(s.mustData(t).Records); left != 7 {
		t.Fatalf("%d records left, want 7", left)
	}
	var bad int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM pragma_foreign_key_check").Scan(&bad); err != nil || bad != 0 {
		t.Fatalf("foreign keys: %d %v", bad, err)
	}
}

func (s *Store) mustData(t *testing.T) *Data {
	t.Helper()
	d, err := s.Data(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSiteRules(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	x := Site{Name: "a.example.org", Upstream: "http://10.0.0.1:80", BlockExploits: true, MaxBodyMB: 20,
		Redirects: []Redirect{{Path: "/", To: "/mcp", Code: 301}}}
	if err := update(t, s, func(tx *Tx) error { return tx.AddSite(ctx, x) }); err != nil {
		t.Fatal(err)
	}
	d, err := s.Data(ctx)
	if err != nil || len(d.Sites) != 1 {
		t.Fatal(d, err)
	}
	got := d.Sites[0]
	if !got.BlockExploits || got.MaxBodyMB != 20 || len(got.Redirects) != 1 || got.Redirects[0] != x.Redirects[0] {
		t.Fatalf("%+v", got)
	}
	x.Redirects, x.BlockExploits = nil, false
	if err := update(t, s, func(tx *Tx) error { return tx.UpdateSite(ctx, x.Name, x) }); err != nil {
		t.Fatal(err)
	}
	d, _ = s.Data(ctx)
	if d.Sites[0].Redirects != nil || d.Sites[0].BlockExploits {
		t.Fatalf("%+v", d.Sites[0])
	}
}

func TestDNSRateLimit(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	d, _ := s.Data(ctx)
	if d.DNS.RateLimit != DefaultDNSRateLimit {
		t.Fatalf("default: %d", d.DNS.RateLimit)
	}
	for _, v := range []int{0, 5000} {
		if err := update(t, s, func(tx *Tx) error { return tx.SetDNS(ctx, DNSSettings{Enabled: true, RateLimit: v}) }); err != nil {
			t.Fatal(err)
		}
		if d, _ = s.Data(ctx); d.DNS.RateLimit != v {
			t.Fatalf("set %d, read %d", v, d.DNS.RateLimit)
		}
	}
}

// The short-name switch becomes the alias of the name's first label.
func TestMigrationShortNameToAlias(t *testing.T) {
	ctx := context.Background()
	path := atVersion(t, 6,
		"INSERT INTO sites (name, upstream, short_name) VALUES ('vault.a.test', 'http://10.0.0.1', 1), ('wiki.a.test', 'http://10.0.0.2', 0)")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := s.mustData(t)
	if len(d.Sites) != 2 || !reflect.DeepEqual(d.Sites[0].Aliases, []string{"vault"}) || d.Sites[1].Aliases != nil {
		t.Fatalf("sites: %+v", d.Sites)
	}
}

func TestQuickCheck(t *testing.T) {
	s, path := open(t)
	if err := s.QuickCheck(context.Background()); err != nil {
		t.Fatalf("new database: %v", err)
	}
	s.Close() // the last connection: the WAL goes into the file
	r, err := OpenReadOnly(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.QuickCheck(context.Background()); err != nil {
		t.Errorf("read-only: %v", err)
	}
	r.Close()

	// A b-tree page overwritten: the schema still reads, the check
	// doesn't pass.
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := f.Stat(); st.Size() < 4*4096 {
		t.Fatalf("database of %d bytes: too small to damage a page", st.Size())
	}
	if _, err := f.WriteAt([]byte(strings.Repeat("\xff", 64)), 2*4096); err != nil {
		t.Fatal(err)
	}
	f.Close()
	r, err = OpenReadOnly(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := r.QuickCheck(context.Background()); err == nil {
		t.Error("a damaged page passed")
	}
}
