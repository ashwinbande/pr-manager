#!/bin/sh
# Install pr-manager + the lean pr-manager-daemon side by side and
# (re)install the launchd daemon pointing at them.
#
#   scripts/install.sh                 # PREFIX=$HOME/.local/bin
#   PREFIX=/opt/homebrew/bin scripts/install.sh
#
# Both binaries are built to a temporary name *in the destination
# directory* and then renamed over the destination. Never overwrite
# a running binary in place: macOS/launchd can SIGKILL the new
# binary when it replaces the running daemon's inode in place
# (observed 2026-12-12, exit 137). Tmp+rename gives the destination
# a fresh inode; the running daemon keeps its old inode until
# `daemon install` below reloads it.
set -eu

PREFIX="${PREFIX:-$HOME/.local/bin}"
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)

mkdir -p "$PREFIX"
cd "$ROOT"

install_one() {
    # $1 = destination name, $2 = go build package
    tmp=$(mktemp "$PREFIX/.$1.tmp.XXXXXX")
    trap 'rm -f "$tmp"' EXIT INT TERM
    go build -o "$tmp" "$2"
    chmod +x "$tmp"
    mv -f "$tmp" "$PREFIX/$1"
    trap - EXIT INT TERM
    echo "installed $PREFIX/$1"
}

install_one pr-manager .
install_one pr-manager-daemon ./cmd/pr-manager-daemon

# Smoke: both binaries answer --version (lean verdict proves the
# exec path end-to-end; seeded-pidfile refusal is covered by
# `go test ./cmd/pr-manager-daemon/`).
"$PREFIX/pr-manager" --version
"$PREFIX/pr-manager-daemon" --version

case ":$PATH:" in
  *":$PREFIX:"*) ;;
  *) echo "note: $PREFIX is not on your PATH; add it to run plain \`pr-manager\` (the daemon itself uses absolute paths)" ;;
esac

# Point launchd at the freshly installed pair (lean sibling wins
# when present; `daemon install` text/JSON shows the chosen binary
# and warns on any fallback).
exec "$PREFIX/pr-manager" daemon install
