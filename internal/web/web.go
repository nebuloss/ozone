// Package web is the controller's UI: server-rendered HTML, no JavaScript.
// It edits the sites in sites.yaml, shows each agent's and site's status,
// pushes changes and lists the history with an undo per change.
package web

import (
	"context"
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nebuloss/ozone/internal/model"
	"github.com/nebuloss/ozone/internal/push"
	"github.com/nebuloss/ozone/internal/status"
	"github.com/nebuloss/ozone/internal/store"
)

//go:embed templates/*.html static/*
var assets embed.FS

// Config is what the server needs.
type Config struct {
	Store *store.Store
	// Render renders an agent's config, as pushed.
	Render func(c *model.Config, agent string) ([]byte, error)
	Client *push.Client
	// Checker runs the status checks; its Render is set by the server.
	Checker *status.Checker
	// PasswordFile holds "user:argon2id-hash".
	PasswordFile string
	// SecureCookie marks the session cookie Secure (the UI is behind
	// adm-agent's HTTPS). Off only for local tests.
	SecureCookie bool
	// TrustProxy takes the client address from X-Forwarded-For, for login
	// throttling.
	TrustProxy bool
	Logger     *slog.Logger
}

// Server is the UI.
type Server struct {
	cfg      Config
	account  *account
	sessions *sessions
	tmpl     map[string]*template.Template
	mux      *http.ServeMux

	pushMu sync.Mutex // one push at a time

	reportMu sync.Mutex
	report   *status.Report
}

// New loads the account and the templates.
func New(cfg Config) (*Server, error) {
	acct, err := loadAccount(cfg.PasswordFile)
	if err != nil {
		return nil, err
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	s := &Server{cfg: cfg, account: acct, sessions: newSessions(), tmpl: map[string]*template.Template{}}
	funcs := template.FuncMap{
		"when": func(t time.Time) string { return t.Local().Format("2006-01-02 15:04") },
		"join": strings.Join,
	}
	for _, page := range []string{"login", "status", "sites", "edit", "history"} {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(assets, "templates/layout.html", "templates/"+page+".html")
		if err != nil {
			return nil, err
		}
		s.tmpl[page] = t
	}
	static, _ := fs.Sub(assets, "static")

	m := http.NewServeMux()
	m.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	m.HandleFunc("GET /login", s.loginPage)
	m.HandleFunc("POST /login", s.login)
	m.HandleFunc("POST /logout", s.authed(s.logout))
	m.HandleFunc("GET /{$}", s.authed(s.statusPage))
	m.HandleFunc("POST /refresh", s.authed(s.refresh))
	m.HandleFunc("POST /push", s.authed(s.push))
	m.HandleFunc("GET /sites", s.authed(s.sitesPage))
	m.HandleFunc("GET /sites/edit", s.authed(s.editPage))
	m.HandleFunc("POST /sites/save", s.authed(s.saveSite))
	m.HandleFunc("POST /sites/delete", s.authed(s.deleteSite))
	m.HandleFunc("GET /history", s.authed(s.historyPage))
	m.HandleFunc("POST /history/undo", s.authed(s.undo))
	s.mux = m
	return s, nil
}

// ServeHTTP sets the security headers, then routes.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Cache-Control", "no-store")
	s.mux.ServeHTTP(w, r)
}

type handler func(w http.ResponseWriter, r *http.Request, se *session)

// authed requires a session, and a valid CSRF token on every POST.
func (s *Server) authed(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		se := s.sessions.get(r)
		if se == nil {
			if r.Method == http.MethodGet {
				http.Redirect(w, r, "/login", http.StatusSeeOther)
				return
			}
			http.Error(w, "not logged in", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
			if !validCSRF(se, r) {
				http.Error(w, "bad or missing form token; reload the page", http.StatusForbidden)
				return
			}
		}
		h(w, r, se)
	}
}

type page struct {
	Title string
	User  string
	CSRF  string
	Flash string
	Error string
	Data  any
}

func (s *Server) render(w http.ResponseWriter, name string, se *session, p page) {
	if se != nil {
		p.User, p.CSRF = se.user, se.csrf
		if p.Flash == "" {
			p.Flash = s.sessions.takeFlash(se)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := s.tmpl[name].Execute(w, p); err != nil {
		s.cfg.Logger.Error("rendering page", "page", name, "err", err)
	}
}

func (s *Server) back(w http.ResponseWriter, r *http.Request, se *session, to, flash string) {
	s.sessions.setFlash(se, flash)
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// --- login

func (s *Server) loginPage(w http.ResponseWriter, r *http.Request) {
	if s.sessions.get(r) != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.render(w, "login", nil, page{Title: "Log in"})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	client := clientOf(r, s.cfg.TrustProxy)
	if s.sessions.locked(client) {
		w.WriteHeader(http.StatusTooManyRequests)
		s.render(w, "login", nil, page{Title: "Log in", Error: "Too many failed attempts; wait 15 minutes."})
		return
	}
	if !s.account.check(r.PostFormValue("user"), r.PostFormValue("password")) {
		s.sessions.failed(client)
		s.cfg.Logger.Warn("failed login", "client", client)
		time.Sleep(failureBackoff)
		w.WriteHeader(http.StatusUnauthorized)
		s.render(w, "login", nil, page{Title: "Log in", Error: "Wrong user or password."})
		return
	}
	id, _ := s.sessions.create(s.account.user)
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: id, Path: "/", HttpOnly: true, Secure: s.cfg.SecureCookie,
		SameSite: http.SameSiteStrictMode, MaxAge: int(sessionMaxAge / time.Second),
	})
	s.cfg.Logger.Info("login", "user", s.account.user, "client", client)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, _ *session) {
	s.sessions.delete(r)
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.cfg.SecureCookie})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// --- status and push

const reportMaxAge = time.Minute

// currentReport returns the last report, running the checks when it is
// missing, older than a minute, or force is set.
func (s *Server) currentReport(c *model.Config, force bool) *status.Report {
	s.reportMu.Lock()
	defer s.reportMu.Unlock()
	if !force && s.report != nil && time.Since(s.report.At) < reportMaxAge {
		return s.report
	}
	k := *s.cfg.Checker
	k.Render = func(agent string) ([]byte, error) { return s.cfg.Render(c, agent) }
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s.report = k.Run(ctx, c)
	return s.report
}

func (s *Server) invalidateReport() {
	s.reportMu.Lock()
	s.report = nil
	s.reportMu.Unlock()
}

func (s *Server) statusPage(w http.ResponseWriter, r *http.Request, se *session) {
	c, err := s.cfg.Store.Load()
	if err != nil {
		s.render(w, "status", se, page{Title: "Status", Error: err.Error()})
		return
	}
	s.render(w, "status", se, page{Title: "Status", Data: s.currentReport(c, false)})
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request, se *session) {
	s.invalidateReport()
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) push(w http.ResponseWriter, r *http.Request, se *session) {
	s.pushMu.Lock()
	defer s.pushMu.Unlock()
	c, err := s.cfg.Store.Load()
	if err != nil {
		s.back(w, r, se, "/", err.Error())
		return
	}
	names := make([]string, 0, len(c.Agents))
	for n := range c.Agents {
		names = append(names, n)
	}
	sort.Strings(names)
	var lines []string
	for _, n := range names {
		want, err := s.cfg.Render(c, n)
		if err == nil {
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			var st string
			st, err = s.cfg.Client.Sync(ctx, c.Agents[n].AdminAPI, want, false)
			cancel()
			if err == nil {
				lines = append(lines, n+": "+st)
				continue
			}
		}
		lines = append(lines, n+": FAILED, "+err.Error())
	}
	s.cfg.Logger.Info("push", "user", se.user, "result", strings.Join(lines, "; "))
	s.invalidateReport()
	s.back(w, r, se, "/", "Push: "+strings.Join(lines, "; "))
}

// --- sites

type zoneSites struct {
	Zone   string
	Agent  string
	DNS    string
	Suffix string
	Sites  []*model.Site
}

func (s *Server) sitesPage(w http.ResponseWriter, r *http.Request, se *session) {
	c, err := s.cfg.Store.Load()
	if err != nil {
		s.render(w, "sites", se, page{Title: "Sites", Error: err.Error()})
		return
	}
	var groups []zoneSites
	for _, zn := range sortedKeys(c.Zones) {
		z := c.Zones[zn]
		g := zoneSites{Zone: zn, Agent: z.Agent, DNS: z.DNS, Suffix: strings.Join(z.Suffixes, ", ")}
		for _, st := range c.Sites {
			if st.Zone == zn {
				g.Sites = append(g.Sites, st)
			}
		}
		sort.Slice(g.Sites, func(i, j int) bool { return g.Sites[i].Name < g.Sites[j].Name })
		groups = append(groups, g)
	}
	s.render(w, "sites", se, page{Title: "Sites", Data: groups})
}

type editData struct {
	Original string
	Site     model.Site
	Zones    []string
}

func (s *Server) editPage(w http.ResponseWriter, r *http.Request, se *session) {
	c, err := s.cfg.Store.Load()
	if err != nil {
		s.render(w, "edit", se, page{Title: "Site", Error: err.Error()})
		return
	}
	d := editData{Zones: sortedKeys(c.Zones)}
	if name := r.URL.Query().Get("name"); name != "" {
		for _, st := range c.Sites {
			if st.Name == name {
				d.Original, d.Site = name, *st
			}
		}
		if d.Original == "" {
			http.NotFound(w, r)
			return
		}
	}
	title := "New site"
	if d.Original != "" {
		title = d.Original
	}
	s.render(w, "edit", se, page{Title: title, Data: d})
}

func siteFromForm(r *http.Request) model.Site {
	f := func(k string) string { return strings.TrimSpace(r.PostFormValue(k)) }
	return model.Site{
		Name:                model.Name(f("name")),
		Zone:                f("zone"),
		Upstream:            f("upstream"),
		WebsocketUpstream:   f("websocket_upstream"),
		TLSInsecureUpstream: r.PostFormValue("tls_insecure_upstream") == "on",
		ShortName:           r.PostFormValue("short_name") == "on",
	}
}

func (s *Server) saveSite(w http.ResponseWriter, r *http.Request, se *session) {
	orig := r.PostFormValue("original")
	site := siteFromForm(r)
	msg := "Add " + site.Name
	if orig != "" {
		msg = "Change " + orig
		if orig != site.Name {
			msg = "Rename " + orig + " to " + site.Name
		}
	}
	err := s.cfg.Store.Update(msg, se.user, func(c *model.Config) error {
		if orig == "" {
			c.Sites = append(c.Sites, &site)
			return nil
		}
		for i, st := range c.Sites {
			if st.Name == orig {
				c.Sites[i] = &site
				return nil
			}
		}
		return fmt.Errorf("site %s no longer exists", orig)
	})
	if err != nil {
		c, _ := s.cfg.Store.Load()
		var zones []string
		if c != nil {
			zones = sortedKeys(c.Zones)
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
		s.render(w, "edit", se, page{Title: "Site", Error: err.Error(), Data: editData{Original: orig, Site: site, Zones: zones}})
		return
	}
	s.invalidateReport()
	s.back(w, r, se, "/sites", msg+". Not pushed yet: use Push on the status page.")
}

func (s *Server) deleteSite(w http.ResponseWriter, r *http.Request, se *session) {
	name := r.PostFormValue("name")
	err := s.cfg.Store.Update("Remove "+name, se.user, func(c *model.Config) error {
		for i, st := range c.Sites {
			if st.Name == name {
				c.Sites = append(c.Sites[:i], c.Sites[i+1:]...)
				return nil
			}
		}
		return fmt.Errorf("site %s doesn't exist", name)
	})
	if err != nil {
		s.back(w, r, se, "/sites", err.Error())
		return
	}
	s.invalidateReport()
	s.back(w, r, se, "/sites", "Removed "+name+". Not pushed yet.")
}

// --- history

func (s *Server) historyPage(w http.ResponseWriter, r *http.Request, se *session) {
	h, err := s.cfg.Store.History(50)
	p := page{Title: "History", Data: h}
	if err != nil {
		p.Error = err.Error()
	}
	s.render(w, "history", se, p)
}

func (s *Server) undo(w http.ResponseWriter, r *http.Request, se *session) {
	if err := s.cfg.Store.Revert(r.PostFormValue("hash"), se.user); err != nil {
		s.back(w, r, se, "/history", err.Error())
		return
	}
	s.invalidateReport()
	s.back(w, r, se, "/history", "Undone. Not pushed yet.")
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
