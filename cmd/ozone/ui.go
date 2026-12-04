package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	caddycmd "github.com/caddyserver/caddy/v2/cmd"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/agentcmd"
	"github.com/nebuloss/ozone/internal/ui"
)

// DefaultPasswordFile holds the UI's one account.
const DefaultPasswordFile = "/etc/ozone/ui.passwd"

func init() {
	caddycmd.RegisterCommand(caddycmd.Command{
		Name:  "ui",
		Usage: "[--listen <addr>] [--config <config.yaml>] [--managed <managed.yaml>] [--password-file <file>]",
		Short: "Serve the agent's web UI",
		Long: "Serves the web UI on a local address: add sites, switch HTTPS on by picking a certificate, declare certificates. " +
			"Entries from config.yaml are shown locked; the UI writes managed.yaml and applies every change at once. " +
			"With a ui section in config.yaml (name and certificate), the agent publishes it over HTTPS and it listens on 127.0.0.1:2080; " +
			"without one, it listens on 0.0.0.0:2080 over plain HTTP, like NPM's port 81, until a name is set. Restart it after changing the ui section.",
		CobraFunc: func(cmd *cobra.Command) {
			f := cmd.Flags()
			f.String("listen", "", "address to listen on (default: 127.0.0.1:2080 when config.yaml publishes the UI as a site, 0.0.0.0:2080 otherwise)")
			f.StringP("config", "c", agentcfg.DefaultConfig, "the agent's configuration (locked entries)")
			f.StringP("managed", "m", agentcfg.DefaultManaged, "the file the UI writes")
			f.String("password-file", DefaultPasswordFile, "the account, written by `ozone passwd`")
			cmd.RunE = func(cmd *cobra.Command, _ []string) error {
				listen, _ := f.GetString("listen")
				var p agentcfg.Paths
				p.Config, _ = f.GetString("config")
				p.Managed, _ = f.GetString("managed")
				pw, _ := f.GetString("password-file")
				return runUI(listen, p, pw)
			}
		},
	})
	caddycmd.RegisterCommand(caddycmd.Command{
		Name:  "passwd",
		Usage: "[--user <name>] [--password-file <file>]",
		Short: "Set the web UI's account",
		Long:  "Reads a password (at least 12 characters) from the terminal or from stdin, and writes the user and its argon2id hash to the password file. The UI reads it at start: restart it afterwards.",
		CobraFunc: func(cmd *cobra.Command) {
			f := cmd.Flags()
			f.String("user", "admin", "user name")
			f.String("password-file", DefaultPasswordFile, "file to write")
			cmd.RunE = func(cmd *cobra.Command, _ []string) error {
				user, _ := f.GetString("user")
				path, _ := f.GetString("password-file")
				return runPasswd(user, path, os.Stdin, os.Stderr)
			}
		},
	})
}

func runUI(listen string, p agentcfg.Paths, passwordFile string) error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	url := ""
	if c, err := agentcfg.Load(p); err == nil {
		if listen == "" {
			listen = c.UIListen()
		}
		url = c.UIURL()
	} else {
		logger.Warn("configuration doesn't load; the UI shows why", "err", err)
	}
	if listen == "" {
		listen = agentcfg.UIOpenListen
	}
	srv, err := ui.New(ui.Config{
		Paths:        p,
		PasswordFile: passwordFile,
		Apply: func(ctx context.Context, c *agentcfg.Config) error {
			return agentcmd.ApplyConfig(ctx, c, io.Discard)
		},
		Status: func(ctx context.Context, p agentcfg.Paths, out io.Writer) (int, error) {
			return agentcmd.Status(ctx, p, out, time.Now())
		},
		Logger: logger,
	})
	if err != nil {
		return err
	}
	hs := &http.Server{
		Addr:              listen,
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(shut)
	}()
	logger.Info("ui listening", "addr", listen, "open", url, "config", p.Config, "managed", p.Managed)
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func runPasswd(name, path string, in *os.File, prompt io.Writer) error {
	var password string
	if term.IsTerminal(int(in.Fd())) {
		fmt.Fprint(prompt, "Password: ")
		b, err := term.ReadPassword(int(in.Fd()))
		fmt.Fprintln(prompt)
		if err != nil {
			return err
		}
		fmt.Fprint(prompt, "Again: ")
		again, err := term.ReadPassword(int(in.Fd()))
		fmt.Fprintln(prompt)
		if err != nil {
			return err
		}
		if string(b) != string(again) {
			return errors.New("the passwords differ")
		}
		password = string(b)
	} else {
		line, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		password = strings.TrimRight(line, "\r\n")
	}
	entry, err := ui.HashPassword(name, password)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(entry+"\n"), 0o640); err != nil {
		return err
	}
	if err := os.Chmod(path, 0o640); err != nil { // whatever the umask
		return err
	}
	// The UI runs as the ozone user: let its group read the file.
	if g, err := user.LookupGroup("ozone"); err == nil {
		if gid, err := strconv.Atoi(g.Gid); err == nil {
			_ = os.Chown(path, -1, gid)
		}
	}
	fmt.Fprintf(prompt, "wrote %s for user %s; restart the UI to use it\n", path, name)
	return nil
}
