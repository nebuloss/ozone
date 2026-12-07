package store

import (
	"context"
	"fmt"
	"time"
)

// NoticesRead are the notifications marked read: when, by notice id.
func (s *Store) NoticesRead(ctx context.Context) (map[string]time.Time, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, read_at FROM notices_read`)
	if err != nil {
		return nil, fmt.Errorf("read notice marks: %w", err)
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var (
			id string
			at int64
		)
		if err := rows.Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("read notice marks: %w", err)
		}
		out[id] = time.UnixMilli(at)
	}
	return out, rows.Err()
}

// MarkNotices marks these notices read. Marking one again keeps when it was
// first read.
func (s *Store) MarkNotices(ctx context.Context, ids []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("mark notices: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UnixMilli()
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `INSERT INTO notices_read (id, read_at) VALUES (?, ?) ON CONFLICT(id) DO NOTHING`, id, now); err != nil {
			return fmt.Errorf("mark notices: %w", err)
		}
	}
	return tx.Commit()
}

// ForgetNoticesRead drops the marks of every notice not among current: its
// problem is gone, and when it comes back it is news again.
func (s *Store) ForgetNoticesRead(ctx context.Context, current map[string]bool) error {
	marks, err := s.NoticesRead(ctx)
	if err != nil {
		return err
	}
	for id := range marks {
		if current[id] {
			continue
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM notices_read WHERE id = ?`, id); err != nil {
			return fmt.Errorf("forget notice marks: %w", err)
		}
	}
	return nil
}
