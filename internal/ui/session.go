package ui

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/store"
)

/*
 * The one account, in the database, set and changed only from the
 * agent's console (`ozone passwd`), never from the web: a browser that
 * reaches the UI can't claim it or change it. Without an account yet, the
 * session endpoint says so (needs_setup) so the login page can tell the
 * operator to run ozone passwd. Sessions live in memory: restarting the
 * UI logs everyone out, and a new password ends every session.
 */

type agentRef struct {
	Name string `json:"name"`
	// Address is left out before login: the login page names the agent
	// only.
	Address string `json:"address,omitempty"`
}

type sessionJSON struct {
	User    string    `json:"user"`
	CSRF    string    `json:"csrf"`
	Version string    `json:"version"`
	Agent   *agentRef `json:"agent"`
	DNS     bool      `json:"dns"`
}

// agentName is the agent without its address, for the signed out.
func (s *Server) agentName() *agentRef {
	if a := s.agentRef(); a != nil {
		return &agentRef{Name: a.Name}
	}
	return nil
}

func (s *Server) agentRef() *agentRef {
	if f, err := agentcfg.LoadFile(s.cfg.ConfigPath); err == nil {
		return &agentRef{Name: f.Name, Address: f.Address}
	}
	return nil
}

func (s *Server) sessionOf(r *http.Request, se *session) sessionJSON {
	out := sessionJSON{User: se.user, CSRF: se.csrf, Version: s.cfg.Version, Agent: s.agentRef()}
	if d, err := s.cfg.Store.Data(r.Context()); err == nil {
		out.DNS = d.DNS.Enabled
	}
	return out
}

// session tells the app whether it is logged in, and which agent this is
// (shown on the login page too); without an account yet, that one must be
// set with ozone passwd on the agent.
func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	se := s.sessions.get(r)
	if se != nil {
		writeJSON(w, http.StatusOK, s.sessionOf(r, se))
		return
	}
	_, err := s.cfg.Store.Admin(r.Context())
	if err != nil && !errors.Is(err, store.ErrNoAdmin) {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusUnauthorized, struct {
		Error          string    `json:"error"`
		Agent          *agentRef `json:"agent"`
		Version        string    `json:"version"`
		NeedsSetup     bool      `json:"needs_setup"`
		MinPasswordLen int       `json:"min_password_len"`
	}{"not logged in", s.agentName(), s.cfg.Version, errors.Is(err, store.ErrNoAdmin), MinPasswordLen})
}

type credentials struct {
	User     string `json:"user"`
	Password string `json:"password"`
}

// startSession logs user in: the cookie, and the session as the app
// wants it.
func (s *Server) startSession(w http.ResponseWriter, r *http.Request, user string) {
	id, se := s.sessions.create(user)
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: id, Path: "/", HttpOnly: true, Secure: s.proxies.overHTTPS(r),
		SameSite: http.SameSiteStrictMode, MaxAge: int(sessionMaxAge / time.Second),
	})
	writeJSON(w, http.StatusOK, s.sessionOf(r, se))
}

func (s *Server) endCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.proxies.overHTTPS(r)})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in credentials
	if !readJSON(w, r, &in) {
		return
	}
	client := s.proxies.clientOf(r)
	if err := s.sessions.begin(client); err != nil {
		writeError(w, http.StatusTooManyRequests, err.Error())
		return
	}
	failed := false
	defer func() { s.sessions.end(client, failed) }()
	a, err := s.cfg.Store.Admin(r.Context())
	if errors.Is(err, store.ErrNoAdmin) {
		writeError(w, http.StatusConflict, "There is no account yet: run ozone passwd on the agent.")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// There is one account: the password is what signs in. A user name,
	// when a client still sends one, must be that account's.
	userOK := in.User == "" || in.User == a.User
	if !passwordMatches(a.Hash, in.Password) || !userOK {
		// Counted when the attempt ends, after the backoff: until then
		// it holds its place as a pending attempt.
		failed = true
		s.cfg.Logger.Warn("failed login", "client", client)
		time.Sleep(failureBackoff)
		writeError(w, http.StatusUnauthorized, "Wrong password.")
		return
	}
	// The password just checked is the account's now: a database watch
	// running late must not take this login for a change and end it.
	s.hashMu.Lock()
	s.hash = a.Hash
	s.hashMu.Unlock()
	s.cfg.Logger.Info("login", "user", a.User, "client", client)
	s.startSession(w, r, a.User)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, se *session) {
	s.sessions.delete(r)
	s.cfg.Logger.Info("logout", "user", se.user, "client", s.proxies.clientOf(r))
	s.endCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
}

// accountChanged ends every session when the account in the database
// isn't the one this process knows: `ozone passwd` ran. The file watch
// calls it whenever the database changes.
func (s *Server) accountChanged(ctx context.Context) {
	a, err := s.cfg.Store.Admin(ctx)
	hash := a.Hash
	if err != nil && !errors.Is(err, store.ErrNoAdmin) {
		return
	}
	s.hashMu.Lock()
	changed := hash != s.hash
	s.hash = hash
	s.hashMu.Unlock()
	if changed {
		s.sessions.clear()
		s.cfg.Logger.Info("the account changed in the database; every session ended")
	}
}
