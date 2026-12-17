# Decisions

Every deviation from PLAN.md, and every choice the plan leaves open, with
the reason. Newest first.

## 2026-12-17: health checks, and an MCP endpoint

- **A change keeps what works.** Each site may list health checks
  (`GET path`, a status or "below 500"). A change runs them on the
  running agent first, applies, then runs again those that passed; one
  that fails undoes the change (the agent reloaded from the database,
  the transaction rolled back). Taken from CaddyUI's "expectations".
- **Only regressions undo a change.** A check failing already (an
  upstream VM off) must not freeze every other edit; the status shows it.
  A new or renamed site's checks have no "before", so they don't hold its
  own creation back either: they guard the changes after it.
- **Called health checks, not checks:** the API's `checks` are already
  the status results on a site's page.
- **Probed from the UI's process, straight to the agent's address**, not
  through the admin API: it is the request a client makes, minus DNS
  (which the status checks apart). No redirect is followed and the
  certificate isn't verified: a 301 or an expired certificate is the
  site's answer, checked elsewhere. 5 s per check, 8 at a time, at most
  10 per site, so a change waits seconds at worst.
- **MCP inside the UI, not a separate binary.** `POST /api/mcp` speaks
  Streamable HTTP with JSON answers and no session: an MCP client needs
  only the URL and a token, nothing installed. Each tool is dispatched
  to the API's own handler with the caller's token, so scopes, validation,
  health checks and the change log are the API's, not reimplemented.
  Tools a token's scope can't use aren't listed. Sessions (cookies) are
  refused there: a browser has no reason to call it, and an Origin from
  another host is refused.
- **`update_site` merges**: the agent gives the fields to change, the
  rest is read first, so an agent can't drop aliases or checks by
  leaving them out.

## 2026-12-11: API tokens

- **Scripts and agents get tokens, not the password.** The UI's API was
  only usable with the account's password: a login, a cookie and a CSRF
  token, rate-limited, ended by `ozone passwd`, logged as the one user. A
  token is a bearer secret with a scope, revocable alone, and its changes
  are logged under its name.
- **Three scopes, by what is changed:** `read` (every GET), `sites`
  (also changes under `/api/sites`), `full` (everything the API changes).
  Finer rules (per zone, per site) would need a rule language for little
  gain: one person runs these agents.
- **Tokens never manage tokens, nor sign out or follow events:** those
  stay with a person signed in, so a leaked token can't make itself a
  successor.
- **Stored as SHA-256, not argon2.** The secret is 32 random bytes:
  nothing to guess, so a slow hash adds nothing but load on every call.
  The first characters are kept apart, to tell tokens apart in the list.
- **No CSRF for tokens:** CSRF exists because a browser sends cookies by
  itself; a cross-site page can't set an Authorization header.
- **Last use is written at most once a minute per token**, through the
  UI's own-write path, so a busy script doesn't rewrite the database (and
  wake the file watch) on every call.
- **Managed from Settings, and from `ozone token` on the agent.** The
  CLI is for a script or an agent with a root shell there, which needs a
  token and has no business knowing the UI's password: whoever has root
  on the agent could set the password anyway (`ozone passwd`). The secret
  is printed alone on stdout, for `T=$(ozone token add ...)`.

## 2026-12-08: a request's detail and its link

- **The live log keeps the headers and the DNS answer, never a body.**
  An HTTP entry keeps the request's and the response's headers (from
  Caddy's own access log fields: the request it logs and its
  `resp_headers`, read as objects, not encoded), the request body's size
  (`bytes_read`), and the upstream reverse_proxy used, its status and its
  latency to headers, read from the request's replacer when the entry is
  written. A DNS entry keeps the answer section as sent (after packing, so
  a truncated UDP answer shows as truncated), its records' name, type, TTL
  and value. The DNS server that answered was already logged; which of
  its upstreams answered isn't known where the entry is made, and isn't
  kept. Bodies are not kept: they would cost more memory than everything
  else together, and carry what the masking below keeps out.
- **Credentials are masked before they are stored**, not when shown:
  `Authorization`, `Proxy-Authorization`, `Cookie`, `Set-Cookie`, and any
  header whose name contains `token`, `secret`, `api-key`, `apikey`,
  `api_key` or `password` (case aside) keep their name, with `•••` for
  value. Nothing in the agent's memory, the admin API or the UI then holds
  them. The query string is kept as it is, as before (it is the URI).
- **Capped, so the 5000-entry ring stays bounded.** Headers: 2 KiB of
  text and 32 lines each way, a value cut at 1 KiB (ending with `…`), a
  line that doesn't fit skipped and counted; copied into one string per
  side, so an entry holds nothing of the request's own memory. Answers: 20
  records, 2 KiB of text, a value cut at 256 bytes. Worst case about 6 KiB
  per HTTP entry and 3.5 KiB per DNS entry, ~31 MiB for a full ring of
  capped entries; a typical request (a dozen headers each way) is ~2 KiB,
  ~10 MiB for 5000, a typical query a few hundred bytes. The agent's
  `GOMEMLIMIT` (256 MiB) leaves room for it.
- **Lists stay light.** `/ozone/logs` and `/api/logs` return the same
  fields as before, plus `id`; the detail is only in
  `GET /ozone/logs/{id}` and `GET /api/logs/{id}` (signed in, like every
  call), 404 once the agent no longer holds the entry, with a message
  saying why.
- **An entry's id is its Seq encrypted with AES-128** under a key drawn
  at the agent's start, base64url (22 characters). It looks random and
  can't be guessed without the key, is unique by construction (AES is a
  permutation; Seq never repeats in a process), and decrypts back to the
  Seq, so a lookup by id is an index into the ring: no map from ids to
  entries to keep in step with it. A new key at each start makes the ids
  of a previous run unknown, as their entries are. `seq` still orders and
  pages.
- **A request's address is `/logs/r/<id>`** (`/sites/<name>/logs/r/<id>`
  from a site's page), the dialog over the Requests page rather than a
  page of its own: the list stays mounted (the app keys a page by its
  path less `/r/<id>`), so closing it returns to the list as it was.
  Opened from the list, closing is Back; opened from a link, it goes to
  the Requests page. A link opened signed out shows the login page at
  that address, and the request once signed in: the app already kept the
  address through the login.

## 2026-12-08: status asks, memory limits

- **A DNS server's upstreams are asked a real query**, each on its own
  and over its own protocol (`/ozone/lookup?server=S&upstream=udp://…`,
  zonedns's `LookupUpstream`), instead of opening a TCP connection: that
  reported a UDP-only server as down and one refusing the agent as fine.
  The question is the SOA of the server's first name (a server for private
  names may refuse others) or, for a default, the root's NS. NOERROR and
  NXDOMAIN pass; SERVFAIL and REFUSED, which make the agent move on, fail.
  The upstreams' health (which orders real queries) is left alone.
- **Status also checks the database** (opened read-only at this build's
  schema, `PRAGMA quick_check`), **the web UI** (`/api/session` where it
  listens; not checked without a `ui` section) **and certwatch** (its last
  reload, and the error keeping a renewal from being served, kept in the
  process since a reload that works replaces the app). The first two run
  even when the agent is down.
- **`GOMEMLIMIT` is set by the services**, 256MiB for the agent and 96MiB
  for the UI, overridable in `/etc/conf.d` or a systemd drop-in. Caddy's
  `run` already sets one through automemlimit, but to 90% of the
  container's cgroup limit (the host's memory when it can't read one),
  for the agent alone: with the UI in the same 512 MiB container, the two
  could together aim past it. Setting the variable makes automemlimit
  step aside. A ratio (`AUTOMEMLIMIT`) would follow the container's size,
  but only for the agent: `ozone ui` isn't Caddy's `run` and has no
  automemlimit.

## 2026-12-08: hardening: placeholders, missing certificates, changes, logins, backups

- **No brace in any value rendered into the Caddy config.** Caddy replaces
  placeholders in a static response's headers (a redirect's `Location`),
  host and path matchers, an upstream's dial address and a certificate's
  file names: a redirect to `/x{file./etc/ozone/ozone.db}` would have sent
  the file. Validation refuses `{` and `}` in redirect paths and targets,
  upstreams, names, aliases, certificate paths, `admin_listen` and every
  DNS value (zonedns doesn't replace them; refused all the same, one rule).
- **A certificate whose files don't load is left out, not fatal.** Caddy
  refuses a whole config when one `load_files` pair fails, and at start
  that meant an agent exiting every 2 s with no DNS (`run --resume` on an
  autosave naming the file). Apply, the UI and status render without such
  certificates (`render.AgentWithout`), checked as Caddy reads them, as the
  process's user.
- **Their sites are left out of HTTPS, not served over HTTP.** Plain HTTP
  would put the UI's login and every cookie on the network in clear, and
  quietly: nobody notices a site that still answers. HTTP keeps redirecting
  them (so their names stay in zonedns, which answers the http app's
  hosts, and nothing caches an NXDOMAIN), the handshake fails, status and
  the UI report the certificate and each site. Restoring the files needs an
  `ozone apply`: certwatch reloads the autosave, which no longer names them.
- **At start, the autosave is repaired, not replaced.** `ozone prestart`
  (ExecStartPre / start_pre, as the agent's user) drops the pairs that
  don't load from the autosave and nothing else; `apply` after the start
  renders afresh as before. Rendering afresh before the start was the
  alternative, rejected: it trades the last config Caddy accepted for one it
  never saw (a render it refuses would be a crash loop again), and it
  needs config.yaml and the database readable at boot. A removed pair's TLS
  policies stay, so its names fail the handshake rather than fall back.
- **A UI change runs to its end without its client.** Its context was the
  request's: a client leaving during the apply cancelled the transaction
  (database/sql rolls back on a cancelled context) while Caddy might have
  loaded the change. The change now runs under `context.WithoutCancel`
  with its own 2-minute bound. An apply that fails without an HTTP answer
  from Caddy (timeout, cut connection) rolls back, then the database's
  configuration is applied again; `ApplyConfig` reads the running config
  first and loads only when it differs. `/api/apply` takes the same lock.
- **Login attempts in progress count as failures**, under the same lock as
  the lockout check, so parallel attempts can't get more than 5 passwords
  checked; and every client together gets 20 attempts a minute, against
  many addresses each under 5. The cost: a flood of attempts can keep the
  owner out for that minute too.
- **Backups.** Before migrating, the database is copied as
  `<db>.pre-v<new schema>` (`VACUUM INTO`, 0600, the last three kept; a
  copy already there from a failed attempt is kept, it holds the data from
  before). `ozone backup [file]` makes a copy any time. `install.sh` keeps
  the replaced binary as `ozone.prev` and restarts nothing when the binary
  and the units are byte for byte the same (the builds are reproducible).

## 2026-12-08: site aliases replace the short-name switch

- **A site has a list of aliases, each redirected to its name**, the
  owner's request: the switch answered one name (the first label, over
  HTTP) where old or alternative names need the same. Redirect, not
  serve: one canonical name per site, for its cookies and links.
- **Two kinds, told apart by the dot.** A single label is answered over
  plain HTTP only (no certificate covers it) and needs no record: clients
  get there through the search domain. A full name must be under one of
  the agent's zones; it gets its DNS record (zonedns answers the http
  app's hosts) and, on an HTTPS site, is answered over HTTPS with the
  site's certificate, which must cover it (refused on save otherwise,
  checked by `ozone status`).
- **Over plain HTTP an alias goes straight to the site's scheme**: one
  redirect, not two.
- **Migration 007 turns `short_name` into the first label's alias** and
  drops the column; `ozone import` does the same for `short_name: true`.

## 2026-12-08: Alpine (OpenRC), and an 8-character password minimum

- **`install.sh --openrc`** installs `deploy/openrc/ozone` and `ozone-ui`
  for Alpine, the owner's choice for the agents' containers (lighter, and
  built with the community-scripts installer like the other guests). The
  binary needs nothing: it is static. Each systemd setting has its
  OpenRC counterpart: `capabilities=^cap_net_bind_service` for
  `AmbientCapabilities`, `start_pre` for the non-local bind sysctl,
  `start_post` retrying `ozone apply` until the admin API answers (no
  sd_notify readiness here), `--cert-group` as group membership (OpenRC
  starts services with the user's groups), Caddy's stderr to syslog. The
  systemd sandboxing (ProtectSystem and the rest) has no OpenRC
  equivalent; the container is the boundary there.
- **The open-file limit is the container's hard limit** (`ulimit -Hn`):
  OpenRC refuses to raise it past that, where systemd silently capped
  LimitNOFILE=1048576 to the same 524288 on pve.
- **All five agents were rebuilt on Alpine 3.24** the same day, with the
  community-scripts installer, keeping their CT IDs, MACs and addresses
  (UniFi reservations and the MAC-based Zeetim route follow). Each switch
  copied config.yaml and the database, then gave the new container the old
  one's NIC (about 9 s), with an automatic rollback if `ozone status` showed
  a new problem. adm-agent's extras became OpenRC services: Alpine's own
  `wg-quick.vpn` for the peer, and `adm-dns-address` for 10.0.0.9.
- **The web UI's password minimum is 8 characters, not 12**, the owner's
  call: the account is reached only from the zone's admin networks, and
  the owner sets the passwords.

## 2026-12-08: migration finished (phases 4 to 7)

All five agents run v0.5.1 and every NPM is gone. Deployed names follow
`<zone>-ozone` and take the replaced container's ID: srv-ozone (CT 201,
10.0.10.1), dev-ozone (CT 305, 10.0.50.1), adm-ozone (CT 102, 10.0.0.4 and
10.0.0.9), dmz-ozone (CT 401, 10.0.60.2), and the new dmz-adm-ozone (CT 410,
10.0.60.5). The replaced containers were backed up with vzdump on pve
before being deleted.

- **adm-agent's VPN peer is 10.0.40.9, not 10.0.40.2**: .2 already
  belonged to a client ("sweet"). Every allow list and rule names .9.
- **The peer's tunnel is `wg-quick@vpn` in adm-agent**, with `AllowedIPs`
  the three agent addresses alone (10.0.10.1, 10.0.50.1, 10.0.60.5). The
  endpoint is the gateway's ADMIN address (10.0.0.254:51842). pve loads
  the wireguard module at boot (`/etc/modules-load.d/wireguard.conf`).
  The UniFi rules allow the peer port 53 on those three addresses, and
  block it to every other zone, ahead of the VPN allow rules.
- **adm-agent's second address 10.0.0.9 is a systemd unit**
  (`adm-dns-address.service`, before `ozone.service`): Proxmox owns the
  container's `/etc/network/interfaces` and has no second-address option.
- **dmz-agent's web UI is published by dmz-adm-agent**, as
  `proxy.dmz.patapouf.club` (the name NPM's own UI had): `ui.listen:
  10.0.60.2:2080`, and the Proxmox firewall lets only dmz-adm-agent reach
  that port. dmz-agent holds only the public certificate, so it can't
  publish a `*.dmz` name itself.
- **`proxy_protocol` is one of the keys `ozone import` moves into the
  database**, so the trusted PROXY senders change in Settings, not in
  config.yaml. dmz-agent was tested side by side, trusting its own address
  so that `curl --haproxy-protocol` could stand in for haproxy, and left
  trusting 10.0.60.1 alone.
- **Certimate**: a new workflow, "dmz-admin certificate", issues
  `*.dmz.patapouf.club` into `/rpool/certs/dmz-admin`; the admin workflow
  dropped `*.dmz`, so the `*.admin` key never enters the DMZ.
- **pve's `certs-reload` is retired**: every agent watches its own
  certificate files (certwatch).
- **AdGuard's `||admin` and `||dmz` NXDOMAIN rules are gone**: srv-agent
  already answers NXDOMAIN for those names, so AdGuard holds no names
  any more. Its `hermes.insia.net` rewrite stays, for the USER client
  with Zeetim access.
- **Still open**: whether ADMIN keeps "ADMIN to SERVER srv-ozone: allow web"
  and "ADMIN to DMZ haproxy: allow web" (PLAN.md, "Decisions to confirm").

## 2026-12-08: the web UI's listen address is a setting, `ui.listen`

- **Moving the UI behind the agent was implicit**: a `ui` section switched
  `ozone ui` from 0.0.0.0:2080 to 127.0.0.1:2080 in one step, with no way
  to keep the direct port during the move or to keep a fresh agent's UI on
  the console only. `ui.listen` now says it, with the old behaviour as
  each stage's default (README, "The web UI", has the table).
- **A `ui` section without a name is allowed**, for `listen` alone; a
  certificate or `allow` without a name is refused, since nothing is
  published. The published site's upstream follows `listen` (loopback when
  it listens on every address).
- **The Configuration page says when the UI still answers past the
  agent**, so a transitional `listen: 0.0.0.0:2080` isn't forgotten.
- **The UI's names are `ozone.<zone>`** (ozone.patapouf.club,
  ozone.dev.patapouf.club, ozone.admin.patapouf.club), not NPM's `proxy.`.
- **Certificates in an unprivileged container are read through the root
  group**, set by `install.sh --cert-group root` (a drop-in on both units)
  instead of by hand. A dedicated group on pve was the alternative, but
  Certimate rewrites the files as its own root on every renewal, so the
  group wouldn't survive one.
- **On boot the agent binds its address before DHCP has given it**
  (`ip_nonlocal_bind`, set by the unit): on 2026-12-07 srv-agent came up on
  its old address after the switch and every `patapouf.club` name failed
  until someone ran `ozone apply`.

## 2026-12-04: what the UI edits is in a database

Replaces "one configuration file, edited by the UI" (same day), which
kept everything in config.yaml with `locked: true` entries.

- **Everything the UI shows is editable, as in claudication.** Zones
  (where the sites are named), PROXY protocol sources, DNS settings
  (on/off, listen, allow), DNS servers, static records (in named groups)
  and sites live in a SQLite database, `/var/lib/ozone/ozone.db`
  (`modernc.org/sqlite`, pure Go, so `CGO_ENABLED=0` builds still work).
  Editing YAML in place, comments kept, worked for sites; zones, DNS
  servers and their lists would have meant node surgery on every
  section, and `locked` split the UI's data in two kinds.
- **config.yaml keeps what provisioning owns:** `name`, `address`,
  `admin_listen`, `ui`, `certificates` (names and paths of files
  provisioning bind-mounts; read-only in the UI) and an optional
  `database` path. It is root's again (`/etc/ozone` 0755, the file 0644):
  the UI never writes it. `locked` is gone.
- **One model:** `agentcfg.Merge` builds the same `Config` from the file
  and the database, validated whole by the same rules as before; render,
  check, apply and status don't know where a value came from. The config
  view does: `file`, `database`, `default` or `running`.
- **Each UI change is a transaction:** the edit, then the whole resulting
  configuration validated and applied to the agent, then the commit. If
  validation fails or Caddy refuses, nothing is committed (no file to put
  back any more).
- **`ozone import`** moves a config.yaml written the old way (zones, dns,
  sites, proxy_protocol) into an empty database and removes those
  sections from the file with the YAML-node editing kept for that only
  (comments and layout survive). The examples in `deploy/agents/` stay in
  that form: it is how an agent is provisioned. A file that still has the
  sections is refused everywhere else ("run `ozone import`", or the
  duplicates named when the database has a configuration too). Run again
  on a database holding exactly that configuration, it only strips the
  file, so an import cut short is finished by running it again. It also
  moves `ui.passwd` into the database (same argon2id hash) and deletes it.
- **Two processes, one database.** `ozone ui` (user ozone) writes; `ozone
  check/apply/status`, often root from a shell, open it `mode=ro`, never
  create it (a missing database reads as empty) and never migrate it.
  WAL lets them read while the UI writes; busy_timeout makes `ozone
  import`/`passwd` wait for the UI's write lock. A root process creating
  the database gives the file to its directory's owner (ozone, through
  `StateDirectory=`), and SQLite gives the -wal and -shm files root
  creates to the database's owner, so a root reader never leaves files
  the UI can't open. Both units run as ozone and share `StateDirectory=ozone`
  (0700); the database is 0600. Schema: numbered migrations embedded in
  the binary, applied by writers, `PRAGMA user_version`.
- **The account is in the database** (one row, argon2id as before), and
  only the console sets or changes it: `ozone passwd`, by whoever has a
  shell on the agent. The UI notices (it watches the database) and ends
  every session. The web has no way to create or change it (amended the
  same day: a first-run setup page, and a password change needing the
  current password, were dropped): a fresh agent's UI on 0.0.0.0:2080
  would otherwise belong to whoever reached it first. Without an account,
  `GET /api/session` says `needs_setup` and `POST /api/login` answers 409
  "run ozone passwd on the agent", so the login page can say so.
  `ui.passwd`, `--password-file` and the unit's condition on it are gone.
  Sessions stay in memory: restarting the UI logs out.
- **DNS servers replace forwarders and default upstreams.** A server is a
  name ("Cloudflare", "ZEETIM-DNS"), upstreams, `names` (each with
  everything below), `except`, `reject` (CIDRs), `no_fallback` and a
  position. The most specific `names` match wins; a name under that
  server's `except` goes to the next most specific server, then the
  defaults. Servers without names are the defaults, tried in position
  order (and skipped for names they except). An A/AAAA answer in a
  `reject` network counts as that upstream failing, then the server
  failing (fallback to the defaults unless `no_fallback`), which catches a
  private resolver answering a captive or wrong-LAN address. Static
  records still answer first; only answers from defaults are cached. The
  query log and `/ozone/lookup` name the answering server, and the UI can
  ask one server directly, from the agent, saying whether its answer
  would be rejected. zonedns still reads `forwarders` and
  `default_upstreams`, so an autosaved config from before loads on
  `run --resume` after an upgrade.
- **Import naming:** forwarders with the same upstreams and `no_fallback`
  become one server named after their first upstream's address (Zeetim's
  `zeetim.com` and `insia.net` become one "192.168.200.19"); the default
  upstreams become one server per `server_name` (else address), named
  after it. Names are made unique with " (2)".
- **Zones are for sites; records are grouped by name** (migrations 002
  and 003; amended twice the same day). A zone is a suffix the sites are
  named under, nothing else. Static records are filed in named groups
  ("Zeetim overrides", like a DNS server has a name), which only organise
  them in the UI; removing a group removes its records. A record may take
  any name but a site's (the error names the site), and is answered for
  exactly its name and type before zones and servers: `hermes.insia.net`
  is answered by the agent while the server for `insia.net` gets the rest
  of the domain, and the other types of hermes's own name too. That is
  the override case without a domain to declare, which records zones
  (zones of a kind "records", tried first) made the operator do. Under an
  authoritative zone a record's name gets NODATA for its other types,
  like a site's name: the name exists there. Migration 003 turns each
  records zone into a group of its name holding its records, and puts a
  record no zone held in a group for its parent domain; `ozone import`
  does the same for a legacy config.yaml (one group per parent domain,
  `hermes.insia.net` → "insia.net").
- **DNS off no longer requires zones without DNS:** with DNS disabled
  the zones' modes are kept but inert, so DNS can be switched off and on
  from the UI without editing every zone.

## 2026-12-04: a TypeScript web UI, and status served from a cache

- **The UI is a single-page app** in `web/` (TypeScript, React 18,
  Tailwind 4, Vite), the stack of claudication's admin, with cafard's
  layout: a top bar, a side navigation for the sections (a drawer on a
  phone), and per section tabs that are real routes (`/sites/https`,
  `/dns/lookup?name=...`, `/certificates/dev`). It replaces the
  server-rendered pages. Go serves a JSON API under `/api` and the built
  files, embedded in the binary; any other path gets `index.html`.
- **The shell is claudication's admin, reused rather than redrawn:** its
  header (mark and name on the left; theme switch, user and Sign out on
  the right), the screens as tabs under it, and each screen's panels as a
  SubNav. `route.ts`, the hooks `usePathTab`/`useHashPanel`, `theme.ts`,
  the theme toggle, `Segmented` and `SubNav` are claudication's files,
  copied as they are. The screen is the path (`/sites`), the panel the
  hash (`/sites#https`), an item the rest of the path
  (`/sites/forgejo.dev.patapouf.club#checks`). The side bar tried before
  is gone: it duplicated the tabs.
- **Same security model:** session cookie (HttpOnly, SameSite=Strict,
  Secure over HTTPS), and every change needs the session's token in an
  `X-CSRF-Token` header and a JSON body, which no cross-site form can
  send. The CSP allows scripts and styles from the UI itself only; the
  theme bootstrap is a file, not inline.
- **New views from existing data:** DNS (names per zone, forwarding, a
  lookup through the agent's own resolver), the agent (identity, how the UI
  is reached, both YAML files), a certificate preview that reads the files
  as their paths are typed.
- **Why the UI felt slow:** not Caddy, which served sites in 7 ms, but the
  status page. It ran every check on each load, one after the other, and a
  dead forwarder (10.0.10.1:53 before srv-agent exists) waited out its 5 s
  dial timeout; each more dead upstream added 5 s. Now the checks run in
  parallel (a run costs the slowest check, not their sum), and the UI keeps
  the last report: pages answer from it at once, a report older than 30 s
  is refreshed in the background, a change refreshes it, and "Check now"
  waits for a new run. `ozone status` prints the same report.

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
- **Two files, one configuration** (replaced on 2026-12-04 by one file
  with `locked: true` entries, then the same day by config.yaml and a
  database). `/etc/ozone/config.yaml` was written by
  hand or provisioning and shown locked in the UI; the UI wrote only
  `/var/lib/ozone/managed.yaml`. `agent.yaml` is renamed `config.yaml`.
- **The UI refuses what a browser would refuse**: a certificate whose files
  don't load as a pair, that has expired, or that doesn't cover the
  site's name. Each change is applied at once; if Caddy refuses it, the
  file is put back.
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
