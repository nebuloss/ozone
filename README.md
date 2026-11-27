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

Phase 0 (build). Both Caddy modules (`zonedns`, `certwatch`) are written
and tested, and so are the controller's model (`sites.yaml`) and the
rendering of each agent's Caddy config. Pushing configs (mTLS) and the web
UI are next; `ozonectl` only has a `version` command so far.

## Install

Releases are built by GitHub Actions from a `v*` tag: one archive per
platform (linux amd64 and arm64) holding both binaries and `deploy/`, plus
a checksum file. On an agent's container:

```sh
curl -fsSL https://raw.githubusercontent.com/nebuloss/ozone/main/scripts/install.sh | sh -s -- --systemd
```

That installs `ozone` and `ozonectl` into `/usr/local/bin`, creates the
`ozone` user and starts `ozone.service` (`ozone run --resume`, binding 53,
80 and 443 without root). `--version v0.1.0` pins a release, `--uninstall`
removes it.

## Release

```sh
git tag v0.1.0 && git push origin v0.1.0
```

## Build and test

CI (`.github/workflows/ci.yml`) runs `make verify` (gofmt, vet,
`test -race`), builds, and checks that the build is reproducible. Before
pushing, the same checks run on **dev-build**:

```sh
scripts/remote.sh                 # gofmt check, go build, go vet, go test -race
scripts/remote.sh make dist-all   # the release archives, into dist/ there
```

See [AGENTS.md](AGENTS.md) for the details.
