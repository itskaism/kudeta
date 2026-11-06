#!/usr/bin/env bash
# install.sh — build sliver-client from source at the pinned tag and print its path.
#
#   bash deploy/c2/install.sh            # build (idempotent: keeps an existing binary)
#   SLIVER_FORCE=1 ... install.sh        # rebuild over an existing binary
#   SLIVER_TAG=v1.7.7 ... install.sh     # pin another tag
#
# Server is untouched: this is only the client. Requires Go >= 1.26 and network
# access for the clone (and for the server-asset fetch the official target runs).
set -euo pipefail

SLIVER_TAG="${SLIVER_TAG:-v1.7.7}"
SLIVER_REPO="${SLIVER_REPO:-https://github.com/BishopFox/sliver}"
here=$(cd "$(dirname "$0")" && pwd)
bin_dir="$here/bin"
out="$bin_dir/sliver-client"

usage() { awk 'NR > 1 && /^#/ { sub(/^# ?/, ""); print; next } NR > 1 { exit }' "$0"; }

die() { echo "install: $*" >&2; exit 1; }

case "${1:-install}" in
  -h|--help|help) usage; exit 0 ;;
  install) ;;
  *) die "unknown argument '$1' (try: help)" ;;
esac

# --- platform ---------------------------------------------------------------
[ "$(uname -s)" = Linux ] || die "client build is wired for linux only (got $(uname -s))"
case "$(uname -m)" in
  x86_64|amd64) arch=amd64 ;;
  aarch64|arm64) arch=arm64 ;;
  *) die "unsupported arch '$(uname -m)'; amd64 and arm64 only" ;;
esac

command -v go >/dev/null 2>&1 || die "go not found in PATH"
go_minor=$(go env GOVERSION | sed -nE 's/^go1\.([0-9]+).*/\1/p')
[ -n "$go_minor" ] && [ "$go_minor" -ge 26 ] ||
  die "Go >= 1.26 required (sliver $SLIVER_TAG), found $(go env GOVERSION)"
command -v git >/dev/null 2>&1 || die "git not found in PATH"
command -v make >/dev/null 2>&1 || die "make not found in PATH"

mkdir -p "$bin_dir"
if [ -x "$out" ] && [ "${SLIVER_FORCE:-0}" != 1 ]; then
  echo "$out"
  exit 0
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/sliver-client.XXXXXX")
trap 'rm -rf "$work"' EXIT

echo "install: cloning $SLIVER_REPO at $SLIVER_TAG" >&2
git clone --quiet --depth 1 --branch "$SLIVER_TAG" "$SLIVER_REPO" "$work/sliver"

# The Makefile target first fetches cross-platform *server* assets (third-party
# mirrors, they do fail); the client embeds none of them, so build ./client
# directly and fall back to `make client` only when that fails.
cd "$work/sliver"
export GOOS=linux GOARCH="$arch" CGO_ENABLED=0
ldflags='-s -w -X github.com/bishopfox/sliver/client/command/update.SliverPublicKey=RWTZPg959v3b7tLG7VzKHRB1/QT+d3c71Uzetfa44qAoX5rH7mGoQTTR -X github.com/bishopfox/sliver/client/assets.DefaultArmoryPublicKey=RWSBpxpRWDrD7Fe+VvRE3c2VEDC2NK80rlNCj+BX0gz44Xw07r6KQD9L -X github.com/bishopfox/sliver/client/assets.DefaultArmoryRepoURL=https://api.github.com/repos/sliverarmory/armory/releases'
if ! go build -mod=vendor -trimpath -tags go_sqlite,client -ldflags "$ldflags" -o sliver-client ./client; then
  echo "install: direct build failed, trying the Makefile target" >&2
  if ! make --quiet client >"$work/make.log" 2>&1; then
    echo "install: Makefile target failed too; last lines:" >&2
    tail -n 20 "$work/make.log" >&2
    exit 1
  fi
fi
[ -s sliver-client ] || die "build produced no binary"

install -m 0755 sliver-client "$out"
echo "install: $(sha256sum "$out" | cut -d' ' -f1)  $SLIVER_TAG  linux/$arch" >&2
echo "$out"
