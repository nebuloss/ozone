package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// userVersion is the schema version of the database file at path.
func userVersion(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", uri(path)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// Before migrating, the database is copied as <db>.pre-v<target>, at its
// old schema, with its data; the last three copies are kept.
func TestMigrationBacksUp(t *testing.T) {
	ctx := context.Background()
	path := atVersion(t, 1, "INSERT INTO zones (suffix, mode) VALUES ('old.test', 'explicit')")
	// Older copies, from earlier upgrades.
	for _, v := range []int{1, 2, 3} {
		os.WriteFile(PreMigrationPath(path, v), []byte("old"), 0o600)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	want := SchemaVersion()
	pre := PreMigrationPath(path, want)
	st, err := os.Stat(pre)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("copy before migrating: %v %v", st, err)
	}
	if v := userVersion(t, pre); v != 1 {
		t.Errorf("the copy is at schema %d, want 1", v)
	}
	// Opened as it was: the previous binary's database, data included.
	old, err := sql.Open("sqlite", uri(pre)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	old.QueryRow("SELECT count(*) FROM zones WHERE suffix = 'old.test'").Scan(&n)
	old.Close()
	if n != 1 {
		t.Error("the copy lost the data")
	}
	if _, err := os.Stat(PreMigrationPath(path, 1)); !errors.Is(err, os.ErrNotExist) {
		t.Error("the oldest copy is kept past three")
	}
	for _, v := range []int{2, 3, want} {
		if _, err := os.Stat(PreMigrationPath(path, v)); err != nil {
			t.Errorf("copy pre-v%d: %v", v, err)
		}
	}
	// Up to date: no new copy, and the copy isn't rewritten.
	before, _ := os.ReadFile(pre)
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if after, _ := os.ReadFile(pre); string(before) != string(after) {
		t.Error("an up-to-date database was copied again")
	}
}

// A new database has nothing to keep.
func TestNewDatabaseNotBackedUp(t *testing.T) {
	_, path := open(t)
	if m, _ := filepath.Glob(path + ".pre-v*"); len(m) != 0 {
		t.Errorf("copies of a new database: %v", m)
	}
}

// A copy left by an earlier attempt to reach the same schema holds the
// data from before any of it, and is kept.
func TestMigrationKeepsEarlierCopy(t *testing.T) {
	path := atVersion(t, 2)
	pre := PreMigrationPath(path, SchemaVersion())
	os.WriteFile(pre, []byte("from the first attempt"), 0o600)
	s, err := Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if b, _ := os.ReadFile(pre); string(b) != "from the first attempt" {
		t.Error("the earlier copy was replaced")
	}
}

func TestBackup(t *testing.T) {
	ctx := context.Background()
	s, path := open(t)
	if err := update(t, s, func(tx *Tx) error { return tx.AddZone(ctx, Zone{Suffix: "dev.test", Mode: "explicit"}) }); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 8, 15, 4, 5, 0, time.FixedZone("CET", 3600))
	dest, err := Backup(ctx, path, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if dest != path+".backup-20261208T140405Z" {
		t.Errorf("default name %s", dest)
	}
	st, err := os.Stat(dest)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("copy: %v %v", st, err)
	}
	// The copy is a database like the original, while it stays open.
	c, err := OpenReadOnly(ctx, dest)
	if err != nil {
		t.Fatal(err)
	}
	d, err := c.Data(ctx)
	c.Close()
	if err != nil || len(d.Zones) != 1 || d.Zones[0].Suffix != "dev.test" {
		t.Errorf("copy holds %+v %v", d, err)
	}
	// An existing file is never overwritten.
	if _, err := Backup(ctx, path, dest, now); err == nil {
		t.Error("overwrote a file")
	}
	explicit := filepath.Join(t.TempDir(), "x.db")
	if got, err := Backup(ctx, path, explicit, now); err != nil || got != explicit {
		t.Errorf("explicit path: %s %v", got, err)
	}
	if _, err := Backup(ctx, filepath.Join(t.TempDir(), "none.db"), "", now); !errors.Is(err, ErrNoDatabase) {
		t.Errorf("missing database: %v", err)
	}
}
