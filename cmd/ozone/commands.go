package main

import (
	"context"
	"fmt"
	"os"
	"time"

	caddycmd "github.com/caddyserver/caddy/v2/cmd"
	"github.com/spf13/cobra"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/agentcmd"
)

func init() {
	register("check", "Validate the configuration",
		"Validates the configuration (config.yaml and the database, read-only) and renders the Caddy config, without touching the running agent.",
		func(ctx context.Context, path string) error { return agentcmd.Check(path, os.Stdout) })
	register("apply", "Validate the configuration and load it into the running agent",
		"Validates the configuration, renders it and loads it through the local admin endpoint. Caddy applies it whole or keeps the running config.",
		func(ctx context.Context, path string) error { return agentcmd.Apply(ctx, path, os.Stdout) })
	register("status", "Check what the agent serves",
		"Checks, through the local admin endpoint, that the running config is the configuration's, that each site's name resolves to the agent, the certificate it serves and its expiry, and that upstreams and DNS servers are reachable. Exits 1 on any problem.",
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
