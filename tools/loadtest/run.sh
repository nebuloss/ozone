#!/bin/sh
# Load test of an agent, run from another machine (dev-build).
#
#   go build -o /tmp/ ./tools/loadtest/...      # origin, blast, dnsblast
#   /tmp/origin -addr :9080 &                    # the upstream, on this machine
#   add a site on the agent: loadtest.<zone> -> http://<this machine>:9080
#   SITE=https://loadtest.dev.patapouf.club AGENT=10.0.50.63 tools/loadtest/run.sh
#
# DNS: raise the agent's rate limit first (Settings > DNS), or every query
# past 200 a second from this machine is REFUSED.
set -eu
B=${BIN:-/tmp}/blast
D=${BIN:-/tmp}/dnsblast
S=${SITE:?the load-test site URL}
C="-connect ${AGENT:?the agent address}:443"
T=${DUR:-10s}
echo "## small requests (HTTPS, keep-alive)"
for c in 1 16 64 256 1024; do $B -mode req -c $c -d $T $C $S/small; done
echo "## a new TLS connection per request"
$B -mode req -c 64 -d $T -new $C $S/small
echo "## slow upstream (50 ms), many in flight"
$B -mode req -c 512 -d $T $C $S/slow
echo "## speed test: 6 parallel downloads, then uploads"
$B -mode down -c 6 -d $T $C "$S/down?mb=100"
$B -mode up -c 6 -d $T $C $S/up
echo "## small requests while 6 downloads run"
$B -mode down -c 6 -d 12s $C "$S/down?mb=100" >/tmp/loadtest-bg.txt &
sleep 1
$B -mode req -c 4 -d $T $C $S/small
wait
cat /tmp/loadtest-bg.txt
if [ -n "${NAMES:-}" ]; then
	echo "## DNS"
	for n in $NAMES; do $D -s "${AGENT}:53" -c 64 -d $T "$n"; done
fi
