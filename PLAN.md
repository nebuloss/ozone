# Plan: ozone, a reverse proxy and DNS per zone, built on Caddy

Status: done (2026-12-08). Every phase below has shipped: the five agents
run v0.5.1 and the NPMs, adm-dns and pve's `certs-reload` are gone.
Deployed as srv-ozone (CT 201), dev-ozone (CT 305), adm-ozone (CT 102),
dmz-ozone (CT 401) and dmz-adm-ozone (CT 410); DECISIONS.md lists where
the deployment differs from this plan. This file is the reference copy of
the plan.

## Goal

Replace the four Nginx Proxy Managers and the hand-written internal DNS
records with one tool where **declaring a site also declares its DNS
name**. Each trust zone keeps its own reverse proxy and its own DNS, and
**no zone ever opens a connection to a more trusted one**.

What this removes:

- the home-name list in AdGuard and in adm-dns;
- the `*.dev`, `*.admin` and `*.dmz` rules in AdGuard;
- the AdGuard DEV profile (Zeetim names move to dev-agent);
- adm-dns (Unbound, CT 104): adm-agent becomes the resolver of ADMIN and
  VPN clients, and takes over its address 10.0.0.9;
- the rule "ADMIN adm-npm to DMZ: allow admin UIs" (ADMIN stops reaching
  into DMZ apps);
- NPM's hand-written nginx files and its token-handling quirks.

What stays as it is:

- **Certimate** issues every certificate and holds the only Cloudflare
  token. The agents read the certificate files, read-only.
- **dmz-haproxy** stays the internet entry point.
- **Cloudflare** holds the public zone.
- **AdGuard** stays as USER's filtering resolver.
- The zone boundaries and the UniFi and Proxmox firewalls stay.

## Target architecture

Five agents, each **self-contained**: one config file on the agent, no
central controller, nothing pushed from outside.

| Agent | Zone | Address | Serves (HTTP) | DNS |
|---|---|---|---|---|
| adm-agent | ADMIN | 10.0.0.4 (takes over adm-npm), 10.0.0.9 (takes over adm-dns); VPN peer 10.0.40.9 | `*.admin.patapouf.club`: pve, unifi, warpgate, BMCs, certs | authoritative for `admin.patapouf.club`; the resolver of ADMIN and VPN clients |
| dmz-adm-agent | DMZ | 10.0.60.5 (new) | `*.dmz.patapouf.club`: the DMZ apps' admin UIs | authoritative for `dmz.patapouf.club` |
| dmz-agent | DMZ | 10.0.60.2 (takes over dmz-npm) | public sites, behind haproxy (PROXY v2) | none |
| dev-agent | DEV | 10.0.50.1 (takes over dev-npm) | `*.dev.patapouf.club` | authoritative for `dev.patapouf.club`; forwards Zeetim zones |
| srv-agent | SERVER | 10.0.10.1 (takes over srv-npm) | home names (`vault.patapouf.club`, ...), short names | explicit for `patapouf.club` |

```
      VPN clients ─┐        ADMIN clients
                   v              v
             adm-agent 10.0.0.9 (ADMIN): answers admin. itself
                   │  peer on the Management VPN (10.0.40.9),
                   │  limited to port 53 on the agents
        ┌──────────┼──────────────┐
        v          v              v
  dmz-adm-agent  dev-agent     srv-agent        (+ Cloudflare for the rest,
  dmz.           dev.          patapouf.club       Zeetim DNS for its zones)
```

DNS queries only go to less trusted zones: adm-agent asks dmz-adm-agent,
dev-agent and srv-agent (through its VPN peer); dev-agent asks srv-agent
(DEV to SERVER is allowed); srv-agent and dmz-adm-agent only answer. Only
adm-agent holds a VPN identity.

### DNS: who answers what

**The rule: DNS follows the firewall.** A zone resolves another zone's
names exactly when it may reach that zone, and the query takes the same
path as the traffic would: DEV asks SERVER because DEV may reach SERVER;
ADMIN and VPN names are resolved through the VPN, which may reach
everything; nothing asks a more trusted zone. Adding a forwarder never
opens a new path, it only follows one that exists.

Every resolver sends each suffix straight to its owner; the most specific
suffix wins.

| Clients | DNS handed out | Answers itself | Forwards |
|---|---|---|---|
| ADMIN, VPN | adm-agent 10.0.0.9 | `*.admin.patapouf.club` | `dmz.` to dmz-adm-agent; `dev.` to dev-agent; `patapouf.club` to srv-agent; `zeetim.com`, `insia.net` to Zeetim DNS; rest to Cloudflare over TLS |
| SERVER | srv-agent 10.0.10.1 | home names | rest to Cloudflare |
| DEV | dev-agent 10.0.50.1 | `*.dev.patapouf.club` | `patapouf.club` to srv-agent; `zeetim.com`, `insia.net` to Zeetim DNS (no fallback); rest to Cloudflare |
| USER | AdGuard 10.0.10.10 (filtering) | nothing | `patapouf.club` to srv-agent; rest to Cloudflare |
| DMZ, IOT, GUEST, TEST, ISP | gateway | nothing | public only |

How each agent answers:

- **Names of its own sites**: its own address, where the sites are
  served. A site added to an agent is in its DNS by construction.
- **Other names under an authoritative zone**: NXDOMAIN, so typos fail
  fast instead of leaking to Cloudflare.
- **Other names under `patapouf.club` on srv-agent** (explicit mode):
  forwarded to Cloudflare, so public sites come back with the WAN IP and
  NAT loopback takes them to haproxy.

Visibility:

| Asker | Sees |
|---|---|
| USER, SERVER | home + public |
| DEV | dev + home + public + Zeetim |
| ADMIN, VPN | admin + dmz + dev + home + public + Zeetim |

- **Admin and dmz names exist only in adm-agent and dmz-adm-agent.**
  Nothing below ADMIN can query adm-agent, and dmz-adm-agent only answers
  adm-agent's VPN peer.
- **ADMIN and VPN get the same answers.** Hiding names isn't the
  protection; the firewall is. adm-agent refuses clients outside ADMIN and
  VPN, so it is never an open resolver.

### adm-agent as the ADMIN and VPN resolver

- **Listens for DNS on 10.0.0.9**, adm-dns's address, taken over as a
  second address of adm-agent: ADMIN DHCP and the WireGuard clients'
  `DNS = 10.0.0.9` don't change. ADMIN clients and VPN clients (through
  the gateway, from 10.0.40.0/24) both reach it there; `allow` is
  10.0.0.0/24 and 10.0.40.0/24.
- **A peer on the Management VPN** (10.0.40.9), for outgoing DNS queries
  only. Its `AllowedIPs` lists **only the lower agents' addresses**
  (10.0.60.5, 10.0.50.1, 10.0.10.1): queries to them leave through the
  tunnel with a VPN source address. Everything else, replies to clients
  and queries to Cloudflare and Zeetim included, uses eth0. 10.0.40.0/24
  must never be in `AllowedIPs`, or replies to VPN clients would leave
  through the tunnel and be dropped.
- **Restricted peer**: a UniFi rule, placed before the VPN allow rules,
  lets 10.0.40.9 reach only port 53 on those agents and blocks the rest.
  The peer is a DNS forwarder, never a second owner.
- **Forwarders**: `dmz.`, `dev.` and `patapouf.club` to their agents
  (no fallback for `dmz.` and `dev.`, which hold only private names);
  `zeetim.com` and `insia.net` to Zeetim DNS through the gateway's Zeetim
  tunnel (traffic route moved from adm-dns to adm-agent); the rest to
  Cloudflare over TLS. Temporary overrides (`hermes.insia.net`) become
  static records.
- **Why one resolver**: clients don't follow DNS referrals, and
  WireGuard's several `DNS =` entries are fallbacks for every name, not
  one server per domain (Android and iOS can't route DNS per domain).

## Components

### 1. Caddy module `zonedns` (done)

A DNS server inside Caddy, written with `codeberg.org/miekg/dns` (v2).

- **Records come from the proxy config.** The host names of the `http`
  app's routes that fall in the agent's zones are answered with its
  address. Static records can be added.
- **Zones**: `authoritative` (unknown names get NXDOMAIN with a SOA) or
  `explicit` (unknown names are forwarded). Names above owned names get
  NODATA.
- **DNS servers**: each a name and its upstreams (UDP, TCP, DNS over
  TLS, failover between them). A server with `names` answers them and
  everything below; the most specific match wins, unless the name is
  under one of that server's `except` entries (then the next most specific
  server). Servers without names are the defaults, tried in order, and the
  fallback of a failing server unless it has `no_fallback`. An answer with
  an address in a server's `reject` networks counts as a failure. The
  answering server is logged with each query.
- **Access list and per-client rate limit**; loopback is exempt.
- **Cache**: TTL-aware LRU, **internet answers only** (default servers);
  answers from servers with names (other agents, private resolvers) are
  never cached, so a change is visible everywhere at once.
- **Sockets kept across reloads**: one socket per address while any config
  uses it, so no query is lost during a reload.
- **Counters** in process; an optional query log.

### 2. Caddy module `certwatch` (done)

Watches the certificate files (fsnotify plus a check every minute) and
reloads Caddy's saved config when their content changes. A rejected
reload is retried. Replaces the `certs-reload` path unit on pve.

### 3. Agent config, commands and web UI

Each agent's configuration has two parts. `/etc/ozone/config.yaml` holds
what provisioning owns, root's and read-only for the UI:

```yaml
name: srv
address: 10.0.10.1
# database: /var/lib/ozone/ozone.db     (the default)
certificates:
  - {name: home, cert: /certs/home/fullchain.pem, key: /certs/home/privkey.pem}
ui: {name: ozone.patapouf.club, certificate: home}     # optional; ui.listen: see README
```

Everything else is in a SQLite database, `/var/lib/ozone/ozone.db`, edited
from the web UI: the zones (the suffixes the sites are named under, and
their DNS mode), the PROXY protocol sources, the DNS settings (on/off,
listen, allow), the DNS servers, the static records (answered for their
exact name and type before anything else, filed in named groups) and the
sites. Provisioning writes the full file the way
config.yaml used to be (`deploy/agents/` has one per agent: zones, `dns`
with forwarders and upstreams, sites), then `ozone import` moves those
sections into the database and removes them from the file, keeping its
comments; forwarders and upstreams become DNS servers, and each static
record goes into a group named after its parent domain.

As in NPM, HTTPS is switched on per site by picking a certificate; a site
without one is served over plain HTTP. A certificate is a name and the
paths of its files: ozone never issues one.

What else a site can do covers every option the four NPMs use (audited
2026-12-07: 32 proxy hosts, no access lists, streams, redirection or dead
hosts): a websocket upstream, an unverified https upstream, the short
name, NPM's "Block common exploits" (its patterns, refused with 403), a
largest upload (413 past it), redirects of exact paths (`/` to `/mcp`),
and the websocket upstream's errors answered with the site's page as 404
(cdn's tunnel). NPM's advanced snippets need nothing more: Caddy streams
responses, doesn't buffer request bodies and sets no read timeout, so
`proxy_buffering off` and hour-long timeouts are its default. Left out:
NPM's "Cache assets", a proxy cache of static files, which Caddy has no
built-in equivalent of; the upstreams' own cache headers still reach the
browsers.

- `ozone check`: validate the configuration, file and database together
  (every site under one of the agent's suffixes, unique names, valid
  upstreams, DNS servers).
- `ozone apply`: validate, render and load into the local Caddy; the
  running config stays if it fails.
- `ozone status`: the agent's own checks (served certificate, DNS answer
  per site, upstream and DNS server reachability, counters).
- `ozone import`: the legacy sections of config.yaml, and `ui.passwd`,
  into an empty database.
- **Web UI** (`ozone ui`, `ozone-ui.service`): on `http://<address>:2080`
  until `config.yaml` gives it a name (`ui: {name, certificate}`), then on
  127.0.0.1:2080, published by the agent as one of its own HTTPS sites.
  Sites, zones, DNS settings, DNS servers (with a lookup through one
  server, from the agent), groups of records; certificates are shown, read-only.
  Each change runs in a database transaction: the whole configuration is
  validated (the certificate must load and cover the name) and applied
  before it commits; if the agent refuses it, nothing is committed. One
  account, in the database (argon2id), set and changed only from the
  console with `ozone passwd` (every session ends). CSRF tokens, login throttling. Never on DMZ agents,
  and reachable only from ADMIN and VPN.

### 4. Agents' runtime

- **Build**: one binary, `cmd/ozone`, built by the GitHub release
  workflow from a `v*` tag; `scripts/install.sh --systemd` installs it.
- **systemd**: `ozone run --resume` (last applied config after a reboot),
  `CAP_NET_BIND_SERVICE` for 53, 80 and 443, no root.
- **Admin API on localhost only.** No remote admin, no port 2021.

Per-agent specifics:

| Agent | Notes |
|---|---|
| adm-agent | no longer proxies DMZ admin UIs; resolver of ADMIN and VPN on 10.0.0.9; the only agent with a VPN peer |
| dmz-adm-agent | own `*.dmz` certificate; reaches DMZ apps' admin ports (Proxmox firewall); no VPN peer, no outgoing DNS: it only answers adm-agent's peer 10.0.40.9 |
| dmz-agent | `:443` with the `proxy_protocol` listener wrapper, accepted from haproxy 10.0.60.1 only; `:80` plain; no DNS |
| dev-agent | Zeetim forwarders with `no_fallback`; UniFi traffic route to Zeetim DNS targets dev-agent instead of srv-adguard |
| srv-agent | short-name redirects (`http://vault/`); AdGuard forwards `[/patapouf.club/]10.0.10.1` |

## Firewall

UniFi (zones) and Proxmox (DMZ guests):

| Rule | Why |
|---|---|
| VPN peer 10.0.40.9 (adm-agent) to 10.0.60.5, 10.0.50.1, 10.0.10.1 UDP/TCP 53: allow; to anything else: block (before the VPN allow rules) | adm-agent forwards for ADMIN and VPN, and nothing more |
| Zeetim DNS traffic route: srv-adguard and adm-dns replaced by dev-agent and adm-agent | Zeetim names for DEV, ADMIN and VPN |
| DEV to srv-agent 10.0.10.1, 53 | replaces "DEV to SERVER AdGuard: allow DNS" |
| srv-adguard 10.0.10.10 to srv-agent 53 | same zone, no rule needed |
| VPN to dmz-adm-agent 80/443 | admin UIs of DMZ apps; already covered by "VPN to DMZ" (built-in) |
| Proxmox `dmz-adm-agent`: in 80/443 from VPN, in 53 from 10.0.40.9; out to each app's admin port only | replaces the apps' `adm_npm` rules |
| Proxmox each DMZ app: in admin port from dmz-adm-agent | replaces `adm_npm` |
| delete "ADMIN adm-npm to DMZ: allow admin UIs" | ADMIN no longer reaches into the DMZ |
| to decide: delete "ADMIN to SERVER srv-npm" and "ADMIN to DMZ haproxy" | only useful if ADMIN hosts browse home or public sites; the owner browses from the VPN |
| delete "ADMIN to AdGuard", "DEV to AdGuard DNS" when unused | DNS moved to the agents |

## Certificates

| Certimate workflow | Covers | Folder | Agent |
|---|---|---|---|
| admin | `*.admin.patapouf.club` **only** | `/rpool/certs/admin` | adm-agent |
| dmz-admin (new) | `*.dmz.patapouf.club` | `/rpool/certs/dmz-admin` | dmz-adm-agent |
| dev | `*.dev`, `*.mcp.dev` | `/rpool/certs/dev` | dev-agent |
| home | `*.patapouf.club` | `/rpool/certs/home` | srv-agent |
| public | apex + public sites, no wildcard | `/rpool/certs/public` | dmz-agent |

The `*.admin` key must never be mounted in the DMZ: the admin workflow
drops `*.dmz` before dmz-adm-agent exists, and adm-agent stops serving
`*.dmz`.

## Repository

```
ozone/
  caddy/zonedns/        Caddy app: DNS for the agent's sites, DNS servers, ACL, cache
  caddy/certwatch/      Caddy app: reload on certificate changes
  caddy/agentapi/       /ozone/* checks on the local admin API
  cmd/ozone/            the agent: Caddy + modules + check/apply/status/import/ui/passwd
  internal/agentcfg/    configuration: config.yaml + database merged, validation, import
  internal/store/       the SQLite database the web UI edits (migrations, account)
  internal/render/      configuration -> Caddy JSON (golden tests)
  internal/ui/          the web UI
  deploy/               ozone.service, ozone-ui.service, config.yaml examples per agent
  scripts/              install.sh, remote.sh, staging.sh
```

Rework from v0.2.0: `internal/model` becomes the per-agent `agentcfg`;
`internal/render` takes one agent's file; `ozone check|apply|status`
replace the controller's commands. `cmd/ozonectl`, `internal/pki`,
`internal/push`, the controller's `internal/store`, `internal/web` and the
remote admin rendering are removed (they stay in git history, v0.2.0).
`internal/store` is back since, as each agent's own database.

## Tests

| Level | What |
|---|---|
| Unit | zonedns (zones, DNS server choice, except, reject, fallback, no_fallback, NXDOMAIN/NODATA, ACL, cache, EDNS, truncation); the database (migrations, read-only readers, transactions); configuration validation and import; web UI (no account until `ozone passwd`, login, CSRF, certificate coverage, DNS endpoints, groups of records, rollback); rendering (golden JSON per example agent) |
| Integration | Caddy in process: DNS over UDP and TCP, reloads under load, certwatch reloads |
| Staging in a namespace | `scripts/staging.sh` on dev-build and in CI: import, adm-agent forwarding to a lower agent; apply, DNS through the DNS servers (except, reject), HTTPS, redirects, both web UIs, reloads, renewal, restart, password recovery |
| Staging on the real network | each new agent next to its NPM on a temporary address; every name tested with `dig @agent` and `curl --resolve`, from each zone, before the switch |

### Load test (2026-12-07)

`tools/loadtest/` drives an agent from dev-build: the test agent, CT 315,
with 2 cores and 2 GiB like the NPMs, in front of an upstream on
dev-build, over HTTPS.

| Load | Result |
|---|---|
| small requests, 1 client | 3,900 req/s, p50 0.26 ms, p99 0.38 ms |
| small requests, 64 clients | 30,000 req/s, p99 7.5 ms |
| 1,024 clients at once | 20,000 req/s, no error |
| a new TLS connection per request | 5,300 req/s |
| slow upstream (50 ms), 512 in flight | 9,800 req/s, p50 51 ms: no queueing |
| speed test, 6 parallel downloads / uploads | 29 / 28 Gbit/s |
| DNS: a site's name, a record, a cached name | 220,000 queries/s, p99 0.75 ms |
| DNS: a name forwarded to a server with names (never cached) | as fast as that server: 7,900/s to ZEETIM-DNS |

Both cores are saturated at these rates, so the network, not the agent,
is the limit at 1 or 2.5 Gbit/s. Following the live log (the Requests
page open) costs about a tenth of the request rate, only while it is open.

What the test changed:

- **Connections to upstreams are kept and reused** (1,024 idle per
  upstream, from Caddy's 32). Past 256 clients every request opened and
  closed one, 28,000 sockets sat in TIME_WAIT and requests failed with
  502.
- **The access log is no longer encoded as JSON and parsed back**: a
  Caddy log encoder files each request in the UI's ring directly. It was
  a fifth of the CPU; now the rate is a quarter higher.
- **The admin API's request log is kept to warnings**: the UI's checks
  and log follower no longer fill the journal.
- **The DNS rate limit per client is a setting** (Settings > DNS, 200 a
  second by default, empty for none): an agent forwarding a whole zone
  to another is one client to it.

## Migration, phase by phase

Each phase ends with every site and name tested from every zone, and can
be rolled back by swapping the addresses back.

| Phase | Work | Exit criteria |
|---|---|---|
| 0. Build | modules, tests, release (done); rework to self-contained agents | all tests green; staging run green |
| 1. Audit (done 2026-12-07) | list every site of the four NPMs and the features each uses (access lists, auth, paths, headers, upload limits) | each site maps to the configuration, or ozone gains the missing feature |
| 2. srv-agent | new CT on a temporary IP; import srv-npm's sites; test; swap addresses; AdGuard `[/patapouf.club/]10.0.10.1`; SERVER DHCP DNS to 10.0.10.1 | USER and SERVER resolve and reach home sites; AdGuard holds no names |
| 3. dev-agent | same, with Zeetim forwarders and DEV DHCP DNS to 10.0.50.1; move the Zeetim DNS traffic route to dev-agent; remove AdGuard's DEV profile | DEV resolves dev, home, public and Zeetim |
| 4. adm-agent | takes adm-npm's `*.admin` sites, then adm-dns's address 10.0.0.9 with its VPN peer, restriction rule and forwarders; retire adm-dns | ADMIN and VPN resolve everything; nothing below sees admin names |
| 5. dmz-adm-agent | new CT 10.0.60.5, `*.dmz` certificate, Proxmox rules; adm-agent forwards `dmz.`; delete "ADMIN adm-npm to DMZ" | DMZ admin UIs reachable from VPN only |
| 6. dmz-agent | dmz-npm's public sites behind haproxy, PROXY v2 | external checks, client IPs logged, cdn websocket works |
| 7. Cleanup | delete the NPMs, AdGuard's leftover rules, `certs-reload` on pve; update `docs/` | `docs/` describes ozone; old containers backed up for a month |

The public side moves last: by then the tool has run for weeks on the
internal zones.

## Decisions to confirm

1. ~~dmz-adm-agent's address~~: 10.0.60.5 (2026-12-08).
2. Whether ADMIN keeps "ADMIN to SERVER srv-npm" and "ADMIN to DMZ
   haproxy" (only needed if ADMIN hosts browse home or public sites).

## Changes from the first plan

- **No controller.** The first plan had `ozonectl` holding `sites.yaml`,
  enrolling agents with a private CA and pushing configs over mTLS on port
  2021. Each agent now owns its file; nothing reaches an agent from
  another zone except DNS questions. Built and released as v0.2.0, then
  dropped.
- **adm-agent is the resolver of ADMIN and VPN**, reaching the lower
  agents through a restricted VPN peer; adm-dns is retired and its address
  moves to adm-agent.
- **DMZ admin UIs move to dmz-adm-agent** in the DMZ, instead of adm-agent
  proxying into the DMZ.
- **Cache for internet answers only.**
- **The web UI's data is in a database** (2026-12-04): config.yaml keeps
  the agent's identity and certificate paths, which provisioning owns;
  everything else, account included, is edited from the UI. Forwarders
  and default upstreams became DNS servers.

## Risks

| Risk | Mitigation |
|---|---|
| A DNS bug in zonedns breaks resolution for a zone | the agent keeps its last good config; DHCP hands out the gateway as a second DNS server; staging before each switch |
| adm-agent's VPN peer is misused (adm-agent compromised) | the peer is limited to port 53 on the agents by a rule placed before the VPN allow rules |
| An agent is down | its names fail for everyone forwarding to it; private zones answer SERVFAIL rather than leaking to Cloudflare |
| A Caddy or miekg/dns upgrade breaks a module | pinned versions; integration and staging tests on each upgrade |
| A site needs an NPM feature ozone lacks | the phase 1 audit, before any migration |
