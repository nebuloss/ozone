package ui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/agentcmd"
	"github.com/nebuloss/ozone/internal/live"
)

/*
 * The live side of the UI: one event stream per tab saying what changed
 * (claudication's design), the agent's request log behind it, and a watch
 * on config.yaml and the database so a change made elsewhere shows too.
 */

const (
	streamKeepalive = 15 * time.Second
	// A stream ends after this long and the tab reconnects, so the session
	// is checked again: one whose session expired idle ends here. Logout
	// and a new password end it at once (session.ended).
	streamLife = 30 * time.Minute
	// How long one read of the agent's log waits for something new.
	logWait = 25 * time.Second
	// After the agent's log moved, how long the follower lets it run on
	// before waiting again: the hub tells the tabs at most this often
	// anyway, and a busy resolver would otherwise turn the follower into a
	// loop of one read per entry.
	logPace = 500 * time.Millisecond
	// How much of the log a tab is shown when it opens.
	logTail = 500
	// How many entries the agent keeps (caddy/accesslog's Capacity, which
	// agentcmd doesn't import), for the message saying one is gone.
	logCapacity = 5000
	// How often config.yaml and the database are looked at.
	filePoll = 2 * time.Second
)

// Run keeps the live side going until ctx ends: the hub, the log follower
// and the file watch. Closing the hub ends every stream, so a stopping UI
// doesn't wait on its open tabs, and they reconnect to the next one.
func (s *Server) Run(ctx context.Context) {
	go s.followLogs(ctx)
	go s.watchFiles(ctx)
	go s.keepChecking(ctx)
	s.hub.Run(ctx.Done())
}

// events is the stream: GET /api/events?topics=sites,checks.
func (s *Server) events(w http.ResponseWriter, r *http.Request, se *session) {
	var topics []live.Topic
	for _, t := range strings.Split(r.URL.Query().Get("topics"), ",") {
		if t != "" && s.hub.Known(live.Topic(t)) {
			topics = append(topics, live.Topic(t))
		}
	}
	sub := s.hub.Subscribe(topics)
	defer s.hub.Unsubscribe(sub)

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 1000\n\n")
	if rc.Flush() != nil {
		return
	}
	keepalive := time.NewTicker(streamKeepalive)
	defer keepalive.Stop()
	life := time.NewTimer(streamLife)
	defer life.Stop()
	for {
		var err error
		select {
		case <-r.Context().Done():
			return
		case <-life.C:
			return
		case <-se.ended:
			// Signed out, or the password changed: the tab reconnects,
			// gets 401 and shows the login page.
			return
		case <-keepalive.C:
			_, err = fmt.Fprint(w, ": keepalive\n\n")
		case n, ok := <-sub.C:
			if !ok {
				return
			}
			if n.Resync {
				_, err = fmt.Fprintf(w, "id: %d\nevent: resync\ndata: {}\n\n", n.Seq)
			} else {
				_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: {\"v\":%d}\n\n", n.Seq, n.Topic, n.Version)
			}
		}
		if err != nil || rc.Flush() != nil {
			return
		}
	}
}

// followLogs waits on the agent's log while a tab shows it, and says so
// when something arrives. One read at a time, whatever the number of tabs,
// and at most one every logPace while entries keep coming.
func (s *Server) followLogs(ctx context.Context) {
	if s.cfg.Logs == nil {
		return
	}
	var last uint64
	boot := ""
	// The agent's address, from the configuration as it was at version
	// seen: read again only when the configuration changes (watchFiles and
	// the UI's own changes say so), not on every turn.
	var c *agentcfg.Config
	var seen uint64
	for ctx.Err() == nil {
		if !s.hub.Watched(live.Logs) {
			if !sleep(ctx, time.Second) {
				return
			}
			continue
		}
		if v := s.hub.Version(live.Config); c == nil || v != seen {
			_, _, now, err := s.stored(ctx)
			if err != nil {
				sleep(ctx, 5*time.Second)
				continue
			}
			c, seen = now, v
		}
		rctx, cancel := context.WithTimeout(ctx, logWait+10*time.Second)
		p, err := s.cfg.Logs(rctx, c, agentcmd.LogQuery{After: last, Limit: 1, Wait: logWait})
		cancel()
		if err != nil {
			// The agent may have moved: read the configuration again.
			c = nil
			sleep(ctx, 2*time.Second)
			continue
		}
		moved := p.Boot != boot || p.Last != last
		boot, last = p.Boot, p.Last
		if moved {
			s.hub.Changed(live.Logs)
			sleep(ctx, logPace)
		}
	}
}

// watchFiles notices config.yaml or the database changing from anywhere
// else: an edit by hand, `ozone import`, `ozone passwd` (which ends every
// session). The UI's own writes are left out (ownWrite): a change has
// already told the tabs and run the checks, and seeing it again 2 s later
// would run them twice.
func (s *Server) watchFiles(ctx context.Context) {
	s.files.mu.Lock()
	s.files.config, s.files.data = stamp(s.cfg.ConfigPath), s.dataStamp()
	s.files.mu.Unlock()
	for sleep(ctx, s.files.poll) {
		s.files.mu.Lock()
		f, d := stamp(s.cfg.ConfigPath), s.dataStamp()
		fileMoved, dataMoved := f != s.files.config, d != s.files.data
		s.files.config, s.files.data = f, d
		s.files.mu.Unlock()
		if !fileMoved && !dataMoved {
			continue
		}
		if dataMoved {
			s.accountChanged(ctx)
		}
		s.hub.Changed(live.Config, live.Sites, live.Certificates)
		s.checks.invalidate()
	}
}

// fileStamps is what watchFiles last saw of config.yaml and the database.
type fileStamps struct {
	poll         time.Duration // filePoll, shorter in tests
	mu           sync.Mutex
	config, data string
}

// stamp is the files' modification times and sizes, in one string.
func stamp(paths ...string) string {
	var b strings.Builder
	for _, p := range paths {
		if st, err := os.Stat(p); err == nil {
			fmt.Fprintf(&b, "%d:%d;", st.ModTime().UnixNano(), st.Size())
		} else {
			b.WriteString("-;")
		}
	}
	return b.String()
}

// dataStamp is the database's stamp: the file, and its WAL, which every
// commit grows.
func (s *Server) dataStamp() string {
	db := s.cfg.Store.Path()
	return stamp(db, db+"-wal")
}

// ownWrite runs write, a write of the UI's own to the database, and takes
// the database's stamp after it, so watchFiles doesn't take it for a
// change made elsewhere. watchFiles takes the same lock, so it can't look
// between the write and the stamp. Another process writing in that window
// (a few milliseconds) is missed until the database changes again.
func (s *Server) ownWrite(write func() error) error {
	s.files.mu.Lock()
	defer s.files.mu.Unlock()
	err := write()
	s.files.data = s.dataStamp()
	return err
}

// keepChecking runs the checks again whenever the report is stale and a
// tab shows it, so an open overview follows the agent without anyone asking.
func (s *Server) keepChecking(ctx context.Context) {
	for sleep(ctx, checkMaxAge) {
		if s.hub.Watched(live.Checks) {
			_, _, _ = s.checks.get(ctx, false)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// logs is GET /api/logs: the newest entries (tail, default 500), or with
// after=N those after N, oldest first. With host, only that site's (or DNS
// name's): the agent filters before counting, so a quiet site's requests
// aren't lost among a busy agent's.
func (s *Server) logs(w http.ResponseWriter, r *http.Request, _ *session) {
	if s.cfg.Logs == nil {
		writeError(w, http.StatusNotImplemented, "this agent keeps no log")
		return
	}
	_, _, c, ok := s.load(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(q.Get("host")), "."))
	read := agentcmd.LogQuery{Limit: 1000, Host: host}
	tail := 0
	if v := q.Get("after"); v != "" {
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			writeError(w, http.StatusBadRequest, "after must be a number")
			return
		}
		read.After = n
	} else {
		tail = logTail
		if v, err := strconv.Atoi(q.Get("tail")); err == nil && v > 0 && v <= 2000 {
			tail = v
		}
		if host != "" {
			read.Limit, read.Tail = 0, tail
		} else {
			// Without a host, the tail is worked out here rather than with
			// the agent's tail, which an agent older than this UI ignores.
			head, err := s.cfg.Logs(r.Context(), c, agentcmd.LogQuery{Limit: 1})
			if err != nil {
				writeError(w, http.StatusBadGateway, "the agent's log can't be read: "+err.Error())
				return
			}
			if head.Last > uint64(tail) {
				read.After = head.Last - uint64(tail)
			}
			read.Limit = tail
		}
	}
	p, err := s.cfg.Logs(r.Context(), c, read)
	if err != nil {
		writeError(w, http.StatusBadGateway, "the agent's log can't be read: "+err.Error())
		return
	}
	if host != "" {
		// Again here, for an agent older than this UI, which ignores host.
		p.Entries = slices.DeleteFunc(p.Entries, func(e agentcmd.LogEntry) bool { return !strings.EqualFold(e.Host, host) })
		if tail > 0 && len(p.Entries) > tail {
			p.Entries = p.Entries[len(p.Entries)-tail:]
		}
	}
	if p.Entries == nil {
		p.Entries = []agentcmd.LogEntry{}
	}
	writeJSON(w, http.StatusOK, p)
}

// logEntry is GET /api/logs/{id}: one entry of the agent's log, with its
// detail (headers, upstream, DNS answer), for its own page, which a link
// opens. 404 once the agent no longer holds it.
func (s *Server) logEntry(w http.ResponseWriter, r *http.Request, _ *session) {
	if s.cfg.LogEntry == nil {
		writeError(w, http.StatusNotImplemented, "this agent keeps no log")
		return
	}
	_, _, c, ok := s.load(w, r)
	if !ok {
		return
	}
	e, err := s.cfg.LogEntry(r.Context(), c, r.PathValue("id"))
	switch {
	case errors.Is(err, agentcmd.ErrLogGone):
		writeError(w, http.StatusNotFound, fmt.Sprintf("This request is no longer in the agent's memory: it keeps the last %d, and forgets them when it restarts.", logCapacity))
	case err != nil:
		writeError(w, http.StatusBadGateway, "the agent's log can't be read: "+err.Error())
	default:
		writeJSON(w, http.StatusOK, e)
	}
}
