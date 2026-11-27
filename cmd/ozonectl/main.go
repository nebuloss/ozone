// Command ozonectl is the controller: it holds sites.yaml and the CA,
// renders each agent's Caddy config and pushes it over mTLS.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/nebuloss/ozone/internal/model"
	"github.com/nebuloss/ozone/internal/pki"
	"github.com/nebuloss/ozone/internal/push"
	"github.com/nebuloss/ozone/internal/render"
	"github.com/nebuloss/ozone/internal/version"
)

const defaultDir = "/var/lib/ozonectl"

const usage = `usage: ozonectl [-dir DIR] <command> [arguments]

The controller's state lives in DIR (default /var/lib/ozonectl, or
$OZONECTL_DIR): sites.yaml, and the CA under pki/.

commands:
  check                   validate sites.yaml
  ca init                 create the CA and the controller's client certificate
  enroll AGENT OUTDIR     issue AGENT's intermediate CA and its first config into OUTDIR
  render AGENT            print AGENT's Caddy config
  push [-n] [AGENT...]    push every changed agent (or the ones named); -n only reports
  version                 print the version
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type env struct {
	dir    string
	stdout io.Writer
	stderr io.Writer
}

func (e *env) sitesPath() string { return filepath.Join(e.dir, "sites.yaml") }
func (e *env) pkiDir() string    { return filepath.Join(e.dir, "pki") }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ozonectl", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, usage) }
	dir := os.Getenv("OZONECTL_DIR")
	if dir == "" {
		dir = defaultDir
	}
	fs.StringVar(&dir, "dir", dir, "state directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	e := &env{dir: dir, stdout: stdout, stderr: stderr}
	args = fs.Args()
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}

	var err error
	switch cmd, rest := args[0], args[1:]; {
	case cmd == "version" && len(rest) == 0:
		fmt.Fprintln(stdout, "ozonectl", version.String())
	case cmd == "check" && len(rest) == 0:
		err = e.check()
	case cmd == "ca" && len(rest) == 1 && rest[0] == "init":
		err = e.caInit()
	case cmd == "enroll" && len(rest) == 2:
		err = e.enroll(rest[0], rest[1])
	case cmd == "render" && len(rest) == 1:
		err = e.render(rest[0])
	case cmd == "push":
		return e.push(rest)
	default:
		fmt.Fprint(stderr, usage)
		return 2
	}
	if err != nil {
		fmt.Fprintln(stderr, "ozonectl:", err)
		return 1
	}
	return 0
}

func (e *env) sites() (*model.Config, error) {
	f, err := os.Open(e.sitesPath())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	c, err := model.Parse(f)
	if err != nil {
		return nil, fmt.Errorf("%s:\n%w", e.sitesPath(), err)
	}
	return c, nil
}

func (e *env) check() error {
	c, err := e.sites()
	if err != nil {
		return err
	}
	fmt.Fprintf(e.stdout, "%s: %d zones, %d agents, %d sites, valid\n", e.sitesPath(), len(c.Zones), len(c.Agents), len(c.Sites))
	return nil
}

func (e *env) caInit() error {
	ca, err := pki.Init(e.pkiDir())
	if err != nil {
		return err
	}
	fmt.Fprintf(e.stdout, "CA created in %s\nroot sha256 %s\n", e.pkiDir(), pki.Fingerprint(ca.Root))
	return nil
}

// renderAgent renders an agent with its remote admin endpoint.
func renderAgent(c *model.Config, ca *pki.CA, name string) ([]byte, error) {
	return render.Agent(c, name, render.Options{ControllerCert: ca.ClientDER()})
}

func (e *env) enroll(name, out string) error {
	c, err := e.sites()
	if err != nil {
		return err
	}
	a, ok := c.Agents[name]
	if !ok {
		return fmt.Errorf("unknown agent %q", name)
	}
	ca, err := pki.Load(e.pkiDir())
	if err != nil {
		return err
	}
	if err := ca.Enroll(name, netip.MustParseAddr(a.Address), filepath.Join(out, "pki")); err != nil {
		return err
	}
	cfg, err := renderAgent(c, ca, name)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "autosave.json"), cfg, 0o600); err != nil {
		return err
	}
	fmt.Fprintf(e.stdout, `%[1]s enrolled into %[2]s. Copy that directory to the agent, then there, as root:

  install -d -o ozone -g ozone -m 0700 %[3]s /var/lib/ozone/config/caddy
  install -o ozone -g ozone -m 0644 pki/root.crt pki/intermediate.crt %[3]s/
  install -o ozone -g ozone -m 0600 pki/intermediate.key %[3]s/
  install -o ozone -g ozone -m 0600 autosave.json /var/lib/ozone/config/caddy/autosave.json
  systemctl restart ozone

The agent then starts on that config (--resume) with its admin endpoint
open to this controller only; later changes go through "ozonectl push".
`, name, out, a.PKI)
	return nil
}

func (e *env) render(name string) error {
	c, err := e.sites()
	if err != nil {
		return err
	}
	ca, err := pki.Load(e.pkiDir())
	if err != nil {
		return err
	}
	cfg, err := renderAgent(c, ca, name)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(e.stdout, "%s\n", cfg)
	return err
}

// push brings every named agent (all by default) to its rendered config.
// It returns 0 only if every agent ends up current.
func (e *env) push(args []string) int {
	fs := flag.NewFlagSet("push", flag.ContinueOnError)
	fs.SetOutput(e.stderr)
	dry := fs.Bool("n", false, "report what would be pushed, change nothing")
	timeout := fs.Duration("timeout", 30*time.Second, "time allowed per agent")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	c, err := e.sites()
	if err != nil {
		fmt.Fprintln(e.stderr, "ozonectl:", err)
		return 1
	}
	ca, err := pki.Load(e.pkiDir())
	if err != nil {
		fmt.Fprintln(e.stderr, "ozonectl:", err)
		return 1
	}
	names := fs.Args()
	if len(names) == 0 {
		for n := range c.Agents {
			names = append(names, n)
		}
		sort.Strings(names)
	}
	client := push.New(ca)
	failed := false
	for _, name := range names {
		status, err := pushOne(client, c, ca, name, *dry, *timeout)
		if err != nil {
			failed = true
			fmt.Fprintf(e.stdout, "%-8s FAILED  %v\n", name, err)
			continue
		}
		fmt.Fprintf(e.stdout, "%-8s %s\n", name, status)
	}
	if failed {
		return 1
	}
	return 0
}

func pushOne(client *push.Client, c *model.Config, ca *pki.CA, name string, dry bool, timeout time.Duration) (string, error) {
	a, ok := c.Agents[name]
	if !ok {
		return "", errors.New("unknown agent")
	}
	want, err := renderAgent(c, ca, name)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	running, err := client.Running(ctx, a.AdminAPI)
	if err != nil {
		return "", err
	}
	if same, err := push.Same(running, want); err != nil {
		return "", err
	} else if same {
		return "up to date", nil
	}
	if dry {
		return "would push", nil
	}
	if err := client.Load(ctx, a.AdminAPI, want); err != nil {
		return "", err
	}
	return "pushed", nil
}
