// Command ozone is the agent binary: Caddy with ozone's modules
// compiled in. The same binary runs in every zone; only its config, pushed
// by ozonectl, differs.
package main

import (
	caddycmd "github.com/caddyserver/caddy/v2/cmd"

	_ "github.com/caddyserver/caddy/v2/modules/standard"

	_ "github.com/nebuloss/ozone/caddy/agentapi"
	_ "github.com/nebuloss/ozone/caddy/certwatch"
	_ "github.com/nebuloss/ozone/caddy/zonedns"
)

func main() {
	caddycmd.Main()
}
