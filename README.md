# ozone

One reverse proxy and one DNS server per trust zone, each agent
self-contained. Declaring a site also declares its DNS name, so no
resolver holds a hand-written list of internal names.

- **Agents** (`cmd/ozone`): Caddy with two extra modules compiled in.
  - `zonedns` answers the names of the sites the agent serves and forwards
    other names by suffix.
  - `certwatch` reloads when renewed certificate files appear.
- **Web UI** (`ozone ui`): like Nginx Proxy Manager, add a site and switch
  HTTPS on by picking a certificate. Certificates are files written by
  Certimate; ozone only points at them.

Built for the patapouf.club home network. The design, data model, firewall
needs and migration plan are in [PLAN.md](PLAN.md).

## Status

The agent is complete for phase 0: both DNS and certificate modules, the
per-agent configuration with `ozone check`, `apply` and `status`, the web
UI, and a staging run of two agents (`scripts/staging.sh`, also in CI). Migration (phase 1, the NPM audit)
hasn't started.

## Install

Releases are built by GitHub Actions from a `v*` tag (linux amd64 and
arm64). On an agent's container:

```sh
curl -fsSL https://raw.githubusercontent.com/nebuloss/ozone/main/scripts/install.sh | sh -s -- --systemd
```

Then write `/etc/ozone/config.yaml` (one example per agent in
`deploy/agents/`) and:

```sh
ozone check     # validate the file
ozone apply     # load it into the running agent (whole, or not at all)
ozone status    # served certificate, DNS answers, upstreams and forwarders
```

`ozone.service` runs `ozone run --resume` (the last applied config) and
applies the configuration again after a restart.

### Sites and certificates

A certificate is a name and the paths of its two files; a site picks one
to be served over HTTPS (HTTP then redirects to it), or none for plain
HTTP:

```yaml
certificates:
  - {name: dev, cert: /certs/dev/fullchain.pem, key: /certs/dev/privkey.pem}
sites:
  - {name: forgejo.dev.patapouf.club, upstream: "http://10.0.50.7:3000", certificate: dev}
```

What `config.yaml` lists is locked. The web UI adds its own entries to
`/var/lib/ozone/managed.yaml`; both files make one configuration.

### Web UI

```sh
ozone passwd                     # the one account, argon2id
systemctl restart ozone-ui
```

Until it has a name, the UI listens on every address, port 2080, over
plain HTTP, like NPM's port 81: open `http://<agent address>:2080/`. Then
give it its own site in `config.yaml` and restart it:

```yaml
ui: {name: proxy.dev.patapouf.club, certificate: dev}
```

The agent then serves it over HTTPS (its DNS name included), and the UI
moves to 127.0.0.1:2080, reachable only through the agent.

Each change is checked against the whole configuration (the certificate
must load and cover the name) and applied at once; if the agent refuses
it, nothing changes.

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
