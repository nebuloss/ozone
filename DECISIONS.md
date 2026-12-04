# Decisions

Every deviation from PLAN.md, and every choice the plan leaves open, with
the reason. Newest first.

## 2026-11-30: how the web UI is reached

- **`ui: {name, certificate}` in `config.yaml`** publishes the UI as a
  locked site of the agent (DNS name, HTTPS, status checks like any site);
  the UI then listens on 127.0.0.1:2080 only.
- **Without it, the UI listens on 0.0.0.0:2080 over plain HTTP**, like NPM's
  port 81, so a fresh agent can be managed before it has a name. The
  password crosses the zone's LAN in clear in that mode: set the name
  first on any agent that matters.
- The session cookie is marked Secure exactly when the browser came over
  HTTPS, and `X-Forwarded-*` headers are trusted only from loopback (the
  agent), so a direct client can't dodge login throttling.
- The name lives in `config.yaml`, not in the UI: changing how the UI is
  reached from the UI could lock its user out. Changing it needs a restart
  of `ozone-ui`.

## 2026-11-30: certificates per site, and a web UI per agent

- **HTTPS is chosen per site by naming a certificate**, as in NPM. A
  certificate is a name and the paths of its two files; a site without
  one is served over plain HTTP. Replaces the agent-wide `certs:`
  directory: an agent can now serve names from two certificates (e.g. a
  wildcard and a single name) without mixing them, and each site gets its
  own by SNI. certwatch watches exactly the declared files.
- **Two files, one configuration.** `/etc/ozone/config.yaml` is written by
  hand or provisioning and shown locked in the UI; the UI writes only
  `/var/lib/ozone/managed.yaml`. Both are merged and validated as one, so
  a name can't be declared twice and a managed site can use a locked
  certificate. `agent.yaml` is renamed `config.yaml`.
- **The UI refuses what a browser would refuse**: a certificate whose files
  don't load as a pair, that has expired, or that doesn't cover the
  site's name. Each change is applied at once; if Caddy refuses it,
  `managed.yaml` is put back.
- **A separate process** (`ozone ui`, `ozone-ui.service`, 127.0.0.1:2080),
  not a Caddy module: the UI can crash or restart without touching the
  proxy, and runs without `CAP_NET_BIND_SERVICE`. The agent publishes it as
  one of its own HTTPS sites. Server-rendered HTML, no JavaScript, strict
  CSP; one argon2id account (`ozone passwd`), CSRF tokens, login
  throttling (5 failures, 15 minutes).
- **ozone still never issues certificates**: Certimate keeps the only
  Cloudflare token.
- **Found by the DEV test container (CT 315):** Certimate's files are
  container `root:root` 0640 inside an unprivileged container, so the
  `ozone` user can't read the key. The test container uses a systemd
  drop-in, `SupplementaryGroups=root`, on both units. To decide before
  phase 2: keep that, or give the files a dedicated group on pve
  (`rpool/certs` has no POSIX ACLs today).

## 2026-11-27: agent rework

- **`agent.yaml` per agent** replaces `sites.yaml`; `ozone check`,
  `apply` and `status` replace `ozonectl`. The controller, its CA, push,
  store and web UI are removed (in git history, v0.2.0).
- **Sites and HTTP are bound to the agent's address**, DNS to
  `dns.listen` (default: the address). adm-agent can then serve sites on
  10.0.0.4 and DNS on 10.0.0.9.
- **Only answers from the default upstreams are cached**; forwarders
  (other agents, Zeetim) are always asked, so a change is visible
  everywhere at once. Staging checks it: a name added on srv resolves
  through adm right after a NXDOMAIN for it.
- **Two bootstrap bugs found by the staging run:** a fresh agent listens on
  Caddy's default admin endpoint, so `apply` falls back to it when the
  configured one isn't up yet; and Caddy refuses Host headers other than
  its defaults, so the rendered admin section lists `admin_listen` as an
  allowed origin.

## 2026-11-27: adm-agent resolves for ADMIN and VPN, adm-dns retired

- **DNS follows the firewall**: a zone resolves another zone's names only
  if it may reach that zone, over the same path. Every forwarder in the
  plan follows an existing allow rule.
- **adm-agent is the resolver**, not adm-dns: it holds the Management VPN
  peer (10.0.40.2) and reaches dmz-adm-agent, dev-agent and srv-agent
  through it, port 53 only. One DNS implementation everywhere, one
  container less. It takes adm-dns's address 10.0.0.9 so ADMIN DHCP and
  the WireGuard clients' `DNS =` don't change.
- **Only adm-agent has a VPN identity.** dev-agent asks srv-agent
  directly (DEV to SERVER is allowed); srv-agent and dmz-adm-agent only
  answer. dmz-adm-agent otherwise only reaches DMZ apps' admin ports.
- Supersedes the "adm-dns stays, as the resolver of ADMIN and VPN"
  point below.

## 2026-11-27: self-contained agents, adm-dns as the VPN resolver

Design revised after v0.2.0; PLAN.md rewritten.

- **No controller.** Each agent owns `/etc/ozone/agent.yaml` and builds its
  own Caddy config (`ozone check`, `ozone apply`). The central
  `sites.yaml`, the private CA, enrollment and mTLS pushes on port 2021
  are dropped: they added a container, keys and cross-zone rules to save
  editing a few files that rarely change. Kept in git history (v0.2.0).
- **Five agents:** adm-agent (ADMIN), dmz-adm-agent and dmz-agent (DMZ),
  dev-agent (DEV), srv-agent (SERVER).
- **DMZ admin UIs move to dmz-adm-agent, in the DMZ.** ADMIN stops opening
  connections into DMZ apps; the admin traffic to them stays in the DMZ.
  It gets its own `*.dmz` certificate: the `*.admin` key never goes to the
  DMZ.
- **adm-dns stays, as the resolver of ADMIN and VPN clients.** It forwards
  each suffix to its agent. Its queries to the lower agents leave through
  a peer on the Management VPN (10.0.40.2), so they come from the zone
  allowed to reach everything, and a UniFi rule limits that peer to port
  53 on the agents. ADMIN itself never talks down; nothing below can query
  adm-dns.
- **dmz-singbox was rejected for that role:** internet-facing and in the
  DMZ, the worst place for a VPN identity.
- **One view for everyone at adm-dns.** ADMIN and VPN clients get the same
  answers: the firewall, not hidden names, decides what is reachable.
  adm-dns still refuses clients outside ADMIN and VPN.
- **Clients don't follow DNS referrals**, and WireGuard's several `DNS =`
  entries are fallbacks, not per-domain routes; one forwarding resolver
  is the only setup that works on every client.
- **Cache for internet answers only:** answers from other agents are
  always fresh, so a change is visible everywhere at once.

## 2026-11-27: status, web UI, staging

- **Every check goes through the agent's mTLS admin endpoint** (module
  `admin.api.ozone`: `/ozone/lookup`, `/ozone/stats`, `/ozone/dial`,
  `/ozone/certificate`), so the status page needs no rule beyond TCP 2021
  from the controller. PLAN.md had the controller query each agent's DNS
  directly; that would have needed port 53 from ADMIN to every zone, and
  every agent's `allow` list to include the controller. `/ozone/dial` only
  opens and closes a TCP connection, nothing is sent.
- **zonedns owns its sockets** instead of using Caddy's `Listen`. Found by
  the staging run: on Linux, Caddy opens a fresh SO_REUSEPORT socket per
  config, the kernel spreads queries over the old and new sockets during
  a reload, and queries queued in the old one are lost when it closes. Now
  one socket and one server live per address as long as any config uses
  it, and a reload swaps the resolver atomically (a config that fails to
  start hands the address back). Staging: 0 of 101,353 queries lost
  across 6 reloads.
- **Loopback is not rate limited.** It is the agent itself: the
  controller's checks reach the resolver as 127.0.0.1.
- **The UI edits sites only.** Zones and agents change rarely and carry
  the network's structure, so they stay in the file. Saving a site
  rewrites sites.yaml from the parsed config: comments in a hand-edited
  file are not kept. Each save is a git commit; Undo is a new commit.
- **Nothing is pushed on save.** Edits accumulate and Push sends them,
  per agent, showing the result; the status page marks agents with
  changes not pushed yet.
- **No JavaScript at all** (PLAN.md suggested htmx): plain forms, a strict
  CSP (`default-src 'none'`), a per-session CSRF token on every POST,
  SameSite=Strict HTTP-only cookies, argon2id, and 5 failed logins per
  client per 15 minutes. The UI listens on 127.0.0.1:8390 (8317 is
  claudication's) for adm-agent to publish.
- **Staging runs in a user + network namespace** (`unshare -rn`): a
  private root and loopback, so the real binaries bind 53, 80 and 443 on
  dev-build and in CI without root or any change to the machine.

## 2026-11-27: mTLS between controller and agents

- **A private CA with one intermediate per agent** (chosen over pinning
  each agent's self-made CA, and over one CA key shared by all agents).
  The root key never leaves the controller. Each agent receives, once, at
  enrollment: the root certificate (no key) and its own intermediate CA,
  name-constrained to its own address (and no DNS name). Caddy's `pki`
  app signs the agent's admin endpoint certificate with it. A compromised
  agent, the DMZ one included, can't issue a certificate the controller
  would accept for any other agent.
- **The controller's client certificate is pinned** in each agent's
  `admin.remote.access_control`, with only `POST /load` and
  `GET /config/` allowed. The client always presents it: Caddy advertises
  the pinned leaf as the acceptable CA, so Go's default selection would
  send nothing.
- **Enrollment writes the agent's first config** as Caddy's autosave
  file, so `ozone run --resume` starts with the remote endpoint already
  open; every later change is an `ozonectl push`.
- **Caveat: re-creating the CA** (not re-enrolling an agent) leaves each
  agent's admin certificate signed by the old root until Caddy renews it
  (hours). Delete the agent's identity certificate in its storage
  (`/var/lib/ozone/data/caddy/certificates/ozone*`) when that happens.
- **Push compares JSON values, not bytes,** with what the agent reports
  running, and loads only the agents that differ.

## 2026-11-27: controller model and rendering

- **The DNS topology is in sites.yaml, per agent** (`agents.<name>.dns`),
  which PLAN.md's data model left out: allowed clients, upstreams, static
  records, extra forwarders (Zeetim) and `forward_zones`. A zone listed
  in `forward_zones` has its suffixes forwarded to its owning agent; that
  is how ADMIN sees dev and home names while nothing lower sees ADMIN's.
- **Fallback rule for forwarded zones:** an authoritative zone is
  forwarded with `no_fallback` (its names are private, and asking
  Cloudflare would only leak them); an explicit zone falls back, since
  its suffix also holds public names the defaults can answer.
- **Two zones can't both serve DNS for one suffix;** `home` and `public`
  share `patapouf.club` only because `public` has `dns: none`.
- **A site belongs to the most specific matching zone,** so a name can't
  be placed on an agent whose DNS would never be asked for it.
- **HTTP is rendered explicitly,** with automatic HTTPS off: a `:80`
  server redirects short names and site names to HTTPS, and `:443` serves
  the one certificate pair from `/certs`. Nothing in an agent tries ACME.
- **PROXY protocol** is accepted from the listed sources only
  (`proxy_protocol`, dmz-haproxy); anyone else sending a header is
  rejected, plain connections are still served (staging tests).
- **The admin endpoint is an input to rendering,** supplied by the push
  side, which holds the mTLS material. Without it the agent gets the local
  endpoint and `persist: true` (certwatch and `--resume` need it).
- **Each rendered config is provisioned by Caddy itself in the tests,**
  besides golden files, so a wrong field name fails CI rather than a push.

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
