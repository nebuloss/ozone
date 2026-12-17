# ozone

One reverse proxy and one DNS server per trust zone, each agent
self-contained. Declaring a site also declares its DNS name, so no
resolver holds a hand-written list of internal names.

- **Agents** (`cmd/ozone`): Caddy with extra modules compiled in.
  - `zonedns` answers the names of the sites the agent serves and sends
    other names to DNS servers by name.
  - `certwatch` reloads when renewed certificate files appear.
  - `accesslog` keeps the last 5000 HTTP requests and DNS queries in
    memory, read live through the admin API (`/ozone/logs`, and
    `/ozone/logs/{id}` for one with its headers or DNS answer).
- **Web UI** (`ozone ui`): like Nginx Proxy Manager, add a site and switch
  HTTPS on by picking a certificate; set the zones and the DNS (servers,
  records). Certificates are files written by Certimate; ozone only points
  at them.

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

On Alpine (OpenRC; the binary is static, so musl is fine), install `curl`
first and use `--openrc` instead: `/etc/init.d/ozone` and `ozone-ui`,
supervised by `supervise-daemon`, logging to syslog, with the same
settings as the systemd units (ports below 1024 through
`cap_net_bind_service` alone, `ozone apply` after each start).

In a Proxmox unprivileged container, Certimate's files bind-mounted
read-only (`/certs/<scope>`) are `root:root` 0640 there, so the `ozone`
user can't read the keys. Add `--cert-group root`: both services then read
them through that group (systemd: a `certs.conf` drop-in; OpenRC: the
`ozone` user joins the group; kept on later installs either way).
Both also let the agent bind its address before DHCP has given it, so a
slow lease at boot can't leave it on an old address.

Each service sets the Go runtime's soft memory limit, `GOMEMLIMIT`:
256MiB for the agent, 96MiB for the web UI, which fits both in a 512 MiB
container. Near it the garbage collector works harder rather than letting
the heap grow; it is not a cap. Caddy would otherwise set the agent's to
90% of the container's limit (nothing left for the UI next to it), and the
UI would have none. To change one, on OpenRC put `GOMEMLIMIT=384MiB` in
`/etc/conf.d/ozone` (or `/etc/conf.d/ozone-ui`); on systemd, `systemctl
edit ozone` and add `Environment=GOMEMLIMIT=384MiB` under `[Service]`.
Then restart the service. `install.sh` never touches either file.

An agent's configuration has two parts:

- `/etc/ozone/config.yaml`, what provisioning owns: the agent's name and
  address, the certificate files, how the web UI is reached, and where
  the database is. root's (`/etc/ozone` 0755, the file 0644); the web UI
  shows it and never writes it.
- the database, `/var/lib/ozone/ozone.db`: zones, DNS (settings, DNS
  servers, groups of static records), sites, PROXY protocol sources and
  the web UI's account. The web UI edits it; it belongs to the `ozone` user
  (0600), in the state directory both units share.

Provisioning writes `/etc/ozone/config.yaml` with the zones, DNS and sites
too (one example per agent in `deploy/agents/`), then:

```sh
ozone import    # move zones, dns and sites into the database (the file keeps its comments)
ozone check     # validate the configuration, file and database together
ozone apply     # load it into the running agent (whole, or not at all)
ozone status    # database, web UI, served certificates, DNS answers, upstreams, DNS servers, certificate reloads
ozone backup    # a copy of the database (see "Backups and rolling back")
```

`check`, `apply` and `status` only read the database (`mode=ro`), so they
can run as root next to the UI. `ozone.service` runs `ozone run --resume`
(the last applied config) and applies the configuration again after a
restart. Before it starts, `ozone prestart` takes out of that saved config
any certificate whose files no longer load (see below): Caddy would refuse
the whole config and the agent, DNS included, wouldn't start.

### config.yaml

```yaml
name: dev
address: 10.0.50.1
certificates:
  - {name: dev, cert: /certs/dev/fullchain.pem, key: /certs/dev/privkey.pem}
ui: {name: ozone.dev.patapouf.club, certificate: dev}   # optional, see "The web UI"
# database: /var/lib/ozone/ozone.db                     # the default
```

A certificate is a name and the paths of its two files (Certimate's);
ozone only points at them. A site picks one to be served over HTTPS (HTTP
then redirects to it), or none for plain HTTP.

A certificate whose files don't load (missing, unreadable by the `ozone`
user, or not a matching pair) is left out of what `apply`, the UI and the
start load, with the HTTPS side of its sites: they are never served over
plain HTTP instead (HTTP still redirects them; the handshake then fails),
their names keep their DNS records, and DNS and every other site go on.
`ozone check` warns, and `ozone status` and the UI's checks report the
certificate and its sites. Once the files are back, run `ozone apply`.

A site can have **aliases**, other names redirected (308, path kept) to
its own: a single label such as `pdf`, answered as `http://pdf/` (clients
reach it through their DHCP search domain; no certificate can cover it),
or a name under one of the agent's zones, which gets its DNS record and,
on an HTTPS site, is answered over HTTPS too: the site's certificate must
cover it. They replace the short-name switch of v0.6 and before, which
became the alias of the name's first label (in the database on upgrade,
and in `short_name: true` on `ozone import`).

### DNS servers

Names the agent doesn't own go to a DNS server: a name ("Cloudflare",
"ZEETIM-DNS"), its upstreams (UDP, TCP or DNS over TLS, tried in order),
and:

- `names`: the names it answers, each with everything below it. The most
  specific match wins. A server without names is a default: defaults
  answer every other name, in order.
- `except`: names below those it must not be asked; the next most
  specific server (or the defaults) gets them.
- `reject`: networks; an answer with an address in one counts as the
  server failing, like SERVFAIL.
- `no_fallback`: when it fails, its names get SERVFAIL rather than going
  to the defaults (private names Cloudflare must not see).

Only answers from defaults are cached. The query log names the server that answered, and
the DNS page can ask one server directly, from the agent. `ozone status`
asks each upstream of each server a real query, over its own protocol:
the SOA of the server's first name, or the root's NS for a default. Any
answer but SERVFAIL or REFUSED counts as working.

### Zones and records

A zone is a suffix the sites are named under: each site's name resolves
to the agent's address. Its mode says what happens to the zone's other
names: `authoritative` (NXDOMAIN), `explicit` (they go on to the DNS
servers) or `none` (no DNS, as on the DMZ agent). A zone still naming
sites can't be removed.

Static records (A, AAAA, CNAME) are the agent's own internal DNS, filed
in named groups ("Zeetim overrides", "Lab") that only organise them;
removing a group removes its records. A record may take any name but a
site's, and is answered for exactly its name and type, before anything
else: a record `hermes.insia.net` overrides that one name while the DNS
server for `insia.net` still answers the rest of it, and another type of
`hermes.insia.net` too. Under an authoritative zone, the record's name
gets NODATA for its other types, like a site's.

### Web UI

`ozone-ui.service` starts once config.yaml exists. Until it has a name,
the UI listens on every address, port 2080, over plain HTTP, like NPM's
port 81: open `http://<agent address>:2080/`. Its one account is set on
the agent's console only, never from the web:

```sh
ozone passwd    # user (--user, default admin) and password (8 characters at least)
```

Until then the login page says to run it. Then give the UI its own site
in `config.yaml` and restart it (`systemctl restart ozone-ui`):

```yaml
ui: {name: ozone.dev.patapouf.club, certificate: dev}
```

The agent then serves it over HTTPS (its DNS name included), and the UI
moves to 127.0.0.1:2080, reachable only through the agent.

Where `ozone ui` listens is `ui.listen`, with a default for each stage:

| `ui` section | `ozone ui` listens on | Reached at |
|---|---|---|
| none | 0.0.0.0:2080 | `http://<address>:2080/` |
| `{listen: 127.0.0.1:2080}` | 127.0.0.1:2080 | the console only (an SSH tunnel) |
| `{name, certificate}` | 127.0.0.1:2080 | `https://<name>/`, through the agent |
| `{name, certificate, listen: 0.0.0.0:2080}` | 0.0.0.0:2080 | both: for the move, until the name works |

`ui.allow` (published UI only) lists the clients that may reach it;
others get 403 before the login page. The Configuration page says when
the UI still answers directly past the agent.

`ui.trusted_proxies` lists the reverse proxies (addresses or CIDRs) whose
`X-Forwarded-For` and `X-Forwarded-Proto` the UI believes, besides the
agent itself on loopback: another agent publishing this one's UI, as
dmz-adm-agent does for dmz-agent.

```yaml
ui: {listen: "10.0.60.2:2080", trusted_proxies: [10.0.60.5]}
```

The client is then the rightmost address of `X-Forwarded-For` that isn't
a trusted proxy, each with its own login lockout, and the session cookie
is marked Secure when the proxy was reached over HTTPS. Without it, every
client looks like the proxy (one lockout for all) and the cookie isn't
Secure. Headers from any other address are ignored. Restart `ozone-ui`
after a change.

`ozone ui --log-level debug|info|warn|error` (default info) sets what it
logs: each change made (who, the request, what was saved or removed) at
info, each change refused or failed (who, the request, why) at warn.

Each change is checked against the whole configuration (the certificate
must load and cover the name) and applied at once; if the agent refuses
it, nothing is saved. To change the password, or when it is lost, run
`ozone passwd` again on the agent: every session of the UI ends.

#### Requests page

**Requests** shows the agent's HTTP requests and DNS queries as they
happen: the newest 500 of the last 5000 it keeps in memory (a site's own
under its page). Click a row for its detail:

- an HTTP request: the request (method, URI, site, client, protocol, TLS,
  user agent, body size, headers) and the response (status, size,
  duration, the upstream that answered, its status and how long it took
  to send its headers, the headers);
- a DNS query: the question, and the answer as the client got it (result,
  code, the DNS server that answered, the records with their TTLs).

Sensitive headers are kept by name only, their value shown as `•••`:
`Authorization`, `Proxy-Authorization`, `Cookie`, `Set-Cookie`, and any
header whose name has `token`, `secret`, `api-key` (`apikey`, `api_key`)
or `password` in it. The headers are capped at 2 KiB and 32 lines each
way (a value at 1 KiB), an answer at 20 records; the detail says what was
left out. No body is ever kept. The query string is part of the URI and
is kept as it is.

An open request has its own address, `/logs/r/<id>` (or
`/sites/<name>/logs/r/<id>`): **Copy link** copies it, and the link opens
the request over the Requests page, after signing in. The id is random
and stays valid as long as the agent holds the request: 5000 newer ones,
or a restart of the agent, and the link says it is gone.

#### API tokens

Scripts and agents use the UI's own JSON API with a token instead of the
password. Make one on **Settings → API tokens**, or from a root shell on
the agent (a script or an agent working there):

```sh
T=$(ozone token add deploy-bot --scope sites)   # the secret, alone on stdout
ozone token list
ozone token remove deploy-bot
```

The secret (`ozt_…`) is shown once. Send it as a header, no session or
CSRF token needed:

```sh
T=ozt_...
curl -H "Authorization: Bearer $T" https://ozone.example.org/api/sites
curl -H "Authorization: Bearer $T" -X POST https://ozone.example.org/api/sites \
  -d '{"name":"app.example.org","upstream":"http://10.0.50.7:8080","certificate":"main","aliases":[]}'
curl -H "Authorization: Bearer $T" -X PUT https://ozone.example.org/api/sites/app.example.org -d '{...}'
curl -H "Authorization: Bearer $T" -X DELETE https://ozone.example.org/api/sites/app.example.org
```

| Scope | Allows |
|---|---|
| `read` | every `GET`: sites, DNS, certificates, overview, logs |
| `sites` | also `POST`, `PUT` and `DELETE` on `/api/sites` |
| `full` | also DNS (`/api/dns/...`), settings and apply |

No token reaches `/api/tokens`, `/api/events` or `/api/logout`: managing
tokens takes a person signed in. A change is checked, applied and logged
as from the UI, with user `token:<name>`. The database keeps the secret's
SHA-256, never the secret; a revoked token is refused at once. The UI's
`ui.allow` and firewall still decide who reaches the API at all.

#### MCP: the API as tools for AI agents

`POST /api/mcp` is a [Model Context Protocol](https://modelcontextprotocol.io)
endpoint (Streamable HTTP, answers as plain JSON, no session) that takes an
API token. For Claude Code:

```sh
claude mcp add --transport http ozone https://ozone.example.org/api/mcp \
  --header "Authorization: Bearer ozt_..."
```

Its tools: `list_sites`, `get_site`, `add_site`, `update_site` (changes
only the fields given), `remove_site`, `list_certificates`, `status`,
`recent_requests`, `dns_lookup`, `get_dns`, `add_record`, `remove_record`.
Each is an ordinary call of the API with the token, so the token's scope
decides (a `read` token lists only the reading tools), and a change is
checked, applied, logged and undone exactly as from the UI.

#### Health checks

A site can list requests it must keep answering: `GET <path>`, wanting a
given status or, without one, any answer below 500. Before a change is
applied the agent runs every site's health checks; after, it runs again
the ones that passed. If one now fails, the change is undone: the agent
is put back on its previous configuration, nothing is stored, and the
change is refused with what broke (`app.example.org: GET /health:
answered 502, want 200`). A check that failed already doesn't hold
changes back, and the status (`ozone status`, the site's page) runs them
all the time.

The request goes to the agent's own address (443 for an HTTPS site, 80
for a plain one) with the site's name, follows no redirect and doesn't
verify the certificate (the status checks it apart). It comes from the
agent's own address: a site's allow list must let it in.

### Upgrading an agent from config.yaml alone

An agent whose config.yaml still has `zones`, `dns`, `sites` or
`proxy_protocol` is refused by `check`, `apply`, `status` and the UI
until they move:

```sh
sudo sh install.sh --systemd    # the new release and units (--openrc on Alpine)
ozone import                    # those sections, and /etc/ozone/ui.passwd, into the database
ozone apply
systemctl restart ozone-ui
```

DNS forwarders and default upstreams become DNS servers named after their
first address (or `server_name`); rename them in the UI. The zones become
zones as they were; each static record goes into a group named after its
parent domain (`hermes.insia.net` → `insia.net`), shared by the records
of that domain.

### Backups and rolling back

```sh
ozone backup                      # /var/lib/ozone/ozone.db.backup-<UTC time>
ozone backup /root/ozone.db.copy  # or anywhere
```

The copy is consistent while the UI writes (SQLite's `VACUUM INTO`), 0600
like the database. To restore one, stop `ozone-ui`, copy it over
`ozone.db`, and start it again.

Upgrades keep what is needed to go back:

- `install.sh` keeps the binary it replaces as `/usr/local/bin/ozone.prev`.
  Installing the release already there changes nothing and restarts
  nothing.
- Before a new release migrates the database to a newer schema, it copies
  it as `ozone.db.pre-v<new schema>` (the last three are kept). An older
  binary refuses a newer schema, so going back takes both:

```sh
rc-service ozone-ui stop                     # systemctl stop ozone-ui
cp /usr/local/bin/ozone.prev /usr/local/bin/ozone
ls /var/lib/ozone/ozone.db.pre-v*            # the newest one, if the upgrade migrated
cp -p /var/lib/ozone/ozone.db.pre-v8 /var/lib/ozone/ozone.db   # owner ozone, 0600
rm -f /var/lib/ozone/ozone.db-wal /var/lib/ozone/ozone.db-shm
rc-service ozone restart && rc-service ozone-ui start
```

The `-wal` and `-shm` files belong to the newer database: left there, they
would be replayed into the copy. Changes made in the UI since the upgrade
are lost with it. The units and init scripts of the newer release stay;
they tolerate an older binary (`ozone prestart`, which it may lack, is
allowed to fail).

## Release

```sh
git tag v0.3.0 && git push origin v0.3.0
```

## Build and test

CI runs the UI typecheck, `make verify` (gofmt, vet, `test -race`), the
staging run, and a reproducibility check. The web UI is TypeScript in
`web/`, built into the binary by `make build` (Node 20.19 or later). On
dev-build:

```sh
scripts/remote.sh                      # gofmt check, build, vet, test -race
scripts/remote.sh scripts/staging.sh   # two agents in a private network namespace
```

See [AGENTS.md](AGENTS.md) for the details.
