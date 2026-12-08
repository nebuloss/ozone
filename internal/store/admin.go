package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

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

// CreateAdmin creates the account, only if there is none: `ozone import`
// moving an old ui.passwd never replaces an account set since.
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
