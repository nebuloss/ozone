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

Phase 0 (build) is complete: both Caddy modules, the controller (CLI and
web UI), mTLS enrollment and push, the status checks, and a staging run
of the whole lifecycle (`scripts/staging.sh`, also in CI). Next is phase
1: the controller container and srv-agent next to srv-npm.

## Controller

```sh
ozonectl ca init              # once: the CA and the controller's client certificate
ozonectl check                # validate /var/lib/ozonectl/sites.yaml
ozonectl enroll srv /tmp/srv  # once per agent: its intermediate CA and first config
ozonectl push -n              # what would change, per agent
ozonectl push                 # push the agents whose config differs
ozonectl status               # every check; exit 1 on any problem
ozonectl passwd               # the UI account (password on stdin)
ozonectl serve                # the UI on 127.0.0.1:8390, for adm-agent to publish
```

Install the controller with `install.sh --systemd --controller`
(`ozonectl.service`, state in `/var/lib/ozonectl`, history in git
there).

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
scripts/remote.sh scripts/staging.sh   # the full lifecycle in a private network namespace
```

See [AGENTS.md](AGENTS.md) for the details.
