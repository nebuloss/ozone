package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTokens(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()

	tok, secret, err := s.AddToken(ctx, "deploy-bot", ScopeSites)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, TokenPrefix) || len(secret) < 40 || !strings.HasPrefix(secret, tok.Prefix) {
		t.Fatalf("secret %q, prefix %q", secret, tok.Prefix)
	}
	// Only the hash is kept.
	var n int
	s.db.QueryRow(`SELECT count(*) FROM api_tokens WHERE hash = ? AND hash != ?`, HashToken(secret), secret).Scan(&n)
	if n != 1 {
		t.Fatalf("stored hash: %d rows", n)
	}

	got, err := s.TokenBySecret(ctx, secret)
	if err != nil || got.Name != "deploy-bot" || got.Scope != ScopeSites || !got.LastUsed.IsZero() {
		t.Fatalf("by secret: %+v %v", got, err)
	}
	for _, bad := range []string{"", "ozt_nope", secret + "x", strings.TrimPrefix(secret, TokenPrefix)} {
		if _, err := s.TokenBySecret(ctx, bad); !errors.Is(err, ErrNotFound) {
			t.Errorf("secret %q: %v", bad, err)
		}
	}

	at := time.UnixMilli(1_800_000_000_000)
	if err := s.TouchToken(ctx, got.ID, at); err != nil {
		t.Fatal(err)
	}
	list, err := s.Tokens(ctx)
	if err != nil || len(list) != 1 || !list[0].LastUsed.Equal(at) {
		t.Fatalf("list: %+v %v", list, err)
	}

	if _, _, err := s.AddToken(ctx, "deploy-bot", ScopeRead); !errors.Is(err, ErrDuplicate) {
		t.Errorf("same name: %v", err)
	}
	for _, c := range [][2]string{{"", ScopeRead}, {"has space", ScopeRead}, {"-x", ScopeRead}, {"ok", "admin"}} {
		if _, _, err := s.AddToken(ctx, c[0], c[1]); err == nil {
			t.Errorf("%q %q accepted", c[0], c[1])
		}
	}

	if err := s.RemoveToken(ctx, "deploy-bot"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TokenBySecret(ctx, secret); !errors.Is(err, ErrNotFound) {
		t.Errorf("after removal: %v", err)
	}
	if err := s.RemoveToken(ctx, "deploy-bot"); !errors.Is(err, ErrNotFound) {
		t.Errorf("removed twice: %v", err)
	}
}
