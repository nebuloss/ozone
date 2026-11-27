#!/usr/bin/env bash
# Staging run: the full ozone lifecycle with the real binaries, real DNS
# packets and real HTTPS, inside a private network namespace (unshare -rn),
# so ports 53, 80 and 443 can be used without root or any system change.
#
#   scripts/remote.sh scripts/staging.sh      # on dev-build
#
# A controller and one agent serving the zone stage.test, enrolled through
# the CA, then: DNS answers (UDP and TCP), HTTPS routing, redirects, a push,
# a certificate renewal picked up by certwatch, an agent restart on its
# saved config, the status checks, the web UI, and DNS kept answering
# during reloads.
set -euo pipefail

if [ "${1:-}" != "--inside" ]; then
	cd "$(dirname "$0")/.."
	make build >/dev/null
	exec unshare -rn bash "$0" --inside "$PWD/dist"
fi
BIN=$2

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

# dnsq NAME [tcp]: print "RCODE addr,addr" from the agent's DNS on :53.
dnsq() {
	python3 - "$@" <<'EOF'
import random, socket, struct, sys
name, tcp = sys.argv[1], len(sys.argv) > 2
qid = random.randrange(65536)
q = struct.pack(">HHHHHH", qid, 0x0100, 1, 0, 0, 0)
q += b"".join(bytes([len(l)]) + l.encode() for l in name.split(".") if l) + b"\0" + struct.pack(">HH", 1, 1)
if tcp:
    s = socket.create_connection(("127.0.0.1", 53), timeout=2)
    s.sendall(struct.pack(">H", len(q)) + q)
    n = struct.unpack(">H", s.recv(2))[0]
    r = b""
    while len(r) < n:
        r += s.recv(n - len(r))
else:
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.settimeout(2)
    s.sendto(q, ("127.0.0.1", 53))
    r = s.recv(4096)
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
expect_dns() { # expect_dns NAME "RCODE addrs" [tcp]
	local got
	got=$(dnsq "$1" ${3:+tcp})
	[ "$got" = "$2" ] || { echo "got '$got', want '$2'"; return 1; }
}
expect_http() { # expect_http URL BODY-SUBSTRING-or-STATUS [curl args...]
	local url=$1 want=$2
	shift 2
	local out
	out=$(curl -s --max-time 5 -w '\n%{http_code} %{redirect_url}' "$@" "$url")
	grep -qF -- "$want" <<<"$out" || { echo "got: $out"; echo "want: $want"; return 1; }
}
https() { # https NAME WANT: through :443 with the staging CA trusted
	expect_http "https://$1/" "$2" --resolve "$1:443:127.0.0.1" --cacert "$T/certs/fullchain.pem"
}
ctl() { "$BIN/ozonectl" -dir "$T/ctl" "$@"; }

new_cert() { # new_cert DAYS
	openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days "$1" \
		-subj "/CN=stage.test" -addext "subjectAltName=DNS:*.stage.test,DNS:stage.test" \
		-keyout "$T/certs/privkey.pem.new" -out "$T/certs/fullchain.pem.new" 2>/dev/null
	# As Certimate does: the new files replace the old ones.
	mv "$T/certs/privkey.pem.new" "$T/certs/privkey.pem"
	mv "$T/certs/fullchain.pem.new" "$T/certs/fullchain.pem"
}
cert_day() { date -u -d "$(openssl x509 -enddate -noout -in "$T/certs/fullchain.pem" | cut -d= -f2)" +%F; }

start_agent() {
	XDG_CONFIG_HOME="$T/agent/config" XDG_DATA_HOME="$T/agent/data" \
		"$BIN/ozone" run --resume >>"$T/agent.log" 2>&1 &
	agent_pid=$!
	pids+=("$agent_pid")
}

step "setup"
mkdir -p "$T/ctl" "$T/certs" "$T/agent/config/caddy" "$T/www"
echo "hello from upstream" >"$T/www/index.html"
python3 -m http.server 9000 --bind 127.0.0.1 --directory "$T/www" >/dev/null 2>&1 &
pids+=($!)
new_cert 30

write_sites() { # write_sites [EXTRA-SITE-NAME]
	cat >"$T/ctl/sites.yaml" <<EOF
zones:
  stage: {agent: stage, suffixes: [stage.test], dns: authoritative}
agents:
  stage:
    address: 127.0.0.1
    admin_api: https://127.0.0.1:2021
    certs: $T/certs
    pki: $T/agent/pki
    dns:
      allow: [127.0.0.0/8]
      forwarders:
        - suffix: private.test
          upstreams: [{addr: "127.0.0.1:5399"}]
          no_fallback: true
sites:
  - {name: app.stage.test, zone: stage, upstream: "http://127.0.0.1:9000", short_name: true}
  - {name: down.stage.test, zone: stage, upstream: "http://127.0.0.1:9001"}
EOF
	if [ -n "${1:-}" ]; then
		echo "  - {name: $1, zone: stage, upstream: \"http://127.0.0.1:9000\"}" >>"$T/ctl/sites.yaml"
	fi
}
write_sites
check "sites.yaml validates" ctl check
check "CA created" ctl ca init
check "agent enrolled" ctl enroll stage "$T/enroll"
cp -r "$T/enroll/pki" "$T/agent/pki"
cp "$T/enroll/autosave.json" "$T/agent/config/caddy/autosave.json"
start_agent
check "agent answers the controller over mTLS" retry 20 ctl push -n

step "DNS"
check "app.stage.test, UDP" expect_dns app.stage.test "NOERROR 127.0.0.1"
check "app.stage.test, TCP" expect_dns app.stage.test "NOERROR 127.0.0.1" tcp
check "unknown name in the zone: NXDOMAIN" expect_dns nope.stage.test "NXDOMAIN "
check "forwarder down, no fallback: SERVFAIL" expect_dns x.private.test "SERVFAIL "
check "nowhere to forward: REFUSED" expect_dns example.org "REFUSED "

step "HTTP"
check "https://app.stage.test/ reaches the upstream" https app.stage.test "hello from upstream"
check "a dead upstream gives 502" https down.stage.test "502"
check "http:// redirects to https://" expect_http "http://127.0.0.1/x?y=1" "308 https://app.stage.test/x?y=1" -H "Host: app.stage.test"
check "http://app/ redirects to the site" expect_http "http://127.0.0.1/" "308 https://app.stage.test/" -H "Host: app"

step "status checks"
ctl status -public=false >"$T/status" || true
check "only the dead upstream is reported" grep -qx "1 problem(s)" "$T/status"
check "  which is down.stage.test" grep -q "FAIL down.stage.test: 127.0.0.1:9001 unreachable from stage" "$T/status"
check "  the certificate is read from the agent" grep -q "ok   app.stage.test: valid until $(cert_day)" "$T/status"
check "  DNS is checked through the agent" grep -q "ok   app.stage.test: stage answers 127.0.0.1" "$T/status"

step "push"
write_sites new.stage.test
check "the change is seen" sh -c "'$BIN/ozonectl' -dir '$T/ctl' push -n | grep -q 'would push'"
check "the change is pushed" sh -c "'$BIN/ozonectl' -dir '$T/ctl' push | grep -q 'stage    pushed'"
check "the new name resolves" retry 10 expect_dns new.stage.test "NOERROR 127.0.0.1"
check "the new site is served" https new.stage.test "hello from upstream"
check "a second push has nothing to do" sh -c "'$BIN/ozonectl' -dir '$T/ctl' push | grep -q 'up to date'"

step "DNS during reloads"
python3 - >"$T/load" <<'EOF' &
import random, socket, struct, time
lost = sent = 0
end = time.time() + 6
while time.time() < end:
    qid = random.randrange(65536)
    q = struct.pack(">HHHHHH", qid, 0x0100, 1, 0, 0, 0) + b"\x03app\x05stage\x04test\x00" + struct.pack(">HH", 1, 1)
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(1)
    s.sendto(q, ("127.0.0.1", 53)); sent += 1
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
	if [ $((i % 2)) -eq 1 ]; then write_sites; else write_sites new.stage.test; fi
	ctl push >/dev/null || true
	sleep 0.5
done
wait "$load"
read -r sent lost <"$T/load"
check "no query lost across 6 reloads ($lost of $sent lost)" test "$lost" -eq 0

step "certificate renewal"
old_day=$(cert_day)
new_cert 90
new_day=$(cert_day)
check "certificate files replaced ($old_day -> $new_day)" test "$old_day" != "$new_day"
served_new() { # status exits 1 for the dead upstream; only its output matters
	local out
	out=$(ctl status -public=false || true)
	grep -q "ok   app.stage.test: valid until $new_day" <<<"$out"
}
check "certwatch reloads, the new certificate is served" retry 30 served_new
check "  verified by a client trusting only the new one" https app.stage.test "hello from upstream"

step "agent restart"
kill "$agent_pid"
wait "$agent_pid" 2>/dev/null || true
start_agent
check "agent back on its saved config, nothing to push" retry 20 sh -c "'$BIN/ozonectl' -dir '$T/ctl' push -n | grep -q 'up to date'"
check "DNS answers again" retry 10 expect_dns new.stage.test "NOERROR 127.0.0.1"

step "web UI"
echo "staging password 123" | ctl passwd >/dev/null
ctl serve -listen 127.0.0.1:8390 -insecure-cookie -trust-proxy=false >>"$T/ui.log" 2>&1 &
pids+=($!)
check "UI up" retry 10 curl -sf -o /dev/null http://127.0.0.1:8390/login
curl -s -c "$T/jar" -o /dev/null -d user=admin -d "password=staging password 123" http://127.0.0.1:8390/login
check "login, then the status page shows the agent in sync" expect_http http://127.0.0.1:8390/ "running the current config" -b "$T/jar"
check "  and the sites" expect_http http://127.0.0.1:8390/sites "new.stage.test" -b "$T/jar"
check "a wrong password is refused" expect_http http://127.0.0.1:8390/login "401" -d user=admin -d password=wrong-password-x

printf '\n%d passed, %d failed\n' "$pass" "$fail"
if [ "$fail" -gt 0 ]; then
	echo "--- agent log (tail)"
	tail -20 "$T/agent.log"
	exit 1
fi
