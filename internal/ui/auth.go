package ui

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

// Password hashing: argon2id, RFC 9106's second recommended option.
const (
	argonTime    = 3
	argonMemory  = 64 * 1024
	argonThreads = 4
	argonKeyLen  = 32
)

// Sessions.
const (
	cookieName    = "ozone_session"
	sessionIdle   = 2 * time.Hour
	sessionMaxAge = 12 * time.Hour
	loginFailures = 5
	loginLockout  = 15 * time.Minute
)

// failureBackoff slows every failed login down.
var failureBackoff = time.Second

// HashPassword returns "user:$argon2id$..." for the password file.
func HashPassword(user, password string) (string, error) {
	if user == "" || strings.ContainsAny(user, ": \n") {
		return "", errors.New("user must be non-empty, without spaces or colons")
	}
	if len(password) < 12 {
		return "", errors.New("password must have at least 12 characters")
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("%s:$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", user, argon2.Version,
		argonMemory, argonTime, argonThreads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// account is the one account, read from the password file.
type account struct {
	user         string
	salt, key    []byte
	memory, time uint32
	threads      uint8
}

func loadAccount(path string) (*account, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w (create it with: ozone passwd)", err)
	}
	user, hash, ok := strings.Cut(strings.TrimSpace(string(data)), ":")
	if !ok {
		return nil, fmt.Errorf("%s: want user:hash", path)
	}
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return nil, fmt.Errorf("%s: not an argon2id hash", path)
	}
	a := &account{user: user}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &a.memory, &a.time, &a.threads); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	b64 := base64.RawStdEncoding
	if a.salt, err = b64.DecodeString(parts[4]); err != nil {
		return nil, fmt.Errorf("%s: salt: %w", path, err)
	}
	if a.key, err = b64.DecodeString(parts[5]); err != nil {
		return nil, fmt.Errorf("%s: key: %w", path, err)
	}
	return a, nil
}

func (a *account) check(user, password string) bool {
	key := argon2.IDKey([]byte(password), a.salt, a.time, a.memory, a.threads, uint32(len(a.key)))
	userOK := subtle.ConstantTimeCompare([]byte(user), []byte(a.user)) == 1
	return subtle.ConstantTimeCompare(key, a.key) == 1 && userOK
}

type session struct {
	user    string
	csrf    string
	created time.Time
	seen    time.Time
	flash   string
}

type sessions struct {
	mu   sync.Mutex
	byID map[string]*session
	now  func() time.Time

	failures map[string][]time.Time // client -> recent failures
}

func newSessions() *sessions {
	return &sessions{byID: map[string]*session{}, failures: map[string][]time.Time{}, now: time.Now}
}

func token() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *sessions) create(user string) (string, *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for id, se := range s.byID {
		if s.expired(se, now) {
			delete(s.byID, id)
		}
	}
	id := token()
	se := &session{user: user, csrf: token(), created: now, seen: now}
	s.byID[id] = se
	return id, se
}

func (s *sessions) expired(se *session, now time.Time) bool {
	return now.Sub(se.seen) > sessionIdle || now.Sub(se.created) > sessionMaxAge
}

func (s *sessions) get(r *http.Request) *session {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	se, ok := s.byID[c.Value]
	if !ok {
		return nil
	}
	now := s.now()
	if s.expired(se, now) {
		delete(s.byID, c.Value)
		return nil
	}
	se.seen = now
	return se
}

func (s *sessions) delete(r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		s.mu.Lock()
		delete(s.byID, c.Value)
		s.mu.Unlock()
	}
}

func (s *sessions) setFlash(se *session, msg string) {
	s.mu.Lock()
	se.flash = msg
	s.mu.Unlock()
}

func (s *sessions) takeFlash(se *session) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := se.flash
	se.flash = ""
	return f
}

// locked reports whether client has failed too often recently.
func (s *sessions) locked(client string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.recent(client)) >= loginFailures
}

func (s *sessions) failed(client string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures[client] = append(s.recent(client), s.now())
}

func (s *sessions) recent(client string) []time.Time {
	now := s.now()
	var out []time.Time
	for _, t := range s.failures[client] {
		if now.Sub(t) < loginLockout {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		delete(s.failures, client)
	}
	return out
}

// clientOf is the client address used for login throttling: the
// X-Forwarded-For set by the agent when it proxies the UI (the connection
// then comes from loopback), else the connection's address.
func clientOf(r *http.Request) string {
	if viaAgent(r) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// viaAgent reports whether the request was proxied by the agent itself.
// Headers from anyone else are never trusted.
func viaAgent(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// overHTTPS reports whether the browser reached the UI over HTTPS, so the
// session cookie is marked Secure. On the plain-HTTP fallback (no ui site
// yet) it can't be.
func overHTTPS(r *http.Request) bool {
	return r.TLS != nil || (viaAgent(r) && r.Header.Get("X-Forwarded-Proto") == "https")
}

func validCSRF(se *session, r *http.Request) bool {
	got := r.PostFormValue("csrf")
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(se.csrf)) == 1
}
