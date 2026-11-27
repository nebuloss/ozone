// Command ozonectl is the controller: it holds sites.yaml, renders each
// agent's Caddy config and pushes it over mTLS. Only "version" exists yet.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/nebuloss/ozone/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "version" {
		fmt.Fprintln(stdout, "ozonectl", version.String())
		return 0
	}
	fmt.Fprintln(stderr, "usage: ozonectl version")
	return 2
}
