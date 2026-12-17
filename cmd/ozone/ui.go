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
	"strings"
	"syscall"
	"time"

	caddycmd "github.com/caddyserver/caddy/v2/cmd"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/agentcmd"
	"github.com/nebuloss/ozone/internal/store"
	"github.com/nebuloss/ozone/internal/ui"
	"github.com/nebuloss/ozone/internal/version"
)

func init() {
	caddycmd.RegisterCommand(caddycmd.Command{
		Name:  "ui",
		Usage: "[--listen <addr>] [--config <config.yaml>] [--log-level <level>]",
		Short: "Serve the agent's web UI",
		Long: "Serves the web UI: sites, zones, DNS settings, DNS servers and static records, kept in the database " +
			"(config.yaml's database, default /var/lib/ozone/ozone.db, created if missing), each change validated and applied at once. " +
			"config.yaml itself (the agent, the certificates, the ui section) is shown, never written. " +
			"Its one account is set with `ozone passwd` on the agent, never from the web. " +
			"With a ui section in config.yaml (name and certificate), the agent publishes it over HTTPS and it listens on 127.0.0.1:2080; " +
			"without one, it listens on 0.0.0.0:2080 over plain HTTP, like NPM's port 81, until a name is set. ui.listen in config.yaml sets the address explicitly. Restart it after changing the ui section.",
		CobraFunc: func(cmd *cobra.Command) {
			f := cmd.Flags()
			f.String("listen", "", "address to listen on (default: ui.listen in config.yaml, else 127.0.0.1:2080 when it publishes the UI as a site, 0.0.0.0:2080 otherwise)")
			f.StringP("config", "c", agentcfg.DefaultConfig, "the agent's config.yaml")
			f.String("log-level", "info", "the least level logged: debug, info, warn or error")
			cmd.RunE = func(cmd *cobra.Command, _ []string) error {
				listen, _ := f.GetString("listen")
				config, _ := f.GetString("config")
				var level slog.Level
				name, _ := f.GetString("log-level")
				if err := level.UnmarshalText([]byte(name)); err != nil {
					return fmt.Errorf("--log-level %q: want debug, info, warn or error", name)
				}
				return runUI(listen, config, level)
			}
		},
	})
	caddycmd.RegisterCommand(caddycmd.Command{
		Name:  "passwd",
		Usage: "[--user <name>] [--config <config.yaml>]",
		Short: "Set the web UI's account",
		Long: "Reads a password (at least 8 characters) from the terminal or from stdin, and sets the web UI's account in the database, " +
			"replacing the one there without asking for it: the way back in when the password is lost. Every open session ends.",
		CobraFunc: func(cmd *cobra.Command) {
			f := cmd.Flags()
			f.String("user", "admin", "user name")
			f.StringP("config", "c", agentcfg.DefaultConfig, "the agent's config.yaml (it names the database)")
			cmd.RunE = func(cmd *cobra.Command, _ []string) error {
				user, _ := f.GetString("user")
				config, _ := f.GetString("config")
				return runPasswd(user, config, os.Stdin, os.Stderr)
			}
		},
	})
}

func runUI(listen, config string, level slog.Level) error {
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	f, err := agentcfg.LoadFile(config)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	db, err := store.Open(ctx, f.DatabasePath())
	if err != nil {
		return err
	}
	defer db.Close()
	c := agentcfg.Merge(f, nil)
	if listen == "" {
		listen = c.UIListen()
	}
	srv, err := ui.New(ui.Config{
		ConfigPath: config,
		Store:      db,
		Apply: func(ctx context.Context, c *agentcfg.Config) error {
			return agentcmd.ApplyConfig(ctx, c, io.Discard)
		},
		Status: func(ctx context.Context, c *agentcfg.Config) (*agentcmd.Report, error) {
			return agentcmd.StatusConfig(ctx, c, time.Now())
		},
		Lookup:   agentcmd.Lookup,
		Logs:     agentcmd.Logs,
		LogEntry: agentcmd.LogEntryByID,
		Runtime:  agentcmd.AgentRuntime,
		Probe:    agentcmd.Probe,
		Version:  version.String(),
		Logger:   logger,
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
	go srv.Run(ctx)
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(shut)
	}()
	logger.Info("ui listening", "addr", listen, "open", c.UIURL(), "config", config, "database", db.Path())
	if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func runPasswd(name, config string, in *os.File, prompt io.Writer) error {
	if err := ui.CheckUser(name); err != nil {
		return err
	}
	f, err := agentcfg.LoadFile(config)
	if err != nil {
		return err
	}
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
	hash, err := ui.HashPassword(password)
	if err != nil {
		return err
	}
	ctx := context.Background()
	db, err := store.Open(ctx, f.DatabasePath())
	if err != nil {
		return err
	}
	defer db.Close()
	if err := db.SetAdmin(ctx, name, hash); err != nil {
		return err
	}
	fmt.Fprintf(prompt, "account %s set in %s; the web UI's sessions end\n", name, db.Path())
	return nil
}
