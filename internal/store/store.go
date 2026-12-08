// Package store is ozone's database: everything the web UI edits (zones,
// DNS settings, DNS servers, static records, sites, PROXY protocol
// sources) and the UI's account. config.yaml keeps only what provisioning
// owns; internal/agentcfg merges the two into the configuration the agent
// runs.
//
// SQLite through modernc.org/sqlite, a pure-Go driver: the binary still
// builds with CGO_ENABLED=0. Two kinds of process open it:
//
//   - writers, with Open: `ozone ui` (all the time), `ozone import` and
//     `ozone passwd`. Open creates the file and brings the schema up to
//     date.
//   - readers, with OpenReadOnly: `ozone check`, `apply` and `status`,
//     often run as root from a shell. They open the file with mode=ro, so
//     they never write it nor migrate it.
//
// WAL lets readers and the writer work at once, and busy_timeout makes a
// second writer wait rather than fail. When root creates the database it
// gives it to the owner of its directory (the ozone user, through
// systemd's StateDirectory), and SQLite itself gives the -wal and -shm
// files root creates to the owner of the database: a root reader never
// leaves files the UI can't open.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite" // the "sqlite" driver
)

// DefaultPath is where the database lives unless config.yaml says
// otherwise: the state directory both units share.
const DefaultPath = "/var/lib/ozone/ozone.db"

// Errors.
var (
	// ErrNotFound: no such zone, server, record or site.
	ErrNotFound = errors.New("not found")
	// ErrDuplicate: the name (or the record) is taken.
	ErrDuplicate = errors.New("already exists")
	// ErrNoDatabase: OpenReadOnly found no file.
	ErrNoDatabase = errors.New("no database yet")
	// ErrNoAdmin: the UI has no account yet (first run).
	ErrNoAdmin = errors.New("no account yet")
	// ErrAdminExists: CreateAdmin when there is one.
	ErrAdminExists = errors.New("the account already exists")
)

//go:embed migrations/*.sql
var migrationFS embed.FS

type migration struct {
	version int
	name    string
	sql     string
}

// migrations are migrations/NNN_name.sql, in order: NNN is the schema
// version (PRAGMA user_version) the file brings the database to.
func migrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		num, _, ok := strings.Cut(e.Name(), "_")
		v, err := strconv.Atoi(num)
		if !ok || err != nil || !strings.HasSuffix(e.Name(), ".sql") {
			return nil, fmt.Errorf("migration %s: want NNN_name.sql", e.Name())
		}
		b, err := fs.ReadFile(migrationFS, "migrations/"+e.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, name: e.Name(), sql: string(b)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	for i, m := range out {
		if m.version != i+1 {
			return nil, fmt.Errorf("migration %s: expected version %d", m.name, i+1)
		}
	}
	return out, nil
}

// SchemaVersion is the schema this build reads and writes.
func SchemaVersion() int {
	m, err := migrations()
	if err != nil {
		panic(err)
	}
	return len(m)
}

// Store is an open database.
type Store struct {
	db       *sql.DB
	path     string
	readOnly bool
}

// Path is the database file.
func (s *Store) Path() string { return s.path }

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// uri is the SQLite URI of the file at path, with ? # and % escaped.
func uri(path string) string {
	r := strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23")
	return "file:" + r.Replace(path)
}

// Open opens the database at path for writing, creating it (mode 0600) and
// its directory if needed, and brings its schema up to date.
func Open(ctx context.Context, path string) (*Store, error) {
	if err := create(path); err != nil {
		return nil, err
	}
	dsn := uri(path) +
		"?_pragma=journal_mode(WAL)" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=foreign_keys(ON)" +
		"&_pragma=synchronous(NORMAL)" +
		// Every write transaction takes the write lock when it begins,
		// where busy_timeout waits for it, rather than failing at its
		// first write when another process wrote meanwhile.
		"&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("database %s: %w", path, err)
	}
	db.SetMaxOpenConns(4)
	s := &Store{db: db, path: path}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("database %s: %w", path, err)
	}
	// Whatever the umask: it holds the account's hash.
	_ = os.Chmod(path, 0o600)
	return s, nil
}

// OpenReadOnly opens the database at path for reading only (mode=ro). A
// missing file is ErrNoDatabase; a schema older or newer than this
// build's is an error, since only a writer may migrate it.
func OpenReadOnly(ctx context.Context, path string) (*Store, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%s: %w", path, ErrNoDatabase)
		}
		return nil, err
	}
	dsn := uri(path) + "?mode=ro" +
		"&_pragma=busy_timeout(5000)" +
		"&_pragma=foreign_keys(ON)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("database %s: %w", path, err)
	}
	db.SetMaxOpenConns(2)
	var v int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		db.Close()
		return nil, fmt.Errorf("database %s: %w", path, err)
	}
	if want := SchemaVersion(); v != want {
		db.Close()
		if v < want {
			return nil, fmt.Errorf("database %s is at schema %d, this ozone reads %d: start ozone-ui (or run ozone passwd) to upgrade it", path, v, want)
		}
		return nil, fmt.Errorf("database %s is at schema %d, newer than this ozone (%d)", path, v, want)
	}
	return &Store{db: db, path: path, readOnly: true}, nil
}

// create makes the database file if it doesn't exist, mode 0600. Run as
// root (ozone import, ozone passwd from a shell), it gives the file to the
// owner of its directory, so the UI, running as that user, can write it;
// SQLite then gives the -wal and -shm files root makes to the same owner.
// A directory it has to create is given to the ozone user, if there is
// one.
func create(path string) error {
	dir := filepath.Dir(path)
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		if os.Geteuid() == 0 {
			if u, err := user.Lookup("ozone"); err == nil {
				uid, _ := strconv.Atoi(u.Uid)
				gid, _ := strconv.Atoi(u.Gid)
				_ = os.Chown(dir, uid, gid)
			}
		}
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	f.Close()
	if os.Geteuid() == 0 {
		if st, err := os.Stat(dir); err == nil {
			if sys, ok := st.Sys().(*syscall.Stat_t); ok && sys.Uid != 0 {
				_ = os.Chown(path, int(sys.Uid), int(sys.Gid))
			}
		}
	}
	return nil
}

// migrate applies every migration after the database's user_version, each
// in its own transaction with the version it reaches.
func (s *Store) migrate(ctx context.Context) error {
	ms, err := migrations()
	if err != nil {
		return err
	}
	var v int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v > len(ms) {
		return fmt.Errorf("schema %d is newer than this ozone (%d)", v, len(ms))
	}
	for _, m := range ms[v:] {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", m.version)); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", m.name, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("migration %s: %w", m.name, err)
		}
	}
	return nil
}

// --- data

// DNSSettings are the resolver's own settings.
type DNSSettings struct {
	Enabled bool
	Listen  []string // empty: the agent's address
	Allow   []string
	// RateLimit is the queries a second each client may send, with a
	// burst of twice that; 0 is no limit.
	RateLimit int
}

// DefaultDNSRateLimit is the rate limit a new database starts with.
const DefaultDNSRateLimit = 200

// Zone is a suffix the sites are named under; Mode is authoritative,
// explicit or none.
type Zone struct {
	Suffix string
	Mode   string
}

// Group is a named set of static records: a name to organise them by,
// nothing more.
type Group struct {
	ID   int64
	Name string
}

// Upstream is one address of a DNS server.
type Upstream struct {
	Proto      string // udp, tcp or tls
	Addr       string
	ServerName string
}

// Server is a DNS server names are forwarded to.
type Server struct {
	ID         int64
	Name       string
	Upstreams  []Upstream
	Names      []string
	Except     []string
	Reject     []string
	NoFallback bool
	Position   int
}

// Record is a static record, answered by its exact name, in a group.
type Record struct {
	ID      int64
	GroupID int64
	Name    string
	Type    string
	Value   string
}

// Site is a name served by the agent.
type Site struct {
	Name                string
	Upstream            string
	Certificate         string
	WebsocketUpstream   string
	TLSInsecureUpstream bool
	// Aliases are other names of the site, each redirected to it: a
	// single label (http://pdf/) or a name under one of the zones.
	Aliases []string
	// BlockExploits refuses requests that look like common exploit
	// probes, as NPM's "Block common exploits".
	BlockExploits bool
	// MaxBodyMB caps a request's body; 0 is no limit.
	MaxBodyMB int
	// Redirects send exact paths elsewhere, before the upstream is asked.
	Redirects []Redirect
	// WebsocketFallback answers the websocket upstream's errors with the
	// main upstream's page, as a 404.
	WebsocketFallback bool
}

// Redirect sends one exact path of a site elsewhere.
type Redirect struct {
	// Path is the exact path redirected, e.g. "/".
	Path string `json:"path" yaml:"path"`
	// To is where to: a path on the same site, or a URL.
	To string `json:"to" yaml:"to"`
	// Code is the HTTP status: 301, 302, 307 or 308. 0 is 302.
	Code int `json:"code,omitempty" yaml:"code,omitempty"`
}

// Data is everything the database holds but the account, as of one
// moment. Lists are sorted: zones by suffix, servers by position, groups
// by name, records by id, sites by name.
type Data struct {
	ProxyProtocol []string
	DNS           DNSSettings
	Zones         []Zone
	Servers       []Server
	Groups        []Group
	Records       []Record
	Sites         []Site
}

// Empty reports whether nothing was ever configured.
func (d *Data) Empty() bool {
	return len(d.ProxyProtocol) == 0 && !d.DNS.Enabled && len(d.DNS.Listen) == 0 && len(d.DNS.Allow) == 0 &&
		len(d.Zones) == 0 && len(d.Servers) == 0 && len(d.Groups) == 0 && len(d.Records) == 0 && len(d.Sites) == 0
}

// querier is what reads run on: the database or a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// Data reads everything, in one read transaction.
func (s *Store) Data(ctx context.Context) (*Data, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	return readData(ctx, tx)
}

func readData(ctx context.Context, q querier) (*Data, error) {
	d := &Data{}
	var pp, listen, allow string
	if err := q.QueryRowContext(ctx, `SELECT proxy_protocol, dns_enabled, dns_listen, dns_allow, dns_rate_limit FROM settings WHERE id = 1`).
		Scan(&pp, &d.DNS.Enabled, &listen, &allow, &d.DNS.RateLimit); err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}
	for _, x := range []struct {
		s string
		v *[]string
	}{{pp, &d.ProxyProtocol}, {listen, &d.DNS.Listen}, {allow, &d.DNS.Allow}} {
		if err := unlist(x.s, x.v); err != nil {
			return nil, err
		}
	}

	rows, err := q.QueryContext(ctx, `SELECT suffix, mode FROM zones ORDER BY suffix`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var z Zone
		if err := rows.Scan(&z.Suffix, &z.Mode); err != nil {
			rows.Close()
			return nil, err
		}
		d.Zones = append(d.Zones, z)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}

	rows, err = q.QueryContext(ctx, `SELECT id, name, names, except_names, reject, no_fallback, position FROM dns_servers ORDER BY position, id`)
	if err != nil {
		return nil, err
	}
	byID := map[int64]int{}
	for rows.Next() {
		var x Server
		var names, except, reject string
		if err := rows.Scan(&x.ID, &x.Name, &names, &except, &reject, &x.NoFallback, &x.Position); err != nil {
			rows.Close()
			return nil, err
		}
		for _, l := range []struct {
			s string
			v *[]string
		}{{names, &x.Names}, {except, &x.Except}, {reject, &x.Reject}} {
			if err := unlist(l.s, l.v); err != nil {
				rows.Close()
				return nil, err
			}
		}
		byID[x.ID] = len(d.Servers)
		d.Servers = append(d.Servers, x)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	rows, err = q.QueryContext(ctx, `SELECT server_id, proto, addr, server_name FROM dns_upstreams ORDER BY server_id, position`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id int64
		var u Upstream
		if err := rows.Scan(&id, &u.Proto, &u.Addr, &u.ServerName); err != nil {
			rows.Close()
			return nil, err
		}
		if i, ok := byID[id]; ok {
			d.Servers[i].Upstreams = append(d.Servers[i].Upstreams, u)
		}
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}

	rows, err = q.QueryContext(ctx, `SELECT id, name FROM record_groups ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var g Group
		if err := rows.Scan(&g.ID, &g.Name); err != nil {
			rows.Close()
			return nil, err
		}
		d.Groups = append(d.Groups, g)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}

	rows, err = q.QueryContext(ctx, `SELECT id, group_id, name, type, value FROM dns_records ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r Record
		if err := rows.Scan(&r.ID, &r.GroupID, &r.Name, &r.Type, &r.Value); err != nil {
			rows.Close()
			return nil, err
		}
		d.Records = append(d.Records, r)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}

	rows, err = q.QueryContext(ctx, `SELECT name, upstream, certificate, websocket_upstream, tls_insecure_upstream, aliases, block_exploits, max_body_mb, redirects, websocket_fallback FROM sites ORDER BY name`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var x Site
		var redirects, aliases string
		if err := rows.Scan(&x.Name, &x.Upstream, &x.Certificate, &x.WebsocketUpstream, &x.TLSInsecureUpstream, &aliases, &x.BlockExploits, &x.MaxBodyMB, &redirects, &x.WebsocketFallback); err != nil {
			rows.Close()
			return nil, err
		}
		if err := json.Unmarshal([]byte(redirects), &x.Redirects); err != nil {
			rows.Close()
			return nil, fmt.Errorf("site %s: stored redirects: %w", x.Name, err)
		}
		if len(x.Redirects) == 0 {
			x.Redirects = nil
		}
		if err := unlist(aliases, &x.Aliases); err != nil {
			rows.Close()
			return nil, fmt.Errorf("site %s: aliases: %w", x.Name, err)
		}
		d.Sites = append(d.Sites, x)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	return d, nil
}

func closeRows(rows *sql.Rows) error {
	err := rows.Err()
	if cerr := rows.Close(); err == nil {
		err = cerr
	}
	return err
}

// list is a string list as stored: a JSON array, never null.
func list(v []string) string {
	if v == nil {
		v = []string{}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// redirectsJSON is a site's redirects as stored: a JSON array, never null.
func redirectsJSON(v []Redirect) string {
	if v == nil {
		v = []Redirect{}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func unlist(s string, v *[]string) error {
	if err := json.Unmarshal([]byte(s), v); err != nil {
		return fmt.Errorf("stored list %q: %w", s, err)
	}
	if len(*v) == 0 {
		*v = nil
	}
	return nil
}

// --- changes

// Tx is a change in progress: nothing is seen by others until Commit.
// The UI validates and applies the result (Data) before committing.
type Tx struct {
	tx *sql.Tx
}

// Begin starts a change. It takes the database's write lock, waiting for
// another writer for up to the busy timeout.
func (s *Store) Begin(ctx context.Context) (*Tx, error) {
	if s.readOnly {
		return nil, errors.New("the database is open read-only")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	return &Tx{tx: tx}, nil
}

// Update runs f in a transaction and commits it unless f fails.
func (s *Store) Update(ctx context.Context, f func(tx *Tx) error) error {
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := f(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Commit makes the change visible.
func (t *Tx) Commit() error { return t.tx.Commit() }

// Rollback drops the change; after Commit it does nothing.
func (t *Tx) Rollback() error {
	err := t.tx.Rollback()
	if errors.Is(err, sql.ErrTxDone) {
		return nil
	}
	return err
}

// Data is everything as this transaction sees it, its changes included.
func (t *Tx) Data(ctx context.Context) (*Data, error) { return readData(ctx, t.tx) }

// constraint maps a uniqueness violation to ErrDuplicate, and a missing
// group (foreign key) to ErrNotFound.
func constraint(err error, what string) error {
	switch {
	case err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed"):
		return fmt.Errorf("%s %w", what, ErrDuplicate)
	case err != nil && strings.Contains(err.Error(), "FOREIGN KEY constraint failed"):
		return fmt.Errorf("%s: its group: %w", what, ErrNotFound)
	}
	return err
}

func affected(res sql.Result, err error, what string) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("%s: %w", what, ErrNotFound)
	}
	return nil
}

// SetProxyProtocol replaces the PROXY protocol sources.
func (t *Tx) SetProxyProtocol(ctx context.Context, sources []string) error {
	_, err := t.tx.ExecContext(ctx, `UPDATE settings SET proxy_protocol = ? WHERE id = 1`, list(sources))
	return err
}

// SetDNS replaces the resolver's settings.
func (t *Tx) SetDNS(ctx context.Context, d DNSSettings) error {
	_, err := t.tx.ExecContext(ctx, `UPDATE settings SET dns_enabled = ?, dns_listen = ?, dns_allow = ?, dns_rate_limit = ? WHERE id = 1`,
		d.Enabled, list(d.Listen), list(d.Allow), max(d.RateLimit, 0))
	return err
}

// AddZone adds a zone.
func (t *Tx) AddZone(ctx context.Context, z Zone) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO zones (suffix, mode) VALUES (?, ?)`, z.Suffix, z.Mode)
	return constraint(err, "zone "+z.Suffix)
}

// UpdateZone replaces the zone called suffix (renaming it if z says so).
func (t *Tx) UpdateZone(ctx context.Context, suffix string, z Zone) error {
	res, err := t.tx.ExecContext(ctx, `UPDATE zones SET suffix = ?, mode = ? WHERE suffix = ?`, z.Suffix, z.Mode, suffix)
	if err = constraint(err, "zone "+z.Suffix); err != nil {
		return err
	}
	return affected(res, nil, "zone "+suffix)
}

// DeleteZone removes a zone.
func (t *Tx) DeleteZone(ctx context.Context, suffix string) error {
	res, err := t.tx.ExecContext(ctx, `DELETE FROM zones WHERE suffix = ?`, suffix)
	return affected(res, err, "zone "+suffix)
}

// AddServer adds a DNS server at position at (at < 0: last) and returns
// its id. The others move to make room.
func (t *Tx) AddServer(ctx context.Context, x Server, at int) (int64, error) {
	res, err := t.tx.ExecContext(ctx, `INSERT INTO dns_servers (name, names, except_names, reject, no_fallback, position) VALUES (?, ?, ?, ?, ?, ?)`,
		x.Name, list(x.Names), list(x.Except), list(x.Reject), x.NoFallback, 1<<30)
	if err = constraint(err, "server "+x.Name); err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	if err := t.putUpstreams(ctx, id, x.Upstreams); err != nil {
		return 0, err
	}
	return id, t.place(ctx, id, at)
}

// UpdateServer replaces server id, moving it to position at (at < 0: it
// stays where it is).
func (t *Tx) UpdateServer(ctx context.Context, id int64, x Server, at int) error {
	res, err := t.tx.ExecContext(ctx, `UPDATE dns_servers SET name = ?, names = ?, except_names = ?, reject = ?, no_fallback = ? WHERE id = ?`,
		x.Name, list(x.Names), list(x.Except), list(x.Reject), x.NoFallback, id)
	if err = constraint(err, "server "+x.Name); err != nil {
		return err
	}
	if err := affected(res, nil, fmt.Sprintf("server %d", id)); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM dns_upstreams WHERE server_id = ?`, id); err != nil {
		return err
	}
	if err := t.putUpstreams(ctx, id, x.Upstreams); err != nil {
		return err
	}
	if at < 0 {
		return nil
	}
	return t.place(ctx, id, at)
}

// DeleteServer removes a DNS server; the others close the gap.
func (t *Tx) DeleteServer(ctx context.Context, id int64) error {
	res, err := t.tx.ExecContext(ctx, `DELETE FROM dns_servers WHERE id = ?`, id)
	if err := affected(res, err, fmt.Sprintf("server %d", id)); err != nil {
		return err
	}
	return t.place(ctx, -1, 0)
}

func (t *Tx) putUpstreams(ctx context.Context, id int64, ups []Upstream) error {
	for i, u := range ups {
		if _, err := t.tx.ExecContext(ctx, `INSERT INTO dns_upstreams (server_id, position, proto, addr, server_name) VALUES (?, ?, ?, ?, ?)`,
			id, i, u.Proto, u.Addr, u.ServerName); err != nil {
			return err
		}
	}
	return nil
}

// place numbers the servers 0, 1, ... in their order, server id (if >= 0)
// moved to index at (last if at < 0 or past the end).
func (t *Tx) place(ctx context.Context, id int64, at int) error {
	rows, err := t.tx.QueryContext(ctx, `SELECT id FROM dns_servers ORDER BY position, id`)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var x int64
		if err := rows.Scan(&x); err != nil {
			rows.Close()
			return err
		}
		if x != id {
			ids = append(ids, x)
		}
	}
	if err := closeRows(rows); err != nil {
		return err
	}
	if id >= 0 {
		if at < 0 || at > len(ids) {
			at = len(ids)
		}
		ids = append(ids[:at], append([]int64{id}, ids[at:]...)...)
	}
	for i, x := range ids {
		if _, err := t.tx.ExecContext(ctx, `UPDATE dns_servers SET position = ? WHERE id = ?`, i, x); err != nil {
			return err
		}
	}
	return nil
}

// AddGroup adds a group of records and returns its id.
func (t *Tx) AddGroup(ctx context.Context, name string) (int64, error) {
	res, err := t.tx.ExecContext(ctx, `INSERT INTO record_groups (name) VALUES (?)`, name)
	if err = constraint(err, "group "+name); err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateGroup renames group id.
func (t *Tx) UpdateGroup(ctx context.Context, id int64, name string) error {
	res, err := t.tx.ExecContext(ctx, `UPDATE record_groups SET name = ? WHERE id = ?`, name, id)
	if err = constraint(err, "group "+name); err != nil {
		return err
	}
	return affected(res, nil, fmt.Sprintf("group %d", id))
}

// DeleteGroup removes group id and its records.
func (t *Tx) DeleteGroup(ctx context.Context, id int64) error {
	res, err := t.tx.ExecContext(ctx, `DELETE FROM record_groups WHERE id = ?`, id)
	return affected(res, err, fmt.Sprintf("group %d", id))
}

// AddRecord adds a static record to its group and returns its id.
func (t *Tx) AddRecord(ctx context.Context, r Record) (int64, error) {
	res, err := t.tx.ExecContext(ctx, `INSERT INTO dns_records (group_id, name, type, value) VALUES (?, ?, ?, ?)`, r.GroupID, r.Name, r.Type, r.Value)
	if err = constraint(err, "record "+r.Name+" "+r.Type+" "+r.Value); err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateRecord replaces record id, its group included.
func (t *Tx) UpdateRecord(ctx context.Context, id int64, r Record) error {
	res, err := t.tx.ExecContext(ctx, `UPDATE dns_records SET group_id = ?, name = ?, type = ?, value = ? WHERE id = ?`, r.GroupID, r.Name, r.Type, r.Value, id)
	if err = constraint(err, "record "+r.Name+" "+r.Type+" "+r.Value); err != nil {
		return err
	}
	return affected(res, nil, fmt.Sprintf("record %d", id))
}

// DeleteRecord removes record id.
func (t *Tx) DeleteRecord(ctx context.Context, id int64) error {
	res, err := t.tx.ExecContext(ctx, `DELETE FROM dns_records WHERE id = ?`, id)
	return affected(res, err, fmt.Sprintf("record %d", id))
}

// AddSite adds a site.
func (t *Tx) AddSite(ctx context.Context, x Site) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO sites (name, upstream, certificate, websocket_upstream, tls_insecure_upstream, aliases, block_exploits, max_body_mb, redirects, websocket_fallback) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		x.Name, x.Upstream, x.Certificate, x.WebsocketUpstream, x.TLSInsecureUpstream, list(x.Aliases), x.BlockExploits, x.MaxBodyMB, redirectsJSON(x.Redirects), x.WebsocketFallback)
	return constraint(err, "site "+x.Name)
}

// UpdateSite replaces the site called name (renaming it if x says so).
func (t *Tx) UpdateSite(ctx context.Context, name string, x Site) error {
	res, err := t.tx.ExecContext(ctx, `UPDATE sites SET name = ?, upstream = ?, certificate = ?, websocket_upstream = ?, tls_insecure_upstream = ?, aliases = ?, block_exploits = ?, max_body_mb = ?, redirects = ?, websocket_fallback = ? WHERE name = ?`,
		x.Name, x.Upstream, x.Certificate, x.WebsocketUpstream, x.TLSInsecureUpstream, list(x.Aliases), x.BlockExploits, x.MaxBodyMB, redirectsJSON(x.Redirects), x.WebsocketFallback, name)
	if err = constraint(err, "site "+x.Name); err != nil {
		return err
	}
	return affected(res, nil, "site "+name)
}

// DeleteSite removes a site.
func (t *Tx) DeleteSite(ctx context.Context, name string) error {
	res, err := t.tx.ExecContext(ctx, `DELETE FROM sites WHERE name = ?`, name)
	return affected(res, err, "site "+name)
}

// Import writes d into the transaction's database, which must hold no
// configuration yet. Ids in d are ignored, but a record's GroupID must be
// the ID of one of d's groups; servers keep d's order.
func (t *Tx) Import(ctx context.Context, d *Data) error {
	cur, err := t.Data(ctx)
	if err != nil {
		return err
	}
	if !cur.Empty() {
		return errors.New("the database already holds a configuration")
	}
	if err := t.SetProxyProtocol(ctx, d.ProxyProtocol); err != nil {
		return err
	}
	if err := t.SetDNS(ctx, d.DNS); err != nil {
		return err
	}
	for _, z := range d.Zones {
		if err := t.AddZone(ctx, z); err != nil {
			return err
		}
	}
	for _, x := range d.Servers {
		if _, err := t.AddServer(ctx, x, -1); err != nil {
			return err
		}
	}
	groups := map[int64]int64{}
	for _, g := range d.Groups {
		id, err := t.AddGroup(ctx, g.Name)
		if err != nil {
			return err
		}
		groups[g.ID] = id
	}
	for _, r := range d.Records {
		id, ok := groups[r.GroupID]
		if !ok {
			return fmt.Errorf("record %s: no group %d", r.Name, r.GroupID)
		}
		r.GroupID = id
		if _, err := t.AddRecord(ctx, r); err != nil {
			return err
		}
	}
	for _, x := range d.Sites {
		if err := t.AddSite(ctx, x); err != nil {
			return err
		}
	}
	return nil
}

// --- the account

// Admin is the UI's one account.
type Admin struct {
	User      string
	Hash      string // argon2id, as internal/ui writes it
	UpdatedAt time.Time
}

// Admin returns the account, or ErrNoAdmin on first run.
func (s *Store) Admin(ctx context.Context) (Admin, error) {
	var a Admin
	var ms int64
	err := s.db.QueryRowContext(ctx, `SELECT user, password_hash, updated_at FROM admin WHERE id = 1`).Scan(&a.User, &a.Hash, &ms)
	if errors.Is(err, sql.ErrNoRows) {
		return Admin{}, ErrNoAdmin
	}
	if err != nil {
		return Admin{}, err
	}
	a.UpdatedAt = time.UnixMilli(ms)
	return a, nil
}

// CreateAdmin creates the account, only if there is none: a setup page
// left open can't be used to take an agent over.
func (s *Store) CreateAdmin(ctx context.Context, user, hash string) error {
	now := time.Now().UnixMilli()
	res, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO admin (id, user, password_hash, created_at, updated_at) VALUES (1, ?, ?, ?, ?)`,
		user, hash, now, now)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAdminExists
	}
	return nil
}

// SetAdmin creates or replaces the account, without asking for the old
// password: `ozone passwd`, for recovery, by whoever has a root shell.
func (s *Store) SetAdmin(ctx context.Context, user, hash string) error {
	now := time.Now().UnixMilli()
	_, err := s.db.ExecContext(ctx, `INSERT INTO admin (id, user, password_hash, created_at, updated_at) VALUES (1, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET user = excluded.user, password_hash = excluded.password_hash, updated_at = excluded.updated_at`,
		user, hash, now, now)
	return err
}

// SetPassword replaces the account's hash (the UI checks the current
// password first).
func (s *Store) SetPassword(ctx context.Context, hash string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE admin SET password_hash = ?, updated_at = ? WHERE id = 1`, hash, time.Now().UnixMilli())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoAdmin
	}
	return nil
}
