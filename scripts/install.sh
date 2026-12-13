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

# Stamp the release tag when built from a tagged checkout, so
# --version prints vX.Y.Z instead of dev (<rev>). See docs/releasing.md.
VERSION=$(git describe --tags --exact-match 2>/dev/null || true)

install_one() {
    # $1 = destination name, $2 = go build package
    tmp=$(mktemp "$PREFIX/.$1.tmp.XXXXXX")
    trap 'rm -f "$tmp"' EXIT INT TERM
    if [ -n "$VERSION" ]; then
        go build -ldflags "-X main.version=$VERSION" -o "$tmp" "$2"
    else
        go build -o "$tmp" "$2"
    fi
    chmod +x "$tmp"
    mv -f "$tmp" "$PREFIX/$1"
    trap - EXIT INT TERM
    echo "installed $PREFIX/$1"
}

install_one pr-manager .
install_one pr-manager-daemon ./cmd/pr-manager-daemon

# Native notification bundle next to the binaries: the daemon's
# notify path looks for pr-manager-notify.app beside its own
# executable and otherwise falls back to osascript (generic icon,
# mangled non-ASCII). Build it every install so the icon and
# native UNUserNotification delivery survive reinstalls. Required:
# a missing swiftc/iconutil aborts here, before the daemon reload
# below, rather than silently degrading notifications.
"$ROOT/scripts/build-notify-app.sh" "$PREFIX/pr-manager-notify.app"
echo "installed $PREFIX/pr-manager-notify.app"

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
