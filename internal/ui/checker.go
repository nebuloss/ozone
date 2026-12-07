package ui

import (
	"context"
	"sync"
	"time"

	"github.com/nebuloss/ozone/internal/agentcmd"
	"github.com/nebuloss/ozone/internal/live"
)

// checker keeps the last status report, so a page never waits on the
// network. A report older than checkMaxAge is refreshed in the background
// while the old one is served; a change, or "Check again", refreshes it
// at once. One run at a time: concurrent asks share it.
type checker struct {
	s       *Server
	mu      sync.Mutex
	report  *agentcmd.Report
	err     error
	at      time.Time
	took    time.Duration // how long the last run took
	runs    int           // runs since the UI started
	running chan struct{} // closed when the run in progress ends
}

const (
	checkMaxAge  = 30 * time.Second
	checkTimeout = 30 * time.Second
)

// get returns the last report, starting a refresh when it is stale. With
// fresh, or with no report yet, it waits for a run to end.
func (k *checker) get(ctx context.Context, fresh bool) (*agentcmd.Report, time.Time, error) {
	k.mu.Lock()
	have := k.report != nil || k.err != nil
	stale := time.Since(k.at) > checkMaxAge
	var wait chan struct{}
	if fresh || !have || stale {
		wait = k.start()
	}
	if have && !fresh {
		r, at, err := k.report, k.at, k.err
		k.mu.Unlock()
		return r, at, err
	}
	k.mu.Unlock()
	select {
	case <-wait:
	case <-ctx.Done():
		return nil, time.Time{}, ctx.Err()
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.report, k.at, k.err
}

// invalidate marks the report stale after a change and refreshes it.
func (k *checker) invalidate() {
	k.mu.Lock()
	k.at = time.Time{}
	k.start()
	k.mu.Unlock()
}

// start begins a run unless one is going; k.mu is held.
func (k *checker) start() chan struct{} {
	if k.running != nil {
		return k.running
	}
	done := make(chan struct{})
	k.running = done
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
		defer cancel()
		var r *agentcmd.Report
		begun := time.Now()
		c, err := k.s.current(ctx)
		if err == nil {
			r, err = k.s.cfg.Status(ctx, c)
		}
		k.mu.Lock()
		k.report, k.err, k.at = r, err, time.Now()
		k.took = time.Since(begun)
		k.runs++
		k.running = nil
		k.mu.Unlock()
		close(done)
		k.s.hub.Changed(live.Checks)
	}()
	return done
}

// checkStats is the checker's side of the diagnostics.
type checkStats struct {
	At      time.Time `json:"at,omitzero"`
	TookMs  int64     `json:"took_ms"`
	Runs    int       `json:"runs"`
	Running bool      `json:"running"`
	OK      int       `json:"ok"`
	Failing int       `json:"failing"`
	Error   string    `json:"error,omitempty"`
}

func (k *checker) stats() checkStats {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := checkStats{At: k.at, TookMs: k.took.Milliseconds(), Runs: k.runs, Running: k.running != nil}
	if k.err != nil {
		out.Error = k.err.Error()
	}
	if k.report != nil {
		for _, x := range k.report.Checks {
			switch x.State {
			case agentcmd.OK:
				out.OK++
			case agentcmd.Fail:
				out.Failing++
			}
		}
	}
	return out
}
