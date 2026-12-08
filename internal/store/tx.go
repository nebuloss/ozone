package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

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
	all, err := queryAll(ctx, t.tx, `SELECT id FROM dns_servers ORDER BY position, id`, func(rows *sql.Rows) (int64, error) {
		var x int64
		return x, rows.Scan(&x)
	})
	if err != nil {
		return err
	}
	var ids []int64
	for _, x := range all {
		if x != id {
			ids = append(ids, x)
		}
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
	_, err := t.tx.ExecContext(ctx, `INSERT INTO sites (`+strings.Join(siteColumns, ", ")+`) VALUES (?`+strings.Repeat(", ?", len(siteColumns)-1)+`)`,
		siteArgs(x)...)
	return constraint(err, "site "+x.Name)
}

// UpdateSite replaces the site called name (renaming it if x says so).
func (t *Tx) UpdateSite(ctx context.Context, name string, x Site) error {
	res, err := t.tx.ExecContext(ctx, `UPDATE sites SET `+strings.Join(siteColumns, " = ?, ")+` = ? WHERE name = ?`,
		append(siteArgs(x), name)...)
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
