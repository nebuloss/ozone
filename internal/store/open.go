package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	_ "modernc.org/sqlite" // the "sqlite" driver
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
	giveToDirOwner(path)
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
	// A copy first, so an upgrade can be undone: the previous binary
	// can't read the new schema (README, "Rolling back"). A new, empty
	// database (version 0) has nothing to keep.
	if v > 0 && v < len(ms) {
		if err := s.backupBeforeMigration(ctx, v, len(ms)); err != nil {
			return err
		}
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
