package ui

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/agentcmd"
	"github.com/nebuloss/ozone/internal/store"
)

// A change keeps what works: the sites' checks that pass on the running
// agent before a change is applied must still pass once it is, or the
// change is undone. A check that already failed doesn't hold a change
// back (its site is broken already: the status says so), and neither
// does a new site's or a renamed one's, which had nothing to keep.

// guarded is one check a change must keep passing, on its site as the
// change leaves it.
type guarded struct {
	site  *agentcfg.Site
	check store.HealthCheck
}

type probeResult struct {
	status int
	err    error
}

// baseline returns the checks of c (the configuration about to be
// applied) that pass now, on old (the running one). Nil when there is
// nothing to check.
func (s *Server) baseline(ctx context.Context, old, c *agentcfg.Config) []guarded {
	if s.cfg.Probe == nil || old == nil {
		return nil
	}
	var before, after []guarded
	for _, x := range c.Sites {
		prev := old.Site(x.Name)
		if prev == nil {
			continue
		}
		for _, k := range x.HealthChecks {
			before = append(before, guarded{prev, k})
			after = append(after, guarded{x, k})
		}
	}
	if len(before) == 0 {
		return nil
	}
	var keep []guarded
	for i, res := range s.probe(ctx, old, before) {
		if agentcmd.CheckPassed(before[i].check, res.status, res.err) {
			keep = append(keep, after[i])
		}
	}
	return keep
}

// broken runs the guarded checks on c, now applied, and says which fail;
// nil when none does.
func (s *Server) broken(ctx context.Context, c *agentcfg.Config, todo []guarded) error {
	if len(todo) == 0 {
		return nil
	}
	var fails []string
	for i, res := range s.probe(ctx, c, todo) {
		if k := todo[i].check; !agentcmd.CheckPassed(k, res.status, res.err) {
			fails = append(fails, fmt.Sprintf("%s: %s", todo[i].site.Name, agentcmd.CheckLine(k, res.status, res.err)))
		}
	}
	if len(fails) == 0 {
		return nil
	}
	return &checksFailed{fails}
}

// checksFailed is a change undone because it broke checks that passed.
type checksFailed struct{ fails []string }

func (e *checksFailed) Error() string {
	return "the change broke what worked, so it was undone and nothing was changed: " +
		strings.Join(e.fails, "; ") + " (it passed before the change)"
}

// probe runs the checks at once, a few at a time, results in their order.
func (s *Server) probe(ctx context.Context, c *agentcfg.Config, todo []guarded) []probeResult {
	out := make([]probeResult, len(todo))
	var wg sync.WaitGroup
	limit := make(chan struct{}, 8)
	for i, g := range todo {
		wg.Add(1)
		go func() {
			defer wg.Done()
			limit <- struct{}{}
			defer func() { <-limit }()
			status, err := s.cfg.Probe(ctx, c, g.site, g.check.Path)
			out[i] = probeResult{status, err}
		}()
	}
	wg.Wait()
	return out
}
