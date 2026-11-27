# Decisions

Every deviation from PLAN.md, and every choice the plan leaves open, with
the reason. Newest first.

## 2026-11-27: certwatch written

- **It reloads from Caddy's autosaved config.** Caddy has no exported way
  for an app to read the running config, and the agents already depend on
  the autosave for `--resume`, so it is by construction the config that
  runs. Consequence: an agent must not set `admin.config.persist` to
  false; the reload logs an error saying so if the file is missing.
- **Polling as well as fsnotify,** every minute by default. Certimate's
  files reach the agents through read-only bind mounts from pve; an event
  can be lost if a mount's source is replaced, and a missed renewal would
  only show up as an expired certificate.
- **Hash, don't trust events:** a reload happens only when the content of
  the watched files differs from what this config instance started with,
  and at most once per instance; a failed reload is retried at the next
  check.

## 2026-11-27: named ozone, shipped by GitHub Actions

- **Name: ozone** (was zoneproxy): the agent binary is `ozone`, the
  controller `ozonectl`, the module `github.com/nebuloss/ozone`. The Caddy
  module IDs (`zonedns`, `certwatch`) keep their names.
- **Releases come from GitHub Actions,** like the other misc projects: CI
  on every push, a release with linux amd64 and arm64 archives on each
  `v*` tag, and `scripts/install.sh` to put one on an agent with its
  systemd unit. dev-build stays the place to check changes before pushing.
- **Reproducible builds** are checked in CI, as in megapet.

## 2026-11-27: zonedns written

- **DNS library: `codeberg.org/miekg/dns` v0.6.151, not
  `github.com/miekg/dns`.** v2 is where miekg develops now; v1 is in
  maintenance. v2 is pre-1.0, so its version is pinned and upgraded
  deliberately. It requires Go 1.27, so `go.mod` moves from 1.26.0 to
  1.27.0. v1 remains in `go.sum` as an indirect dependency of Caddy
  (certmagic); ozone's code never imports it.
- **v2 specifics handled in zonedns:** its UDP server needs the raw
  `*net.UDPConn`, so the socket is unwrapped from Caddy's listener; a
  server may only be shut down after it has started, so `Start` waits for
  each one; a message's packed bytes are reused when present, so every
  answer is repacked after its ID and question are rewritten, and each
  upstream query is built fresh.

- **No Prometheus.** zonedns keeps plain in-process counters (queries by
  result, upstream failures per forwarder) and exposes them as a snapshot
  (`App.Stats`). The controller reads them through the agent and shows them
  on the status page. Nothing scrapes the agents. Prometheus still appears
  in `go.sum` as an indirect dependency of Caddy itself; we don't use it.
- **Zone mode is per zone** (`zones: [{name, mode}]`), not one
  `zone_mode` for the whole app: adm-agent could own one zone
  authoritatively and another explicitly.
- **Forwarders fall back to the default upstreams unless `no_fallback`
  is set.** dev-agent sets it on `zeetim.com` and `insia.net`, so those
  private names are never sent to Cloudflare when the tunnel is down; the
  client gets SERVFAIL instead.
- **Names above owned names get NODATA, not NXDOMAIN** (empty
  non-terminals, RFC 8020), so `svc.dev.patapouf.club` doesn't make
  resolvers forget `x.svc.dev.patapouf.club`.
- **Listen addresses must name their network** (`udp/` or `tcp/`) and a
  non-zero port: Caddy would otherwise silently default to TCP alone, and a
  resolver without UDP looks up but fails for every client.

## 2026-11-27: repository created

- **Base: Caddy v2.11.9, not a proxy written from scratch.** The HTTP side
  (HTTP/2 and HTTP/3, websockets, PROXY protocol, hot reloads) is Caddy's.
  We only write the DNS app, the certificate watcher and the controller.
- **Module path `github.com/nebuloss/ozone`,** like the other
  projects.
- **Go 1.26.0 in `go.mod`,** because Caddy v2.11.9 requires it. dev-build
  fetches that toolchain automatically.
- **No xcaddy:** `cmd/ozone` is a regular `main` importing Caddy's
  standard modules and ours, so `go build` produces the agent and tests can
  run Caddy in-process.
- **`*.dmz` is served by adm-agent, with `*.admin`.** A separate DMZ admin
  agent was considered and dropped: it needed more cross-zone rules and
  moved admin TLS sessions into the DMZ.
- **AdGuard filters USER only.** SERVER, DEV, ADMIN and VPN use their
  zone's agent as DNS server directly.

Still open, from PLAN.md "Decisions to confirm":
1. adm-agent's DNS address: 10.0.0.4, or a second address 10.0.0.9.
2. Controller in its own container or inside adm-agent.
3. Filtering: USER only, or SERVER too.
4. Search domains on DEV and ADMIN.
