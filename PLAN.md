# Plan: ozone, a reverse proxy and DNS per zone, built on Caddy

Status: phase 0 (build) started 2026-11-27. This file is the reference copy of the plan.

## Goal

Replace the four Nginx Proxy Managers and the internal DNS records with one
tool where **declaring a site also declares its DNS name**. Each trust zone
keeps its own reverse proxy and its own DNS. AdGuard stays only as a filter
for USER and holds no names.

What this removes:

- the home-name list in AdGuard and in adm-dns;
- the `*.dev`, `*.admin` and `*.dmz` rules in AdGuard;
- adm-dns (Unbound) as a separate container;
- the AdGuard DEV profile and the "srv-adguard to Zeetim DNS" traffic route;
- NPM's hand-written nginx files and its token-handling quirks.

What stays as it is:

- **Certimate** issues every certificate and holds the only Cloudflare
  token. The agents read the certificate files, read-only.
- **dmz-haproxy** stays the internet entry point.
- **Cloudflare** holds the public zone.
- The zone boundaries and the UniFi and Proxmox firewalls stay. A few DNS
  and admin-API rules are added.

## Target architecture

```
                         ozone controller (ADMIN, web UI)
                         source of truth: sites.yaml
                         pushes config over mTLS, never receives connections from other zones
                    .-------------------+--------------------+------------------.
                    v                   v                    v                  v
             adm-agent 10.0.0.4   dev-agent 10.0.50.1   srv-agent 10.0.10.1   dmz-agent 10.0.60.2
             proxy + DNS          proxy + DNS           proxy + DNS           proxy only
             *.admin, *.dmz       *.dev                 home names            public sites
```

adm-agent also serves the DMZ apps' admin UIs (`*.dmz`), so administering a
public site never goes through a network users or the internet can reach.
dmz-agent stays as small as possible: public sites only, no DNS.

Each agent is **one Caddy binary** with ozone's modules compiled in. It
takes over the address of the NPM it replaces, so certificates, firewall
rules and haproxy don't change.

### DNS: who answers what

The rule is by suffix, the most specific suffix wins, and each resolver
sends each suffix straight to its owner:

| Network | DNS handed out by DHCP | Answers itself | Forwards |
|---|---|---|---|
| USER | AdGuard 10.0.10.10 (filtering only) | nothing | `patapouf.club` to srv-agent, rest to Cloudflare |
| SERVER | srv-agent 10.0.10.1 | home names | rest to Cloudflare |
| DEV | dev-agent 10.0.50.1 | `*.dev.patapouf.club` | `patapouf.club` to srv-agent; `zeetim.com`, `insia.net` to Zeetim DNS; rest to Cloudflare |
| ADMIN, VPN | adm-agent 10.0.0.4 | `*.admin`, `*.dmz` | `dev.patapouf.club` to dev-agent; `patapouf.club` to srv-agent; rest to Cloudflare |
| DMZ, IOT, GUEST, TEST, ISP | gateway | nothing | public only |

How each agent answers:

- **Names for its own sites**: it answers with its own address, which is
  where the sites are served.
- **Names under a zone it owns but without a site**: NXDOMAIN, so typos
  fail fast instead of leaking to Cloudflare.
- **Names under `patapouf.club` that srv-agent doesn't own**: srv-agent
  asks Cloudflare, so public sites come back with the WAN IP and NAT
  loopback takes them to haproxy.
- **Everything else**: forwarded to the configured upstream.

That gives this visibility:

| Asker | Sees |
|---|---|
| USER, SERVER | home + public |
| DEV | dev + home + public + Zeetim |
| ADMIN, VPN | admin + dmz + dev + home + public |

- **Admin names (`*.admin`, `*.dmz`) exist only inside adm-agent.** No
  other agent or resolver knows them, so a compromised SERVER or DEV can't
  leak or hijack them.
- **DNS queries only flow towards less trusted zones**: ADMIN to DEV to
  SERVER, then the internet.

## Components

### 1. Caddy module `zonedns` (a Caddy app)

A DNS server inside Caddy, written with `codeberg.org/miekg/dns` (v2).

- **Listeners**: UDP and TCP on port 53, opened through Caddy's
  `NetworkAddress.Listen`, so a config reload keeps the sockets and DNS
  never stops during a reload.
- **Records come from the proxy config itself.** At provisioning, the app
  reads the host names of the Caddy `http` app's routes that match its
  `zones`, and answers them with `answer_ipv4`. A site added to the proxy
  is therefore in DNS by construction. Extra static records (e.g. the gateway
  or the Proxmox host) can be listed in `records`.
- **Zones**: the suffixes the agent is authoritative for. Owned names
  without a site get NXDOMAIN, with a proper SOA record in the authority
  section, so negative answers are cached correctly.
- **Forwarders**: a list of `suffix -> upstreams`, longest match first, plus
  a default upstream.
  - Upstream types: plain DNS (`udp`/`tcp`) and DNS over TLS.
  - Several upstreams per forwarder, with failover. A forwarder that doesn't
    answer within its timeout fails over to the next upstream, then to the
    default, so a lower agent being down only loses its own names.
  - `no_fallback` on a forwarder stops that last step, for private
    suffixes (Zeetim's) that must never be asked of a public resolver.
- **Access control**: a list of allowed source networks per listener. Any
  other client is refused, so it's never an open resolver. Plus a per-client
  rate limit.
- **Cache**: a small LRU cache that respects TTLs, for forwarded answers only.
- **DNSSEC**: the DO and AD bits are passed through. Validation stays with
  the upstream (Cloudflare and Quad9 validate).
- **Observability**:
  - in-process counters (queries by result, upstream failures), no
    Prometheus; the controller reads them through the agent and shows them
    on its status page;
  - an optional query log in Caddy's structured log, off by default.

Example of the app's config (the controller generates it, nobody writes it
by hand):

```json
"zonedns": {
  "listen": ["udp/10.0.10.1:53", "tcp/10.0.10.1:53"],
  "allow": ["10.0.10.0/24", "10.0.50.1/32", "10.0.0.4/32", "10.0.10.10/32"],
  "zones": [{"name": "patapouf.club", "mode": "explicit"}],
  "answer_ipv4": "10.0.10.1",
  "records": [],
  "forwarders": [],
  "default_upstreams": [{"proto": "tls", "addr": "1.1.1.1:853", "server_name": "cloudflare-dns.com"},
                        {"proto": "tls", "addr": "9.9.9.9:853", "server_name": "dns.quad9.net"}]
}
```

- **`mode: explicit`**, used by srv-agent: it answers only its own
  site names, and forwards every other name under the zone to the upstream
  (that's how public sites keep resolving).
- **`mode: authoritative`** (the default), used by dev-agent and adm-agent: any
  name under the zone without a site gets NXDOMAIN.

### 2. Caddy module `certwatch` (a small Caddy app)

- **Watches** the certificate files mounted at `/certs`, using `fsnotify`
  on their directories plus a check every minute in case an event is
  missed. Only a change of content counts (files are hashed), and a
  renewal writing several files reloads once (5 s debounce).
- **Reloads** the config Caddy autosaved (the one `--resume` starts from)
  with a forced reload, so the tls app reads the new files. A rejected
  reload leaves the running config in place and is retried at the next
  check.
- **Why not Caddy's own ACME:** Caddy could renew certificates itself, but
  the token would then sit in every agent. Certimate stays the only issuer.
- **Effect on pve:** the `certs-reload` path unit and script go away.

### 3. Agents (one per zone)

- **Build**: one binary per release, `cmd/ozone` (plain `go build`, no
  xcaddy), built by the GitHub release workflow from a `v*` tag. The same binary runs in every zone; only the config
  differs.
- **Runtime**:
  - a systemd unit running `caddy run --resume`, so after a reboot or
    restart the agent runs on its last good config even if the controller
    is down;
  - `AmbientCapabilities=CAP_NET_BIND_SERVICE` for ports 53, 80 and 443, so
    Caddy doesn't run as root.
- **Admin API**:
  - Caddy's remote admin endpoint on port 2021, mTLS only, accepting just
    the controller's client certificate and limited to `/load` and
    `/config`;
  - the local admin endpoint stays on `localhost`.
- **Rejected configs**: a bad config is refused by Caddy, so the agent
  keeps serving the previous one, proxy and DNS included.

Per-zone specifics:

| Agent | HTTP | DNS | Notes |
|---|---|---|---|
| adm-agent | infrastructure UIs (pve, unifi, warpgate, BMC, certs, zones) and the DMZ apps' admin UIs | `admin.patapouf.club`, `dmz.patapouf.club`, authoritative; forwarders to dev-agent and srv-agent; default upstream Cloudflare/Quad9 over TLS | replaces adm-npm and adm-dns; reaches the DMZ admin ports through the existing rule "ADMIN adm-npm to DMZ: allow admin UIs" (same address 10.0.0.4) |
| dev-agent | dev services | `dev.patapouf.club`, authoritative; forwarders to srv-agent and Zeetim (192.168.200.19, later .20); default upstream Cloudflare | DEV is already routed through the Zeetim tunnel |
| srv-agent | home services; short-name redirect (`http://vault/`) | home names, explicit mode; default upstream Cloudflare | AdGuard forwards `patapouf.club` here |
| dmz-agent | public sites | none (`zonedns` not configured) | `:443` with Caddy's `proxy_protocol` listener wrapper (haproxy sends PROXY v2), `:80` plain |

### 4. Controller

A Go service in its own container in ADMIN (`adm-ozonectl`). Its web UI is
published by adm-agent as `zones.admin.patapouf.club`.

- **Source of truth**: one file, `sites.yaml`, that you can read, diff and
  back up. The UI edits it and every change is committed to a local git
  repository, so there's a history and an easy undo.
- **Data model**: `deploy/sites.example.yaml` is the reference, and
  `internal/model` parses it strictly (unknown fields are errors). In
  short:
  - `zones`: name, owning agent, suffixes, `dns` mode (`authoritative`,
    `explicit` or `none`);
  - `agents`: address, admin API URL, certificate directory, optional
    `proxy_protocol` sources, and a `dns` section (allowed clients,
    `forward_zones` it may see, extra forwarders, upstreams, static
    records);
  - `sites`: name, zone, upstream, plus `tls_insecure_upstream`,
    `websocket_upstream` and `short_name`.

- **Validation before any push**:
  - each name must end with one of its zone's suffixes, and belong to the
    most specific zone that matches (`x.dev.patapouf.club` can't be a
    home site);
  - home and public sites share `patapouf.club`, so a name can't be both;
  - names must be unique;
  - upstreams must be reachable from the agent (a TCP check through the
    agent itself, via a tiny endpoint in `zonedns`).
- **Rendering**: for each agent, it builds the full Caddy JSON:
  - the `http` app, with routes, websockets and short-name redirects;
  - the `tls` app, loading `/certs/fullchain.pem` and `privkey.pem`;
  - `zonedns`, with zones, forwarders and access lists;
  - `certwatch`.

  Golden-file tests pin the output.
- **Push**: a `POST /load` with the rendered config to each changed agent,
  over mTLS. The agent applies it atomically or rejects it, and the
  controller shows the result per agent.
- **Trust**: a private CA on the controller; each agent is enrolled once
  with an intermediate CA limited to its own address, which signs its
  admin endpoint certificate. The agents pin the controller's client
  certificate (`ozonectl ca init`, `ozonectl enroll`, `ozonectl push`).
- **Status page**: per agent and site, through each agent's admin
  endpoint (no other port needed):
  - whether the agent runs the rendered config, or has changes pending;
  - the certificate it actually serves for each name, and its expiry;
  - a DNS self-test: each site's name asked of its own agent and of every
    agent that forwards its zone;
  - whether the agent can open TCP to each upstream;
  - DNS counters.
- **Outside-world checklist** for public sites: the controller can't touch
  Cloudflare or Certimate (their tokens stay out of it). It shows what's
  missing instead: "cafard.patapouf.club: no public DNS record",
  "certificate doesn't cover x".
- **Auth**:
  - the UI is reachable only from ADMIN and VPN, through adm-agent;
  - one local account, with an argon2 password hash and an HTTP-only
    session cookie;
  - optionally SSO through warpgate later.

## Firewall changes

| Rule | Why |
|---|---|
| adm-ozonectl to agents TCP 2021 (UniFi: ADMIN to SERVER 10.0.10.1, DEV 10.0.50.1, DMZ 10.0.60.2; Proxmox: `401.fw` allow 2021 from the controller alias) | config push, from ADMIN towards less trusted zones |
| adm-agent to dev-agent and srv-agent UDP/TCP 53 | DNS forwarders |
| unchanged: "ADMIN adm-npm to DMZ: allow admin UIs" and the apps' `adm_npm` Proxmox rules | adm-agent keeps 10.0.0.4 and keeps proxying the DMZ admin UIs |
| dev-agent to srv-agent UDP/TCP 53 | replaces "DEV to SERVER AdGuard: allow DNS" |
| delete: ADMIN to AdGuard, DEV to AdGuard DNS | no longer used |

## Repository

Repository `ozone` (github.com/nebuloss/ozone), checked on dev-build with
`scripts/remote.sh`; GitHub Actions run the same checks on every push and
build the release archives from a tag, like the other projects.

```
ozone/
  caddy/zonedns/        Caddy app: DNS server, records from http routes, forwarders, ACL, cache
  caddy/certwatch/      Caddy app: reload on /certs changes
  cmd/ozone/            agent binary: Caddy with the modules compiled in
  cmd/ozonectl/         controller binary
  internal/model/       sites.yaml types and validation
  internal/render/      sites -> Caddy JSON per agent (golden tests)
  internal/push/        mTLS client for Caddy's admin API
  internal/web/         UI: server-rendered HTML (html/template + htmx), no Node build
  deploy/               systemd units, example sites.yaml
  scripts/install.sh    download a release, verify it, install (and --systemd)
  scripts/remote.sh     rsync to dev-build, build, vet, test
  .github/workflows/    CI on push; release archives on a v* tag
  docs/
```

- **Go**: the version Caddy currently requires.
- **Dependencies**: Caddy v2, `codeberg.org/miekg/dns`, `fsnotify`, a YAML library and
  `go-git` (or shelling out to `git`) for the history.

## Tests

| Level | What |
|---|---|
| Unit | `zonedns`: suffix matching (longest wins), explicit vs authoritative mode, NXDOMAIN with SOA, ACL refusal, failover between upstreams, cache TTLs, records derived from Caddy host matchers |
| Unit | controller: validation rules, rendering (golden JSON per agent), diffing (push only changed agents) |
| Integration | a test starts Caddy with the modules in-process, loads a rendered config, then checks DNS answers with real DNS clients and HTTP routing with an `httptest` backend, including a reload under load (no dropped DNS queries) |
| Staging in a namespace | `scripts/staging.sh`, on dev-build and in CI: controller and agent with the real binaries in a private network namespace; enrollment, DNS (UDP, TCP), HTTPS, redirects, pushes, DNS during reloads, certificate renewal, restart, web UI |
| Staging on the real network | each new agent runs next to its NPM on a temporary address. Every name is tested with `dig @agent` and `curl --resolve`, from each zone, before the switch |

## Migration, phase by phase

Each phase ends with every site and name tested from every zone, and can be
rolled back by swapping the addresses back.

| Phase | Work | Exit criteria |
|---|---|---|
| 0. Build | modules, controller, tests, release binary on dev-build | all tests green; a staging agent on dev-build serves a test zone |
| 1. Controller + srv-agent | create `adm-ozonectl`; create `srv-agent` (new CT, temporary IP); import srv-npm's sites; test | home sites and DNS identical to today when queried on the temporary IP |
| 1b. Switch SERVER | swap addresses (srv-agent takes 10.0.10.1, srv-npm parked); AdGuard upstream `[/patapouf.club/]10.0.10.1`; SERVER DHCP DNS to 10.0.10.1; remove the home-name rule from AdGuard | USER and SERVER tests pass; AdGuard holds no names |
| 2. dev-agent | same, with dev-npm's sites, the Zeetim forwarder and DEV DHCP DNS to 10.0.50.1; remove AdGuard's DEV profile and the Zeetim traffic route | DEV resolves dev, home, public and Zeetim; USER and SERVER don't see dev |
| 3. adm-agent | same as phase 1, with adm-npm's sites (`*.admin` and `*.dmz`); ADMIN and VPN DHCP DNS to 10.0.0.4; update the WireGuard clients' `DNS =`; retire adm-dns | ADMIN and VPN see everything; no other zone sees admin or dmz |
| 4. dmz-agent | same, with dmz-npm's public sites, behind haproxy with PROXY v2; Proxmox firewall `401.fw` unchanged (same address) | external checks from several countries, client IP logged correctly, cdn websocket works |
| 5. Cleanup | delete the four NPM containers, adm-dns, AdGuard's leftover rules, `certs-reload` on pve; update the docs | `docs/` describes ozone; backups of the old containers kept a month |

Migrating the DMZ public side last limits the risk: by then the tool has run
for weeks on the internal zones.

## Certificates

| Certimate workflow | Covers | Folder | Agent |
|---|---|---|---|
| admin | `*.admin.patapouf.club`, `*.dmz.patapouf.club` | `/rpool/certs/admin` | adm-agent |
| dev | `*.dev`, `*.mcp.dev` | `/rpool/certs/dev` | dev-agent |
| home | `*.patapouf.club` | `/rpool/certs/home` | srv-agent |
| public | apex + public sites, no wildcard | `/rpool/certs/public` | dmz-agent |

## Decisions to confirm

1. **adm-agent DNS address**: serve DNS on 10.0.0.4 (one address, but the
   WireGuard clients' `DNS =` changes once), or give adm-agent a second
   address 10.0.0.9 so clients don't change.
2. **Controller placement**: its own container (recommended, restarts
   independently of the admin proxy) or inside adm-agent.
3. **AdGuard for USER**: it forwards `patapouf.club` to srv-agent; is
   filtering for USER enough, or should SERVER also be filtered?
4. **Short names in DEV and ADMIN**: search domains `dev.patapouf.club` and
   `admin.patapouf.club` on those networks (UniFi accepts one per network),
   or leave them as `patapouf.club`.

## Risks

| Risk | Mitigation |
|---|---|
| A DNS bug in `zonedns` breaks name resolution for a whole zone | the agent keeps its last good config; DHCP hands out the gateway as a second DNS server; a staging run before each switch |
| Caddy's admin API exposed on the network | mTLS with the controller's certificate only, a firewall rule limited to the controller, and the local endpoint on localhost |
| Controller down | agents keep running on their last config (`--resume`); the controller is only needed for changes |
| A Caddy upgrade breaks the module | pinned Caddy version, the integration tests run on each upgrade, rebuild with `xcaddy` |
| Divergence between `sites.yaml` and an agent | the status page compares each agent's running config with the rendered one, and a push fixes it |
