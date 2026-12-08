package ui

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/nebuloss/ozone/internal/agentcmd"
)

// --- overview

type checkJSON struct {
	State  string `json:"state"`
	Detail string `json:"detail"`
}

type groupJSON struct {
	Subject string      `json:"subject"`
	Kind    string      `json:"kind"` // agent, site, server (a DNS server)
	State   string      `json:"state"`
	Checks  []checkJSON `json:"checks"`
}

// overviewDNS is what the overview says of the DNS: where it listens, and
// how many upstream servers it has.
type overviewDNS struct {
	Listen  []string `json:"listen"`
	Servers int      `json:"servers"`
}

type overviewJSON struct {
	Version      string       `json:"version"`
	Problems     int          `json:"problems"`
	Groups       []groupJSON  `json:"groups"`
	Info         []string     `json:"info"`
	Sites        int          `json:"sites"`
	HTTPS        int          `json:"https"`
	Certificates int          `json:"certificates"`
	NextExpiry   *certJSON    `json:"next_expiry"`
	DNS          *overviewDNS `json:"dns"`
	CheckedAt    time.Time    `json:"checked_at"`
	Error        string       `json:"error,omitempty"`
}

func (s *Server) overview(w http.ResponseWriter, r *http.Request, _ *session) {
	_, _, c, ok := s.load(w, r)
	if !ok {
		return
	}
	out := overviewJSON{Version: s.cfg.Version, Sites: len(c.Sites), Certificates: len(c.Certificates), Groups: []groupJSON{}, Info: []string{}}
	for _, x := range c.Sites {
		if x.HTTPS() {
			out.HTTPS++
		}
	}
	for _, ci := range s.certInfos(c) {
		if ci.Error == "" && (out.NextExpiry == nil || ci.NotAfter.Before(*out.NextExpiry.NotAfter)) {
			j := s.certJSON(ci)
			out.NextExpiry = &j
		}
	}
	if c.DNS != nil {
		out.DNS = &overviewDNS{Listen: c.DNS.Listen, Servers: len(c.DNS.Servers)}
	}
	// The last report, at once; ?fresh=1 waits for a new one.
	rep, at, err := s.checks.get(r.Context(), r.URL.Query().Get("fresh") == "1")
	out.CheckedAt = at
	if err != nil {
		out.Error = err.Error()
		writeJSON(w, http.StatusOK, out)
		return
	}
	if rep.Version != "" {
		out.Version = rep.Version
	}
	out.Problems = rep.Problems
	index := map[string]int{}
	for _, x := range rep.Checks {
		if x.State == agentcmd.Info && !strings.Contains(x.Subject, ".") {
			out.Info = append(out.Info, x.Subject+": "+x.Detail)
			continue
		}
		i, ok := index[x.Subject]
		if !ok {
			i = len(out.Groups)
			index[x.Subject] = i
			kind := "agent"
			switch {
			case strings.HasPrefix(x.Subject, "server "):
				kind = "server"
			case c.Site(x.Subject) != nil:
				kind = "site"
			}
			out.Groups = append(out.Groups, groupJSON{Subject: x.Subject, Kind: kind, State: agentcmd.OK})
		}
		g := &out.Groups[i]
		g.Checks = append(g.Checks, checkJSON{State: x.State, Detail: x.Detail})
		if x.State == agentcmd.Fail {
			g.State = agentcmd.Fail
		}
	}
	sort.SliceStable(out.Groups, func(i, j int) bool {
		return out.Groups[i].State == agentcmd.Fail && out.Groups[j].State != agentcmd.Fail
	})
	writeJSON(w, http.StatusOK, out)
}
