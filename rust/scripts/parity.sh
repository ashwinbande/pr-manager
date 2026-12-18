#!/usr/bin/env bash
# Diffs `pr-manager pr list --json` (Go) against prm-core's dump, on a copy of a config dir.
# usage: parity.sh [config_dir]
set -euo pipefail

rust_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
src=${1:-$HOME/.config/pr-manager}
[[ -f $src/tracking.yaml ]] || { echo "parity.sh: no tracking.yaml in $src" >&2; exit 1; }
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

mkdir "$tmp/cfg"
for f in config.yaml tracking.yaml state.yaml; do
  if [[ -e $src/$f ]]; then cp "$src/$f" "$tmp/cfg/"; fi
done
# The owner's commands never reach a binary under test.
for f in config.yaml tracking.yaml; do
  [[ -s $tmp/cfg/$f ]] || continue
  yq -i 'del(.. | select(tag == "!!map") | (.hooks, .schedules, .actions, .keybindings))' "$tmp/cfg/$f"
done

# Build both first, so the runs below are milliseconds apart.
(cd "$rust_dir/../legacy-go" && go build -o "$tmp/prm" .)
cargo build -q --manifest-path "$rust_dir/Cargo.toml" -p prm-core --example dump \
  --target-dir "$rust_dir/target"
dump="$rust_dir/target/debug/examples/dump"

# No notify helper: a bundled app must never post a banner from here.
export PR_MANAGER_NOTIFY_HELPER="$tmp/no-notify-helper"
# Go runs with an empty HOME and a `gh` that always fails.
mkdir "$tmp/home" "$tmp/bin"
printf '#!/bin/sh\nexit 1\n' >"$tmp/bin/gh"
chmod +x "$tmp/bin/gh"
go_run() { HOME="$tmp/home" PATH="$tmp/bin:$PATH" "$tmp/prm" "$@" --json --config-dir "$tmp/cfg"; }

# `snoozed` and `stale` depend on the clock, so Rust runs between two Go runs
# and must equal one of them in full.
compare() {
  local filter='.data' url=${1:-}
  local -a go=(pr list) rs=("$dump" "$tmp/cfg")
  if [[ -n $url ]]; then go=(pr show "$url"); rs+=("$url"); fi
  go_run "${go[@]}" | jq -S "$filter" >"$tmp/go1.json"
  "${rs[@]}" | jq -S . >"$tmp/rust.json"
  go_run "${go[@]}" | jq -S "$filter" >"$tmp/go2.json"
  cmp -s "$tmp/go1.json" "$tmp/rust.json" || cmp -s "$tmp/go2.json" "$tmp/rust.json" || {
    diff -u --label go --label rust "$tmp/go2.json" "$tmp/rust.json" || true
    exit 1
  }
}

compare
# `pr show` for every listed PR. A URL tracked twice is ambiguous by URL, so `uniq -u`.
# Skip refs Go cannot resolve (a deliberately bad URL in a fixture): Go exits
# non-zero, and its error envelope is a CLI (Task 9) concern, already covered
# by the differential `reference_errors` test. Keep pr-show parity to valid PRs.
go_run pr list | jq -r '.data.features[].repos[].prs[].url' | sort | uniq -u >"$tmp/urls"
while read -r url; do
  if go_run pr show "$url" >/dev/null 2>&1; then
    compare "$url"
  fi
done <"$tmp/urls"
echo "PARITY OK"
