#!/usr/bin/env bash
# Staging run: two agents with the real binary, real DNS packets and real
# HTTPS, inside a private network namespace (unshare -rn), so ports 53, 80
# and 443 can be used without root or any system change.
#
#   scripts/remote.sh scripts/staging.sh      # on dev-build (also in CI)
#
# "srv" (127.0.0.2) serves stage.test. "adm" (127.0.0.3) serves admin.test,
# answers DNS on a second address (127.0.0.4, like adm-dns's 10.0.0.9) and
# forwards stage.test to srv. Each is provisioned as an agent is: a full
# config.yaml, moved into its database by `ozone import`. Both start empty,
# as after install, and get their config with `ozone apply`. Then: DNS
# through the DNS servers and its freshness, HTTPS, redirects, status, a
# change, the web UI of each (an account only from the console, sites,
# a request's detail, DNS servers with except and reject, groups of
# records, settings), DNS during reloads, certificate renewal, restart, a
# certificate that no longer loads, password recovery.
set -euo pipefail

if [ "${1:-}" != "--inside" ]; then
	cd "$(dirname "$0")/.."
	make build >/dev/null
	exec unshare -rn bash "$0" --inside "$PWD/dist/ozone"
fi
OZONE=$2

ip link set lo up
T=$(mktemp -d)
pids=()
cleanup() {
	for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done
	wait 2>/dev/null || true
	rm -rf "$T"
}
trap cleanup EXIT

pass=0 fail=0
check() {
	local desc=$1
	shift
	if "$@" >"$T/last" 2>&1; then
		pass=$((pass + 1))
		printf '  ok    %s\n' "$desc"
	else
		fail=$((fail + 1))
		printf '  FAIL  %s\n' "$desc"
		sed 's/^/        /' "$T/last" | tail -15
	fi
}
step() { printf '== %s\n' "$*"; }
retry() { # retry SECONDS command...: until it succeeds
	local until=$((SECONDS + $1))
	shift
	until "$@"; do
		[ "$SECONDS" -lt "$until" ] || return 1
		sleep 0.5
	done
}

# dnsq SERVER NAME [tcp]: print "RCODE addr,addr".
dnsq() {
	python3 - "$@" <<'EOF'
import random, socket, struct, sys
server, name, tcp = sys.argv[1], sys.argv[2], len(sys.argv) > 3
qid = random.randrange(65536)
q = struct.pack(">HHHHHH", qid, 0x0100, 1, 0, 0, 0)
q += b"".join(bytes([len(l)]) + l.encode() for l in name.split(".") if l) + b"\0" + struct.pack(">HH", 1, 1)
try:
    if tcp:
        s = socket.create_connection((server, 53), timeout=2)
        s.sendall(struct.pack(">H", len(q)) + q)
        n = struct.unpack(">H", s.recv(2))[0]
        r = b""
        while len(r) < n:
            r += s.recv(n - len(r))
    else:
        s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        s.settimeout(2)
        s.sendto(q, (server, 53))
        r = s.recv(4096)
except OSError as e:
    print("NOANSWER", type(e).__name__)
    sys.exit(0)
rid, flags, qd, an = struct.unpack(">HHHH", r[:8])
assert rid == qid, "id mismatch"
rcode = {0: "NOERROR", 2: "SERVFAIL", 3: "NXDOMAIN", 5: "REFUSED"}.get(flags & 15, str(flags & 15))
off = 12
def skip_name(off):
    while True:
        l = r[off]
        if l == 0: return off + 1
        if l & 0xC0 == 0xC0: return off + 2
        off += l + 1
off = skip_name(off) + 4
ips = []
for _ in range(an):
    off = skip_name(off)
    t, c, ttl, ln = struct.unpack(">HHIH", r[off:off + 10]); off += 10
    if t == 1: ips.append(socket.inet_ntoa(r[off:off + 4]))
    off += ln
print(rcode, ",".join(ips))
EOF
}
expect_dns() { # expect_dns SERVER NAME "RCODE addrs" [tcp]
	local got
	got=$(dnsq "$1" "$2" ${4:+tcp})
	[ "$got" = "$3" ] || { echo "got '$got', want '$3'"; return 1; }
}
expect_http() { # expect_http URL WANT [curl args...]
	local url=$1 want=$2
	shift 2
	local out
	out=$(curl -s --max-time 5 -w '\n%{http_code} %{redirect_url}' "$@" "$url")
	grep -qF -- "$want" <<<"$out" || { echo "got: $out"; echo "want: $want"; return 1; }
}
https() { # https NAME ADDRESS WANT AGENT: with that agent's certificate trusted
	expect_http "https://$1/" "$3" --resolve "$1:443:$2" --cacert "$T/certs/$4/fullchain.pem"
}
expect_out() { # expect_out PATTERN command...: output contains PATTERN, exit status ignored
	local out
	out=$("${@:2}" 2>&1 || true)
	grep -qF -- "$1" <<<"$out" || { echo "$out"; return 1; }
}

new_cert() { # new_cert AGENT DAYS
	openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days "$2" \
		-subj "/CN=stage" -addext "subjectAltName=DNS:*.stage.test,DNS:*.admin.test" \
		-keyout "$T/certs/$1/privkey.pem.new" -out "$T/certs/$1/fullchain.pem.new" 2>/dev/null
	# As Certimate does: the new files replace the old ones.
	mv "$T/certs/$1/privkey.pem.new" "$T/certs/$1/privkey.pem"
	mv "$T/certs/$1/fullchain.pem.new" "$T/certs/$1/fullchain.pem"
}
cert_day() { date -u -d "$(openssl x509 -enddate -noout -in "$T/certs/$1/fullchain.pem" | cut -d= -f2)" +%F; }

start_agent() { # start_agent NAME: as ozone.service does
	XDG_CONFIG_HOME="$T/$1/config" "$OZONE" prestart >>"$T/$1.log" 2>&1 || true
	XDG_CONFIG_HOME="$T/$1/config" XDG_DATA_HOME="$T/$1/data" \
		"$OZONE" run --resume >>"$T/$1.log" 2>&1 &
	pids+=($!)
	last_pid=$!
}
oz() { "$OZONE" "$1" --config "$T/$2.yaml"; } # oz COMMAND AGENT

# Provisioning's files: the agent, its certificates and its database,
# plus the zones, DNS and sites `ozone import` moves into the database.
cat >"$T/srv.yaml" <<EOF
# srv: written by provisioning.
name: srv
address: 127.0.0.2
admin_listen: 127.0.0.2:2019
database: $T/srv.db
zones:
  - {suffix: stage.test, dns: authoritative}
dns:
  allow: [127.0.0.0/8]
certificates:
  - {name: srv, cert: $T/certs/srv/fullchain.pem, key: $T/certs/srv/privkey.pem}   # Certimate's
sites:
  - {name: app.stage.test, upstream: "http://127.0.0.1:9000", certificate: srv, short_name: true}
  - {name: down.stage.test, upstream: "http://127.0.0.1:9001", certificate: srv}
  - {name: trap.stage.test, upstream: "http://127.0.0.1:9000", certificate: srv}
EOF
cat >"$T/adm.yaml" <<EOF
name: adm
address: 127.0.0.3
admin_listen: 127.0.0.3:2019
database: $T/adm.db
zones:
  - {suffix: admin.test, dns: authoritative}
dns:
  listen: [127.0.0.4]
  allow: [127.0.0.0/8]
  forwarders:
    - {suffix: stage.test, upstreams: [{addr: 127.0.0.2}], no_fallback: true}
    - {suffix: private.test, upstreams: [{addr: "127.0.0.1:5399"}], no_fallback: true}
  records:
    - {name: hermes.private.test, type: A, value: 192.0.2.10}
certificates:
  - {name: adm, cert: $T/certs/adm/fullchain.pem, key: $T/certs/adm/privkey.pem}
sites:
  - {name: ui.admin.test, upstream: "http://127.0.0.1:9000", certificate: adm}
EOF

# sql AGENT STATEMENT: a change straight into the database, as if made
# elsewhere and not applied yet.
sql() {
	python3 -c 'import sqlite3, sys; c = sqlite3.connect(sys.argv[1]); c.execute(sys.argv[2]); c.commit()' "$T/$1.db" "$2"
}
# json FIELD: read a field of the JSON on stdin (a.b for nested, [n] for lists).
json() {
	python3 -c 'import json, sys
v = json.load(sys.stdin)
for k in sys.argv[1].split("."):
    v = v[int(k)] if k.isdigit() else v[k]
print(v)' "$1"
}

step "setup"
mkdir -p "$T/certs/srv" "$T/certs/adm" "$T/www"
echo "hello from upstream" >"$T/www/index.html"
python3 -m http.server 9000 --bind 127.0.0.1 --directory "$T/www" >/dev/null 2>&1 &
pids+=($!)
new_cert srv 30
new_cert adm 30
check "a full config.yaml is to import first" expect_out "run \`ozone import\`" oz check srv
check "srv: ozone import" expect_out "1 zone(s), 0 DNS server(s), 0 record(s) in 0 group(s), 3 site(s)" oz import srv
check "adm: ozone import, forwarders as DNS servers" expect_out 'DNS server "127.0.0.2": stage.test' oz import adm
check "  config.yaml keeps its comments, without the sections" bash -c "grep -q '^# srv: written by provisioning.' '$T/srv.yaml' && grep -q \"# Certimate's\" '$T/srv.yaml' && ! grep -qE '^(zones|dns|sites):' '$T/srv.yaml'"
check "  the database is the user's own, 0600" bash -c "[ \"\$(stat -c %a '$T/srv.db')\" = 600 ]"
check "  a second import has nothing to do" expect_out "nothing to import" oz import srv
check "srv config validates" oz check srv
check "adm config validates" oz check adm
# Each starts empty with the default local admin endpoint, gets its
# configuration, and moves its admin endpoint to its own address: one at
# a time.
start_agent srv
srv_pid=$last_pid
check "srv: apply on a fresh agent" retry 20 oz apply srv
start_agent adm
check "adm: apply on a fresh agent" retry 20 oz apply adm
check "a second apply has nothing to do" expect_out "already running" oz apply adm

step "DNS"
check "srv answers its own site (UDP)" expect_dns 127.0.0.2 app.stage.test "NOERROR 127.0.0.2"
check "srv answers its own site (TCP)" expect_dns 127.0.0.2 app.stage.test "NOERROR 127.0.0.2" tcp
check "adm answers its own site" expect_dns 127.0.0.4 ui.admin.test "NOERROR 127.0.0.3"
check "adm forwards stage.test to srv" expect_dns 127.0.0.4 app.stage.test "NOERROR 127.0.0.2"
check "  and says which DNS server answered" expect_out '"server":"127.0.0.2"' curl -s "http://127.0.0.3:2019/ozone/lookup?name=app.stage.test"
check "unknown name in srv's zone, through adm: NXDOMAIN" expect_dns 127.0.0.4 nope.stage.test "NXDOMAIN "
check "unknown name in adm's zone: NXDOMAIN" expect_dns 127.0.0.4 nope.admin.test "NXDOMAIN "
check "static record wins over its DNS server" expect_dns 127.0.0.4 hermes.private.test "NOERROR 192.0.2.10"
check "DNS server down, no fallback: SERVFAIL" expect_dns 127.0.0.4 x.private.test "SERVFAIL "
check "nowhere to forward: REFUSED" expect_dns 127.0.0.4 example.org "REFUSED "
check "adm serves DNS on its DNS address only" expect_dns 127.0.0.3 ui.admin.test "NOANSWER ConnectionRefusedError" tcp

step "HTTP"
check "https://app.stage.test/ on srv" https app.stage.test 127.0.0.2 "hello from upstream" srv
check "https://ui.admin.test/ on adm" https ui.admin.test 127.0.0.3 "hello from upstream" adm
check "a dead upstream gives 502" https down.stage.test 127.0.0.2 "502" srv
check "http:// redirects to https://" expect_http "http://127.0.0.2/x?y=1" "308 https://app.stage.test/x?y=1" -H "Host: app.stage.test"
check "http://app/ redirects to the site" expect_http "http://127.0.0.2/" "308 https://app.stage.test/" -H "Host: app"
check "sites are served on the agent's address only" expect_http "https://app.stage.test/" "000" --resolve "app.stage.test:443:127.0.0.4" -k

step "status"
check "srv: only the dead upstream" expect_out "1 problem(s)" oz status srv
check "  which is down.stage.test" expect_out "FAIL down.stage.test: upstream 127.0.0.1:9001 unreachable" oz status srv
check "  certificate read from the agent" expect_out "ok   app.stage.test: certificate srv valid until $(cert_day srv)" oz status srv
check "adm: only the dead private DNS server" expect_out "1 problem(s)" oz status adm
check "  the DNS server srv answers a real query" expect_out "ok   server 127.0.0.2 udp://127.0.0.2:53 answers NOERROR for stage.test SOA" oz status adm
check "  the dead one doesn't" expect_out "FAIL server 127.0.0.1:5399 udp://127.0.0.1:5399 doesn't answer private.test SOA" oz status adm
check "  the database is sound" expect_out "ok   database: $T/srv.db, schema" oz status srv
check "  no ui section: the web UI isn't checked" expect_out "     web UI: no ui section in config.yaml: not checked" oz status srv
check "  certwatch watches the certificate's files" expect_out "ok   certwatch: watching 2 file(s), no renewal since the agent started" oz status srv

step "a change on srv"
check "new.stage.test doesn't exist yet, through adm" expect_dns 127.0.0.4 new.stage.test "NXDOMAIN "
check "a site written into the database" sql srv "INSERT INTO sites (name, upstream, certificate) VALUES ('new.stage.test', 'http://127.0.0.1:9000', 'srv')"
check "status sees it isn't applied" expect_out "isn't applied (run ozone apply)" oz status srv
check "apply" expect_out "applied" oz apply srv
# Forwarded answers aren't cached: no wait, even right after a NXDOMAIN.
check "the new name resolves through adm at once" expect_dns 127.0.0.4 new.stage.test "NOERROR 127.0.0.2"
check "the new site is served" https new.stage.test 127.0.0.2 "hello from upstream" srv

step "web UI on srv"
# As an operator would, through the API the app uses: the account set up
# on first run, a site added with a certificate picked from the list,
# another left on plain HTTP. The build must carry the app itself, too.
"$OZONE" ui --listen 127.0.0.2:2080 --config "$T/srv.yaml" >>"$T/ui-srv.log" 2>&1 &
pids+=($!)
"$OZONE" ui --listen 127.0.0.3:2080 --config "$T/adm.yaml" >>"$T/ui-adm.log" 2>&1 &
pids+=($!)
UI=http://127.0.0.2:2080 AGENT=srv
on() { # on AGENT: the UI the next calls go to
	AGENT=$1
	case $1 in srv) UI=http://127.0.0.2:2080 ;; adm) UI=http://127.0.0.3:2080 ;; esac
}
api() { # api METHOD PATH [JSON]: with the session and its CSRF token
	local csrf
	csrf=$(cat "$T/csrf-$AGENT" 2>/dev/null || true)
	curl -s --max-time 30 -b "$T/jar-$AGENT" -c "$T/jar-$AGENT" -X "$1" -H "X-CSRF-Token: $csrf" \
		${3:+-H 'Content-Type: application/json' --data "$3"} -w '\n%{http_code}' "$UI$2"
}
session() { # session ENDPOINT USER PASSWORD: log in (or set up), keep the CSRF token
	curl -s -c "$T/jar-$AGENT" -H 'Content-Type: application/json' \
		--data "{\"user\":\"$2\",\"password\":\"$3\"}" "$UI/api/$1" | json csrf >"$T/csrf-$AGENT"
}
sum_srv=$(sha256sum "$T/srv.yaml")
check "the app is built into the binary" retry 20 expect_http "$UI/sites/new" '<div id="root"></div>'
check "first run: the UI says it has no account" expect_out '"needs_setup":true' api GET /api/session
check "  logging in says to run ozone passwd" expect_out "There is no account yet: run ozone passwd on the agent." \
	curl -s -H 'Content-Type: application/json' --data '{"user":"admin","password":"staging password 1"}' "$UI/api/login"
check "  the web can't set it" expect_out "404" api POST /api/setup '{"user":"evil","password":"another password"}'
check "  a short password is refused by ozone passwd" expect_out "at least 8 characters" \
	bash -c "echo short | '$OZONE' passwd --user admin --config '$T/srv.yaml'"
check "  ozone passwd sets it" bash -c "echo 'staging password 1' | '$OZONE' passwd --user admin --config '$T/srv.yaml'"
check "  the UI knows" expect_out '"needs_setup":false' api GET /api/session
check "the API wants a session" expect_out '"error":"not logged in"' curl -s "$UI/api/sites"
check "a wrong password is refused" expect_out "401" curl -s -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' --data '{"user":"admin","password":"nope"}' "$UI/api/login"
check "log in" session login admin "staging password 1"
check "the certificate is offered with what it covers" expect_out '"names":["*.stage.test","*.admin.test"]' api GET '/api/certificates?for=added.stage.test'
check "  and says it covers the name" expect_out '"covers":true' api GET '/api/certificates?for=added.stage.test'
check "  certificates are read-only" expect_out "404" api DELETE /api/certificates/srv
check "a certificate that doesn't cover the name is refused" expect_out "covers *.stage.test, *.admin.test, not added.example.org" \
	api POST /api/sites '{"name":"added.example.org","upstream":"http://127.0.0.1:9000","certificate":"srv"}'
check "a request without the CSRF token is refused" expect_out "403" curl -s -o /dev/null -w '%{http_code}' -b "$T/jar-srv" -X DELETE "$UI/api/sites/app.stage.test"
check "add a site with HTTPS on" expect_out '"https":true' \
	api POST /api/sites '{"name":"added.stage.test","upstream":"http://127.0.0.1:9000","certificate":"srv"}'
check "  twice is a conflict" expect_out "409" \
	api POST /api/sites '{"name":"added.stage.test","upstream":"http://127.0.0.1:9000"}'
check "add a site on plain HTTP" expect_out '"https":false' \
	api POST /api/sites '{"name":"plain.stage.test","upstream":"http://127.0.0.1:9000"}'
check "  served over HTTPS with the picked certificate" https added.stage.test 127.0.0.2 "hello from upstream" srv
check "  its name resolves through adm at once" expect_dns 127.0.0.4 added.stage.test "NOERROR 127.0.0.2"
check "  the plain site is served over HTTP, not redirected" expect_http "http://127.0.0.2/" "hello from upstream" -H "Host: plain.stage.test"
check "  config.yaml untouched" bash -c "[ \"\$(sha256sum '$T/srv.yaml')\" = '$sum_srv' ]"
check "  an imported site can be edited, given aliases" expect_out '"aliases":["down","old-down.stage.test"]' \
	api PUT /api/sites/down.stage.test '{"name":"down.stage.test","upstream":"http://127.0.0.1:9001","certificate":"srv","aliases":["Down"," old-down.stage.test",""]}'
check "    a full-name alias resolves" expect_dns 127.0.0.2 old-down.stage.test "NOERROR 127.0.0.2"
check "    and redirects over HTTPS" expect_http "https://old-down.stage.test/a?b=1" "308 https://down.stage.test/a?b=1" --resolve old-down.stage.test:443:127.0.0.2 --cacert "$T/certs/srv/fullchain.pem"
check "    and over HTTP, straight to https" expect_http "http://127.0.0.2/a" "308 https://down.stage.test/a" -H "Host: old-down.stage.test"
check "    a single-label alias redirects over HTTP" expect_http "http://127.0.0.2/" "308 https://down.stage.test/" -H "Host: down"
check "    an alias outside the zones is refused" expect_out "is not under any of this agent's zones" \
	api PUT /api/sites/down.stage.test '{"name":"down.stage.test","upstream":"http://127.0.0.1:9001","certificate":"srv","aliases":["down.example.org"]}'
check "    an alias the certificate doesn't cover is refused" expect_out "not the alias x.y.stage.test" \
	api PUT /api/sites/down.stage.test '{"name":"down.stage.test","upstream":"http://127.0.0.1:9001","certificate":"srv","aliases":["x.y.stage.test"]}'
check "    another site's name can't be an alias" expect_out "is the name of site added.stage.test" \
	api PUT /api/sites/down.stage.test '{"name":"down.stage.test","upstream":"http://127.0.0.1:9001","certificate":"srv","aliases":["added.stage.test"]}'
check "  ozone check agrees with the database the UI wrote" expect_out "6 site(s)" oz check srv
check "  the UI's lookup asks the agent's resolver" expect_out '"values":["127.0.0.2"]' api GET '/api/dns/lookup?name=added.stage.test&type=A'
check "  the overview answers from the last checks" expect_out '"problems":1' api GET '/api/overview?fresh=1'
check "  the configuration view shows where the sites listen" expect_out '"group":"Listening","key":"HTTPS","value":"127.0.0.2:443","origin":"derived"' api GET /api/config
check "remove the plain site" expect_out "204" api DELETE /api/sites/plain.stage.test
check "  gone from DNS" expect_dns 127.0.0.2 plain.stage.test "NXDOMAIN "

step "web UI on srv: an API token"
bapi() { # bapi SECRET METHOD PATH [JSON]: with a bearer token, no session
	curl -s --max-time 30 -H "Authorization: Bearer $1" -X "$2" \
		${4:+-H 'Content-Type: application/json' --data "$4"} -w '\n%{http_code}' "$UI$3"
}
tok=$(curl -s -b "$T/jar-$AGENT" -H "X-CSRF-Token: $(cat "$T/csrf-$AGENT")" -H 'Content-Type: application/json' \
	--data '{"name":"stage-bot","scope":"sites"}' "$UI/api/tokens" | json secret)
check "a sites token adds a site, without a session" expect_out '"name":"bot.stage.test"' \
	bapi "$tok" POST /api/sites '{"name":"bot.stage.test","upstream":"http://127.0.0.1:9000","certificate":"srv","aliases":[]}'
check "  its name answers" retry 10 expect_dns 127.0.0.2 bot.stage.test "NOERROR 127.0.0.2"
check "  the token can't change DNS" expect_out "403" bapi "$tok" PUT /api/dns/settings '{"enabled":true}'
check "  nor manage tokens" expect_out "403" bapi "$tok" GET /api/tokens
check "  it removes the site" expect_out "204" bapi "$tok" DELETE /api/sites/bot.stage.test
check "the token revoked from the UI" expect_out "204" api DELETE /api/tokens/stage-bot
check "  is refused at once" expect_out "401" bapi "$tok" GET /api/sites

step "web UI on srv: health checks undo a change that breaks a site"
hc='"name":"hc.stage.test","certificate":"srv","aliases":[],"health_checks":[{"path":"/","status":200}]'
check "a site with a health check" expect_out '"health_checks":[{"path":"/","status":200}]' \
	api POST /api/sites "{$hc,\"upstream\":\"http://127.0.0.1:9000\"}"
check "  the status runs it" expect_out "ok   hc.stage.test: health check GET /: 200" oz status srv
check "  a dead upstream is undone" expect_out "hc.stage.test: GET /: answered 502, want 200" \
	api PUT /api/sites/hc.stage.test "{$hc,\"upstream\":\"http://127.0.0.1:9001\"}"
check "  the database kept the upstream" expect_out '"upstream":"http://127.0.0.1:9000"' api GET /api/sites/hc.stage.test
check "  and the agent serves it still" https hc.stage.test 127.0.0.2 "hello from upstream" srv

step "web UI on srv: the MCP endpoint"
tok=$(curl -s -b "$T/jar-$AGENT" -H "X-CSRF-Token: $(cat "$T/csrf-$AGENT")" -H 'Content-Type: application/json' \
	--data '{"name":"stage-mcp","scope":"sites"}' "$UI/api/tokens" | json secret)
check "initialize" expect_out '"protocolVersion":"2025-06-18"' bapi "$tok" POST /api/mcp \
	'{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"staging","version":"1"}}}'
check "  tools/list has the site tools" expect_out '"name":"update_site"' bapi "$tok" POST /api/mcp '{"jsonrpc":"2.0","id":2,"method":"tools/list"}'
check "  a tool removes the site" expect_out '"text":"done"' bapi "$tok" POST /api/mcp \
	'{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"remove_site","arguments":{"name":"hc.stage.test"}}}'
check "  it is gone" expect_out "404" api GET /api/sites/hc.stage.test
check "  the token revoked" expect_out "204" api DELETE /api/tokens/stage-mcp

step "web UI on srv: a request's detail"
# A request with credentials through a site, and a DNS query: their
# detail, by id, has the headers (the credentials masked) and the answer.
log_id() { # log_id PYTHON-CONDITION: the id of the newest entry of srv's log (e) it holds for
	api GET "/api/logs?tail=500" | head -1 | python3 -c 'import json, sys
for e in reversed(json.load(sys.stdin)["entries"]):
    if eval(sys.argv[1]):
        print(e["id"])
        sys.exit(0)
sys.exit(1)' "$1"
}
detail_has() { # detail_has ID PYTHON-CONDITION: GET /api/logs/ID's entry (e) and its detail (d) pass it
	api GET "/api/logs/$1" | head -1 | python3 -c 'import json, sys
e = json.load(sys.stdin); d = e["detail"]
h = {x["name"]: x["value"] for x in d.get("request_headers", [])}
r = {x["name"]: x["value"] for x in d.get("response_headers", [])}
if not eval(sys.argv[1]):
    print(json.dumps(e))
    sys.exit(1)' "$2"
}
check "a request with an Authorization header and a cookie" expect_http "https://app.stage.test/detail-check?x=1" "404" \
	--resolve app.stage.test:443:127.0.0.2 --cacert "$T/certs/srv/fullchain.pem" \
	-H "Authorization: Bearer staging-secret-1" -H "Cookie: session=staging-secret-2" -H "X-Api-Key: staging-secret-3" -H "X-Staging: visible"
check "  is in the log, with an id" retry 10 log_id 'e.get("uri") == "/detail-check?x=1"'
http_id=$(log_id 'e.get("uri") == "/detail-check?x=1"' || true)
check "  the list carries no headers" bash -c "! curl -s -b '$T/jar-srv' '$UI/api/logs?tail=500' | grep -q request_headers"
check "  its detail has the request's headers" detail_has "$http_id" 'h.get("X-Staging") == "visible" and h.get("User-Agent", "").startswith("curl/")'
check "    the credentials masked" detail_has "$http_id" 'h.get("Authorization") == "•••" and h.get("Cookie") == "•••" and h.get("X-Api-Key") == "•••"'
check "    none of them anywhere" bash -c "! curl -s -b '$T/jar-srv' '$UI/api/logs/$http_id' | grep -q staging-secret"
check "  the response's headers and the upstream" detail_has "$http_id" 'r.get("Server") and d.get("upstream") == "127.0.0.1:9000" and d.get("upstream_status") == 404'
check "a DNS query" expect_dns 127.0.0.2 app.stage.test "NOERROR 127.0.0.2"
check "  is in the log" retry 10 log_id 'e["kind"] == "dns" and e["host"] == "app.stage.test" and e.get("qtype") == "A"'
dns_id=$(log_id 'e["kind"] == "dns" and e["host"] == "app.stage.test" and e.get("qtype") == "A"' || true)
check "  its detail has the answer" detail_has "$dns_id" 'e["rcode"] == "NOERROR" and d["answer"][0]["type"] == "A" and d["answer"][0]["value"] == "127.0.0.2" and d["answer"][0]["ttl"] > 0'
check "an unknown id is a 404 that says why" expect_out "no longer in the agent's memory" api GET /api/logs/AAAAAAAAAAAAAAAAAAAAAA
check "its link is served the app" expect_http "$UI/logs/r/$http_id" '<div id="root"></div>'

step "web UI on adm: DNS servers"
on adm
check "adm's account from its console" bash -c "echo 'staging password 2' | '$OZONE' passwd --user admin --config '$T/adm.yaml'"
check "  log in" retry 20 session login admin "staging password 2"
check "the imported record is in a group for its domain" expect_out '"groups":[{"id":1,"name":"private.test","records":[{"id":1,"name":"hermes.private.test","type":"A","value":"192.0.2.10"}]}]' api GET /api/dns
no_kind() { ! api GET /api/dns | grep -q '"kind"'; }
check "  zones have no kind" no_kind
check "the imported DNS servers are listed" expect_out '"name":"127.0.0.1:5399","upstreams":[{"proto":"udp","addr":"127.0.0.1:5399","server_name":""}],"names":["private.test"]' api GET /api/dns
srv_id=$(api GET /api/dns | head -1 | python3 -c 'import json, sys; print([s["id"] for s in json.load(sys.stdin)["servers"] if s["name"] == "127.0.0.2"][0])')
check "rename srv's server, down.stage.test excepted" expect_out '"except":["down.stage.test"]' \
	api PUT "/api/dns/servers/$srv_id" '{"name":"srv","upstreams":[{"proto":"udp","addr":"127.0.0.2"}],"names":["stage.test"],"except":["down.stage.test"],"no_fallback":true}'
check "  an excepted name with no other server: REFUSED" expect_dns 127.0.0.4 down.stage.test "REFUSED "
check "add a server for all of test, over TCP" expect_out '"name":"all of test"' \
	api POST /api/dns/servers '{"name":"all of test","upstreams":[{"proto":"tcp","addr":"127.0.0.2"}],"names":["test"]}'
check "  the excepted name goes to the next most specific server" expect_dns 127.0.0.4 down.stage.test "NOERROR 127.0.0.2"
check "    which answered it" expect_out '"server":"all of test"' curl -s "http://127.0.0.3:2019/ozone/lookup?name=down.stage.test"
check "  the others still go to srv" expect_out '"server":"srv"' curl -s "http://127.0.0.3:2019/ozone/lookup?name=app.stage.test"
check "  and the query log says so" expect_out '"server":"all of test"' api GET /api/logs
check "a server whose answers must not be 127.0.0.0/8" expect_out '"reject":["127.0.0.0/8"]' \
	api POST /api/dns/servers '{"name":"guard","upstreams":[{"addr":"127.0.0.2"}],"names":["trap.stage.test"],"reject":["127.0.0.0/8"]}'
guard_id=$(api GET /api/dns | head -1 | python3 -c 'import json, sys; print([s["id"] for s in json.load(sys.stdin)["servers"] if s["name"] == "guard"][0])')
check "  its rejected answer is a failure: SERVFAIL" expect_dns 127.0.0.4 trap.stage.test "SERVFAIL "
check "  asked directly, it says the answer is rejected" expect_out '"rejected":true' api GET "/api/dns/lookup?name=trap.stage.test&server=$guard_id"
check "  an unknown server id is a 404" expect_out "404" api GET "/api/dns/lookup?name=trap.stage.test&server=999"
check "  removed, the name resolves through srv again" expect_out "204" api DELETE "/api/dns/servers/$guard_id"
check "    at once" expect_dns 127.0.0.4 trap.stage.test "NOERROR 127.0.0.2"
check "a group of records" expect_out '"name":"Lab","records":[]' api POST /api/dns/groups '{"name":"Lab"}'
lab_id=$(api GET /api/dns | head -1 | python3 -c 'import json, sys; print([g["id"] for g in json.load(sys.stdin)["groups"] if g["name"] == "Lab"][0])')
check "  a record in it, inside the authoritative sites zone" expect_out '"group_id":'"$lab_id" \
	api POST /api/dns/records '{"name":"nas.admin.test","type":"A","value":"192.0.2.99","group_id":'"$lab_id"'}'
check "    answered" expect_dns 127.0.0.4 nas.admin.test "NOERROR 192.0.2.99"
check "    other names of the zone still NXDOMAIN" expect_dns 127.0.0.4 other.admin.test "NXDOMAIN "
check "  a record without a group is refused" expect_out "group_id is required" \
	api POST /api/dns/records '{"name":"x.admin.test","type":"A","value":"192.0.2.98"}'
check "  a record on a site's name is refused" expect_out "is the name of site ui.admin.test" \
	api POST /api/dns/records '{"name":"ui.admin.test","type":"A","value":"192.0.2.98","group_id":'"$lab_id"'}'
check "  a site on a record's name is refused" expect_out "is the name of site nas.admin.test" \
	api POST /api/sites '{"name":"nas.admin.test","upstream":"http://127.0.0.1:9000"}'
check "  removed, with its records" expect_out "204" api DELETE "/api/dns/groups/$lab_id"
check "    gone from DNS" expect_dns 127.0.0.4 nas.admin.test "NXDOMAIN "
check "a sites zone naming sites can't be removed" expect_out "409" api DELETE /api/dns/zones/admin.test
# Override: a record for one name of a domain a DNS server answers.
check "a group of overrides" expect_out '"name":"Stage overrides"' api POST /api/dns/groups '{"name":"Stage overrides"}'
ov_id=$(api GET /api/dns | head -1 | python3 -c 'import json, sys; print([g["id"] for g in json.load(sys.stdin)["groups"] if g["name"] == "Stage overrides"][0])')
check "  a record overriding one name of stage.test" expect_out '"name":"pinned.stage.test"' \
	api POST /api/dns/records '{"name":"pinned.stage.test","type":"A","value":"192.0.2.77","group_id":'"$ov_id"'}'
check "    answered by adm itself" expect_dns 127.0.0.4 pinned.stage.test "NOERROR 192.0.2.77"
check "    the domain's other names still go to srv" expect_dns 127.0.0.4 app.stage.test "NOERROR 127.0.0.2"
check "      by its DNS server" expect_out '"server":"srv"' curl -s "http://127.0.0.3:2019/ozone/lookup?name=app.stage.test"
check "a zone" expect_out '"suffix":"lab.test","mode":"explicit","names":[]' api POST /api/dns/zones '{"suffix":"lab.test","mode":"explicit"}'
check "DNS settings that nobody could query are refused" expect_out "nobody could query it" api PUT /api/dns/settings '{"enabled":true,"listen":["127.0.0.4"],"allow":[]}'
check "  and nothing changed" expect_dns 127.0.0.4 pinned.stage.test "NOERROR 192.0.2.77"
check "ozone check agrees with adm's database" expect_out "2 zone(s), 1 site(s), 1 certificate(s), DNS on 127.0.0.4, 3 DNS server(s), 2 record(s)" oz check adm
on srv

step "DNS during reloads"
python3 - >"$T/load" <<'EOF' &
import random, socket, struct, time
lost = sent = 0
end = time.time() + 6
while time.time() < end:
    qid = random.randrange(65536)
    q = struct.pack(">HHHHHH", qid, 0x0100, 1, 0, 0, 0) + b"\x03app\x05stage\x04test\x00" + struct.pack(">HH", 1, 1)
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(1)
    s.sendto(q, ("127.0.0.2", 53)); sent += 1
    try:
        r = s.recv(512)
        if struct.unpack(">H", r[:2])[0] != qid or r[3] & 15 != 0: lost += 1
    except socket.timeout:
        lost += 1
    s.close()
print(sent, lost)
EOF
load=$!
for i in 1 2 3 4 5 6; do
	# Each change through the UI is a reload.
	if [ $((i % 2)) -eq 1 ]; then
		api DELETE /api/sites/new.stage.test >/dev/null
	else
		api POST /api/sites '{"name":"new.stage.test","upstream":"http://127.0.0.1:9000","certificate":"srv"}' >/dev/null
	fi
	sleep 0.5
done
wait "$load"
read -r sent lost <"$T/load"
check "no query lost across 6 reloads ($lost of $sent lost)" test "$lost" -eq 0

step "certificate renewal"
old_day=$(cert_day srv)
new_cert srv 90
new_day=$(cert_day srv)
check "srv's certificate files replaced ($old_day -> $new_day)" test "$old_day" != "$new_day"
check "certwatch reloads, the new certificate is served" retry 30 expect_out "ok   app.stage.test: certificate srv valid until $new_day" oz status srv
check "  verified by a client trusting only the new one" https app.stage.test 127.0.0.2 "hello from upstream" srv
check "  status counts the reload" expect_out "reload(s) after a renewal, the last at" oz status srv

step "restart"
kill "$srv_pid"
wait "$srv_pid" 2>/dev/null || true
start_agent srv
srv_pid=$last_pid
check "srv back on its saved config" retry 20 expect_dns 127.0.0.2 app.stage.test "NOERROR 127.0.0.2"
check "apply after restart is a no-op" expect_out "already running" oz apply srv
check "a request's link is gone after the restart" expect_out "no longer in the agent's memory" api GET "/api/logs/$http_id"

step "a certificate that no longer loads"
# A second certificate on srv, for down.stage.test alone.
mkdir -p "$T/certs/extra"
new_cert extra 30
sed -i "s#^certificates:#certificates:\n  - {name: extra, cert: $T/certs/extra/fullchain.pem, key: $T/certs/extra/privkey.pem}#" "$T/srv.yaml"
check "down.stage.test moved to a certificate of its own" sql srv "UPDATE sites SET certificate = 'extra' WHERE name = 'down.stage.test'"
check "  applied" expect_out "applied" oz apply srv
check "  served with it" https down.stage.test 127.0.0.2 "502" extra
mv "$T/certs/extra/privkey.pem" "$T/certs/extra/privkey.pem.away"
kill "$srv_pid"
wait "$srv_pid" 2>/dev/null || true
# Its autosaved config names the missing key: Caddy alone would refuse to
# start on it, and srv would answer nothing.
start_agent srv
srv_pid=$last_pid
check "key removed, srv restarted: DNS still answers" retry 20 expect_dns 127.0.0.2 app.stage.test "NOERROR 127.0.0.2"
check "  the other sites are served" https app.stage.test 127.0.0.2 "hello from upstream" srv
check "  the site's name still resolves" expect_dns 127.0.0.2 down.stage.test "NOERROR 127.0.0.2"
check "  the site isn't served in clear" expect_http "http://127.0.0.2/" "308 https://down.stage.test/" -H "Host: down.stage.test"
check "  nor over HTTPS" expect_http "https://down.stage.test/" "000" --resolve down.stage.test:443:127.0.0.2 -k
check "  apply (as after each start) leaves it out" expect_out "warning: certificate extra: open $T/certs/extra/privkey.pem" oz apply srv
check "    and serves the rest" https app.stage.test 127.0.0.2 "hello from upstream" srv
check "  status names the certificate" expect_out "FAIL certificate extra: open $T/certs/extra/privkey.pem" oz status srv
check "    and the site" expect_out "FAIL down.stage.test: certificate extra can't be loaded: not served over HTTPS" oz status srv
mv "$T/certs/extra/privkey.pem.away" "$T/certs/extra/privkey.pem"
check "key restored, apply" expect_out "applied" oz apply srv
check "  the site is served over HTTPS again" https down.stage.test 127.0.0.2 "502" extra
check "  status is back to the dead upstream alone" expect_out "1 problem(s)" oz status srv

step "password recovery"
check "ozone passwd sets srv's account from the shell" bash -c "echo 'recovered password 1' | '$OZONE' passwd --user admin --config '$T/srv.yaml'"
check "  the UI's sessions end" retry 10 expect_out '"error":"not logged in"' api GET /api/sites
check "  the old password is refused" expect_out "401" curl -s -o /dev/null -w '%{http_code}' -H 'Content-Type: application/json' --data '{"user":"admin","password":"staging password 1"}' "$UI/api/login"
check "  the new one logs in" session login admin "recovered password 1"
check "the web can't change it" expect_out "404" api POST /api/password '{"current":"recovered password 1","next":"changed password 1"}'

printf '\n%d passed, %d failed\n' "$pass" "$fail"
if [ "$fail" -gt 0 ]; then
	for a in srv adm ui-srv ui-adm; do
		echo "--- $a log (tail)"
		tail -8 "$T/$a.log"
	done
	exit 1
fi
