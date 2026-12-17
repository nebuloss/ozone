// Package ui is the agent's web UI, in the spirit of Nginx Proxy Manager:
// add a site, switch HTTPS on by picking a certificate, set the zones and
// the DNS: settings, DNS servers, static records. Everything it edits is
// in the database (internal/store); config.yaml, what provisioning owns
// (the agent's identity, the certificate files), is shown, never written.
//
// Every change runs in a database transaction: the whole resulting
// configuration (config.yaml and the database) is validated and applied
// to the agent before the transaction commits; if it doesn't validate or
// the agent refuses it, nothing is committed. The UI never issues or
// writes certificates, it only points at them.
//
// It is a JSON API under /api and a TypeScript single-page app (web/,
// built into webdist/ by `make web`) served for every other path, so each
// view has its own URL. Its one account is in the database too, set from
// the agent's console only (ozone passwd).
package ui

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/agentcmd"
	"github.com/nebuloss/ozone/internal/live"
	"github.com/nebuloss/ozone/internal/store"
)

// webdist holds the built frontend. `make web` fills it; the .gitkeep
// keeps the directory, so Go builds without Node (the UI then says it
// wasn't built).
//
//go:embed all:webdist
var webdist embed.FS

// Config is what the UI needs.
type Config struct {
	// ConfigPath is the agent's config.yaml, which the UI reads.
	ConfigPath string
	// Store is the database the UI edits, open for writing.
	Store *store.Store
	// Apply loads a validated configuration into the running agent.
	Apply func(ctx context.Context, c *agentcfg.Config) error
	// Status runs the agent's checks.
	Status func(ctx context.Context, c *agentcfg.Config) (*agentcmd.Report, error)
	// Lookup asks the agent's resolver, or with server (a name) that DNS
	// server directly.
	Lookup func(ctx context.Context, c *agentcfg.Config, server, name, qtype string) (*agentcmd.Answer, error)
	// Logs reads the agent's request log: the entries q asks for,
	// waiting up to q.Wait for one. Nil: the UI shows no log.
	Logs func(ctx context.Context, c *agentcfg.Config, q agentcmd.LogQuery) (*agentcmd.LogPage, error)
	// LogEntry reads one entry of it, with its detail, by id
	// (agentcmd.ErrLogGone once the agent forgot it).
	LogEntry func(ctx context.Context, c *agentcfg.Config, id string) (*agentcmd.LogEntry, error)
	// Probe asks the running agent for a site's path and returns the
	// answer's status (agentcmd.Probe). Nil: changes aren't checked.
	Probe func(ctx context.Context, c *agentcfg.Config, s *agentcfg.Site, path string) (int, error)
	// Runtime reads the agent process's figures. Nil: the diagnostics
	// leave the agent out.
	Runtime func(ctx context.Context, c *agentcfg.Config) (*agentcmd.Runtime, error)
	// Version is the agent's build.
	Version string
	Logger  *slog.Logger
	Now     func() time.Time
	// Web replaces the embedded frontend (tests).
	Web fs.FS
}

// Server is the UI.
type Server struct {
	cfg      Config
	sessions *sessions
	web      fs.FS
	// build is the script the served index.html loads, content-hashed:
	// every answer carries it (X-Ozone-UI), so an open tab knows when it
	// runs an older build.
	build  string
	checks *checker
	hub    *live.Hub
	mux    *http.ServeMux
	// proxies are the peers whose forwarding headers are believed:
	// loopback and ui.trusted_proxies, as config.yaml said at start.
	proxies proxies
	mu      sync.Mutex   // one change at a time
	seen    seen         // when each notice was first worked out
	files   fileStamps   // what the file watch last saw
	touches tokenTouches // when API tokens' last use was written

	// hash is the account's password hash as this process last knew it:
	// when the database's differs (`ozone passwd` ran), every session ends.
	hashMu sync.Mutex
	hash   string
}

// New sets the UI up on an open database.
func New(cfg Config) (*Server, error) {
	if cfg.Store == nil {
		return nil, errors.New("ui: no database")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	s := &Server{cfg: cfg, sessions: newSessions(), web: cfg.Web, hub: live.New(), files: fileStamps{poll: filePoll}}
	if s.web == nil {
		s.web, _ = fs.Sub(webdist, "webdist")
	}
	if index, err := fs.ReadFile(s.web, "index.html"); err == nil {
		if m := moduleScript.FindSubmatch(index); m != nil {
			s.build = string(m[1])
		}
	}
	if f, err := agentcfg.LoadFile(cfg.ConfigPath); err == nil && f.UI != nil {
		var skipped []string
		s.proxies, skipped = parseProxies(f.UI.TrustedProxies)
		for _, x := range skipped {
			cfg.Logger.Warn("ui.trusted_proxies: not an address or a CIDR, skipped", "entry", x)
		}
	}
	if a, err := cfg.Store.Admin(context.Background()); err == nil {
		s.hash = a.Hash
	} else if !errors.Is(err, store.ErrNoAdmin) {
		return nil, err
	}
	s.checks = &checker{s: s}
	// Run the checks now, so the first page opened has a report.
	s.checks.invalidate()

	m := http.NewServeMux()
	m.HandleFunc("GET /api/session", s.session)
	m.HandleFunc("POST /api/login", s.login)
	m.HandleFunc("POST /api/logout", s.authed(sessionOnly(s.logout)))

	m.HandleFunc("GET /api/overview", s.authed(s.overview))
	m.HandleFunc("POST /api/apply", s.authed(s.apply))

	m.HandleFunc("GET /api/sites", s.authed(s.listSites))
	m.HandleFunc("POST /api/sites", s.authed(s.saveSite))
	m.HandleFunc("GET /api/sites/{name}", s.authed(s.getSite))
	m.HandleFunc("PUT /api/sites/{name}", s.authed(s.saveSite))
	m.HandleFunc("DELETE /api/sites/{name}", s.authed(s.deleteSite))

	m.HandleFunc("GET /api/certificates", s.authed(s.listCerts))
	m.HandleFunc("GET /api/certificates/{name}", s.authed(s.getCert))

	m.HandleFunc("GET /api/dns", s.authed(s.dns))
	m.HandleFunc("GET /api/dns/lookup", s.authed(s.lookup))
	m.HandleFunc("PUT /api/dns/settings", s.authed(s.putDNSSettings))
	m.HandleFunc("POST /api/dns/servers", s.authed(s.saveServer))
	m.HandleFunc("PUT /api/dns/servers/{id}", s.authed(s.saveServer))
	m.HandleFunc("DELETE /api/dns/servers/{id}", s.authed(s.deleteServer))
	m.HandleFunc("POST /api/dns/zones", s.authed(s.saveZone))
	m.HandleFunc("PUT /api/dns/zones/{suffix}", s.authed(s.saveZone))
	m.HandleFunc("DELETE /api/dns/zones/{suffix}", s.authed(s.deleteZone))
	m.HandleFunc("POST /api/dns/groups", s.authed(s.saveGroup))
	m.HandleFunc("PUT /api/dns/groups/{id}", s.authed(s.saveGroup))
	m.HandleFunc("DELETE /api/dns/groups/{id}", s.authed(s.deleteGroup))
	m.HandleFunc("POST /api/dns/records", s.authed(s.saveRecord))
	m.HandleFunc("PUT /api/dns/records/{id}", s.authed(s.saveRecord))
	m.HandleFunc("DELETE /api/dns/records/{id}", s.authed(s.deleteRecord))

	m.HandleFunc("GET /api/settings", s.authed(s.getSettings))
	m.HandleFunc("PUT /api/settings", s.authed(s.putSettings))

	m.HandleFunc("GET /api/config", s.authed(s.configView))
	m.HandleFunc("GET /api/notices", s.authed(s.notices))
	m.HandleFunc("GET /api/diagnostics", s.authed(s.diagnostics))
	m.HandleFunc("POST /api/notices/read", s.authed(s.markNotices))
	m.HandleFunc("GET /api/logs", s.authed(s.logs))
	m.HandleFunc("GET /api/logs/{id}", s.authed(s.logEntry))
	m.HandleFunc("GET /api/events", s.authed(sessionOnly(s.events)))

	m.HandleFunc("GET /api/tokens", s.authed(sessionOnly(s.listTokens)))
	m.HandleFunc("POST /api/tokens", s.authed(sessionOnly(s.addToken)))
	m.HandleFunc("DELETE /api/tokens/{name}", s.authed(sessionOnly(s.removeToken)))

	// MCP's Streamable HTTP, answers only: no stream to GET, no session
	// to DELETE.
	m.HandleFunc("POST /api/mcp", s.authed(s.mcp))
	m.HandleFunc("/api/mcp", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", http.MethodPost)
		writeError(w, http.StatusMethodNotAllowed, "POST JSON-RPC requests here")
	})

	m.HandleFunc("/", s.frontend)
	s.mux = m
	return s, nil
}

// ServeHTTP sets the security headers, then routes. The script and the
// styles are files of the build: no inline code, no other origin.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; manifest-src 'self'; form-action 'none'; frame-ancestors 'none'; base-uri 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	if s.build != "" {
		h.Set("X-Ozone-UI", s.build)
	}
	s.mux.ServeHTTP(w, r)
}

// moduleScript finds the app's script in index.html.
var moduleScript = regexp.MustCompile(`<script[^>]*type="module"[^>]*src="([^"]+)"`)

// --- frontend

// frontend serves a file of the build, or index.html for any other path:
// the app routes on the client.
func (s *Server) frontend(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusNotFound, "no such API endpoint")
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, http.StatusMethodNotAllowed, "GET only")
		return
	}
	name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
	// Browsers ask for /favicon.ico whatever the page links: the same mark.
	if name == "favicon.ico" {
		name = "favicon.svg"
	}
	if name != "" && name != "index.html" {
		if b, err := fs.ReadFile(s.web, name); err == nil {
			if ct := mime.TypeByExtension(path.Ext(name)); ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			// Vite names assets by content hash: they never change. The
			// build's other files (theme.js, favicon.svg) keep their names
			// across releases: an hour, so a page load doesn't ask for
			// them again, and a new release shows within the hour.
			if strings.HasPrefix(name, "assets/") {
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				w.Header().Set("Cache-Control", "public, max-age=3600")
			}
			w.Write(b)
			return
		}
		if strings.HasPrefix(name, "assets/") {
			http.NotFound(w, r)
			return
		}
	}
	index, err := fs.ReadFile(s.web, "index.html")
	if err != nil {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, "ozone: the web UI wasn't built into this binary (make web).\n")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(index)
}

// --- JSON

type apiError struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	if cl, ok := w.(*changeLog); ok {
		cl.err = msg
	}
	writeJSON(w, status, apiError{Error: msg})
}

// writeFound answers the first of items match accepts, or 404 with
// missing.
func writeFound[T any](w http.ResponseWriter, items []T, match func(T) bool, missing string) {
	if i := slices.IndexFunc(items, match); i >= 0 {
		writeJSON(w, http.StatusOK, items[i])
		return
	}
	writeError(w, http.StatusNotFound, missing)
}

// readJSON decodes a body strictly. Requiring the JSON content type is a
// second guard against cross-site requests: a form can't send it.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct != "application/json" {
		writeError(w, http.StatusUnsupportedMediaType, "send application/json")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "bad request: "+err.Error())
		return false
	}
	return true
}

type handler func(w http.ResponseWriter, r *http.Request, se *session)

// authed requires a session, and the CSRF header on every change. A
// change the UI doesn't make is logged with who asked and why it wasn't
// made, whichever step refused it: the browser's banner is otherwise the
// only trace of it.
func (s *Server) authed(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// An API token, when the request sends one, wins over a cookie.
		var se *session
		if secret, ok := bearer(r); ok {
			if se = s.tokenSession(w, r, secret); se == nil {
				return
			}
		} else if se = s.sessions.get(r); se == nil {
			writeError(w, http.StatusUnauthorized, "not logged in")
			return
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			h(w, r, se)
			return
		}
		cl := &changeLog{ResponseWriter: w}
		// A token is a header no cross-site form can set: no CSRF token.
		if se.token != nil || validCSRF(se, r) {
			h(cl, r, se)
		} else {
			writeError(cl, http.StatusForbidden, "bad or missing CSRF token; reload the page")
		}
		if cl.status >= 400 {
			msg := "change refused"
			if cl.status >= 500 {
				msg = "change failed"
			}
			s.cfg.Logger.Warn(msg, "user", se.user, "action", action(r), "status", cl.status, "err", cl.err)
		}
	}
}

// changeLog is a change's answer as the log wants it: its status, and
// the error writeError sent.
type changeLog struct {
	http.ResponseWriter
	status int
	err    string
}

func (c *changeLog) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *changeLog) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	return c.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the connection.
func (c *changeLog) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// action is what a request asks, for the log: PUT /api/sites/app.example.org.
func action(r *http.Request) string { return r.Method + " " + r.URL.Path }

// logChange logs a change made, one line: msg, who, the request, and
// what was saved or removed (args).
func (s *Server) logChange(r *http.Request, se *session, msg string, args ...any) {
	s.cfg.Logger.Info(msg, append([]any{"user", se.user, "action", action(r)}, args...)...)
}

// --- the configuration

// stored reads config.yaml and the database: the configuration as it is
// stored, merged but not validated, so a page shows it even when it
// doesn't validate (a fresh database has no zones).
func (s *Server) stored(ctx context.Context) (*agentcfg.File, *store.Data, *agentcfg.Config, error) {
	f, err := agentcfg.LoadFile(s.cfg.ConfigPath)
	if err != nil {
		return nil, nil, nil, err
	}
	d, err := s.cfg.Store.Data(ctx)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("the database: %w", err)
	}
	return f, d, agentcfg.Merge(f, d), nil
}

// current is the configuration, validated: what the agent should run.
func (s *Server) current(ctx context.Context) (*agentcfg.Config, error) {
	f, err := agentcfg.LoadFile(s.cfg.ConfigPath)
	if err != nil {
		return nil, err
	}
	d, err := s.cfg.Store.Data(ctx)
	if err != nil {
		return nil, err
	}
	return agentcfg.Build(f, d)
}

// load is stored for a handler: it answers 500 itself when reading fails.
func (s *Server) load(w http.ResponseWriter, r *http.Request) (*agentcfg.File, *store.Data, *agentcfg.Config, bool) {
	f, d, c, err := s.stored(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "the configuration can't be read: "+err.Error())
		return nil, nil, nil, false
	}
	return f, d, c, true
}

// --- changes

// Errors of a change, and their status.
type (
	// badInput is a request that makes no sense: 400.
	badInput struct{ msg string }
	// conflict is a name taken, by the UI's own site for instance: 409.
	conflict struct{ msg string }
)

func (e *badInput) Error() string { return e.msg }
func (e *conflict) Error() string { return e.msg }

func bad(format string, args ...any) error       { return &badInput{fmt.Sprintf(format, args...)} }
func conflicts(format string, args ...any) error { return &conflict{fmt.Sprintf(format, args...)} }

// change runs edit in a database transaction, then validates the whole
// resulting configuration (and check, if given, on it), applies it to the
// agent, runs the sites' checks that passed before (see guard.go), and
// only then commits. Nothing is committed when any step fails.
// The topics (and config) are told.
//
// The change runs to its end whatever the client does: once Caddy may have
// loaded a configuration, the transaction must commit or the agent be put
// back, and a request's context, cancelled when the client goes away,
// would roll the transaction back under a loaded config (database/sql
// rolls back a transaction whose context ends) and cut the repair short.
func (s *Server) change(ctx context.Context, edit func(tx *store.Tx) error, check func(c *agentcfg.Config) error, topics ...live.Topic) (*agentcfg.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	f, err := agentcfg.LoadFile(s.cfg.ConfigPath)
	if err != nil {
		return nil, err
	}
	// What the agent runs, before the change: what its checks pass on.
	// Without it (it doesn't build), the change isn't checked.
	old, _ := s.current(ctx)
	tx, err := s.cfg.Store.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("the database: %w", err)
	}
	defer tx.Rollback()
	if err := edit(tx); err != nil {
		return nil, err
	}
	d, err := tx.Data(ctx)
	if err != nil {
		return nil, err
	}
	// The change's own check (a certificate covering its site) and the
	// whole configuration's validation, both reported.
	var errs []error
	if check != nil {
		if err := check(agentcfg.Merge(f, d)); err != nil {
			errs = append(errs, err)
		}
	}
	c, err := agentcfg.Build(f, d)
	if err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	keep := s.baseline(ctx, old, c)
	if err := s.cfg.Apply(ctx, c); err != nil {
		tx.Rollback()
		var refused *agentcmd.HTTPError
		if errors.As(err, &refused) {
			// Caddy answered: it refused the config and runs the old one.
			return nil, fmt.Errorf("the agent refused the change, nothing was changed: %w", err)
		}
		// No answer (a timeout, a connection cut): Caddy may have loaded
		// c all the same. Put back what the database holds.
		s.restore(ctx)
		return nil, fmt.Errorf("the change couldn't be applied, nothing was changed: %w", err)
	}
	if err := s.broken(ctx, c, keep); err != nil {
		tx.Rollback()
		s.restore(ctx)
		return nil, err
	}
	if err := s.ownWrite(tx.Commit); err != nil {
		// The agent runs c, which the database doesn't hold: put back
		// what it does hold.
		s.restore(ctx)
		return nil, fmt.Errorf("the database refused the change: %w", err)
	}
	s.hub.Changed(append(topics, live.Config)...)
	s.checks.invalidate()
	return c, nil
}

// changeTimeout bounds a change, the agent's apply and putting it back
// included: Caddy's admin client gives up on each request after 30 s.
const changeTimeout = 2 * time.Minute

// restore applies the configuration the database holds, after an apply
// whose outcome is unknown or a commit that failed: the agent may run a
// configuration the database doesn't hold. Apply reads the running config
// back first and loads only when it differs, so an agent that refused the
// change isn't reloaded.
func (s *Server) restore(ctx context.Context) {
	old, err := s.current(ctx)
	if err == nil {
		err = s.cfg.Apply(ctx, old)
	}
	if err != nil {
		s.cfg.Logger.Error("the agent may run a change the database doesn't hold; run ozone apply", "err", err)
		return
	}
	s.checks.invalidate()
}

// changeError answers a refused change: 400 bad input, 404 missing, 409
// duplicate, 422 invalid configuration or refused by the agent.
func changeError(w http.ResponseWriter, err error) {
	var bi *badInput
	var cf *conflict
	switch {
	case errors.As(err, &bi):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.As(err, &cf), errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, err.Error())
	default:
		writeError(w, http.StatusUnprocessableEntity, err.Error())
	}
}

// commit is change for a handler: it answers a refused change itself
// (changeError), and ok says whether the handler goes on.
func (s *Server) commit(w http.ResponseWriter, r *http.Request, edit func(tx *store.Tx) error, check func(c *agentcfg.Config) error, topics ...live.Topic) (*agentcfg.Config, bool) {
	c, err := s.change(r.Context(), edit, check, topics...)
	if err != nil {
		changeError(w, err)
		return nil, false
	}
	return c, true
}

// pathID is the id in the request's path.
func pathID(r *http.Request) (int64, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return 0, bad("%q is not an id", r.PathValue("id"))
	}
	return id, nil
}

// addOrUpdate adds an item (POST, no id in the path) or updates the one
// the path's id names (PUT), and returns its id.
func addOrUpdate(r *http.Request, add func() (int64, error), update func(id int64) error) (int64, error) {
	if r.PathValue("id") == "" {
		return add()
	}
	id, err := pathID(r)
	if err != nil {
		return 0, err
	}
	return id, update(id)
}

// deleteByID removes the item the path's id names with del (a DNS
// server, a group, a record), logs msg with what name says it was, and
// answers 204.
func (s *Server) deleteByID(w http.ResponseWriter, r *http.Request, se *session, msg string, name func(d *store.Data, id int64) string, del func(tx *store.Tx, ctx context.Context, id int64) error) {
	var was string
	if _, ok := s.commit(w, r, func(tx *store.Tx) error {
		id, err := pathID(r)
		if err != nil {
			return err
		}
		d, err := tx.Data(r.Context())
		if err != nil {
			return err
		}
		was = name(d, id)
		return del(tx, r.Context(), id)
	}, nil); !ok {
		return
	}
	s.logChange(r, se, msg, "id", r.PathValue("id"), "name", was)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) apply(w http.ResponseWriter, r *http.Request, se *session) {
	// One change at a time: an apply between a change's own apply and its
	// commit would load the configuration without it, then the commit
	// would leave the agent behind the database.
	s.mu.Lock()
	defer s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), changeTimeout)
	defer cancel()
	c, err := s.current(ctx)
	if err == nil {
		err = s.cfg.Apply(ctx, c)
	}
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, "Apply failed: "+err.Error())
		return
	}
	s.checks.invalidate()
	s.logChange(r, se, "configuration applied", "sites", len(c.Sites))
	w.WriteHeader(http.StatusNoContent)
}
