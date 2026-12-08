package certwatch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
)

// newTestApp provisions an App on paths whose reloads are counted.
func newTestApp(t *testing.T, poll time.Duration, paths ...string) (*App, *atomic.Int32) {
	t.Helper()
	var reloads atomic.Int32
	a := &App{
		Paths:        paths,
		Debounce:     caddy.Duration(20 * time.Millisecond),
		PollInterval: caddy.Duration(poll),
		reload:       func() error { reloads.Add(1); return nil },
	}
	ctx, cancel := caddy.NewContext(caddy.Context{Context: context.Background()})
	t.Cleanup(cancel)
	if err := a.Provision(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Stop() })
	return a, &reloads
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// eventually waits for cond, failing after a while.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// stays checks that cond holds for a little while.
func stays(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for range 20 {
		if !cond() {
			t.Fatalf("%s did not hold", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestReloadOnChange(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "fullchain.pem"), "cert v1")
	write(t, filepath.Join(dir, "privkey.pem"), "key v1")
	_, reloads := newTestApp(t, -1, dir)

	// Same content: no reload.
	write(t, filepath.Join(dir, "fullchain.pem"), "cert v1")
	stays(t, "no reload on unchanged content", func() bool { return reloads.Load() == 0 })

	// A renewal writes both files; the debounce makes it one reload.
	write(t, filepath.Join(dir, "fullchain.pem"), "cert v2")
	write(t, filepath.Join(dir, "privkey.pem"), "key v2")
	eventually(t, "a reload", func() bool { return reloads.Load() == 1 })

	// Until the reload replaces this app, it doesn't reload again.
	write(t, filepath.Join(dir, "privkey.pem"), "key v3")
	stays(t, "a single reload", func() bool { return reloads.Load() == 1 })
}

func TestReloadOnRenameOver(t *testing.T) {
	dir := t.TempDir()
	cert := filepath.Join(dir, "fullchain.pem")
	write(t, cert, "cert v1")
	_, reloads := newTestApp(t, -1, cert)

	tmp := filepath.Join(dir, ".fullchain.pem.tmp")
	write(t, tmp, "cert v2")
	stays(t, "no reload for an unwatched file", func() bool { return reloads.Load() == 0 })
	if err := os.Rename(tmp, cert); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a reload", func() bool { return reloads.Load() == 1 })
}

func TestPollingCatchesMissedEvents(t *testing.T) {
	dir := t.TempDir()
	cert := filepath.Join(dir, "fullchain.pem")
	write(t, cert, "cert v1")
	a, reloads := newTestApp(t, 30*time.Millisecond, cert)

	// Pretend fsnotify missed the change: stop watching, then change it.
	if err := a.watcher.Remove(dir); err != nil {
		t.Fatal(err)
	}
	write(t, cert, "cert v2")
	eventually(t, "a reload from polling", func() bool { return reloads.Load() == 1 })
}

func TestFailedReloadIsRetried(t *testing.T) {
	dir := t.TempDir()
	cert := filepath.Join(dir, "fullchain.pem")
	write(t, cert, "cert v1")
	var calls atomic.Int32
	a := &App{
		Paths:        []string{cert},
		Debounce:     caddy.Duration(10 * time.Millisecond),
		PollInterval: caddy.Duration(20 * time.Millisecond),
		reload:       func() error { calls.Add(1); return errors.New("rejected") },
	}
	ctx, cancel := caddy.NewContext(caddy.Context{Context: context.Background()})
	defer cancel()
	if err := a.Provision(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(); err != nil {
		t.Fatal(err)
	}
	defer a.Stop()
	write(t, cert, "cert v2")
	eventually(t, "retries", func() bool { return calls.Load() >= 3 })
}

// A refused reload is kept as the status's error until a reload works;
// files back to what the running config loaded clear it too.
func TestStatusKeepsTheReloadError(t *testing.T) {
	// Under the lock: a reload started by an earlier test may still be
	// reporting.
	status.mu.Lock()
	status.s = Status{}
	status.mu.Unlock()
	dir := t.TempDir()
	cert := filepath.Join(dir, "fullchain.pem")
	write(t, cert, "cert v1")
	var refuse atomic.Bool
	refuse.Store(true)
	a := &App{
		Paths:        []string{cert},
		Debounce:     caddy.Duration(10 * time.Millisecond),
		PollInterval: caddy.Duration(20 * time.Millisecond),
		reload: func() error {
			if refuse.Load() {
				return errors.New("loading new config: bad key")
			}
			return nil
		},
	}
	ctx, cancel := caddy.NewContext(caddy.Context{Context: context.Background()})
	defer cancel()
	if err := a.Provision(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Start(); err != nil {
		t.Fatal(err)
	}
	defer a.Stop()
	write(t, cert, "cert v2")
	eventually(t, "the error", func() bool { return CurrentStatus().Error == "loading new config: bad key" })
	if CurrentStatus().ErrorAt.IsZero() {
		t.Error("no time for the error")
	}
	refuse.Store(false)
	eventually(t, "a reload", func() bool { s := CurrentStatus(); return s.Reloads >= 1 && s.Error == "" && !s.LastReload.IsZero() })

	// Put back as they were (this app's baseline): nothing is pending.
	status.failed("loading new config: bad key", time.Now())
	a.check()
	if s := CurrentStatus(); s.Error == "" {
		t.Errorf("error cleared while v2 is still pending: %+v", s)
	}
	write(t, cert, "cert v1")
	a.check()
	if s := CurrentStatus(); s.Error != "" {
		t.Errorf("error kept with the files as loaded: %+v", s)
	}
}

func TestMissingPathAppearing(t *testing.T) {
	dir := t.TempDir()
	cert := filepath.Join(dir, "fullchain.pem")
	_, reloads := newTestApp(t, -1, cert)
	write(t, cert, "cert v1")
	eventually(t, "a reload when the file appears", func() bool { return reloads.Load() == 1 })
}

func TestProvisionDefaultsAndErrors(t *testing.T) {
	ctx, cancel := caddy.NewContext(caddy.Context{Context: context.Background()})
	defer cancel()

	a := &App{}
	if err := a.Provision(ctx); err != nil {
		t.Fatal(err)
	}
	if len(a.Paths) != 1 || a.Paths[0] != defaultPath || a.debounce != defaultDebounce || a.poll != defaultPoll {
		t.Errorf("defaults: %+v %v %v", a.Paths, a.debounce, a.poll)
	}

	if err := (&App{Paths: []string{"certs"}}).Provision(ctx); err == nil {
		t.Error("relative path accepted")
	}
}

func TestFingerprint(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.pem"), "a")
	write(t, filepath.Join(dir, "b.pem"), "b")
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "sub", "c.pem"), "c")
	if err := os.Symlink(filepath.Join(dir, "a.pem"), filepath.Join(dir, "link.pem")); err != nil {
		t.Fatal(err)
	}

	files, err := expand([]string{dir, filepath.Join(dir, "a.pem"), filepath.Join(dir, "nope")})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{filepath.Join(dir, "a.pem"), filepath.Join(dir, "b.pem"), filepath.Join(dir, "link.pem")}
	if len(files) != len(want) {
		t.Fatalf("expand = %v, want %v", files, want)
	}
	for i := range want {
		if files[i] != want[i] {
			t.Fatalf("expand = %v, want %v", files, want)
		}
	}

	before, _ := fingerprint([]string{dir})
	// Moving content between files is a change.
	write(t, filepath.Join(dir, "a.pem"), "ab")
	write(t, filepath.Join(dir, "b.pem"), "")
	after, _ := fingerprint([]string{dir})
	if string(before) == string(after) {
		t.Error("fingerprint blind to content moving between files")
	}
	// Subdirectories are not watched.
	write(t, filepath.Join(dir, "sub", "c.pem"), "c2")
	again, _ := fingerprint([]string{dir})
	if string(after) != string(again) {
		t.Error("fingerprint includes a subdirectory")
	}
}

// TestReloadsRunningCaddy runs Caddy with certwatch, changes a watched file,
// and checks that Caddy provisioned a new config from its autosave.
func TestReloadsRunningCaddy(t *testing.T) {
	dir := t.TempDir()
	cert := filepath.Join(dir, "fullchain.pem")
	write(t, cert, "cert v1")

	old := caddy.ConfigAutosavePath
	caddy.ConfigAutosavePath = filepath.Join(t.TempDir(), "autosave.json")
	t.Cleanup(func() { caddy.ConfigAutosavePath = old })

	cfg, err := json.Marshal(map[string]any{
		"admin":   map[string]any{"disabled": true},
		"logging": map[string]any{"logs": map[string]any{"default": map[string]any{"level": "ERROR"}}},
		"apps": map[string]any{
			"certwatch": map[string]any{"paths": []string{cert}, "debounce": "20ms", "poll_interval": -1},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := caddy.Load(cfg, true); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = caddy.Stop() })

	running := func() *App {
		app, err := caddy.ActiveContext().App("certwatch")
		if err != nil {
			return nil
		}
		return app.(*App)
	}
	first := running()
	if first == nil {
		t.Fatal("certwatch not running")
	}
	eventually(t, "the autosave", func() bool { _, err := os.Stat(caddy.ConfigAutosavePath); return err == nil })

	write(t, cert, "cert v2")
	eventually(t, "a new config", func() bool { a := running(); return a != nil && a != first })
	if got := running().baseline; string(got) == string(first.baseline) {
		t.Error("new app kept the old baseline")
	}
}
