package store

import (
	"context"
	"errors"
	"strings"
)

// QuickCheck runs SQLite's PRAGMA quick_check on the database: nil when it
// finds nothing wrong, else the problems it lists (the first few). It
// reads the whole file, but ozone's database is small, and it works on a
// read-only one.
func (s *Store) QuickCheck(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, "PRAGMA quick_check(5)")
	if err != nil {
		return err
	}
	defer rows.Close()
	var found []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return err
		}
		found = append(found, line)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(found) == 1 && found[0] == "ok" {
		return nil
	}
	if len(found) == 0 {
		return errors.New("quick_check said nothing")
	}
	return errors.New("quick_check: " + strings.Join(found, "; "))
}
