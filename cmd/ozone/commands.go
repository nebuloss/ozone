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
		"Validates config.yaml merged with managed.yaml and renders the Caddy config, without touching the running agent.",
		func(ctx context.Context, p agentcfg.Paths) error { return agentcmd.Check(p, os.Stdout) })
	register("apply", "Validate the configuration and load it into the running agent",
		"Validates the configuration, renders it and loads it through the local admin endpoint. Caddy applies it whole or keeps the running config.",
		func(ctx context.Context, p agentcfg.Paths) error { return agentcmd.Apply(ctx, p, os.Stdout) })
	register("status", "Check what the agent serves",
		"Checks, through the local admin endpoint, that the running config is the configuration's, that each site's name resolves to the agent, the certificate it serves and its expiry, and that upstreams and DNS forwarders are reachable. Exits 1 on any problem.",
		func(ctx context.Context, p agentcfg.Paths) error {
			n, err := agentcmd.Status(ctx, p, os.Stdout, time.Now())
			if err == nil && n > 0 {
				err = fmt.Errorf("%d problem(s)", n)
			}
			return err
		})
}

func register(name, short, long string, run func(ctx context.Context, p agentcfg.Paths) error) {
	caddycmd.RegisterCommand(caddycmd.Command{
		Name:  name,
		Usage: "[--config <config.yaml>] [--managed <managed.yaml>]",
		Short: short,
		Long:  long,
		CobraFunc: func(cmd *cobra.Command) {
			cmd.Flags().StringP("config", "c", agentcfg.DefaultConfig, "the agent's configuration (locked entries)")
			cmd.Flags().StringP("managed", "m", agentcfg.DefaultManaged, "the web UI's entries (\"\" for none)")
			cmd.RunE = func(cmd *cobra.Command, _ []string) error {
				var p agentcfg.Paths
				p.Config, _ = cmd.Flags().GetString("config")
				p.Managed, _ = cmd.Flags().GetString("managed")
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				return run(ctx, p)
			}
		},
	})
}
