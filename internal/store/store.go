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
	"database/sql"
	"errors"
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
