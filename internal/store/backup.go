package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// keepPreMigration is how many copies taken before a migration are kept:
// the last three upgrades can be undone.
const keepPreMigration = 3

// PreMigrationPath is the copy of the database at path taken before it
// was migrated to schema version: what to put back with the previous
// binary (ozone.prev) to undo that upgrade.
func PreMigrationPath(path string, version int) string {
	return fmt.Sprintf("%s.pre-v%d", path, version)
}

// Backup writes a copy of the database at path to dest and returns dest;
// an empty dest is next to the database, <path>.backup-<now, UTC>. The
// copy is SQLite's VACUUM INTO: a consistent snapshot taken in a read
// transaction, so the web UI may write meanwhile, of a database at any
// schema version. The database is opened read-only (mode=ro), never
// migrated.
func Backup(ctx context.Context, path, dest string, now time.Time) (string, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("%s: %w", path, ErrNoDatabase)
		}
		return "", err
	}
	if dest == "" {
		dest = path + ".backup-" + now.UTC().Format("20060102T150405Z")
	}
	db, err := sql.Open("sqlite", uri(path)+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return "", fmt.Errorf("database %s: %w", path, err)
	}
	defer db.Close()
	if err := vacuumInto(ctx, db, dest); err != nil {
		return "", fmt.Errorf("copying database %s to %s: %w", path, dest, err)
	}
	return dest, nil
}

// vacuumInto copies db into dest, a file that must not exist. dest is
// made first, empty and 0600 (VACUUM INTO accepts an empty file), so the
// account's hash is never readable by others, not even for a moment; run
// as root, it belongs to the owner of its directory, as the database does.
func vacuumInto(ctx context.Context, db *sql.DB, dest string) error {
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	giveToDirOwner(dest)
	if _, err := db.ExecContext(ctx, "VACUUM INTO ?", dest); err != nil {
		os.Remove(dest)
		return err
	}
	return nil
}

// backupBeforeMigration copies the database, at schema from, before it is
// migrated to schema to, and keeps the last keepPreMigration such copies.
// A copy already there for the same target is kept: it was taken before
// an earlier attempt that failed part way, and holds the data as it was
// before any of it.
func (s *Store) backupBeforeMigration(ctx context.Context, from, to int) error {
	dest := PreMigrationPath(s.path, to)
	if _, err := os.Stat(dest); errors.Is(err, os.ErrNotExist) {
		if err := vacuumInto(ctx, s.db, dest); err != nil {
			return fmt.Errorf("copying the database before migrating it from schema %d to %d (%s): %w", from, to, dest, err)
		}
	} else if err != nil {
		return err
	}
	pruneBackups(s.path)
	return nil
}

// pruneBackups removes all but the newest keepPreMigration copies taken
// before a migration.
func pruneBackups(path string) {
	matches, _ := filepath.Glob(path + ".pre-v*")
	type saved struct {
		file    string
		version int
	}
	var copies []saved
	for _, m := range matches {
		v, err := strconv.Atoi(strings.TrimPrefix(m, path+".pre-v"))
		if err == nil {
			copies = append(copies, saved{m, v})
		}
	}
	sort.Slice(copies, func(i, j int) bool { return copies[i].version > copies[j].version })
	for i := keepPreMigration; i < len(copies); i++ {
		os.Remove(copies[i].file)
	}
}

// giveToDirOwner gives path, a file root just made, to the owner of its
// directory: the ozone user, who must be able to read and replace it.
func giveToDirOwner(path string) {
	if os.Geteuid() != 0 {
		return
	}
	if st, err := os.Stat(filepath.Dir(path)); err == nil {
		if sys, ok := st.Sys().(*syscall.Stat_t); ok && sys.Uid != 0 {
			_ = os.Chown(path, int(sys.Uid), int(sys.Gid))
		}
	}
}
