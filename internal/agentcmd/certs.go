package agentcmd

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/render"
)

// Unloadable returns the certificates of c whose files don't load as a
// pair, by name, with why: missing, unreadable by this process, or not
// a matching certificate and key. It reads them as Caddy's load_files
// does (both files, then the pair).
//
// The answer is this process's: ozone-ui and the services run as the
// agent's user, with its groups, and see what Caddy sees; root, running
// `ozone apply` from a shell, can read a key the agent can't, and Caddy
// then refuses the config whole (the running one stays).
func Unloadable(c *agentcfg.Config) map[string]error {
	var out map[string]error
	for _, x := range c.Certificates {
		if _, err := tls.LoadX509KeyPair(x.Cert, x.Key); err != nil {
			if out == nil {
				out = map[string]error{}
			}
			out[x.Name] = err
		}
	}
	return out
}

// Render renders c for the running agent: without the certificates that
// don't load (skipped, with why), since Caddy refuses a whole config for
// one of them, DNS and every other site with it. Their sites are left out
// of HTTPS (render.AgentWithout).
func Render(c *agentcfg.Config) (cfg []byte, skipped map[string]error, err error) {
	skipped = Unloadable(c)
	skip := map[string]bool{}
	for name := range skipped {
		skip[name] = true
	}
	cfg, err = render.AgentWithout(c, skip)
	return cfg, skipped, err
}

// warnSkipped says which certificates Render left out.
func warnSkipped(out io.Writer, c *agentcfg.Config, skipped map[string]error) {
	for _, x := range c.Certificates {
		if err, ok := skipped[x.Name]; ok {
			fmt.Fprintf(out, "warning: certificate %s: %v; left out, so HTTPS is off for %s\n", x.Name, err, sitesOf(c, x.Name))
		}
	}
}

// sitesOf names the sites served with certificate name.
func sitesOf(c *agentcfg.Config, name string) string {
	var out []string
	for _, s := range c.Sites {
		if s.Certificate == name {
			out = append(out, s.Name)
		}
	}
	if len(out) == 0 {
		return "no site"
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// Prestart makes Caddy's autosaved config (autosave, the file `ozone run
// --resume` starts from) safe to start: it removes the certificates whose
// files don't load. Caddy refuses a config whose certificate can't be
// read, and at start that is no reload kept at bay but an agent that
// exits, restarted every 2 s, with no DNS for the zone: a renewal caught
// half-written, a key deleted, a bind mount gone.
//
// Only that is changed: the rest is the last config the agent ran, which
// it accepted. The sites of a removed certificate keep their routes and
// TLS policies, so their handshake fails rather than their pages going out
// in clear; the `ozone apply` that follows the start renders the
// configuration afresh (render.AgentWithout). A missing autosave (a fresh
// agent) is left missing.
func Prestart(autosave string, out io.Writer) error {
	raw, err := os.ReadFile(autosave)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("%s: %w", autosave, err)
	}
	apps, _ := cfg["apps"].(map[string]any)
	tlsApp, _ := apps["tls"].(map[string]any)
	certs, _ := tlsApp["certificates"].(map[string]any)
	files, _ := certs["load_files"].([]any)
	keep := []any{}
	dropped := map[string]bool{}
	for _, f := range files {
		pair, _ := f.(map[string]any)
		cert, _ := pair["certificate"].(string)
		key, _ := pair["key"].(string)
		if _, err := tls.LoadX509KeyPair(cert, key); err != nil {
			fmt.Fprintf(out, "certificate %s: %v; left out of the resumed config\n", cert, err)
			dropped[cert], dropped[key] = true, true
			continue
		}
		keep = append(keep, f)
	}
	if len(dropped) == 0 {
		return nil
	}
	certs["load_files"] = keep
	// certwatch fails to start on a file it can't read: it watches only
	// the files kept, or nothing (with no paths it would watch /certs).
	if cw, ok := apps["certwatch"].(map[string]any); ok {
		paths, _ := cw["paths"].([]any)
		var left []any
		for _, p := range paths {
			if s, _ := p.(string); !dropped[s] {
				left = append(left, p)
			}
		}
		if len(left) == 0 {
			delete(apps, "certwatch")
		} else {
			cw["paths"] = left
		}
	}
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return writeAtomic(autosave, b, 0o600)
}

// writeAtomic replaces path with data: a crash leaves the old file or the
// new one, never half of it.
func writeAtomic(path string, data []byte, mode fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
