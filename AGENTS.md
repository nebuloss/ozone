# AGENTS.md: ozone

A per-zone reverse proxy + DNS server built on Caddy, and the controller
that configures every zone's agent.

- **Read `PLAN.md` first.** It is the specification: architecture, the
  `zonedns` and `certwatch` modules, the controller's data model, the
  firewall needs, the tests and the migration phases.
- **Record every deviation from the plan, with the reason, in
  `DECISIONS.md`.**

## Build and test

Builds and tests run on **dev-build**, through `scripts/remote.sh`. It
rsyncs the working tree, uncommitted changes included, to `~/ozone`
there.

```sh
scripts/remote.sh                                   # gofmt -l, build, vet, test -race
scripts/remote.sh go test -race ./caddy/zonedns/... # any command in the remote tree
scripts/remote.sh make build                       # dist/ozone and dist/ozonectl
scripts/remote.sh make dist-all                    # release archives + checksums
```

- **Shipping is GitHub's job.** CI (`.github/workflows/ci.yml`) runs
  `make verify`, builds and checks the build is reproducible on every push
  to `main`. Pushing a `v*` tag runs `release.yml`, which publishes the
  linux amd64/arm64 archives; `scripts/install.sh` installs them on the
  agents. Nothing built on dev-build or here is deployed by hand.
- **Make targets** (`verify`, `build`, `dist-all`) are what CI calls.
  `make` isn't installed on this machine; run them through `remote.sh`.
- **Reproducible builds:** keep `-trimpath -buildvcs=false -buildid=` and
  the fixed tar metadata in the Makefile; CI fails if two builds of the
  same source differ.

- **Go version:** `go.mod` asks for Go 1.27.0, because the DNS library
  (`codeberg.org/miekg/dns`) requires it. dev-build's default `go` is older
  and fetches the 1.27.0 toolchain by itself (`GOTOOLCHAIN=auto`, already
  cached there).
- **DNS library:** `codeberg.org/miekg/dns` (miekg's v2), pinned to an exact
  version. It is pre-1.0 and changes its API; bump it on purpose, never as a
  side effect of `go get -u`. `github.com/miekg/dns` (v1) shows up in
  `go.sum` only as a Caddy dependency; never import it.
- **Local checks** on the editing machine (`go build`, `go vet`,
  `go test`) are fine for a quick look, but only a pass on dev-build counts.
- **The agent binary** is built with plain `go build` of `cmd/ozone`,
  which imports Caddy's standard modules plus ours. `xcaddy` isn't needed.

## Layout

| Path | What |
|---|---|
| `cmd/ozone` | agent binary: Caddy's `main` with our modules imported |
| `cmd/ozonectl` | controller binary |
| `caddy/zonedns` | Caddy app: DNS for the agent's own sites, suffix forwarders, ACL, cache |
| `caddy/certwatch` | Caddy app: reload on certificate file changes |
| `internal/version` | build version string |
| `internal/model` | `sites.yaml` types, strict parsing, validation |
| `internal/render` | each agent's Caddy JSON (golden files in `testdata/`, `go test ./internal/render -update` to rewrite) |
| `internal/pki` | controller CA, client certificate, per-agent intermediates |
| `internal/push` | mTLS client for the agents' admin endpoints |
| `internal/store` | sites.yaml edits, validated, committed to git in the state directory |
| `internal/status` | the checks behind `ozonectl status` and the status page |
| `internal/web` | UI: html/template, no JavaScript, embedded assets |
| `caddy/agentapi` | `/ozone/*` admin endpoints the controller's checks call |
| `deploy/` | `ozone.service` (agent unit), later `sites.example.yaml` |
| `scripts/install.sh` | install a release (`--systemd` the agent, `--controller` the controller) |
| `scripts/staging.sh` | full lifecycle in a private network namespace; run it before a release |
| `scripts/remote.sh` | sync to dev-build and run the checks |
| `.github/workflows/` | CI on push, release on a `v*` tag |

## Conventions

- **Formatting:** `gofmt` everywhere; the default `remote.sh` run fails on
  any unformatted file.
- **Tests:** every package has tests, run with `-race`. `zonedns` must be
  tested against real DNS packets and a real Caddy instance
  in the integration tests (PLAN.md, "Tests").
- **Secrets:** never commit secrets, network-specific data or keys. A real
  `sites.yaml` stays out of git; `.gitignore` and
  `scripts/rsync-excludes` cover it.
- **Deployment:** the deployed network is described in the home
  infrastructure docs (`~/misc/pve/docs/`). Changes on the live network
  follow PLAN.md's migration phases, never ad hoc.
