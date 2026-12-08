// Package certwatch is a Caddy app that reloads the running config when the
// certificate files it watches change, so certificates renewed by Certimate
// (written under /certs) are served without anyone pushing a config.
//
// Changes are noticed through fsnotify on the directories holding the
// watched files, with a periodic check as a safety net for events that
// never arrive (a bind mount whose source is replaced, for instance). Either
// way, the files are hashed, and only a change of content triggers a
// reload: touching a file does nothing.
//
// The reload loads Caddy's autosaved config (what `caddy run --resume`
// starts from) with a forced reload, so every app is provisioned again and
// the tls app reads the new files. If that config is rejected, the running
// one stays, and the change is retried at the next check.
package certwatch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/fsnotify/fsnotify"
	"go.uber.org/zap"
)

func init() {
	caddy.RegisterModule(App{})
}

// Defaults.
const (
	defaultPath     = "/certs"
	defaultDebounce = 5 * time.Second
	defaultPoll     = time.Minute
)

// App is the "certwatch" Caddy app.
type App struct {
	// Paths are the files to watch. A directory stands for the regular
	// files directly inside it, listed again at every check. Default
	// ["/certs"].
	Paths []string `json:"paths,omitempty"`

	// Debounce is how long to wait after the last file event before
	// checking, so a renewal that writes several files reloads once.
	// Default 5s.
	Debounce caddy.Duration `json:"debounce,omitempty"`

	// PollInterval is the time between checks made without any event.
	// Default 1m; a negative value disables polling.
	PollInterval caddy.Duration `json:"poll_interval,omitempty"`

	logger   *zap.Logger
	debounce time.Duration
	poll     time.Duration
	baseline []byte

	// reload is replaced by tests.
	reload func() error

	watcher   *fsnotify.Watcher
	cancel    context.CancelFunc
	done      chan struct{}
	reloading *atomic.Bool
}

// CaddyModule returns the Caddy module information.
func (App) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "certwatch",
		New: func() caddy.Module { return new(App) },
	}
}

// Provision records the files' current content as the baseline.
func (a *App) Provision(ctx caddy.Context) error {
	a.logger = ctx.Logger()
	if len(a.Paths) == 0 {
		a.Paths = []string{defaultPath}
	}
	for i, p := range a.Paths {
		if !filepath.IsAbs(p) {
			return fmt.Errorf("paths[%d]: %q is not absolute", i, p)
		}
		a.Paths[i] = filepath.Clean(p)
	}
	a.debounce = defaultDebounce
	if a.Debounce > 0 {
		a.debounce = time.Duration(a.Debounce)
	}
	a.poll = defaultPoll
	if a.PollInterval != 0 {
		a.poll = time.Duration(a.PollInterval)
	}
	if a.reload == nil {
		a.reload = reloadAutosaved
	}
	sum, err := fingerprint(a.Paths)
	if err != nil {
		return err
	}
	a.baseline = sum
	a.reloading = new(atomic.Bool)
	return nil
}

// Start watches the directories of the paths and starts checking.
func (a *App) Start() error {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("certwatch: %w", err)
	}
	for _, dir := range watchDirs(a.Paths) {
		if err := w.Add(dir); err != nil {
			// Polling still covers it; a missing directory may appear later.
			a.logger.Warn("not watching directory", zap.String("dir", dir), zap.Error(err))
		}
	}
	a.watcher = w
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.done = make(chan struct{})
	go a.loop(ctx)
	a.logger.Info("watching certificates", zap.Strings("paths", a.Paths))
	return nil
}

// Stop ends the watch. It doesn't wait for a reload in progress: that
// reload is what stops this app.
func (a *App) Stop() error {
	if a.cancel == nil {
		return nil
	}
	a.cancel()
	err := a.watcher.Close()
	<-a.done
	a.cancel = nil
	return err
}

func (a *App) loop(ctx context.Context) {
	defer close(a.done)

	var tick <-chan time.Time
	if a.poll > 0 {
		t := time.NewTicker(a.poll)
		defer t.Stop()
		tick = t.C
	}
	settle := time.NewTimer(time.Hour)
	settle.Stop()
	defer settle.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-a.watcher.Events:
			if !ok {
				return
			}
			if a.relevant(ev.Name) {
				settle.Reset(a.debounce)
			}
		case err, ok := <-a.watcher.Errors:
			if !ok {
				return
			}
			a.logger.Warn("watch error", zap.Error(err))
		case <-settle.C:
			a.check()
		case <-tick:
			a.check()
		}
	}
}

// relevant reports whether an event on name concerns a watched file.
func (a *App) relevant(name string) bool {
	name = filepath.Clean(name)
	for _, p := range a.Paths {
		if name == p || filepath.Dir(name) == p {
			return true
		}
	}
	return false
}

// check hashes the files and reloads once if they changed since Provision.
func (a *App) check() {
	sum, err := fingerprint(a.Paths)
	if err != nil {
		a.logger.Warn("reading certificates", zap.Error(err))
		status.failed("reading the certificates: "+err.Error(), time.Now())
		return
	}
	if bytes.Equal(sum, a.baseline) {
		status.settled()
		return
	}
	if !a.reloading.CompareAndSwap(false, true) {
		return
	}
	a.logger.Info("certificates changed, reloading")
	go func() {
		err := a.reload()
		if err != nil {
			a.logger.Error("reload after certificate change failed", zap.Error(err))
			status.failed(err.Error(), time.Now())
			// Let the next check try again: the running config is still
			// the old one, this app included.
			a.reloading.Store(false)
			return
		}
		status.reloaded(time.Now())
	}()
}

// Status is what certwatch has done since the agent started, for
// `ozone status` (through the admin API's /ozone/certwatch).
type Status struct {
	// Reloads counts the reloads that worked; LastReload is the last.
	Reloads    int       `json:"reloads"`
	LastReload time.Time `json:"last_reload,omitzero"`
	// Error is why the change seen last isn't served yet (the reload was
	// refused, or the files couldn't be read), and ErrorAt when that
	// happened; empty once a reload works. A refused reload is tried
	// again at every check.
	Error   string    `json:"error,omitempty"`
	ErrorAt time.Time `json:"error_at,omitzero"`
}

// status outlives the apps: a reload that works replaces the app that
// asked for it, and a failure has to be remembered past a reload of
// something else.
var status statusBox

type statusBox struct {
	mu sync.Mutex
	s  Status
}

func (b *statusBox) failed(msg string, at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.s.Error, b.s.ErrorAt = msg, at
}

func (b *statusBox) reloaded(at time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.s.Reloads++
	b.s.LastReload = at
	b.s.Error, b.s.ErrorAt = "", time.Time{}
}

// settled clears the error: the files are what the running config
// loaded (put back as they were, or loaded since by an ozone apply), so no
// change is waiting.
func (b *statusBox) settled() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.s.Error, b.s.ErrorAt = "", time.Time{}
}

// CurrentStatus returns certwatch's reloads and its last error.
func CurrentStatus() Status {
	status.mu.Lock()
	defer status.mu.Unlock()
	return status.s
}

// reloadAutosaved reloads the config Caddy saved when it last loaded one.
func reloadAutosaved() error {
	cfg, err := os.ReadFile(caddy.ConfigAutosavePath)
	if err != nil {
		return fmt.Errorf("reading the autosaved config (is admin.config.persist off?): %w", err)
	}
	return caddy.Load(cfg, true)
}

// fingerprint hashes the names and contents of the files paths stand for.
// A missing path counts as empty, so its appearance is a change too.
func fingerprint(paths []string) ([]byte, error) {
	files, err := expand(paths)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	for _, f := range files {
		data, err := os.ReadFile(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", f, len(data))
		h.Write(data)
	}
	return h.Sum(nil), nil
}

// expand lists the regular files paths stand for, sorted.
func expand(paths []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	add := func(f string) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	for _, p := range paths {
		info, err := os.Stat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue
		case err != nil:
			return nil, err
		case !info.IsDir():
			add(p)
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			f := filepath.Join(p, e.Name())
			// Stat, not e.Type: Certimate's files may be symlinks.
			if fi, err := os.Stat(f); err == nil && fi.Mode().IsRegular() {
				add(f)
			}
		}
	}
	sort.Strings(out)
	return out, nil
}

// watchDirs returns the directories to watch: each directory path itself,
// and the parent of each file path, since renewals often replace files by
// renaming over them.
func watchDirs(paths []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range paths {
		dir := p
		if info, err := os.Stat(p); err != nil || !info.IsDir() {
			dir = filepath.Dir(p)
		}
		if !seen[dir] {
			seen[dir] = true
			out = append(out, dir)
		}
	}
	return out
}

// Interface guards.
var (
	_ caddy.App         = (*App)(nil)
	_ caddy.Provisioner = (*App)(nil)
)
