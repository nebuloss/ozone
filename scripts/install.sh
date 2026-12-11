#!/bin/sh
#
# ozone installer.
#
#   curl -fsSL https://raw.githubusercontent.com/nebuloss/ozone/main/scripts/install.sh | sh -s -- --systemd
#   curl -fsSL https://raw.githubusercontent.com/nebuloss/ozone/main/scripts/install.sh | sh -s -- --openrc
#
# Downloads the release archive for this machine, checks its SHA-256 against
# the published checksum file, and installs ozone (the agent) into
# PREFIX/bin, keeping the binary it replaces as ozone.prev (README,
# "Rolling back"). Nothing else is written unless --systemd or --openrc is
# given. The services are restarted only when something changed: the same
# release installed again (builds are reproducible: the same bytes) with
# the same units leaves them running. The units' settings an admin
# overrides (GOMEMLIMIT: /etc/conf.d/ozone, or a systemd drop-in) are
# never touched.
#
# Environment:
#   OZONE_VERSION   tag to install, e.g. v0.1.0     (default: latest release)
#   PREFIX          install prefix                  (default: /usr/local)
#   OZONE_BASE_URL  where to fetch archives from    (default: GitHub releases)
#
# Flags:
#   --systemd         also create the ozone user, /etc/ozone, the agent's
#                     unit and the web UI's, and (re)start them
#   --openrc          the same for OpenRC (Alpine): /etc/init.d/ozone and
#                     ozone-ui, added to the default runlevel and (re)started
#   --cert-group <g>  with --systemd or --openrc: let both services read the
#                     certificates through group <g> (systemd: a drop-in,
#                     certs.conf; OpenRC: the ozone user joins <g>).
#                     Certimate's files bind-mounted into an unprivileged
#                     container are root:root 0640 there: use --cert-group
#                     root. Kept on later installs without the flag.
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
WITH_OPENRC=0
UNINSTALL=0
CERT_GROUP=""

TMP=""
cleanup() { if [ -n "$TMP" ]; then rm -rf "$TMP"; fi; }
# A trap on INT alone would remove TMP and carry on with the next command:
# exit instead, which runs the EXIT trap.
trap cleanup EXIT
trap 'exit 130' INT TERM

say() { printf '%s\n' "$*"; }
die() { printf 'error: %s\n' "$*" >&2; exit 1; }
need() { command -v "$1" >/dev/null 2>&1 || die "$1 is required but not installed"; }

while [ $# -gt 0 ]; do
	case "$1" in
	--systemd) WITH_SYSTEMD=1 ;;
	--openrc) WITH_OPENRC=1 ;;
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
		# Piped from curl, $0 is the shell, not this file.
		if [ -f "$0" ]; then
			sed -n '3,/^set -eu$/p' "$0" | sed '$d' | sed 's/^# \{0,1\}//'
		else
			say "see the comments at the top of https://github.com/nebuloss/ozone/blob/main/scripts/install.sh"
		fi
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
INITD="/etc/init.d/$SERVICE"
UI_INITD="/etc/init.d/$SERVICE-ui"
SERVICE_USER="$SERVICE"
WITH_SERVICE=$((WITH_SYSTEMD + WITH_OPENRC))
[ "$WITH_SERVICE" -le 1 ] || die "--systemd and --openrc exclude each other"

if [ "$(id -u)" -eq 0 ]; then
	SUDO=""
elif [ "$WITH_SERVICE" -eq 0 ] && writable "$PREFIX/bin"; then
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
	if [ -f "$INITD" ]; then
		for svc in "$SERVICE" "$SERVICE-ui"; do
			$SUDO rc-service "$svc" stop 2>/dev/null || true
			$SUDO rc-update del "$svc" default 2>/dev/null || true
		done
		$SUDO rm -f "$INITD" "$UI_INITD"
	fi
	for b in $BINARIES; do $SUDO rm -f "$PREFIX/bin/$b" "$PREFIX/bin/$b.prev"; done
	say "ozone removed; $STATE is kept"
	exit 0
fi

if [ -n "$CERT_GROUP" ]; then
	[ "$WITH_SERVICE" -eq 1 ] || die "--cert-group needs --systemd or --openrc"
	grep -q "^$CERT_GROUP:" /etc/group || die "no group $CERT_GROUP"
fi
need curl
need tar
need sha256sum
# Before anything is written: a missing init system would otherwise stop
# the script with the new binary installed and no service using it.
if [ "$WITH_OPENRC" -eq 1 ]; then
	need rc-service
	need rc-update
fi
if [ "$WITH_SYSTEMD" -eq 1 ]; then
	need systemctl
fi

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

# CHANGED: anything the services run was written, so they restart.
CHANGED=0
$SUDO mkdir -p "$PREFIX/bin"
for b in $BINARIES; do
	dest="$PREFIX/bin/$b"
	if $SUDO test -f "$dest" && $SUDO cmp -s "$TMP/$name/$b" "$dest"; then
		say "ozone $VERSION is already installed in $PREFIX/bin"
		continue
	fi
	# The binary being replaced, to go back to (with the database's
	# .pre-v copy when the upgrade migrated it).
	kept=""
	if $SUDO test -f "$dest"; then
		$SUDO cp -p "$dest" "$dest.prev"
		kept=" (the previous one is $dest.prev)"
	fi
	# Written beside it, then renamed over it: the running agent's binary
	# is never opened for writing (BusyBox's install may, and fail with
	# "text file busy"), and the agent never sees half a file.
	$SUDO install -m 0755 "$TMP/$name/$b" "$dest.new"
	$SUDO mv -f "$dest.new" "$dest"
	CHANGED=1
	say "installed ozone $VERSION into $PREFIX/bin$kept"
done

# put SRC DEST: copy SRC to DEST unless DEST already holds exactly that.
# Not at the end of a pipeline: that runs in a subshell, and CHANGED would
# be lost.
put() {
	if $SUDO test -f "$2" && $SUDO cmp -s "$1" "$2"; then
		return 0
	fi
	$SUDO tee "$2" <"$1" >/dev/null
	CHANGED=1
}

# The ozone user and the directories both services share.
setup_user_and_dirs() {
	if ! id "$SERVICE_USER" >/dev/null 2>&1; then
		if command -v useradd >/dev/null 2>&1; then
			$SUDO useradd --system --no-create-home --home-dir "$STATE" \
				--shell /usr/sbin/nologin "$SERVICE_USER"
		else
			# BusyBox (Alpine)
			$SUDO addgroup -S "$SERVICE_USER"
			$SUDO adduser -S -D -H -h "$STATE" -s /sbin/nologin -G "$SERVICE_USER" "$SERVICE_USER"
		fi
	fi
	# config.yaml is root's: provisioning writes it, everything reads it.
	# What the web UI edits is in the database, in the state directory
	# both services share (the ozone user's, 0700).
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
}

next_steps() {
	restart="$1"
	if ! $SUDO test -f /etc/ozone/config.yaml; then
		say "next: write /etc/ozone/config.yaml (examples: https://github.com/$REPO/tree/main/deploy/agents),"
		say "then: ozone import && ozone apply && $restart"
	elif $SUDO grep -qE '^(zones|dns|sites|proxy_protocol):' /etc/ozone/config.yaml ||
		$SUDO test -f /etc/ozone/ui.passwd; then
		say "next: ozone import && ozone apply && $restart"
		say "(moves zones, dns, sites and the web UI's account into $STATE/ozone.db)"
	fi
	say "web UI: ozone passwd (its account, set on this console only), then open http://<this address>:2080/ (or its ui name)"
}

if [ "$WITH_OPENRC" -eq 1 ]; then
	setup_user_and_dirs
	for svc in "$SERVICE" "$SERVICE-ui"; do
		[ -f "$TMP/$name/deploy/openrc/$svc" ] || die "release $VERSION has no OpenRC script $svc (too old for --openrc)"
		sed "s#/usr/local/bin/#$PREFIX/bin/#g" "$TMP/$name/deploy/openrc/$svc" >"$TMP/$svc.initd"
		put "$TMP/$svc.initd" "/etc/init.d/$svc"
		$SUDO chmod 0755 "/etc/init.d/$svc"
		$SUDO rc-update add "$svc" default >/dev/null
	done
	if [ -n "$CERT_GROUP" ]; then
		# OpenRC starts the services with the user's groups (initgroups).
		if ! id -nG "$SERVICE_USER" | tr ' ' '\n' | grep -qx "$CERT_GROUP"; then
			if command -v usermod >/dev/null 2>&1; then
				$SUDO usermod -a -G "$CERT_GROUP" "$SERVICE_USER"
			else
				$SUDO addgroup "$SERVICE_USER" "$CERT_GROUP"
			fi
			CHANGED=1
		fi
		say "both services read the certificates through group $CERT_GROUP"
	fi
	if [ "$CHANGED" -eq 1 ]; then
		# The UI first: it brings the database to the new schema, which the
		# agent's start (ozone apply, read-only) then reads.
		if $SUDO test -f /etc/ozone/config.yaml; then
			$SUDO rc-service "$SERVICE-ui" restart >/dev/null ||
				die "$SERVICE-ui didn't start: rc-service $SERVICE-ui status, and its log in syslog (tag $SERVICE-ui)"
		fi
		$SUDO rc-service "$SERVICE" restart >/dev/null ||
			die "$SERVICE didn't start: rc-service $SERVICE status, and its log in syslog (tag $SERVICE)"
		say "$SERVICE and $SERVICE-ui added to the default runlevel and (re)started"
	else
		# Started if they were stopped, left alone if running.
		$SUDO rc-service "$SERVICE" start >/dev/null 2>&1 || true
		if $SUDO test -f /etc/ozone/config.yaml; then
			$SUDO rc-service "$SERVICE-ui" start >/dev/null 2>&1 || true
		fi
		say "nothing changed: $SERVICE and $SERVICE-ui not restarted"
	fi
	next_steps "rc-service $SERVICE-ui restart"
fi

if [ "$WITH_SYSTEMD" -eq 1 ]; then
	setup_user_and_dirs
	sed "s#/usr/local/bin/#$PREFIX/bin/#g" "$TMP/$name/deploy/$SERVICE.service" >"$TMP/unit"
	put "$TMP/unit" "$UNIT"
	sed "s#/usr/local/bin/#$PREFIX/bin/#g" "$TMP/$name/deploy/$SERVICE-ui.service" >"$TMP/ui-unit"
	put "$TMP/ui-unit" "$UI_UNIT"
	if [ -n "$CERT_GROUP" ]; then
		for u in "$UNIT" "$UI_UNIT"; do
			$SUDO mkdir -p "$u.d"
			printf '%s\n' "[Service]" \
				"# Written by install.sh --cert-group: the certificates are read" \
				"# through this group (Certimate's files are root:root 0640 in an" \
				"# unprivileged container's bind mount)." \
				"SupplementaryGroups=$CERT_GROUP" >"$TMP/certs.conf"
			put "$TMP/certs.conf" "$u.d/certs.conf"
		done
		say "both units read the certificates through group $CERT_GROUP"
	fi
	$SUDO systemctl daemon-reload
	$SUDO systemctl enable "$SERVICE.service" "$SERVICE-ui.service" >/dev/null
	if [ "$CHANGED" -eq 1 ]; then
		# The UI first: it brings the database to the new schema, which the
		# agent's start then reads. Skipped by systemd until config.yaml exists.
		$SUDO systemctl restart "$SERVICE-ui.service" ||
			die "$SERVICE-ui.service didn't start: journalctl -u $SERVICE-ui"
		$SUDO systemctl restart "$SERVICE.service" ||
			die "$SERVICE.service didn't start: journalctl -u $SERVICE"
		say "$SERVICE.service and $SERVICE-ui.service enabled and (re)started"
	else
		# Started if they were stopped, left alone if running.
		$SUDO systemctl start "$SERVICE.service" "$SERVICE-ui.service"
		say "nothing changed: $SERVICE.service and $SERVICE-ui.service not restarted"
	fi
	next_steps "systemctl restart $SERVICE-ui"
fi
