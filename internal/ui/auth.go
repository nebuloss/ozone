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
	// loginsPerMinute caps the attempts of every client together: many
	// addresses (a botnet, or a spoofable range on the plain-HTTP port)
	// each under loginFailures would otherwise guess without end. A
	// person signs in a few times a minute at most.
	loginsPerMinute = 20
)

// failureBackoff slows every failed login down.
var failureBackoff = time.Second

// MinPasswordLen is the shortest password the account takes.
const MinPasswordLen = 8

// CheckUser explains why a user name can't be used, or returns nil.
func CheckUser(user string) error {
	if user == "" || len(user) > 64 || strings.ContainsAny(user, ": \t\n") {
		return errors.New("the user name must be 1 to 64 characters, without spaces or colons")
	}
	return nil
}

// CheckPassword explains why a password can't be used, or returns nil.
func CheckPassword(password string) error {
	if len([]rune(password)) < MinPasswordLen {
		return fmt.Errorf("the password must have at least %d characters", MinPasswordLen)
	}
	return nil
}

// kdf bounds the argon2 derivations running at once: each takes 64 MiB,
// and /api/login and /api/setup take no session.
var kdf = make(chan struct{}, 2)

func derive(password string, salt []byte, t, m uint32, p uint8, n uint32) []byte {
	kdf <- struct{}{}
	defer func() { <-kdf }()
	return argon2.IDKey([]byte(password), salt, t, m, p, n)
}

// HashPassword returns the password's argon2id hash, as the database
// keeps it: $argon2id$v=19$m=65536,t=3,p=4$salt$key.
func HashPassword(password string) (string, error) {
	if err := CheckPassword(password); err != nil {
		return "", err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := derive(password, salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	b64 := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version,
		argonMemory, argonTime, argonThreads, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// passwordMatches checks password against a hash HashPassword made.
func passwordMatches(hash, password string) bool {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var m, t uint32
	var p uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil {
		return false
	}
	b64 := base64.RawStdEncoding
	salt, err := b64.DecodeString(parts[4])
	if err != nil {
		return false
	}
	want, err := b64.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return false
	}
	return subtle.ConstantTimeCompare(derive(password, salt, t, m, p, uint32(len(want))), want) == 1
}

type session struct {
	user    string
	csrf    string
	created time.Time
	seen    time.Time
	flash   string
}

// count is how many sessions are open.
func (ss *sessions) count() int {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return len(ss.byID)
}

type sessions struct {
	mu   sync.Mutex
	byID map[string]*session
	now  func() time.Time

	failures map[string][]time.Time // client -> recent failures
	pending  map[string]int         // client -> attempts being checked
	attempts []time.Time            // every client's attempts, the last minute
}

func newSessions() *sessions {
	return &sessions{byID: map[string]*session{}, failures: map[string][]time.Time{}, pending: map[string]int{}, now: time.Now}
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

// clear ends every session: the password changed.
func (s *sessions) clear() {
	s.mu.Lock()
	s.byID = map[string]*session{}
	s.mu.Unlock()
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

// Why a login attempt isn't made.
var (
	errLockedOut    = errors.New("Too many failed attempts; wait 15 minutes.")
	errTooManyTries = errors.New("Too many login attempts on this agent; wait a minute.")
)

// begin starts a login attempt for client, or says why it can't be made:
// the client failed too often recently, or every client together tried
// too often in the last minute. An attempt still being checked counts as
// a failure until end: the check takes a while (argon2, then
// failureBackoff), and a client sending many attempts at once would
// otherwise have them all pass this test before the first failure is
// counted. Every begin that returns nil must be followed by end.
func (s *sessions) begin(client string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.recent(client))+s.pending[client] >= loginFailures {
		return errLockedOut
	}
	now := s.now()
	recent := s.attempts[:0]
	for _, t := range s.attempts {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	s.attempts = recent
	if len(s.attempts) >= loginsPerMinute {
		return errTooManyTries
	}
	s.attempts = append(s.attempts, now)
	s.pending[client]++
	return nil
}

// end finishes an attempt begin started; failed counts it as a failure.
func (s *sessions) end(client string, failed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if failed {
		s.failures[client] = append(s.recent(client), s.now())
	}
	if s.pending[client]--; s.pending[client] <= 0 {
		delete(s.pending, client)
	}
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

// validCSRF checks the token the frontend sends in a header with every
// change. A header can't be set by a cross-site form, and the session
// cookie is SameSite=Strict besides.
func validCSRF(se *session, r *http.Request) bool {
	got := r.Header.Get(csrfHeader)
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(se.csrf)) == 1
}

const csrfHeader = "X-CSRF-Token"
