package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	caddycmd "github.com/caddyserver/caddy/v2/cmd"
	"github.com/spf13/cobra"

	"github.com/nebuloss/ozone/internal/agentcfg"
	"github.com/nebuloss/ozone/internal/store"
)

// ozone token: the web UI's API tokens, from a root shell on the agent:
// how a script or an agent with a shell there gets a token without the
// UI's password.

func init() {
	caddycmd.RegisterCommand(caddycmd.Command{
		Name:  "token",
		Usage: "list | add <name> [--scope read|sites|full] | remove <name>",
		Short: "Manage the web UI's API tokens",
		Long: "API tokens let scripts and agents call the web UI's API with Authorization: Bearer <token>, without the password. " +
			"Scopes: read (reads everything), sites (also adds, edits and removes sites), full (also changes DNS and settings). " +
			"No token manages tokens or the account. The secret is shown once, when the token is added: alone on stdout, so " +
			"`T=$(ozone token add bot --scope sites)` keeps it.",
		CobraFunc: func(cmd *cobra.Command) {
			cmd.PersistentFlags().StringP("config", "c", agentcfg.DefaultConfig, "the agent's config.yaml (it names the database)")
			config := func(c *cobra.Command) string {
				v, _ := c.Flags().GetString("config")
				return v
			}

			list := &cobra.Command{
				Use:   "list",
				Short: "List the tokens",
				Args:  cobra.NoArgs,
				RunE: func(c *cobra.Command, _ []string) error {
					return withStore(config(c), func(ctx context.Context, db *store.Store) error {
						return listTokens(ctx, db, os.Stdout)
					})
				},
			}
			add := &cobra.Command{
				Use:   "add <name>",
				Short: "Add a token and print its secret, once",
				Args:  cobra.ExactArgs(1),
				RunE: func(c *cobra.Command, args []string) error {
					scope, _ := c.Flags().GetString("scope")
					return withStore(config(c), func(ctx context.Context, db *store.Store) error {
						t, secret, err := db.AddToken(ctx, args[0], scope)
						if err != nil {
							return err
						}
						fmt.Fprintf(os.Stderr, "token %s added, scope %s. Its secret, shown only now:\n", t.Name, t.Scope)
						fmt.Println(secret)
						return nil
					})
				},
			}
			add.Flags().String("scope", store.ScopeRead, "read, sites or full")
			remove := &cobra.Command{
				Use:     "remove <name>",
				Aliases: []string{"rm", "revoke"},
				Short:   "Revoke a token",
				Args:    cobra.ExactArgs(1),
				RunE: func(c *cobra.Command, args []string) error {
					return withStore(config(c), func(ctx context.Context, db *store.Store) error {
						if err := db.RemoveToken(ctx, args[0]); err != nil {
							return err
						}
						fmt.Fprintf(os.Stderr, "token %s revoked\n", args[0])
						return nil
					})
				},
			}
			cmd.AddCommand(list, add, remove)
			cmd.Args = cobra.NoArgs
			cmd.RunE = func(c *cobra.Command, _ []string) error { return c.Help() }
		},
	})
}

// withStore opens the database config.yaml names, for writing.
func withStore(config string, f func(context.Context, *store.Store) error) error {
	file, err := agentcfg.LoadFile(config)
	if err != nil {
		return err
	}
	ctx := context.Background()
	db, err := store.Open(ctx, file.DatabasePath())
	if err != nil {
		return err
	}
	defer db.Close()
	return f(ctx, db)
}

func listTokens(ctx context.Context, db *store.Store, w io.Writer) error {
	list, err := db.Tokens(ctx)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Fprintln(w, "no API tokens")
		return nil
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tSCOPE\tSECRET STARTS\tCREATED\tLAST USED")
	for _, t := range list {
		used := "never"
		if !t.LastUsed.IsZero() {
			used = t.LastUsed.Local().Format(time.DateTime)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s…\t%s\t%s\n", t.Name, t.Scope, strings.TrimSpace(t.Prefix), t.Created.Local().Format(time.DateTime), used)
	}
	return tw.Flush()
}
