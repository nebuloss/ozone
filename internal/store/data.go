package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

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

// Upstream is one address of a DNS server: "udp" (default), "tcp" or
// "tls". The yaml tags are config.yaml's, from before the database (see
// agentcfg.Legacy).
type Upstream struct {
	Proto      string `yaml:"proto,omitempty"`
	Addr       string `yaml:"addr"`
	ServerName string `yaml:"server_name,omitempty"`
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

// Site is one name served by the agent. It is the one definition of a
// site: the json tags are the web UI's API, the yaml tags config.yaml's
// from before the database (see agentcfg.LegacySite).
type Site struct {
	Name     string `json:"name" yaml:"name"`
	Upstream string `json:"upstream" yaml:"upstream"`
	// Certificate names the certificate for HTTPS. Empty: the site is
	// served over plain HTTP only.
	Certificate string `json:"certificate" yaml:"certificate,omitempty"`
	// WebsocketUpstream receives the requests that upgrade to a websocket.
	WebsocketUpstream string `json:"websocket_upstream" yaml:"websocket_upstream,omitempty"`
	// TLSInsecureUpstream skips verifying an https upstream's certificate.
	TLSInsecureUpstream bool `json:"tls_insecure_upstream" yaml:"tls_insecure_upstream,omitempty"`
	// Aliases are other names of the site, each redirected (308) to it:
	// a single label, answered over plain HTTP (http://pdf/, through the
	// clients' search domain), or a name under one of the agent's zones,
	// which gets its DNS record and, on an HTTPS site, is answered over
	// HTTPS too (the site's certificate must cover it).
	Aliases []string `json:"aliases" yaml:"aliases,omitempty"`
	// BlockExploits refuses requests that look like exploit probes (SQL
	// or file injection in the query, known attack tools), as NPM's
	// "Block common exploits".
	BlockExploits bool `json:"block_exploits" yaml:"block_exploits,omitempty"`
	// MaxBodyMB caps a request's body, in MiB; 0 is no limit.
	MaxBodyMB int `json:"max_body_mb" yaml:"max_body_mb,omitempty"`
	// Redirects send exact paths elsewhere, before the upstream is asked.
	Redirects []Redirect `json:"redirects" yaml:"redirects,omitempty"`
	// WebsocketFallback: when the websocket upstream answers an error,
	// the main upstream's page is sent instead, as a 404, so a tunnel
	// behind it shows nothing but the site.
	WebsocketFallback bool `json:"websocket_fallback" yaml:"websocket_fallback,omitempty"`
	// Checks are requests the site must keep answering: a change that
	// makes one fail, when it passed before, is undone.
	HealthChecks []HealthCheck `json:"health_checks" yaml:"health_checks,omitempty"`
}

// HealthCheck is one request a site must keep answering: GET Path, from
// the agent itself, answered with Status (0: any answer below 500).
type HealthCheck struct {
	Path   string `json:"path" yaml:"path"`
	Status int    `json:"status,omitempty" yaml:"status,omitempty"`
}

// Clone is a copy of x that shares no slice with it.
func (x Site) Clone() Site {
	x.Aliases = append([]string(nil), x.Aliases...)
	x.Redirects = append([]Redirect(nil), x.Redirects...)
	x.HealthChecks = append([]HealthCheck(nil), x.HealthChecks...)
	return x
}

// siteColumns are the sites table's columns, in the order of siteArgs
// and scanSite: inserting, updating and reading a site share them.
var siteColumns = []string{"name", "upstream", "certificate", "websocket_upstream", "tls_insecure_upstream",
	"aliases", "block_exploits", "max_body_mb", "redirects", "websocket_fallback", "health_checks"}

// siteArgs are x's values for siteColumns, lists as stored.
func siteArgs(x Site) []any {
	return []any{x.Name, x.Upstream, x.Certificate, x.WebsocketUpstream, x.TLSInsecureUpstream,
		list(x.Aliases), x.BlockExploits, x.MaxBodyMB, jsonList(x.Redirects), x.WebsocketFallback, jsonList(x.HealthChecks)}
}

// scanSite reads a row of siteColumns.
func scanSite(rows *sql.Rows) (Site, error) {
	var x Site
	var aliases, redirects, checks string
	if err := rows.Scan(&x.Name, &x.Upstream, &x.Certificate, &x.WebsocketUpstream, &x.TLSInsecureUpstream,
		&aliases, &x.BlockExploits, &x.MaxBodyMB, &redirects, &x.WebsocketFallback, &checks); err != nil {
		return x, err
	}
	if err := json.Unmarshal([]byte(redirects), &x.Redirects); err != nil {
		return x, fmt.Errorf("site %s: stored redirects: %w", x.Name, err)
	}
	if len(x.Redirects) == 0 {
		x.Redirects = nil
	}
	if err := json.Unmarshal([]byte(checks), &x.HealthChecks); err != nil {
		return x, fmt.Errorf("site %s: stored checks: %w", x.Name, err)
	}
	if len(x.HealthChecks) == 0 {
		x.HealthChecks = nil
	}
	if err := unlist(aliases, &x.Aliases); err != nil {
		return x, fmt.Errorf("site %s: aliases: %w", x.Name, err)
	}
	return x, nil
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

	var err error
	if d.Zones, err = queryAll(ctx, q, `SELECT suffix, mode FROM zones ORDER BY suffix`, func(rows *sql.Rows) (Zone, error) {
		var z Zone
		return z, rows.Scan(&z.Suffix, &z.Mode)
	}); err != nil {
		return nil, err
	}

	if d.Servers, err = queryAll(ctx, q, `SELECT id, name, names, except_names, reject, no_fallback, position FROM dns_servers ORDER BY position, id`, func(rows *sql.Rows) (Server, error) {
		var x Server
		var names, except, reject string
		if err := rows.Scan(&x.ID, &x.Name, &names, &except, &reject, &x.NoFallback, &x.Position); err != nil {
			return x, err
		}
		for _, l := range []struct {
			s string
			v *[]string
		}{{names, &x.Names}, {except, &x.Except}, {reject, &x.Reject}} {
			if err := unlist(l.s, l.v); err != nil {
				return x, err
			}
		}
		return x, nil
	}); err != nil {
		return nil, err
	}
	// Each upstream goes to its server, in order.
	type serverUpstream struct {
		id int64
		u  Upstream
	}
	ups, err := queryAll(ctx, q, `SELECT server_id, proto, addr, server_name FROM dns_upstreams ORDER BY server_id, position`, func(rows *sql.Rows) (serverUpstream, error) {
		var x serverUpstream
		return x, rows.Scan(&x.id, &x.u.Proto, &x.u.Addr, &x.u.ServerName)
	})
	if err != nil {
		return nil, err
	}
	byID := map[int64]int{}
	for i, x := range d.Servers {
		byID[x.ID] = i
	}
	for _, x := range ups {
		if i, ok := byID[x.id]; ok {
			d.Servers[i].Upstreams = append(d.Servers[i].Upstreams, x.u)
		}
	}

	if d.Groups, err = queryAll(ctx, q, `SELECT id, name FROM record_groups ORDER BY name, id`, func(rows *sql.Rows) (Group, error) {
		var g Group
		return g, rows.Scan(&g.ID, &g.Name)
	}); err != nil {
		return nil, err
	}

	if d.Records, err = queryAll(ctx, q, `SELECT id, group_id, name, type, value FROM dns_records ORDER BY id`, func(rows *sql.Rows) (Record, error) {
		var r Record
		return r, rows.Scan(&r.ID, &r.GroupID, &r.Name, &r.Type, &r.Value)
	}); err != nil {
		return nil, err
	}

	if d.Sites, err = queryAll(ctx, q, `SELECT `+strings.Join(siteColumns, ", ")+` FROM sites ORDER BY name`, scanSite); err != nil {
		return nil, err
	}
	return d, nil
}

// queryAll runs query and reads each row with scan: nil when there is
// none.
func queryAll[T any](ctx context.Context, q querier, query string, scan func(*sql.Rows) (T, error)) ([]T, error) {
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	var out []T
	for rows.Next() {
		x, err := scan(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, x)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	return out, nil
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

// jsonList is v as stored: a JSON array, never null.
func jsonList[T any](v []T) string {
	if v == nil {
		v = []T{}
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
