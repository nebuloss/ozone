package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/nebuloss/ozone/internal/store"
)

// withToken is f.do with a bearer token, without the fixture's cookies
// or CSRF token.
func (f *fixture) withToken(secret, method, path string, body any) (int, string) {
	f.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, f.ts.URL+path, rd)
	req.Header.Set("Authorization", "Bearer "+secret)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestTokenScopes(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	add := func(name, scope string) string {
		t.Helper()
		_, secret, err := f.db.AddToken(ctx, name, scope)
		if err != nil {
			t.Fatal(err)
		}
		return secret
	}
	read, sites, full := add("reader", store.ScopeRead), add("sites-bot", store.ScopeSites), add("full-bot", store.ScopeFull)

	site := newSite("tok.dev.example.org", "http://10.0.50.9", "dev")
	for _, c := range []struct {
		name, secret, method, path string
		body                       any
		want                       int
	}{
		{"read reads", read, "GET", "/api/sites", nil, 200},
		{"read can't change a site", read, "POST", "/api/sites", site, 403},
		{"sites adds a site, without a CSRF token", sites, "POST", "/api/sites", site, 200},
		{"sites edits it", sites, "PUT", "/api/sites/tok.dev.example.org", newSite("tok.dev.example.org", "http://10.0.50.10", "dev"), 200},
		{"sites can't change DNS", sites, "PUT", "/api/settings", map[string]any{"proxy_protocol": []string{}}, 403},
		{"full changes the settings", full, "PUT", "/api/settings", map[string]any{"proxy_protocol": []string{}}, 200},
		{"full removes the site", full, "DELETE", "/api/sites/tok.dev.example.org", nil, 204},
		{"no token lists tokens", full, "GET", "/api/tokens", nil, 403},
		{"no token adds one", full, "POST", "/api/tokens", map[string]string{"name": "x", "scope": "full"}, 403},
		{"no token follows events", full, "GET", "/api/events", nil, 403},
		{"no token logs out", full, "POST", "/api/logout", nil, 403},
		{"an unknown token", "ozt_nope", "GET", "/api/sites", nil, 401},
		{"a secret of another form", "nope", "GET", "/api/sites", nil, 401},
	} {
		if code, body := f.withToken(c.secret, c.method, c.path, c.body); code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, code, body, c.want)
		}
	}

	list, _ := f.db.Tokens(ctx)
	for _, tk := range list {
		if tk.LastUsed.IsZero() {
			t.Errorf("%s: last use not recorded", tk.Name)
		}
	}
	if err := f.db.RemoveToken(ctx, "reader"); err != nil {
		t.Fatal(err)
	}
	if code, _ := f.withToken(read, "GET", "/api/sites", nil); code != 401 {
		t.Errorf("revoked token: %d", code)
	}
}

func TestTokensFromTheUI(t *testing.T) {
	f := newFixture(t)
	f.login()
	var made tokenJSON
	if code, body := f.do("POST", "/api/tokens", map[string]string{"name": "deploy", "scope": "sites"}, &made); code != 200 {
		t.Fatalf("add: %d %s", code, body)
	}
	if !strings.HasPrefix(made.Secret, store.TokenPrefix) || made.Scope != "sites" || !strings.HasPrefix(made.Secret, made.Prefix) {
		t.Fatalf("made: %+v", made)
	}
	if code, _ := f.do("POST", "/api/tokens", map[string]string{"name": "deploy", "scope": "read"}, nil); code != http.StatusConflict {
		t.Errorf("same name: %d", code)
	}
	if code, _ := f.do("POST", "/api/tokens", map[string]string{"name": "bad name", "scope": "read"}, nil); code != http.StatusUnprocessableEntity {
		t.Errorf("bad name: %d", code)
	}
	if code, _ := f.do("POST", "/api/tokens", map[string]string{"name": "x", "scope": "admin"}, nil); code != http.StatusUnprocessableEntity {
		t.Errorf("bad scope: %d", code)
	}

	var list struct{ Tokens []tokenJSON }
	f.do("GET", "/api/tokens", nil, &list)
	if len(list.Tokens) != 1 || list.Tokens[0].Name != "deploy" || list.Tokens[0].Secret != "" {
		t.Fatalf("list: %+v", list)
	}
	if code, _ := f.withToken(made.Secret, "GET", "/api/overview", nil); code != 200 {
		t.Errorf("the new token: %d", code)
	}

	if code, _ := f.do("DELETE", "/api/tokens/deploy", nil, nil); code != http.StatusNoContent {
		t.Errorf("revoke: %d", code)
	}
	if code, _ := f.do("DELETE", "/api/tokens/deploy", nil, nil); code != http.StatusNotFound {
		t.Errorf("revoke twice: %d", code)
	}
	if code, _ := f.withToken(made.Secret, "GET", "/api/overview", nil); code != 401 {
		t.Errorf("revoked: %d", code)
	}
}
