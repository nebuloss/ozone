package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// API token scopes, from least to most.
const (
	// ScopeRead reads everything the UI shows, changes nothing.
	ScopeRead = "read"
	// ScopeSites reads, and adds, edits and removes sites.
	ScopeSites = "sites"
	// ScopeFull changes everything the UI changes, but never tokens or
	// the account.
	ScopeFull = "full"
)

// Scopes lists the scopes, from least to most.
var Scopes = []string{ScopeRead, ScopeSites, ScopeFull}

// TokenPrefix starts every secret, so a leaked one is recognizable.
const TokenPrefix = "ozt_"

// Token is an API token, without its secret.
type Token struct {
	ID       int64
	Name     string
	Scope    string
	Prefix   string // the secret's first characters, to tell tokens apart
	Created  time.Time
	LastUsed time.Time // zero: never used
}

var tokenName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// CheckToken explains why a token can't have this name or scope.
func CheckToken(name, scope string) error {
	if !tokenName.MatchString(name) {
		return errors.New("a token's name is 1 to 64 letters, digits, dots, dashes or underscores, starting with a letter or digit")
	}
	for _, s := range Scopes {
		if scope == s {
			return nil
		}
	}
	return fmt.Errorf("scope %q: want one of %s", scope, strings.Join(Scopes, ", "))
}

// NewTokenSecret makes a secret: ozt_ and 32 random bytes.
func NewTokenSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return TokenPrefix + base64.RawURLEncoding.EncodeToString(b)
}

// HashToken is what the database keeps of a secret. The secret is random
// and long, so a plain SHA-256 is enough: there is nothing to guess.
func HashToken(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

// AddToken creates a token and returns its secret, which nothing keeps.
func (s *Store) AddToken(ctx context.Context, name, scope string) (Token, string, error) {
	if err := CheckToken(name, scope); err != nil {
		return Token{}, "", err
	}
	secret := NewTokenSecret()
	t := Token{Name: name, Scope: scope, Prefix: secret[:len(TokenPrefix)+6], Created: time.Now()}
	res, err := s.db.ExecContext(ctx, `INSERT INTO api_tokens (name, scope, hash, prefix, created_at) VALUES (?, ?, ?, ?, ?)`,
		name, scope, HashToken(secret), t.Prefix, t.Created.UnixMilli())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return Token{}, "", fmt.Errorf("token %s: %w", name, ErrDuplicate)
		}
		return Token{}, "", fmt.Errorf("add token: %w", err)
	}
	t.ID, _ = res.LastInsertId()
	return t, secret, nil
}

// Tokens lists the tokens, by name.
func (s *Store) Tokens(ctx context.Context) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, scope, prefix, created_at, last_used FROM api_tokens ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("read tokens: %w", err)
	}
	defer rows.Close()
	out := []Token{}
	for rows.Next() {
		t, err := scanToken(rows)
		if err != nil {
			return nil, fmt.Errorf("read tokens: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TokenBySecret is the token a secret belongs to, or ErrNotFound.
func (s *Store) TokenBySecret(ctx context.Context, secret string) (Token, error) {
	if !strings.HasPrefix(secret, TokenPrefix) {
		return Token{}, ErrNotFound
	}
	row := s.db.QueryRowContext(ctx, `SELECT id, name, scope, prefix, created_at, last_used FROM api_tokens WHERE hash = ?`, HashToken(secret))
	t, err := scanToken(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrNotFound
	}
	return t, err
}

// RemoveToken revokes a token, or says ErrNotFound.
func (s *Store) RemoveToken(ctx context.Context, name string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM api_tokens WHERE name = ?`, name)
	if err != nil {
		return fmt.Errorf("remove token: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("token %s: %w", name, ErrNotFound)
	}
	return nil
}

// TouchToken records when a token was last used.
func (s *Store) TouchToken(ctx context.Context, id int64, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE api_tokens SET last_used = ? WHERE id = ?`, at.UnixMilli(), id)
	return err
}

type scanner interface{ Scan(...any) error }

func scanToken(r scanner) (Token, error) {
	var t Token
	var created, used int64
	if err := r.Scan(&t.ID, &t.Name, &t.Scope, &t.Prefix, &created, &used); err != nil {
		return Token{}, err
	}
	t.Created = time.UnixMilli(created)
	if used > 0 {
		t.LastUsed = time.UnixMilli(used)
	}
	return t, nil
}
