// Package ui is the agent's web UI, in the spirit of Nginx Proxy Manager:
// add a site, switch HTTPS on by picking a certificate, declare
// certificates by the paths of their files. Entries from config.yaml are
// shown locked; everything the UI adds lives in managed.yaml. Every change
// is validated with the whole configuration and applied at once; if the
// agent refuses it, the file is put back as it was. The UI never issues
// or writes certificates, it only points at them.
//
// Server-rendered HTML, no JavaScript. It listens on localhost and is
// published like any other site by the agent itself.
package ui

import (
	"bytes"
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
)

//go:embed templates/*.html static/*
var assets embed.FS

// Config is what the UI needs.
type Config struct {
	Paths agentcfg.Paths
	// PasswordFile holds "user:argon2id-hash".
	PasswordFile string
	// Apply loads a validated configuration into the running agent.
	Apply func(ctx context.Context, c *agentcfg.Config) error
	// Status writes the agent's checks and returns the problem count.
	Status func(ctx context.Context, p agentcfg.Paths, out io.Writer) (int, error)
	// SecureCookie marks the session cookie Secure (the UI is reached
	// through HTTPS). Off only for local tests.
	SecureCookie bool
	// TrustProxy takes the client address from X-Forwarded-For.
	TrustProxy bool
	Logger     *slog.Logger
	Now        func() time.Time
}

// Server is the UI.
type Server struct {
	cfg      Config
	account  *account
	sessions *sessions
	tmpl     map[string]*template.Template
	mux      *http.ServeMux
	mu       sync.Mutex // one change at a time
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
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	s := &Server{cfg: cfg, account: acct, sessions: newSessions(), tmpl: map[string]*template.Template{}}
	funcs := template.FuncMap{
		"day":   func(t time.Time) string { return t.Format(time.DateOnly) },
		"join":  strings.Join,
		"short": func(name string) string { first, _, _ := strings.Cut(name, "."); return first },
	}
	for _, page := range []string{"login", "status", "sites", "edit", "certs", "certedit"} {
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
	m.HandleFunc("POST /apply", s.authed(s.apply))
	m.HandleFunc("GET /sites", s.authed(s.sitesPage))
	m.HandleFunc("GET /sites/edit", s.authed(s.editPage))
	m.HandleFunc("POST /sites/save", s.authed(s.saveSite))
	m.HandleFunc("POST /sites/delete", s.authed(s.deleteSite))
	m.HandleFunc("GET /certificates", s.authed(s.certsPage))
	m.HandleFunc("GET /certificates/edit", s.authed(s.editCertPage))
	m.HandleFunc("POST /certificates/save", s.authed(s.saveCert))
	m.HandleFunc("POST /certificates/delete", s.authed(s.deleteCert))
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
	Title, User, CSRF, Flash, Error string
	Agent                           string
	Data                            any
}

func (s *Server) render(w http.ResponseWriter, name string, se *session, p page) {
	if se != nil {
		p.User, p.CSRF = se.user, se.csrf
		if p.Flash == "" {
			p.Flash = s.sessions.takeFlash(se)
		}
	}
	if c, err := agentcfg.Load(s.cfg.Paths); err == nil {
		p.Agent = c.Name + " · " + c.Address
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

// --- changes

// change edits managed.yaml through f, validates the result with the
// whole configuration, writes it and applies it. If the agent refuses it,
// managed.yaml is put back. It returns the applied configuration.
func (s *Server) change(ctx context.Context, f func(m *agentcfg.Managed) error) (*agentcfg.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	path := s.cfg.Paths.Managed
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	m, err := agentcfg.ReadManaged(path)
	if err != nil {
		return nil, err
	}
	if err := f(m); err != nil {
		return nil, err
	}
	data, err := agentcfg.Marshal(m)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".managed.yaml.")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	c, err := agentcfg.Load(agentcfg.Paths{Config: s.cfg.Paths.Config, Managed: tmp.Name()})
	if err != nil {
		return nil, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return nil, err
	}
	if err := s.cfg.Apply(ctx, c); err != nil {
		restore(path, old)
		return nil, fmt.Errorf("the agent refused the change, nothing was changed: %w", err)
	}
	return c, nil
}

func restore(path string, old []byte) {
	if old == nil {
		os.Remove(path)
		return
	}
	_ = os.WriteFile(path, old, 0o600)
}

// --- status

func (s *Server) statusPage(w http.ResponseWriter, r *http.Request, se *session) {
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	n, err := s.cfg.Status(ctx, s.cfg.Paths, &out)
	p := page{Title: "Status", Data: map[string]any{"Report": out.String(), "Problems": n}}
	if err != nil {
		p.Error = err.Error()
	}
	s.render(w, "status", se, p)
}

func (s *Server) apply(w http.ResponseWriter, r *http.Request, se *session) {
	c, err := agentcfg.Load(s.cfg.Paths)
	if err == nil {
		err = s.cfg.Apply(r.Context(), c)
	}
	if err != nil {
		s.back(w, r, se, "/", "Apply failed: "+err.Error())
		return
	}
	s.back(w, r, se, "/", "Configuration applied.")
}

// --- sites

type siteRow struct {
	*agentcfg.Site
	Cert    *certInfo
	Problem string
}

func (s *Server) certInfos(c *agentcfg.Config) []certInfo {
	var out []certInfo
	for _, x := range c.Certificates {
		info := inspect(x, s.cfg.Now())
		for _, site := range c.Sites {
			if site.Certificate == x.Name {
				info.UsedBy = append(info.UsedBy, site.Name)
			}
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *Server) sitesPage(w http.ResponseWriter, r *http.Request, se *session) {
	c, err := agentcfg.Load(s.cfg.Paths)
	if err != nil {
		s.render(w, "sites", se, page{Title: "Sites", Error: err.Error()})
		return
	}
	infos := map[string]*certInfo{}
	for _, ci := range s.certInfos(c) {
		infos[ci.Name] = &ci
	}
	var rows []siteRow
	for _, site := range c.Sites {
		row := siteRow{Site: site}
		if site.HTTPS() {
			row.Cert = infos[site.Certificate]
			if row.Cert != nil && !covers(*row.Cert, site.Name) {
				row.Problem = "the certificate doesn't cover this name"
			}
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Name < rows[j].Name })
	s.render(w, "sites", se, page{Title: "Sites", Data: rows})
}

type editData struct {
	Original string
	Site     agentcfg.Site
	Certs    []certInfo
	Zones    []string
}

func (s *Server) editData(c *agentcfg.Config, orig string, site agentcfg.Site) editData {
	d := editData{Original: orig, Site: site, Certs: s.certInfos(c)}
	for _, z := range c.Zones {
		d.Zones = append(d.Zones, z.Suffix)
	}
	return d
}

func (s *Server) editPage(w http.ResponseWriter, r *http.Request, se *session) {
	c, err := agentcfg.Load(s.cfg.Paths)
	if err != nil {
		s.render(w, "edit", se, page{Title: "Site", Error: err.Error()})
		return
	}
	name := r.URL.Query().Get("name")
	if name == "" {
		s.render(w, "edit", se, page{Title: "New site", Data: s.editData(c, "", agentcfg.Site{})})
		return
	}
	site := c.Site(name)
	if site == nil {
		http.NotFound(w, r)
		return
	}
	s.render(w, "edit", se, page{Title: name, Data: s.editData(c, name, *site)})
}

func siteFromForm(r *http.Request) agentcfg.Site {
	f := func(k string) string { return strings.TrimSpace(r.PostFormValue(k)) }
	return agentcfg.Site{
		Name:                agentcfg.Name(f("name")),
		Upstream:            f("upstream"),
		Certificate:         f("certificate"),
		WebsocketUpstream:   f("websocket_upstream"),
		TLSInsecureUpstream: r.PostFormValue("tls_insecure_upstream") == "on",
		ShortName:           r.PostFormValue("short_name") == "on",
	}
}

func (s *Server) saveSite(w http.ResponseWriter, r *http.Request, se *session) {
	orig := r.PostFormValue("original")
	site := siteFromForm(r)
	_, err := s.change(r.Context(), func(m *agentcfg.Managed) error {
		if err := s.checkCertCovers(site); err != nil {
			return err
		}
		if orig == "" {
			m.Sites = append(m.Sites, &site)
			return nil
		}
		for i, x := range m.Sites {
			if x.Name == orig {
				m.Sites[i] = &site
				return nil
			}
		}
		return fmt.Errorf("site %s can't be changed here (locked in config.yaml, or removed)", orig)
	})
	if err != nil {
		c, _ := agentcfg.Load(s.cfg.Paths)
		var d editData
		if c != nil {
			d = s.editData(c, orig, site)
		}
		w.WriteHeader(http.StatusUnprocessableEntity)
		s.render(w, "edit", se, page{Title: "Site", Error: err.Error(), Data: d})
		return
	}
	s.cfg.Logger.Info("site saved", "user", se.user, "site", site.Name)
	s.back(w, r, se, "/sites", "Saved and applied: "+site.Name+".")
}

// checkCertCovers refuses a certificate that isn't valid for the site's
// name, as a browser would.
func (s *Server) checkCertCovers(site agentcfg.Site) error {
	if !site.HTTPS() {
		return nil
	}
	c, err := agentcfg.Load(s.cfg.Paths)
	if err != nil {
		return err
	}
	x := c.Certificate(site.Certificate)
	if x == nil {
		return fmt.Errorf("unknown certificate %q", site.Certificate)
	}
	info := inspect(x, s.cfg.Now())
	if err := usable(info); err != nil {
		return err
	}
	if !covers(info, site.Name) {
		return fmt.Errorf("certificate %s covers %s, not %s", x.Name, strings.Join(info.Names, ", "), site.Name)
	}
	return nil
}

func (s *Server) deleteSite(w http.ResponseWriter, r *http.Request, se *session) {
	name := r.PostFormValue("name")
	_, err := s.change(r.Context(), func(m *agentcfg.Managed) error {
		for i, x := range m.Sites {
			if x.Name == name {
				m.Sites = append(m.Sites[:i], m.Sites[i+1:]...)
				return nil
			}
		}
		return fmt.Errorf("site %s can't be removed here (locked in config.yaml, or already gone)", name)
	})
	if err != nil {
		s.back(w, r, se, "/sites", err.Error())
		return
	}
	s.cfg.Logger.Info("site removed", "user", se.user, "site", name)
	s.back(w, r, se, "/sites", "Removed and applied: "+name+".")
}

// --- certificates

func (s *Server) certsPage(w http.ResponseWriter, r *http.Request, se *session) {
	c, err := agentcfg.Load(s.cfg.Paths)
	if err != nil {
		s.render(w, "certs", se, page{Title: "Certificates", Error: err.Error()})
		return
	}
	s.render(w, "certs", se, page{Title: "Certificates", Data: s.certInfos(c)})
}

type certEdit struct {
	Original string
	Cert     agentcfg.Certificate
}

func (s *Server) editCertPage(w http.ResponseWriter, r *http.Request, se *session) {
	name := r.URL.Query().Get("name")
	if name == "" {
		s.render(w, "certedit", se, page{Title: "New certificate", Data: certEdit{}})
		return
	}
	c, err := agentcfg.Load(s.cfg.Paths)
	if err != nil {
		s.render(w, "certedit", se, page{Title: "Certificate", Error: err.Error()})
		return
	}
	x := c.Certificate(name)
	if x == nil {
		http.NotFound(w, r)
		return
	}
	s.render(w, "certedit", se, page{Title: name, Data: certEdit{Original: name, Cert: *x}})
}

// saveCert adds a certificate, or changes one added here. The files must
// load as a pair and be valid for every site already using it.
func (s *Server) saveCert(w http.ResponseWriter, r *http.Request, se *session) {
	orig := r.PostFormValue("original")
	x := agentcfg.Certificate{
		Name: strings.TrimSpace(r.PostFormValue("name")),
		Cert: strings.TrimSpace(r.PostFormValue("cert")),
		Key:  strings.TrimSpace(r.PostFormValue("key")),
	}
	_, err := s.change(r.Context(), func(m *agentcfg.Managed) error {
		info := inspect(&x, s.cfg.Now())
		if err := usable(info); err != nil {
			return err
		}
		if orig == "" {
			m.Certificates = append(m.Certificates, &x)
			return nil
		}
		for i, old := range m.Certificates {
			if old.Name != orig {
				continue
			}
			for _, site := range m.Sites {
				if site.Certificate != orig {
					continue
				}
				if x.Name != orig {
					site.Certificate = x.Name // follow the rename
				}
				if !covers(info, site.Name) {
					return fmt.Errorf("%s uses this certificate, and the new files don't cover it", site.Name)
				}
			}
			m.Certificates[i] = &x
			return nil
		}
		return fmt.Errorf("certificate %s can't be changed here (locked in config.yaml, or removed)", orig)
	})
	if err != nil {
		w.WriteHeader(http.StatusUnprocessableEntity)
		s.render(w, "certedit", se, page{Title: "Certificate", Error: err.Error(), Data: certEdit{Original: orig, Cert: x}})
		return
	}
	s.cfg.Logger.Info("certificate saved", "user", se.user, "certificate", x.Name)
	s.back(w, r, se, "/certificates", "Saved and applied: certificate "+x.Name+".")
}

func (s *Server) deleteCert(w http.ResponseWriter, r *http.Request, se *session) {
	name := r.PostFormValue("name")
	_, err := s.change(r.Context(), func(m *agentcfg.Managed) error {
		for _, site := range m.Sites {
			if site.Certificate == name {
				return fmt.Errorf("certificate %s is used by %s", name, site.Name)
			}
		}
		for i, x := range m.Certificates {
			if x.Name == name {
				m.Certificates = append(m.Certificates[:i], m.Certificates[i+1:]...)
				return nil
			}
		}
		return fmt.Errorf("certificate %s can't be removed here (locked in config.yaml, or already gone)", name)
	})
	if err != nil {
		s.back(w, r, se, "/certificates", err.Error())
		return
	}
	s.cfg.Logger.Info("certificate removed", "user", se.user, "certificate", name)
	s.back(w, r, se, "/certificates", "Removed certificate "+name+" (its files are untouched).")
}
