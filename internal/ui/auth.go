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

	"github.com/nebuloss/ozone/internal/store"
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
	// token is the API token a request came with: its session is made
	// for that request alone (tokenSession). Nil for a person signed in.
	token *store.Token
	// ended is closed when the session ends (logout, expiry, a new
	// password): its live streams stop then, rather than at the end of
	// their life, carrying notices to a browser no longer signed in.
	ended chan struct{}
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
			s.drop(id)
		}
	}
	id := token()
	se := &session{user: user, csrf: token(), created: now, seen: now, ended: make(chan struct{})}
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
		s.drop(c.Value)
		return nil
	}
	se.seen = now
	return se
}

// drop ends the session id, its streams with it; s.mu is held.
func (s *sessions) drop(id string) {
	if se, ok := s.byID[id]; ok {
		close(se.ended)
		delete(s.byID, id)
	}
}

// clear ends every session: the password changed.
func (s *sessions) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.byID {
		s.drop(id)
	}
}

func (s *sessions) delete(r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		s.mu.Lock()
		s.drop(c.Value)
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
		s.prune()
		s.failures[client] = append(s.recent(client), s.now())
	}
	if s.pending[client]--; s.pending[client] <= 0 {
		delete(s.pending, client)
	}
}

// prune forgets the clients whose failures are all older than the
// lockout: one that failed once and never came back would otherwise stay
// in the map for the life of the process. Run on each new failure, so the
// map is never larger than the clients that failed in the last 15 minutes,
// which loginsPerMinute bounds. s.mu is held.
func (s *sessions) prune() {
	now := s.now()
	for client, times := range s.failures {
		// Failures are appended in order: the last is the newest.
		if len(times) == 0 || now.Sub(times[len(times)-1]) >= loginLockout {
			delete(s.failures, client)
		}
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

// proxies are the peers whose X-Forwarded-For and X-Forwarded-Proto the
// UI believes: loopback, where the agent publishing its own UI connects
// from, and config.yaml's ui.trusted_proxies, another agent publishing
// this one's UI. Headers from anyone else are never trusted: a client
// could name any address, and dodge its login lockout with each attempt.
type proxies []netip.Prefix

// parseProxies reads ui.trusted_proxies, addresses or CIDRs, and says
// which entries it skipped (config validation refuses them first).
func parseProxies(list []string) (proxies, []string) {
	var out proxies
	var skipped []string
	for _, s := range list {
		s = strings.TrimSpace(s)
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p.Masked())
		} else if ip, err := netip.ParseAddr(s); err == nil {
			ip = ip.Unmap()
			out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
		} else {
			skipped = append(skipped, s)
		}
	}
	return out, skipped
}

// trusts reports whether ip is a proxy the UI believes.
func (p proxies) trusts(ip netip.Addr) bool {
	ip = ip.Unmap()
	if ip.IsLoopback() {
		return true
	}
	for _, x := range p {
		if x.Contains(ip) {
			return true
		}
	}
	return false
}

// peer is the connection's address, without its port.
func peer(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// viaProxy reports whether the connection comes from a trusted proxy.
func (p proxies) viaProxy(r *http.Request) bool {
	ip, err := netip.ParseAddr(peer(r))
	return err == nil && p.trusts(ip)
}

// headerList is a header's comma-separated values, every line of it
// together, in order.
func headerList(r *http.Request, name string) []string {
	var out []string
	for _, v := range r.Header.Values(name) {
		for _, x := range strings.Split(v, ",") {
			out = append(out, strings.TrimSpace(x))
		}
	}
	return out
}

// clientOf is the client address used for login throttling and the log.
// Through trusted proxies, it is the rightmost address of X-Forwarded-For
// that isn't one of them: each proxy appends the address it was reached
// from, so the entries left of the first untrusted one are whatever the
// client chose to send. Otherwise it is the connection's address.
func (p proxies) clientOf(r *http.Request) string {
	client := peer(r)
	if !p.viaProxy(r) {
		return client
	}
	hops := headerList(r, "X-Forwarded-For")
	for i := len(hops) - 1; i >= 0; i-- {
		ip, err := netip.ParseAddr(hops[i])
		if err != nil {
			// Not an address: a trusted proxy wrote nonsense. The last
			// hop known is the best the UI can do.
			break
		}
		client = ip.Unmap().String()
		if !p.trusts(ip) {
			break
		}
	}
	return client
}

// overHTTPS reports whether the browser reached the UI over HTTPS, so the
// session cookie is marked Secure: a TLS connection, or a trusted proxy
// saying so. Of a list, the last value counts, the one the nearest proxy
// set. On the plain-HTTP fallback (no ui site yet) it can't be.
func (p proxies) overHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if !p.viaProxy(r) {
		return false
	}
	protos := headerList(r, "X-Forwarded-Proto")
	return len(protos) > 0 && strings.EqualFold(protos[len(protos)-1], "https")
}

// validCSRF checks the token the frontend sends in a header with every
// change. A header can't be set by a cross-site form, and the session
// cookie is SameSite=Strict besides.
func validCSRF(se *session, r *http.Request) bool {
	got := r.Header.Get(csrfHeader)
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(se.csrf)) == 1
}

const csrfHeader = "X-CSRF-Token"
