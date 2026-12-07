package ui

import (
	"context"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/nebuloss/ozone/internal/agentcmd"
	"github.com/nebuloss/ozone/internal/live"
)

// Diagnostics, after claudication's: not what the agent serves (the other
// pages say that) but how its machinery is doing: the agent process and
// its resolver, the request log, the checks, and this UI with its live
// stream. What to look at when a page is late, DNS is slow, or memory
// climbs.

// started is when the UI process started, near enough.
var started = time.Now()

type processJSON struct {
	Started    time.Time `json:"started"`
	GoVersion  string    `json:"go_version"`
	Goroutines int       `json:"goroutines"`
	HeapBytes  uint64    `json:"heap_bytes"`
	SysBytes   uint64    `json:"sys_bytes"`
	GCRuns     uint32    `json:"gc_runs"`
}

type diagnosticsJSON struct {
	// Agent is the agent process; AgentError says why it isn't there.
	Agent      *agentcmd.Runtime `json:"agent"`
	AgentError string            `json:"agent_error,omitempty"`
	// Applied: the agent runs the configuration saved here.
	Applied  *bool       `json:"applied"`
	Checks   checkStats  `json:"checks"`
	UI       processJSON `json:"ui"`
	Live     live.Stats  `json:"live"`
	Sessions int         `json:"sessions"`
}

func (s *Server) diagnostics(w http.ResponseWriter, r *http.Request, _ *session) {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	out := diagnosticsJSON{
		Checks: s.checks.stats(),
		UI: processJSON{
			Started:    started,
			GoVersion:  runtime.Version(),
			Goroutines: runtime.NumGoroutine(),
			HeapBytes:  m.HeapAlloc,
			SysBytes:   m.Sys,
			GCRuns:     m.NumGC,
		},
		Live:     s.hub.Stats(),
		Sessions: s.sessions.count(),
	}
	if s.cfg.Runtime != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if c, err := s.current(ctx); err != nil {
			out.AgentError = err.Error()
		} else if rt, err := s.cfg.Runtime(ctx, c); err != nil {
			out.AgentError = err.Error()
		} else {
			out.Agent = rt
		}
	}
	if rep, _, err := s.checks.get(r.Context(), false); err == nil && rep != nil {
		for _, x := range rep.Checks {
			if strings.HasPrefix(x.Subject, "agent ") && x.State != agentcmd.Info {
				ok := x.State == agentcmd.OK
				out.Applied = &ok
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}
