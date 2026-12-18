#!/bin/sh
# Install the Rust pr-manager binaries (prm, prm-tui, prm-daemon) plus
# the pr-manager and pr-manager-daemon command names, then (re)install
# the launchd daemon pointing at them.
#
#   scripts/install.sh                        # PREFIX=$HOME/.local/bin
#   PREFIX=/opt/homebrew/bin scripts/install.sh
#   SKIP_DAEMON_INSTALL=1 scripts/install.sh  # stop before the launchd reload
#
# Every binary is copied to a temporary name *in the destination
# directory* and then renamed over the destination. Never overwrite
# a running binary in place: macOS/launchd can SIGKILL the new
# binary when it replaces the running daemon's inode in place
# (observed 2026-12-12, exit 137). Tmp+rename gives the destination
# a fresh inode; the running daemon keeps its old inode until
# `daemon install` below reloads it.
#
# The legacy Go build lives in legacy-go/ (see legacy-go/README.md).
set -eu

PREFIX="${PREFIX:-$HOME/.local/bin}"
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
OUT="$ROOT/rust/target/release"

mkdir -p "$PREFIX"
cargo build --release --manifest-path "$ROOT/rust/Cargo.toml"

# $1 = built file, $2 = name in PREFIX
install_bin() {
    tmp=$(mktemp "$PREFIX/.$2.tmp.XXXXXX")
    trap 'rm -f "$tmp"' EXIT INT TERM
    cp "$1" "$tmp"
    chmod 755 "$tmp"
    mv -f "$tmp" "$PREFIX/$2"
    trap - EXIT INT TERM
    echo "installed $PREFIX/$2"
}

# $1 = link name in PREFIX, $2 = relative target (same dir)
install_link() {
    tmp=$(mktemp "$PREFIX/.$1.tmp.XXXXXX")
    trap 'rm -f "$tmp"' EXIT INT TERM
    rm -f "$tmp"
    ln -s "$2" "$tmp"
    mv -f "$tmp" "$PREFIX/$1"
    trap - EXIT INT TERM
    echo "linked $PREFIX/$1 -> $2"
}

install_bin "$OUT/prm" prm
install_bin "$OUT/prm-tui" prm-tui
install_bin "$OUT/prm-daemon" prm-daemon
install_link pr-manager prm
install_link pr-manager-daemon prm-daemon

# Native notification bundle next to the binaries: the daemon's
# notify path looks for pr-manager-notify.app beside its own
# executable and otherwise falls back to osascript (generic icon,
# mangled non-ASCII). Build it every install so the icon and
# native UNUserNotification delivery survive reinstalls. Required:
# a missing swiftc/iconutil aborts here, before the daemon reload
# below, rather than silently degrading notifications.
NOTIFY_TMP=$(mktemp -d "$PREFIX/.pr-manager-notify.app.tmp.XXXXXX")
trap 'rm -rf "$NOTIFY_TMP"' EXIT INT TERM
"$ROOT/rust/scripts/build-notify-app.sh" "$NOTIFY_TMP"
rm -rf "$PREFIX/pr-manager-notify.app"
chmod 755 "$NOTIFY_TMP"
mv -f "$NOTIFY_TMP" "$PREFIX/pr-manager-notify.app"
trap - EXIT INT TERM
# The build registered the temp path; register the final one so the bundle id resolves here.
/System/Library/Frameworks/CoreServices.framework/Versions/A/Frameworks/LaunchServices.framework/Versions/A/Support/lsregister -f "$PREFIX/pr-manager-notify.app" || true
echo "installed $PREFIX/pr-manager-notify.app"

# Smoke: both command names answer --version.
"$PREFIX/pr-manager" --version
"$PREFIX/pr-manager-daemon" --version

case ":$PATH:" in
  *":$PREFIX:"*) ;;
  *) echo "note: $PREFIX is not on your PATH; add it to run plain \`pr-manager\` (the daemon itself uses absolute paths)" ;;
esac

if [ "${SKIP_DAEMON_INSTALL:-0}" = 1 ]; then
    echo "SKIP_DAEMON_INSTALL=1: skipped launchd install (run: $PREFIX/prm daemon install)"
    exit 0
fi

# Point launchd at the freshly installed daemon.
exec "$PREFIX/prm" daemon install
