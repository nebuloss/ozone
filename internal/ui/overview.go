package ui

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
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
	out.Groups, out.Info = groupChecks(rep, c)
	writeJSON(w, http.StatusOK, out)
}

// groupChecks sorts a report's checks by subject (the agent, a site, a DNS
// server), failing subjects first; the agent's informative lines (a
// subject without a dot) are info instead.
func groupChecks(rep *agentcmd.Report, c *agentcfg.Config) ([]groupJSON, []string) {
	groups, info := []groupJSON{}, []string{}
	index := map[string]int{}
	for _, x := range rep.Checks {
		if x.State == agentcmd.Info && !strings.Contains(x.Subject, ".") {
			info = append(info, x.Subject+": "+x.Detail)
			continue
		}
		i, ok := index[x.Subject]
		if !ok {
			i = len(groups)
			index[x.Subject] = i
			kind := "agent"
			switch {
			case strings.HasPrefix(x.Subject, "server "):
				kind = "server"
			case c.Site(x.Subject) != nil:
				kind = "site"
			}
			groups = append(groups, groupJSON{Subject: x.Subject, Kind: kind, State: agentcmd.OK})
		}
		g := &groups[i]
		g.Checks = append(g.Checks, checkJSON{State: x.State, Detail: x.Detail})
		if x.State == agentcmd.Fail {
			g.State = agentcmd.Fail
		}
	}
	sort.SliceStable(groups, func(i, j int) bool {
		return groups[i].State == agentcmd.Fail && groups[j].State != agentcmd.Fail
	})
	return groups, info
}
