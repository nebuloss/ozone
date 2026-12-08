#!/bin/sh
#
# ozone installer.
#
#   curl -fsSL https://raw.githubusercontent.com/nebuloss/ozone/main/scripts/install.sh | sh -s -- --systemd
#
# Downloads the release archive for this machine, checks its SHA-256 against
# the published checksum file, and installs ozone (the agent) into
# PREFIX/bin. Nothing else is written unless --systemd is given.
#
# Environment:
#   OZONE_VERSION   tag to install, e.g. v0.1.0     (default: latest release)
#   PREFIX          install prefix                  (default: /usr/local)
#   OZONE_BASE_URL  where to fetch archives from    (default: GitHub releases)
#
# Flags:
#   --systemd         also create the ozone user, /etc/ozone, the agent's
#                     unit and the web UI's, and (re)start them
#   --cert-group <g>  with --systemd: let both units read the certificates
#                     through group <g> (a drop-in, certs.conf). Certimate's
#                     files bind-mounted into an unprivileged container are
#                     root:root 0640 there: use --cert-group root. Kept on
#                     later installs without the flag.
#   --uninstall       remove what this script installed (keeps /var/lib/ozone)
#   --version <tag>   same as OZONE_VERSION
#   --prefix <path>   same as PREFIX
#
set -eu

REPO="nebuloss/ozone"
BINARIES="ozone"
PREFIX="${PREFIX:-/usr/local}"
VERSION="${OZONE_VERSION:-}"
WITH_SYSTEMD=0
UNINSTALL=0
CERT_GROUP=""

TMP=""
cleanup() { if [ -n "$TMP" ]; then rm -rf "$TMP"; fi; }
trap cleanup EXIT INT TERM

say() { printf '%s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || die "$1 is required but not installed"; }

while [ $# -gt 0 ]; do
	case "$1" in
	--systemd) WITH_SYSTEMD=1 ;;
	--uninstall) UNINSTALL=1 ;;
	--cert-group)
		shift
		[ $# -gt 0 ] || die "--cert-group needs a group"
		CERT_GROUP="$1"
		;;
	--version)
		shift
		[ $# -gt 0 ] || die "--version needs a tag"
		VERSION="$1"
		;;
	--prefix)
		shift
		[ $# -gt 0 ] || die "--prefix needs a path"
		PREFIX="$1"
		;;
	-h | --help)
		sed -n '3,27p' "$0" | sed 's/^# \{0,1\}//'
		exit 0
		;;
	*) die "unknown option: $1 (try --help)" ;;
	esac
	shift
done

writable() {
	target="$1"
	while [ ! -e "$target" ]; do target="$(dirname "$target")"; done
	[ -w "$target" ]
}

SERVICE="ozone"
STATE="/var/lib/ozone"
UNIT="/etc/systemd/system/$SERVICE.service"
UI_UNIT="/etc/systemd/system/$SERVICE-ui.service"
SERVICE_USER="$SERVICE"

if [ "$(id -u)" -eq 0 ]; then
	SUDO=""
elif [ "$WITH_SYSTEMD" -eq 0 ] && writable "$PREFIX/bin"; then
	SUDO=""
elif command -v sudo >/dev/null 2>&1; then
	SUDO="sudo"
else
	die "run as root, or install sudo"
fi

if [ "$UNINSTALL" -eq 1 ]; then
	if [ -f "$UNIT" ]; then
		$SUDO systemctl disable --now "$SERVICE.service" "$SERVICE-ui.service" 2>/dev/null || true
		$SUDO rm -f "$UNIT" "$UI_UNIT"
		$SUDO rm -rf "$UNIT.d" "$UI_UNIT.d"
		$SUDO systemctl daemon-reload
	fi
	for b in $BINARIES; do $SUDO rm -f "$PREFIX/bin/$b"; done
	say "ozone removed; $STATE is kept"
	exit 0
fi

if [ -n "$CERT_GROUP" ]; then
	[ "$WITH_SYSTEMD" -eq 1 ] || die "--cert-group needs --systemd"
	getent group "$CERT_GROUP" >/dev/null 2>&1 || die "no group $CERT_GROUP"
fi
need curl
need tar
need sha256sum

case "$(uname -s)" in
Linux) os=linux ;;
*) die "unsupported OS: $(uname -s)" ;;
esac
case "$(uname -m)" in
x86_64 | amd64) arch=amd64 ;;
aarch64 | arm64) arch=arm64 ;;
*) die "unsupported architecture: $(uname -m)" ;;
esac

if [ -z "$VERSION" ]; then
	VERSION="$(curl -fsSL "https://api.github.com/repos/$REPO/releases/latest" |
		sed -n 's/.*"tag_name": *"\([^"]*\)".*/\1/p' | head -n 1)"
	[ -n "$VERSION" ] || die "could not find the latest release of $REPO"
fi
BASE_URL="${OZONE_BASE_URL:-https://github.com/$REPO/releases/download/$VERSION}"

name="ozone_${VERSION}_${os}_${arch}"
TMP="$(mktemp -d)"
say "downloading $name"
curl -fsSL -o "$TMP/$name.tar.gz" "$BASE_URL/$name.tar.gz"
curl -fsSL -o "$TMP/checksums.txt" "$BASE_URL/ozone_${VERSION}_checksums.txt"
(cd "$TMP" && grep " $name.tar.gz\$" checksums.txt | sha256sum -c -) >/dev/null ||
	die "checksum mismatch for $name.tar.gz"
tar -C "$TMP" -xzf "$TMP/$name.tar.gz"

$SUDO mkdir -p "$PREFIX/bin"
for b in $BINARIES; do
	$SUDO install -m 0755 "$TMP/$name/$b" "$PREFIX/bin/$b"
done
say "installed ozone $VERSION into $PREFIX/bin"

if [ "$WITH_SYSTEMD" -eq 1 ]; then
	need systemctl
	if ! id "$SERVICE_USER" >/dev/null 2>&1; then
		$SUDO useradd --system --no-create-home --home-dir "$STATE" \
			--shell /usr/sbin/nologin "$SERVICE_USER"
	fi
	sed "s#/usr/local/bin/#$PREFIX/bin/#g" "$TMP/$name/deploy/$SERVICE.service" |
		$SUDO tee "$UNIT" >/dev/null
	sed "s#/usr/local/bin/#$PREFIX/bin/#g" "$TMP/$name/deploy/$SERVICE-ui.service" |
		$SUDO tee "$UI_UNIT" >/dev/null
	if [ -n "$CERT_GROUP" ]; then
		for u in "$UNIT" "$UI_UNIT"; do
			$SUDO mkdir -p "$u.d"
			printf '%s\n' "[Service]" \
				"# Written by install.sh --cert-group: the certificates are read" \
				"# through this group (Certimate's files are root:root 0640 in an" \
				"# unprivileged container's bind mount)." \
				"SupplementaryGroups=$CERT_GROUP" | $SUDO tee "$u.d/certs.conf" >/dev/null
		done
		say "both units read the certificates through group $CERT_GROUP"
	fi
	$SUDO systemctl daemon-reload
	$SUDO systemctl enable "$SERVICE.service" "$SERVICE-ui.service" >/dev/null
	# config.yaml is root's: provisioning writes it, everything reads it.
	# What the web UI edits is in the database, in the state directory
	# both units share (the ozone user's, 0700).
	$SUDO install -d -m 0755 -o root -g root /etc/ozone
	if $SUDO test -f /etc/ozone/config.yaml; then
		$SUDO chown root:root /etc/ozone/config.yaml
		$SUDO chmod 0644 /etc/ozone/config.yaml
	fi
	$SUDO install -d -m 0700 -o "$SERVICE_USER" -g "$SERVICE_USER" "$STATE"
	if $SUDO test -f "$STATE/ozone.db"; then
		$SUDO chown "$SERVICE_USER:$SERVICE_USER" "$STATE/ozone.db"
		$SUDO chmod 0600 "$STATE/ozone.db"
	fi
	$SUDO systemctl restart "$SERVICE.service"
	# Skipped by systemd until config.yaml exists.
	$SUDO systemctl restart "$SERVICE-ui.service"
	say "$SERVICE.service and $SERVICE-ui.service enabled and (re)started"
	if ! $SUDO test -f /etc/ozone/config.yaml; then
		say "next: write /etc/ozone/config.yaml (examples: https://github.com/$REPO/tree/main/deploy/agents),"
		say "then: ozone import && ozone apply && systemctl restart $SERVICE-ui"
	elif $SUDO grep -qE '^(zones|dns|sites|proxy_protocol):' /etc/ozone/config.yaml ||
		$SUDO test -f /etc/ozone/ui.passwd; then
		say "next: ozone import && ozone apply && systemctl restart $SERVICE-ui"
		say "(moves zones, dns, sites and the web UI's account into $STATE/ozone.db)"
	fi
	say "web UI: ozone passwd (its account, set on this console only), then open http://<this address>:2080/ (or its ui name)"
fi
