package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/agentcmd"
	"github.com/nebuloss/ozone/internal/render"
)

// fakeCaddy stands for the agent behind Apply: it runs a config, compares
// it with the one applied (as agentcmd.ApplyConfig reads the running
// config back first) and loads only a different one.
type fakeCaddy struct {
	mu      sync.Mutex
	running []byte
	loads   int
	calls   int
	// fail, when set, is what the next apply returns, after loading
	// (lost) or not (refused).
	fail   error
	loaded bool // fail comes after the config was loaded
	// hold, when set, blocks each apply until it is closed.
	hold chan struct{}
}

func (k *fakeCaddy) apply(ctx context.Context, c *agentcfg.Config) error {
	if k.hold != nil {
		select {
		case <-k.hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.calls++
	cfg, err := render.Agent(c)
	if err != nil {
		return err
	}
	if fail := k.fail; fail != nil {
		k.fail = nil
		if k.loaded {
			k.running, k.loads = cfg, k.loads+1
		}
		return fail
	}
	if !bytes.Equal(cfg, k.running) {
		k.running, k.loads = cfg, k.loads+1
	}
	return nil
}

// runs reports whether the agent runs the configuration the database
// holds.
func (k *fakeCaddy) runs(t *testing.T, f *fixture) bool {
	t.Helper()
	c, err := f.srv.current(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want, _ := render.Agent(c)
	k.mu.Lock()
	defer k.mu.Unlock()
	return bytes.Equal(want, k.running)
}

// hasSite reports whether the database holds site name.
func hasSite(f *fixture, name string) bool {
	for _, s := range f.data().Sites {
		if s.Name == name {
			return true
		}
	}
	return false
}

func withFakeCaddy(t *testing.T) (*fixture, *fakeCaddy) {
	f := newFixture(t)
	f.login()
	k := &fakeCaddy{}
	f.srv.cfg.Apply = k.apply
	// The agent runs the database's configuration to begin with.
	if code, body := f.do("POST", "/api/apply", nil, nil); code != http.StatusNoContent {
		t.Fatalf("apply: %d %s", code, body)
	}
	return f, k
}

// An apply without an answer from Caddy (a timeout, a cut connection) may
// have loaded the change: the transaction rolls back, and the database's
// configuration is put back on the agent.
func TestLostApplyIsPutBack(t *testing.T) {
	f, k := withFakeCaddy(t)
	before := f.data()
	k.mu.Lock()
	k.fail, k.loaded = errors.New(`Post "http://localhost:2019/load": EOF`), true
	k.mu.Unlock()
	code, body := f.do("POST", "/api/sites", newSite("b.dev.example.org", "http://10.0.50.7:2", ""), nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "couldn't be applied, nothing was changed") {
		t.Fatalf("lost apply: %d %s", code, body)
	}
	if !agentcfg.SameData(before, f.data()) {
		t.Fatal("the change was committed")
	}
	if !k.runs(t, f) {
		t.Fatal("the agent still runs the change the database doesn't hold")
	}
	if k.loads != 3 { // the first apply, the lost change, the database's again
		t.Errorf("%d loads", k.loads)
	}

	// Caddy answered with an error: it runs the old config, which isn't
	// loaded again.
	k.mu.Lock()
	k.fail, k.loaded = &agentcmd.HTTPError{Status: 400, Msg: "loading new config: bad things"}, false
	calls := k.calls
	k.mu.Unlock()
	code, body = f.do("POST", "/api/sites", newSite("b.dev.example.org", "http://10.0.50.7:2", ""), nil)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "the agent refused the change") {
		t.Fatalf("refused apply: %d %s", code, body)
	}
	if k.calls != calls+1 || !k.runs(t, f) || !agentcfg.SameData(before, f.data()) {
		t.Errorf("after a refusal: %d calls (want %d), agent runs the database: %v", k.calls, calls+1, k.runs(t, f))
	}
}

// A client that goes away during the apply doesn't cut the change short:
// it commits, and the agent runs it.
func TestChangeOutlivesItsClient(t *testing.T) {
	f, k := withFakeCaddy(t)
	k.hold = make(chan struct{})
	b, _ := json.Marshal(newSite("b.dev.example.org", "http://10.0.50.7:2", ""))
	req, _ := http.NewRequest("POST", f.ts.URL+"/api/sites", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(csrfHeader, f.csrf)
	client := *f.client
	client.Timeout = 200 * time.Millisecond
	if _, err := client.Do(req); err == nil {
		t.Fatal("the request finished while the apply was held")
	}
	close(k.hold) // the agent answers after the client left
	deadline := time.Now().Add(5 * time.Second)
	for !hasSite(f, "b.dev.example.org") {
		if time.Now().After(deadline) {
			t.Fatal("the change was dropped with its client")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !k.runs(t, f) {
		t.Error("the agent doesn't run the committed change")
	}
}

// /api/apply waits for a change in progress, rather than loading the
// configuration without it between its apply and its commit.
func TestApplyWaitsForChange(t *testing.T) {
	f, k := withFakeCaddy(t)
	k.hold = make(chan struct{})
	changed := make(chan int)
	go func() {
		code, _ := f.do("POST", "/api/sites", newSite("b.dev.example.org", "http://10.0.50.7:2", ""), nil)
		changed <- code
	}()
	// The change holds the lock, blocked in its apply.
	time.Sleep(100 * time.Millisecond)
	applied := make(chan int)
	go func() {
		code, _ := f.do("POST", "/api/apply", nil, nil)
		applied <- code
	}()
	select {
	case <-applied:
		t.Fatal("/api/apply ran during a change")
	case <-time.After(200 * time.Millisecond):
	}
	close(k.hold)
	if code := <-changed; code/100 != 2 {
		t.Fatalf("change: %d", code)
	}
	if code := <-applied; code != http.StatusNoContent {
		t.Fatalf("apply: %d", code)
	}
	if !k.runs(t, f) || !hasSite(f, "b.dev.example.org") {
		t.Error("the agent and the database differ")
	}
}
