package ui

import (
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nebuloss/ozone/internal/live"
	"github.com/nebuloss/ozone/internal/store"
)

// API tokens: scripts and agents call the same API as the frontend, with
// Authorization: Bearer <secret> instead of a session cookie and its CSRF
// token. A token has a scope (store.ScopeRead, ScopeSites, ScopeFull);
// none manages tokens or the account, which take a signed-in session.
// Changes made with one are logged as user "token:<name>".

// tokenTouchEvery is how often a token's last use is written: every
// request would rewrite the database, and wake the file watch, each time.
const tokenTouchEvery = time.Minute

// tokenTouches is when each token's last use was last written, by id.
type tokenTouches struct {
	mu sync.Mutex
	at map[int64]time.Time
}

// bearer is the request's API token secret, if it sends one.
func bearer(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	scheme, secret, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	secret = strings.TrimSpace(secret)
	return secret, secret != ""
}

// tokenSession resolves an API token to a session for the handlers: the
// token's name as the user, never stored, never ended (the token-only
// endpoints, events among them, are refused before).
func (s *Server) tokenSession(w http.ResponseWriter, r *http.Request, secret string) *session {
	t, err := s.cfg.Store.TokenBySecret(r.Context(), secret)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusUnauthorized, "unknown or revoked API token")
		return nil
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "read the API tokens: "+err.Error())
		return nil
	}
	if !tokenAllows(t.Scope, r) {
		writeError(w, http.StatusForbidden, "token "+t.Name+" has scope "+t.Scope+", which doesn't allow "+action(r))
		return nil
	}
	s.touchToken(r, t)
	return &session{user: "token:" + t.Name, token: &t, ended: make(chan struct{})}
}

// tokenAllows reports whether a token of scope may make this request:
// read only reads, sites also changes sites, full changes everything the
// token API reaches.
func tokenAllows(scope string, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	if r.URL.Path == "/api/mcp" {
		// A transport: each tool's call is checked as its own request.
		return true
	}
	switch scope {
	case store.ScopeFull:
		return true
	case store.ScopeSites:
		return r.URL.Path == "/api/sites" || strings.HasPrefix(r.URL.Path, "/api/sites/")
	}
	return false
}

// touchToken records the token's use, at most every tokenTouchEvery.
func (s *Server) touchToken(r *http.Request, t store.Token) {
	now := s.cfg.Now()
	s.touches.mu.Lock()
	if s.touches.at == nil {
		s.touches.at = map[int64]time.Time{}
	}
	if last, ok := s.touches.at[t.ID]; ok && now.Sub(last) < tokenTouchEvery {
		s.touches.mu.Unlock()
		return
	}
	s.touches.at[t.ID] = now
	s.touches.mu.Unlock()
	if err := s.ownWrite(func() error { return s.cfg.Store.TouchToken(r.Context(), t.ID, now) }); err != nil {
		s.cfg.Logger.Warn("record an API token's use", "token", t.Name, "err", err)
	}
}

// sessionOnly refuses API tokens: managing tokens, logging out, and the
// live event stream take a person signed in.
func sessionOnly(h handler) handler {
	return func(w http.ResponseWriter, r *http.Request, se *session) {
		if se.token != nil {
			writeError(w, http.StatusForbidden, "API tokens can't use "+action(r)+": sign in to the UI")
			return
		}
		h(w, r, se)
	}
}

// --- managing tokens, from the UI

type tokenJSON struct {
	Name     string `json:"name"`
	Scope    string `json:"scope"`
	Prefix   string `json:"prefix"`
	Created  string `json:"created"`
	LastUsed string `json:"last_used,omitempty"`
	// Secret is set once, in the answer to the token's creation.
	Secret string `json:"secret,omitempty"`
}

func tokenOut(t store.Token) tokenJSON {
	out := tokenJSON{Name: t.Name, Scope: t.Scope, Prefix: t.Prefix, Created: t.Created.UTC().Format(time.RFC3339)}
	if !t.LastUsed.IsZero() {
		out.LastUsed = t.LastUsed.UTC().Format(time.RFC3339)
	}
	return out
}

func (s *Server) listTokens(w http.ResponseWriter, r *http.Request, _ *session) {
	list, err := s.cfg.Store.Tokens(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]tokenJSON, 0, len(list))
	for _, t := range list {
		out = append(out, tokenOut(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

func (s *Server) addToken(w http.ResponseWriter, r *http.Request, se *session) {
	var in struct {
		Name  string `json:"name"`
		Scope string `json:"scope"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	var (
		t      store.Token
		secret string
	)
	err := s.ownWrite(func() (err error) {
		t, secret, err = s.cfg.Store.AddToken(r.Context(), in.Name, in.Scope)
		return err
	})
	switch {
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, "a token is already named "+in.Name)
		return
	case err != nil && store.CheckToken(in.Name, in.Scope) != nil:
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.logChange(r, se, "API token added", "token", t.Name, "scope", t.Scope)
	s.hub.Changed(live.Config)
	out := tokenOut(t)
	out.Secret = secret
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) removeToken(w http.ResponseWriter, r *http.Request, se *session) {
	name := r.PathValue("name")
	err := s.ownWrite(func() error { return s.cfg.Store.RemoveToken(r.Context(), name) })
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no token named "+name)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.logChange(r, se, "API token revoked", "token", name)
	s.hub.Changed(live.Config)
	w.WriteHeader(http.StatusNoContent)
}
