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
scripts/remote.sh make build                       # dist/ozone, the web UI built in
scripts/remote.sh make typecheck                   # tsc over web/
scripts/remote.sh make dist-all                    # release archives + checksums
```

- **Shipping is GitHub's job.** CI (`.github/workflows/ci.yml`) runs
  `make verify`, builds and checks the build is reproducible on every push
  to `main`. Pushing a `v*` tag runs `release.yml`, which publishes the
  linux amd64/arm64 archives; `scripts/install.sh` installs them on the
  agents. Nothing built on dev-build or here is deployed by hand.
- **Make targets** (`verify`, `build`, `dist-all`) are what CI calls.
  `make` isn't installed on this machine; run them through `remote.sh`.
- **The web UI** is TypeScript (React, Tailwind 4, Vite) in `web/`.
  `make web` installs its dependencies from `web/package-lock.json` (only
  when the lockfile changed) and builds it into `internal/ui/webdist/`,
  which `go:embed` puts in the binary; `make build` and `make dist-all` do
  it first. Without it, Go still builds and the UI answers "not built".
  Node runs on dev-build (and here, for `npm run typecheck`); the built
  files are never committed. To work on it with hot reload, run
  `npm run dev` in `web/` against an `ozone ui` on 127.0.0.1:2080 (or set
  `OZONE_UI`).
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
| `cmd/ozone` | the agent: Caddy with our modules, plus `check`, `apply`, `status`, `import`, `ui`, `passwd` |
| `caddy/zonedns` | Caddy app: DNS for the agent's sites, DNS servers (names, except, reject, defaults), ACL, cache |
| `caddy/accesslog` | the last 5000 HTTP requests and DNS queries in memory, for the UI's live log |
| `caddy/certwatch` | Caddy app: reload on certificate file changes |
| `caddy/agentapi` | `/ozone/*` checks on the local admin endpoint (used by `ozone status`) |
| `internal/agentcfg` | the configuration: `config.yaml` (strict parsing) merged with the database into one `Config`, validation, the legacy sections `ozone import` moves (and strips from the file, comments kept) |
| `internal/store` | the SQLite database (`modernc.org/sqlite`): embedded numbered migrations, zones, DNS settings, DNS servers, records, sites, the UI's account; writers `Open`, readers `OpenReadOnly` (`mode=ro`) |
| `internal/render` | the configuration to Caddy JSON (golden files in `testdata/`, `go test ./internal/render -update` to rewrite) |
| `internal/agentcmd` | the check, apply, status and import commands |
| `internal/ui` | the web UI's server: JSON API under `/api` (session cookie + CSRF header), each change a database transaction validated and applied before commit, status cache, serves `webdist/` |
| `internal/live` | the UI's live notices (server-sent events per topic) |
| `web/` | the web UI: TypeScript, React, Tailwind; built by `make web` |
| `internal/version` | build version string |
| `deploy/agents/` | example `config.yaml` for each of the five agents, as provisioning writes it before `ozone import` (also the golden tests' input) |
| `deploy/ozone.service` | systemd unit: `prestart`, `run --resume`, then `apply` |
| `deploy/ozone-ui.service` | systemd unit of the web UI (user ozone, writes the database in the shared `/var/lib/ozone`) |
| `scripts/install.sh` | install a release (`--systemd` for the unit and `/etc/ozone`) |
| `scripts/staging.sh` | two agents in a private network namespace; run it before a release |
| `.github/workflows/` | CI on push (verify, staging, reproducibility), release on a `v*` tag |

## Conventions

- **Formatting:** `gofmt` everywhere; the default `remote.sh` run fails on
  any unformatted file.
- **Tests:** every package has tests, run with `-race`. `zonedns` must be
  tested against real DNS packets and a real Caddy instance
  in the integration tests (PLAN.md, "Tests").
- **Database schema:** a change is a new `internal/store/migrations/NNN_*.sql`
  (NNN the next number); a released migration is never edited. Readers
  (`check`, `apply`, `status`, often root) never write or migrate.
- **Secrets:** never commit secrets, network-specific data or keys. A real
  `config.yaml` stays out of git; `.gitignore` and
  `scripts/rsync-excludes` cover it.
- **Deployment:** the deployed network is described in the home
  infrastructure docs (`~/misc/pve/docs/`). Changes on the live network
  follow PLAN.md's migration phases, never ad hoc.
