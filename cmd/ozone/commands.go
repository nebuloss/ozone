package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/caddyserver/caddy/v2"
	caddycmd "github.com/caddyserver/caddy/v2/cmd"
	"github.com/spf13/cobra"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/agentcmd"
	"github.com/nebuloss/ozone/internal/store"
)

func init() {
	register("check", "Validate the configuration",
		"Validates the configuration (config.yaml and the database, read-only) and renders the Caddy config, without touching the running agent.",
		func(ctx context.Context, path string) error { return agentcmd.Check(path, os.Stdout) })
	register("apply", "Validate the configuration and load it into the running agent",
		"Validates the configuration, renders it and loads it through the local admin endpoint. Caddy applies it whole or keeps the running config.",
		func(ctx context.Context, path string) error { return agentcmd.Apply(ctx, path, os.Stdout) })
	register("status", "Check what the agent serves",
		"Checks that the database opens and passes SQLite's quick_check, that the web UI answers where it listens, and, through the local admin endpoint, that the running config is the configuration's, that each site's name resolves to the agent, the certificate it serves and its expiry, that upstreams are reachable, that each DNS server's upstreams answer a real query, and that certwatch's last reload worked. Exits 1 on any problem.",
		func(ctx context.Context, path string) error {
			n, err := agentcmd.Status(ctx, path, os.Stdout, time.Now())
			if err == nil && n > 0 {
				err = fmt.Errorf("%d problem(s)", n)
			}
			return err
		})
	register("import", "Move config.yaml's zones, DNS and sites into the database",
		"Moves the sections config.yaml held before the database (zones, dns, sites, proxy_protocol) into it, then removes them from config.yaml, keeping its comments. "+
			"DNS forwarders and upstreams become DNS servers, to rename in the web UI. The database must hold no configuration yet (or this one). "+
			"Nothing is written unless the result validates. Run `ozone apply` afterwards.",
		func(ctx context.Context, path string) error { return agentcmd.Import(ctx, path, os.Stdout) })
}

func init() {
	caddycmd.RegisterCommand(caddycmd.Command{
		Name:  "prestart",
		Usage: "[--autosave <file>]",
		Short: "Make the autosaved config safe for run --resume",
		Long: "Removes from Caddy's autosaved config (what `ozone run --resume` starts from) the certificates whose files don't load, " +
			"so a missing or unreadable key costs their sites HTTPS instead of stopping the agent, DNS and every other site with it. " +
			"The services run it before the agent starts, as the agent's user; the `ozone apply` after the start renders the configuration afresh.",
		CobraFunc: func(cmd *cobra.Command) {
			cmd.Flags().String("autosave", caddy.ConfigAutosavePath, "Caddy's autosaved config")
			cmd.RunE = func(cmd *cobra.Command, _ []string) error {
				autosave, _ := cmd.Flags().GetString("autosave")
				return agentcmd.Prestart(autosave, os.Stderr)
			}
		},
	})
	caddycmd.RegisterCommand(caddycmd.Command{
		Name:  "backup",
		Usage: "[--config <config.yaml>] [<file>]",
		Short: "Copy the database",
		Long: "Writes a consistent copy of the database (SQLite's VACUUM INTO, safe while the web UI writes) to <file>, " +
			"by default next to the database: ozone.db.backup-<UTC time>. The copy is 0600, like the database. " +
			"To restore one, stop ozone-ui and copy it over the database.",
		CobraFunc: func(cmd *cobra.Command) {
			cmd.Flags().StringP("config", "c", agentcfg.DefaultConfig, "the agent's config.yaml (it names the database)")
			cmd.Args = cobra.MaximumNArgs(1)
			cmd.RunE = func(cmd *cobra.Command, args []string) error {
				config, _ := cmd.Flags().GetString("config")
				f, err := agentcfg.LoadFile(config)
				if err != nil {
					return err
				}
				dest := ""
				if len(args) == 1 {
					dest = args[0]
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
				defer cancel()
				dest, err = store.Backup(ctx, f.DatabasePath(), dest, time.Now())
				if err != nil {
					return err
				}
				fmt.Printf("database %s copied to %s\n", f.DatabasePath(), dest)
				return nil
			}
		},
	})
}

func register(name, short, long string, run func(ctx context.Context, path string) error) {
	caddycmd.RegisterCommand(caddycmd.Command{
		Name:  name,
		Usage: "[--config <config.yaml>]",
		Short: short,
		Long:  long,
		CobraFunc: func(cmd *cobra.Command) {
			cmd.Flags().StringP("config", "c", agentcfg.DefaultConfig, "the agent's configuration")
			cmd.RunE = func(cmd *cobra.Command, _ []string) error {
				path, _ := cmd.Flags().GetString("config")
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				return run(ctx, path)
			}
		},
	})
}
