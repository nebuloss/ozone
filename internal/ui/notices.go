package ui

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/agentcmd"
	"github.com/nebuloss/ozone/internal/live"
)

// The notification centre, after claudication's: the agent's current
// problems, worked out from its state on every read (the last check report,
// the certificates' files, the configuration). A notice is there while its
// problem is and gone once it is not; one marked read leaves the list, and
// the mark is forgotten once the problem is gone, so the same problem
// starting again is news.

const (
	noticeError = "error"
	noticeWarn  = "warn"
	noticeInfo  = "info"
)

type noticeJSON struct {
	// ID is stable while the problem lasts.
	ID       string `json:"id"`
	Severity string `json:"severity"`
	// Kind is what it is about: agent, site, server, certificate.
	Kind   string    `json:"kind"`
	Title  string    `json:"title"`
	Detail string    `json:"detail,omitempty"`
	Link   string    `json:"link,omitempty"`
	Since  time.Time `json:"since,omitzero"`
	Read   time.Time `json:"read,omitzero"`
}

// seen is when each notice was first worked out, for "since": this process
// only knows what it has seen.
type seen struct {
	mu sync.Mutex
	at map[string]time.Time
}

func (x *seen) stamp(out []noticeJSON, now time.Time) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.at == nil {
		x.at = map[string]time.Time{}
	}
	cur := map[string]bool{}
	for i := range out {
		id := out[i].ID
		cur[id] = true
		if _, ok := x.at[id]; !ok {
			x.at[id] = now
		}
		out[i].Since = x.at[id]
	}
	for id := range x.at {
		if !cur[id] {
			delete(x.at, id)
		}
	}
}

func (s *Server) notices(w http.ResponseWriter, r *http.Request, _ *session) {
	out := s.workOutNotices(r.Context())
	s.seen.stamp(out, s.cfg.Now())
	marks, err := s.cfg.Store.NoticesRead(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	current := map[string]bool{}
	for i := range out {
		current[out[i].ID] = true
		out[i].Read = marks[out[i].ID]
	}
	// Marks are forgotten only when one's notice is gone: a read is not a
	// write, and the notice bell reads on every change.
	gone := false
	for id := range marks {
		gone = gone || !current[id]
	}
	if gone {
		if err := s.ownWrite(func() error { return s.cfg.Store.ForgetNoticesRead(r.Context(), current) }); err != nil {
			s.cfg.Logger.Warn("forget notice marks", "err", err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"notices": out})
}

func (s *Server) markNotices(w http.ResponseWriter, r *http.Request, _ *session) {
	var in struct {
		IDs []string `json:"ids"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if len(in.IDs) == 0 || len(in.IDs) > 500 {
		writeError(w, http.StatusBadRequest, "name between 1 and 500 notices")
		return
	}
	if err := s.ownWrite(func() error { return s.cfg.Store.MarkNotices(r.Context(), in.IDs) }); err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.Changed(live.Notices)
	w.WriteHeader(http.StatusNoContent)
}

// workOutNotices lists the problems, the worst first.
func (s *Server) workOutNotices(ctx context.Context) []noticeJSON {
	out := []noticeJSON{}
	add := func(n noticeJSON) { out = append(out, n) }

	f, d, c, err := s.stored(ctx)
	if err != nil {
		add(noticeJSON{ID: "config", Severity: noticeError, Kind: "agent", Title: "The configuration can't be read", Detail: err.Error(), Link: "/settings/configuration"})
		return out
	}
	if _, err := agentcfg.Build(f, d); err != nil {
		add(noticeJSON{ID: "config", Severity: noticeError, Kind: "agent", Title: "The configuration doesn't load", Detail: err.Error(), Link: "/settings/configuration"})
	}

	for _, ci := range s.certInfos(c) {
		link := "/certificates/" + ci.Name
		switch {
		case ci.Error != "":
			add(noticeJSON{ID: "cert:" + ci.Name + ":unreadable", Severity: noticeError, Kind: "certificate", Title: "Certificate " + ci.Name + " can't be read", Detail: ci.Error, Link: link})
		case ci.Expired:
			add(noticeJSON{ID: "cert:" + ci.Name + ":expired", Severity: noticeError, Kind: "certificate", Title: "Certificate " + ci.Name + " has expired", Detail: "Expired on " + ci.NotAfter.Format(time.DateOnly) + ".", Link: link})
		case ci.Soon:
			add(noticeJSON{ID: "cert:" + ci.Name + ":soon", Severity: noticeWarn, Kind: "certificate", Title: "Certificate " + ci.Name + " expires soon", Detail: "Valid until " + ci.NotAfter.Format(time.DateOnly) + "; Certimate should renew it.", Link: link})
		}
	}
	if d.DNS.Enabled && len(d.DNS.Allow) == 0 {
		add(noticeJSON{ID: "dns:allow", Severity: noticeInfo, Kind: "agent", Title: "DNS refuses every client", Detail: "DNS is on, but no client is allowed to query.", Link: "/settings/dns"})
	}

	// The last check report, without waiting for a new one.
	rep, _, err := s.checks.get(ctx, false)
	if err != nil {
		add(noticeJSON{ID: "checks", Severity: noticeError, Kind: "agent", Title: "The agent can't be checked", Detail: err.Error(), Link: "/settings/diagnostics"})
	} else if rep != nil {
		for _, x := range rep.Checks {
			if x.State != agentcmd.Fail {
				continue
			}
			// The certificates' own notices say it once, not once per site.
			if strings.HasPrefix(x.Detail, "certificate expire") {
				continue
			}
			n := noticeJSON{ID: "check:" + x.Subject + ":" + firstWord(x.Detail), Severity: noticeError, Kind: "agent", Detail: x.Detail, Link: "/settings/diagnostics"}
			switch {
			case strings.HasPrefix(x.Subject, "server "):
				name := strings.TrimPrefix(x.Subject, "server ")
				n.Kind, n.Title, n.Link = "server", "DNS server "+name+" doesn't answer", "/dns/servers/"+name
			case c.Site(x.Subject) != nil:
				n.Kind, n.Title, n.Link = "site", x.Subject+" has a problem", "/sites/"+x.Subject
			default:
				n.Title = strings.ToUpper(x.Subject[:1]) + x.Subject[1:] + " has a problem"
			}
			add(n)
		}
	}

	rank := map[string]int{noticeError: 0, noticeWarn: 1, noticeInfo: 2}
	sort.SliceStable(out, func(i, j int) bool { return rank[out[i].Severity] < rank[out[j].Severity] })
	return out
}

// firstWord keys a check's notice by what failed (DNS, certificate,
// upstream), not by the values its detail carries.
func firstWord(s string) string {
	if i := strings.IndexAny(s, " :"); i > 0 {
		return s[:i]
	}
	return s
}
