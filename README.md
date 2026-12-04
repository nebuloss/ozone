# ozone

One reverse proxy and one DNS server per trust zone, managed from a single
controller. Declaring a site also declares its DNS name, so no resolver
holds a hand-written list of internal names.

- **Agents** (`cmd/ozone`): Caddy with two extra modules compiled in.
  - `zonedns` answers the names of the sites the agent serves and forwards
    other names by suffix.
  - `certwatch` reloads when renewed certificate files appear.
- **Controller** (`cmd/ozonectl`): holds `sites.yaml`, renders each agent's
  Caddy config, pushes it over mTLS, and serves a small web UI.

Built for the patapouf.club home network. The design, data model, firewall
needs and migration plan are in [PLAN.md](PLAN.md).

## Status

The agent is complete for phase 0: both DNS and certificate modules, the
per-agent `agent.yaml` with `ozone check`, `apply` and `status`, and a
staging run of two agents (`scripts/staging.sh`, also in CI). The
web management UI is being designed. Migration (phase 1, the NPM audit)
hasn't started.

## Install

Releases are built by GitHub Actions from a `v*` tag (linux amd64 and
arm64). On an agent's container:

```sh
curl -fsSL https://raw.githubusercontent.com/nebuloss/ozone/main/scripts/install.sh | sh -s -- --systemd
```

Then write `/etc/ozone/agent.yaml` (one example per agent in
`deploy/agents/`) and:

```sh
ozone check     # validate the file
ozone apply     # load it into the running agent (whole, or not at all)
ozone status    # served certificate, DNS answers, upstreams and forwarders
```

`ozone.service` runs `ozone run --resume` (the last applied config) and
applies the file again after a restart.

## Release

```sh
git tag v0.3.0 && git push origin v0.3.0
```

## Build and test

CI runs `make verify` (gofmt, vet, `test -race`), the staging run, and a
reproducibility check. On dev-build:

```sh
scripts/remote.sh                      # gofmt check, build, vet, test -race
scripts/remote.sh scripts/staging.sh   # two agents in a private network namespace
```

See [AGENTS.md](AGENTS.md) for the details.
