#!/usr/bin/env bash
# Sync the working tree to dev-build and run a command there.
#
#   scripts/remote.sh                 # gofmt -l, build, vet, test -race
#   scripts/remote.sh <command ...>   # run <command> in the remote tree
#
# dev-build is authoritative: a pass there is the only pass that counts.
set -euo pipefail

REMOTE_HOST=${REMOTE_HOST:-guillaume@10.0.50.21}
REMOTE_DIR=${REMOTE_DIR:-ozone}

repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

rsync -a --delete --exclude-from="$repo_root/scripts/rsync-excludes" \
	"$repo_root/" "$REMOTE_HOST:$REMOTE_DIR/"

if [ "$#" -eq 0 ]; then
	# gofmt -l exits 0 whatever it finds, so its output is what fails the run.
	# Single quotes on purpose: this expands on dev-build, not here.
	# shellcheck disable=SC2016
	set -- 'out=$(gofmt -l .); if [ -n "$out" ]; then echo "not gofmt-ed:"; echo "$out"; exit 1; fi;' \
		'go build ./... && go vet ./... && go test -race ./...'
fi

# .git is not synced, so the version is worked out here, where the history
# is, and handed to make (VERSION ?= in the Makefile takes it from the
# environment).
version=$(git -C "$repo_root" describe --tags --always --dirty 2>/dev/null || echo dev)

# shellcheck disable=SC2029
ssh "$REMOTE_HOST" "cd $REMOTE_DIR && export VERSION=$version && $*"
