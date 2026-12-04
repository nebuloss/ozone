#!/usr/bin/env bash
# Staging run: two agents with the real binary, real DNS packets and real
# HTTPS, inside a private network namespace (unshare -rn), so ports 53, 80
# and 443 can be used without root or any system change.
#
#   scripts/remote.sh scripts/staging.sh      # on dev-build (also in CI)
#
# "srv" (127.0.0.2) serves stage.test. "adm" (127.0.0.3) serves admin.test,
# answers DNS on a second address (127.0.0.4, like adm-dns's 10.0.0.9) and
# forwards stage.test to srv. Both start empty, as after install, and get
# their config with `ozone apply`. Then: DNS through forwarding and its
# freshness, HTTPS, redirects, status, a change, DNS during reloads,
# certificate renewal, restart.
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
	XDG_CONFIG_HOME="$T/$1/config" XDG_DATA_HOME="$T/$1/data" \
		"$OZONE" run --resume >>"$T/$1.log" 2>&1 &
	pids+=($!)
	last_pid=$!
}
oz() { "$OZONE" "$1" --config "$T/$2.yaml" --managed "$T/$2.managed.yaml"; } # oz COMMAND AGENT

write_srv() { # write_srv [EXTRA-SITE]
	cat >"$T/srv.yaml" <<EOF
name: srv
address: 127.0.0.2
admin_listen: 127.0.0.2:2019
zones:
  - {suffix: stage.test, dns: authoritative}
dns:
  allow: [127.0.0.0/8]
certificates:
  - {name: srv, cert: $T/certs/srv/fullchain.pem, key: $T/certs/srv/privkey.pem}
sites:
  - {name: app.stage.test, upstream: "http://127.0.0.1:9000", certificate: srv, short_name: true}
  - {name: down.stage.test, upstream: "http://127.0.0.1:9001", certificate: srv}
EOF
	if [ -n "${1:-}" ]; then
		echo "  - {name: $1, upstream: \"http://127.0.0.1:9000\", certificate: srv}" >>"$T/srv.yaml"
	fi
}
cat >"$T/adm.yaml" <<EOF
name: adm
address: 127.0.0.3
admin_listen: 127.0.0.3:2019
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

step "setup"
mkdir -p "$T/certs/srv" "$T/certs/adm" "$T/www"
echo "hello from upstream" >"$T/www/index.html"
python3 -m http.server 9000 --bind 127.0.0.1 --directory "$T/www" >/dev/null 2>&1 &
pids+=($!)
new_cert srv 30
new_cert adm 30
write_srv
check "srv config validates" oz check srv
check "adm config validates" oz check adm
# Each starts empty with the default local admin endpoint, gets its file,
# and moves its admin endpoint to its own address: one at a time.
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
check "unknown name in srv's zone, through adm: NXDOMAIN" expect_dns 127.0.0.4 nope.stage.test "NXDOMAIN "
check "unknown name in adm's zone: NXDOMAIN" expect_dns 127.0.0.4 nope.admin.test "NXDOMAIN "
check "static record wins over its forwarder" expect_dns 127.0.0.4 hermes.private.test "NOERROR 192.0.2.10"
check "forwarder down, no fallback: SERVFAIL" expect_dns 127.0.0.4 x.private.test "SERVFAIL "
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
check "adm: only the dead private forwarder" expect_out "1 problem(s)" oz status adm
check "  forwarder to srv reachable" expect_out "ok   forwarder stage.test 127.0.0.2:53 reachable" oz status adm

step "a change on srv"
check "new.stage.test doesn't exist yet, through adm" expect_dns 127.0.0.4 new.stage.test "NXDOMAIN "
write_srv new.stage.test
check "status sees the file isn't applied" expect_out "isn't applied (run ozone apply)" oz status srv
check "apply" expect_out "applied" oz apply srv
# Forwarded answers aren't cached: no wait, even right after a NXDOMAIN.
check "the new name resolves through adm at once" expect_dns 127.0.0.4 new.stage.test "NOERROR 127.0.0.2"
check "the new site is served" https new.stage.test 127.0.0.2 "hello from upstream" srv

step "web UI"
# As an operator would: an account, the UI on srv, a site added with a
# certificate picked from the list, another one left on plain HTTP.
check "ozone passwd writes the account" bash -c "echo 'staging password 1' | '$OZONE' passwd --user admin --password-file '$T/ui.passwd'"
"$OZONE" ui --listen 127.0.0.2:2080 --config "$T/srv.yaml" --managed "$T/srv.managed.yaml" \
	--password-file "$T/ui.passwd" --insecure-cookie >>"$T/ui.log" 2>&1 &
pids+=($!)
UI=http://127.0.0.2:2080
uicurl() { curl -s --max-time 30 -b "$T/jar" -c "$T/jar" "$@"; }
csrf() { uicurl "$UI/sites" | sed -n 's/.*name="csrf" value="\([^"]*\)".*/\1/p' | head -n 1; }
check "the UI asks for a login" retry 20 expect_http "$UI/sites" "303 $UI/login"
check "a wrong password is refused" expect_http "$UI/login" "401" -d user=admin -d "password=not the password"
check "log in" expect_http "$UI/login" "303 $UI/" -c "$T/jar" -d user=admin -d "password=staging password 1"
check "the certificate is offered with what it covers" expect_out '<option value="srv">srv: *.stage.test, *.admin.test' uicurl "$UI/sites/edit"
check "a certificate that doesn't cover the name is refused" expect_out "covers *.stage.test, *.admin.test, not added.example.org" \
	uicurl "$UI/sites/save" -d "csrf=$(csrf)" -d name=added.example.org -d upstream=http://127.0.0.1:9000 -d certificate=srv
check "add a site with HTTPS on" expect_http "$UI/sites/save" "303 $UI/sites" -b "$T/jar" \
	-d "csrf=$(csrf)" -d name=added.stage.test -d upstream=http://127.0.0.1:9000 -d certificate=srv
check "add a site on plain HTTP" expect_http "$UI/sites/save" "303 $UI/sites" -b "$T/jar" \
	-d "csrf=$(csrf)" -d name=plain.stage.test -d upstream=http://127.0.0.1:9000
check "  served over HTTPS with the picked certificate" https added.stage.test 127.0.0.2 "hello from upstream" srv
check "  its name resolves through adm at once" expect_dns 127.0.0.4 added.stage.test "NOERROR 127.0.0.2"
check "  the plain site is served over HTTP, not redirected" expect_http "http://127.0.0.2/" "hello from upstream" -H "Host: plain.stage.test"
check "  written to managed.yaml, config.yaml untouched" bash -c "grep -q added.stage.test '$T/srv.managed.yaml' && ! grep -q added.stage.test '$T/srv.yaml'"
check "  the locked sites can't be removed" expect_out "locked in config.yaml" \
	uicurl -L "$UI/sites/delete" -d "csrf=$(csrf)" -d name=app.stage.test
check "  status agrees with what runs" expect_out "1 problem(s)" oz status srv
check "remove the plain site" expect_http "$UI/sites/delete" "303 $UI/sites" -b "$T/jar" -d "csrf=$(csrf)" -d name=plain.stage.test
check "  gone from DNS" expect_dns 127.0.0.2 plain.stage.test "NXDOMAIN "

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
	if [ $((i % 2)) -eq 1 ]; then write_srv; else write_srv new.stage.test; fi
	oz apply srv >/dev/null || true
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

step "restart"
kill "$srv_pid"
wait "$srv_pid" 2>/dev/null || true
start_agent srv
check "srv back on its saved config" retry 20 expect_dns 127.0.0.2 app.stage.test "NOERROR 127.0.0.2"
check "apply after restart is a no-op" expect_out "already running" oz apply srv

printf '\n%d passed, %d failed\n' "$pass" "$fail"
if [ "$fail" -gt 0 ]; then
	for a in srv adm; do
		echo "--- $a log (tail)"
		tail -8 "$T/$a.log"
	done
	exit 1
fi
