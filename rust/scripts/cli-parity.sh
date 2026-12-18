#!/usr/bin/env bash
# Differential test: Go `pr-manager` against Rust `prm` for every pr and feature command.
# Each case runs both binaries (--json) on a fresh copy of rust/scripts/cli-fixture.
# Compared: exit code, stdout and stderr (canonical JSON), every file in the config
# dir, and the argv log of the fake gh. Timestamps near now and temp paths are normalised.
# Safety: fake gh (Go testdata stub) first on PATH; every other side-effect tool is a
# recording fake that fails. Config dirs are always fresh temp dirs.
# usage: cli-parity.sh
set -euo pipefail

rust_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
repo_root=$(cd "$rust_dir/.." && pwd)
go_root=$repo_root/legacy-go
fixture=$rust_dir/scripts/cli-fixture
# Synthetic fixtures for hooks that run and for invalid configs (see case_run_in).
exec_fixture=$rust_dir/scripts/cli-fixture-exec
invalid_fixture=$rust_dir/scripts/cli-fixture-invalid
normalize=$rust_dir/scripts/cli-normalize.py
tmp=$(mktemp -d)
# A stand-in daemon: a process we own that ignores the poll signal (SIGUSR1), so
# run-action can see a live pidfile without any real daemon being touched.
python3 -I -c 'import signal,time; signal.signal(signal.SIGUSR1, signal.SIG_IGN); time.sleep(3600)' &
daemon_pid=$!
trap 'kill -9 "$daemon_pid" 2>/dev/null || true; rm -rf "$tmp"' EXIT

# Build both first, so runs below are milliseconds apart.
(cd "$go_root" && go build -o "$tmp/go-pr-manager" .)
cargo build -q --manifest-path "$rust_dir/Cargo.toml" -p prm-cli --bin prm \
  --target-dir "$rust_dir/target"
# prm runs from a directory with no prm-daemon sibling, so both sides find no lean daemon
# binary and report the same fallback (the sibling name is normalised below).
mkdir -p "$tmp/rs"
cp "$rust_dir/target/debug/prm" "$tmp/rs/prm"
prm_bin="$tmp/rs/prm"
export PRM_BIN_GO="$tmp/go-pr-manager" PRM_BIN_RS="$prm_bin" PRM_TMP="$tmp"

# The command catalog from the Go binary: "path<TAB>effect" per line (root = empty path).
HOME="$tmp/home" "$tmp/go-pr-manager" commands --json |
  jq -r '.data.commands[] | "\(.path)|\(.effect)"' >"$tmp/catalog"

# Fakes: the Go gh stub (scripted by FAKEGH_RESPONSES), and failing stand-ins for
# anything that would open a browser or post a notification.
bin="$tmp/bin"
mkdir -p "$bin" "$tmp/home" "$tmp/tmp"
cp "$go_root/testdata/fakegh/gh" "$go_root/testdata/fakegh/fakegh.py" "$bin/"
for tool in open osascript terminal-notifier xdg-open; do
  printf '#!/bin/sh\necho "cli-parity: %s must not run" >&2\nexit 97\n' "$tool" >"$bin/$tool"
  chmod +x "$bin/$tool"
done
# launchctl records its argv in the side's log and exits FAKE_LAUNCHCTL_EXIT (default 0).
# It never reaches launchd. PATH holds only $bin and the system dirs, so no other launchctl is found first.
printf '#!/bin/sh\necho "$*" >>"$FAKE_LAUNCHCTL_LOG"\nexit "${FAKE_LAUNCHCTL_EXIT:-0}"\n' >"$bin/launchctl"
chmod +x "$bin/launchctl"
json_mode=1
empty_responses="$tmp/no-responses"
mkdir -p "$empty_responses"

NOW_EPOCH=$(date +%s)
export PRM_NOW_EPOCH=$NOW_EPOCH

failures=0
cases=0
live_daemon=0

# setup_side <root>: a fresh config dir, HOME, working dir and empty logs.
setup_side() {
  local root=$1
  rm -rf "$root"
  mkdir -p "$root/cfg" "$root/log" "$root/home" "$root/work"
  : >"$root/log/gh.log"
  : >"$root/log/launchctl.log"
  cp "${case_fixture:-$fixture}"/*.yaml "$root/cfg/"
  # actions.log is built at run time so its timestamps stay inside the notification window.
  NOW_EPOCH=$NOW_EPOCH python3 -I "$rust_dir/scripts/cli-actionlog.py" >"$root/cfg/actions.log"
  if ((live_daemon)); then echo "$daemon_pid" >"$root/cfg/daemon.pid"; fi
}

# run_step <bin> <root> <gh-responses> <n> args...
# One invocation on the side's config dir. Writes <root>/s<n>.{out,err,code}.
run_step() {
  local exe=$1 root=$2 responses=$3 n=$4
  shift 4
  local code=0 json_arg=""
  if ((json_mode)); then json_arg=--json; fi
  (
    cd "$root/work"
    env -i HOME="$root/home" PATH="$bin:/usr/bin:/bin" TMPDIR="$tmp/tmp" \
      PR_MANAGER_NOTIFY_HELPER="$tmp/no-notify-helper" \
      FAKEGH_LOG="$root/log/gh.log" FAKEGH_RESPONSES="$responses" \
      FAKE_LAUNCHCTL_LOG="$root/log/launchctl.log" FAKE_LAUNCHCTL_EXIT="${FAKE_LAUNCHCTL_EXIT:-0}" \
      "$exe" "$@" $json_arg --config-dir "$root/cfg" \
      >"$root/s$n.out" 2>"$root/s$n.err"
  ) || code=$?
  echo "$code" >"$root/s$n.code"
}

# norm <mode> <file> <go-root> <rs-root> <dest>: fails loudly on any error.
norm() {
  local mode=$1 file=$2 go=$3 rs=$4 dest=$5
  [[ -f $file ]] || { echo "  harness: missing $file" >&2; return 1; }
  python3 -I "$normalize" "$mode" "$file" "$go" "$rs" >"$dest" || {
    echo "  harness: normaliser failed on $file" >&2
    return 1
  }
}

# Each comparison writes normalised copies under <root>/norm and diffs them.
# Returns 1 with a diff printed when they differ.
same() {
  local name=$1 mode=$2 go_file=$3 rs_file=$4 go_root=$5 rs_root=$6
  local dir="$tmp/norm/$cases"
  mkdir -p "$dir"
  local a="$dir/$name.go" b="$dir/$name.rs"
  norm "$mode" "$go_file" "$go_root" "$rs_root" "$a" || return 1
  norm "$mode" "$rs_file" "$go_root" "$rs_root" "$b" || return 1
  if ! cmp -s "$a" "$b"; then
    echo "  $name differs:"
    diff -u --label go --label rs "$a" "$b" | sed 's/^/    /' || true
    return 1
  fi
}

# keyed_files <cfg-dir>: "key<TAB>path" per file, sorted by key.
keyed_files() {
  (cd "$1" && find . -type f | while IFS= read -r f; do
    printf '%s\t%s\n' "$(sed -E -e 's/-[0-9a-f]{8}\.json$/-<ID>.json/' \
      -e 's/[0-9]{8}T[0-9]{6}\.[0-9]{6}Z/<TS>/' <<<"$f")" "$f"
  done | sort)
}

# compare_case <go-root> <rs-root> <steps>: per step exit code, stdout, stderr;
# then gh argv log and every file in the config dir.
compare_case() {
  local go=$1 rs=$2 steps=$3 bad=0 f n
  for ((n = 1; n <= steps; n++)); do
    local gc rc
    gc=$(cat "$go/s$n.code")
    rc=$(cat "$rs/s$n.code")
    if [[ $gc != "$rc" ]]; then
      echo "  step $n exit code: go=$gc rs=$rc"
      bad=1
    fi
    same "step$n-stdout" canon "$go/s$n.out" "$rs/s$n.out" "$go" "$rs" || bad=1
    same "step$n-stderr" canon "$go/s$n.err" "$rs/s$n.err" "$go" "$rs" || bad=1
  done
  same gh-argv gh-argv "$go/log/gh.log" "$rs/log/gh.log" "$go" "$rs" || bad=1
  same launchctl-argv text "$go/log/launchctl.log" "$rs/log/launchctl.log" "$go" "$rs" || bad=1
  # The config dir, the temp HOME (LaunchAgents plist, skills) and the working dir.
  compare_tree cfg "$go" "$rs" || bad=1
  compare_tree home "$go" "$rs" || bad=1
  compare_tree work "$go" "$rs" || bad=1
  return $bad
}

# compare_tree <sub> <go-root> <rs-root>: every file under <root>/<sub>, keyed by name.
compare_tree() {
  local sub=$1 go=$2 rs=$3 bad=0
  local go_k rs_k
  go_k=$(keyed_files "$go/$sub")
  rs_k=$(keyed_files "$rs/$sub")
  if [[ $(cut -f1 <<<"$go_k") != "$(cut -f1 <<<"$rs_k")" ]]; then
    echo "  $sub file list differs:"
    diff <(cut -f1 <<<"$go_k") <(cut -f1 <<<"$rs_k") | sed 's/^/    /' || true
    bad=1
  fi
  local gk gp rk rp
  while IFS=$'\t' read -r gk gp rk rp; do
    [[ -n $gk ]] || continue
    same "$sub-$(echo "$gk" | tr -d '<>' | tr '/.' '__')" text "$go/$sub/$gp" "$rs/$sub/$rp" "$go" "$rs" || bad=1
  done < <(paste <(echo "$go_k") <(echo "$rs_k"))
  return $bad
}

# case_run <name> <gh-scenario|-> <args of step 1> [@@ <args of step 2>] ...
# Every step runs on the same config dir, in order, for both binaries.
case_run() {
  local name=$1 scenario=$2
  shift 2
  cases=$((cases + 1))
  local responses=$empty_responses
  if [[ $scenario != - ]]; then
    responses="$fixture/gh/$scenario"
  fi
  local root="$tmp/case-$cases"
  local go_root="$root/go" rs_root="$root/rs"
  setup_side "$go_root"
  setup_side "$rs_root"
  local -a step=()
  local n=0 shown="" exits=""
  local arg
  for arg in "$@" "@@"; do
    if [[ $arg == "@@" ]]; then
      n=$((n + 1))
      echo "${step[*]}" >>"$tmp/covered"
      run_step "$tmp/go-pr-manager" "$go_root" "$responses" "$n" "${step[@]}"
      run_step "$prm_bin" "$rs_root" "$responses" "$n" "${step[@]}"
      exits+=" $(cat "$go_root/s$n.code")"
      shown+=" ${step[*]}"
      step=()
    else
      step+=("$arg")
    fi
  done
  if compare_case "$go_root" "$rs_root" "$n"; then
    echo "ok   $name [exit$exits]:$shown"
  else
    echo "FAIL $name [exit$exits]:$shown"
    failures=$((failures + 1))
  fi
}

# case_run_text: as case_run, in text mode (no --json). Text output is compared as raw text.
case_run_text() {
  json_mode=0
  case_run "$@"
  json_mode=1
}

# case_run_live: as case_run, with a live daemon pidfile in the config dir.
case_run_live() {
  live_daemon=1
  case_run "$@"
  live_daemon=0
}

# case_run_in <fixture-dir> <name> <gh-scenario|-> <args...>: as case_run, on a synthetic
# fixture. Hooks there write only into the side's temp config dir.
case_run_in() {
  local dir=$1
  shift
  case_fixture=$dir
  case_run "$@"
  case_fixture=""
}

# case_run_text_in <fixture-dir> ...: case_run_in in text mode.
case_run_text_in() {
  json_mode=0
  case_run_in "$@"
  json_mode=1
}

# ---- cases -------------------------------------------------------------------
# Read-only.
case_run pr-list - pr list
case_run pr-list-feature - pr list --feature checkout
case_run pr-list-open-only - pr list --open-only --repo acme/api
case_run pr-list-bad-status - pr list --status nope
case_run pr-list-unknown-feature - pr list --feature missing
case_run pr-list-require-fresh - pr list --require-fresh
case_run pr-show-url - pr show https://github.com/acme/api/pull/3
case_run pr-show-number - pr show 3 --repo acme/api
case_run pr-show-bad-ref - pr show nope
case_run pr-show-missing-arg - pr show
case_run pr-show-require-fresh - pr show 3 --repo acme/api --require-fresh
case_run pr-show-scoped - feature set-var checkout owners a,b @@ pr set-var 3 --repo acme/api team alpha @@ pr add-hook 3 --repo acme/api pr_merged --command 'echo ok' @@ feature add-action checkout --name ship --on feature --command 'echo s' @@ pr add-action 3 --repo acme/api --name refresh --on pr --command 'echo r' @@ pr show 3 --repo acme/api
case_run pr-show-feature-hook - feature add-hook checkout pr_added --command 'echo ok' --mode per_pr @@ pr show https://github.com/acme/api/pull/3
case_run feature-list - feature list
case_run feature-list-archived - feature list --archived
case_run feature-show - feature show checkout
case_run feature-show-missing - feature show missing

# Vars, hooks, schedules and actions: one step per command, then a read back.
case_run pr-set-var - pr set-var https://github.com/acme/api/pull/3 team alpha @@ pr list-vars https://github.com/acme/api/pull/3
case_run pr-set-var-noop - pr set-var https://github.com/acme/api/pull/3 team alpha @@ pr set-var https://github.com/acme/api/pull/3 team alpha
case_run pr-set-var-as-list - pr set-var 3 --repo acme/api owners a,b --as-list
case_run pr-set-var-bad-key - pr set-var 3 --repo acme/api 'bad key' x
case_run pr-unset-var - pr set-var 3 --repo acme/api k v @@ pr unset-var 3 --repo acme/api k @@ pr unset-var 3 --repo acme/api k
case_run pr-add-hook - pr add-hook 3 --repo acme/api pr_merged --command 'echo ok' @@ pr list-hooks 3 --repo acme/api
case_run pr-add-hook-notify - pr add-hook 3 --repo acme/api pr_merged --notify-body 'done' --notify-title 'PR' @@ pr add-hook 3 --repo acme/api pr_merged --notify-body 'done' --notify-title 'PR'
case_run pr-add-hook-no-kind - pr add-hook 3 --repo acme/api pr_merged
case_run pr-add-hook-bad-timeout - pr add-hook 3 --repo acme/api pr_merged --command x --timeout abc
case_run pr-remove-hook-bad-index - pr remove-hook 3 --repo acme/api pr_merged --index x
case_run feature-set-var - feature set-var checkout owners a,b @@ feature list-vars checkout
case_run feature-set-var-bad-args - feature set-var checkout owners
case_run feature-add-hook - feature add-hook checkout pr_added --command 'echo ok' --mode per_pr @@ feature list-hooks checkout
case_run feature-add-hook-bad-mode - feature add-hook checkout feature_completed --command 'echo ok' --mode nope
case_run feature-remove-hook-missing - feature remove-hook checkout feature_completed
case_run pr-add-schedule - pr add-schedule 3 --repo acme/api nightly --cron '0 9 * * *' --command 'echo tick' @@ pr list-schedules 3 --repo acme/api
case_run pr-add-schedule-no-cron - pr add-schedule 3 --repo acme/api nightly --command 'echo tick'
case_run pr-add-schedule-actions - pr add-schedule 3 --repo acme/api nightly --cron '0 9 * * *' --actions '[{"command":"echo a"},{"notify":{"body":"b"}}]'
case_run feature-add-schedule - feature add-schedule checkout nightly --cron '0 9 * * *' --command 'echo tick' --mode feature @@ feature list-schedules checkout
case_run feature-remove-schedule-missing - feature remove-schedule checkout nope
case_run pr-add-action - pr add-action 3 --repo acme/api --name refresh --on pr --command 'echo r' @@ pr list-actions 3 --repo acme/api
case_run feature-add-action - feature add-action checkout --name ship --on feature --command 'echo s' --confirm @@ feature list-actions checkout @@ feature remove-action checkout --name ship @@ feature list-actions checkout
case_run feature-add-action-bad-on - feature add-action checkout --name ship --on nope --command 'echo s'
case_run feature-unset-var - feature set-var checkout team alpha @@ feature unset-var checkout team @@ feature unset-var checkout team
case_run feature-schedule-actions - feature add-schedule checkout nightly --cron '0 9 * * *' --command 'echo tick' @@ feature add-schedule-action checkout nightly --command 'echo two' @@ feature remove-schedule-action checkout nightly --index 1 @@ feature remove-schedule checkout nightly @@ feature list-schedules checkout
case_run feature-remove-action - feature add-action checkout --name ship --on feature --command 'echo s' @@ feature remove-action checkout --name ship @@ feature remove-action checkout --name ship
case_run pr-schedule-actions - pr add-schedule 3 --repo acme/api nightly --cron '0 9 * * *' --command 'echo tick' @@ pr add-schedule-action 3 --repo acme/api nightly --command 'echo two' @@ pr remove-schedule-action 3 --repo acme/api nightly --index 1 @@ pr remove-schedule 3 --repo acme/api nightly @@ pr list-schedules 3 --repo acme/api
case_run pr-remove-action - pr add-action 3 --repo acme/api --name refresh --on pr --command 'echo r' @@ pr remove-action 3 --repo acme/api --name refresh @@ pr remove-action 3 --repo acme/api --name refresh
case_run group-help-feature-pr - feature --help @@ pr --help @@ pr mark --help

# Tracking writes.
NEW=https://github.com/acme/api/pull/9
case_run pr-add-no-stack - pr add $NEW --feature checkout
case_run pr-add-stack - pr add $NEW --feature checkout --stack 2
case_run pr-add-existing - pr add https://github.com/acme/api/pull/3 --feature checkout --stack 0
case_run pr-add-vars - pr add $NEW --feature checkout --var k=v --stack 0 --self-reviewed --skip-global-defaults
case_run pr-add-no-url - pr add --feature checkout
case_run pr-add-bad-url - pr add not-a-url --feature checkout --stack 0
case_run pr-add-missing-feature - pr add $NEW --feature nope --stack 0
case_run pr-add-snooze - pr add $NEW --feature checkout --stack 0 --snooze 2h
case_run pr-add-snooze-bad - pr add $NEW --feature checkout --stack 0 --snooze 2x
case_run pr-add-stack-bad - pr add $NEW --feature checkout --stack x
case_run pr-add-hooks - pr add $NEW --feature checkout --stack 0 --hook '[{"event":"pr_merged","command":"echo x"}]' --schedule '[{"name":"n","cron":"0 9 * * *","actions":[{"command":"echo y"}]}]'
case_run pr-add-hook-unknown-field - pr add $NEW --feature checkout --stack 0 --hook '[{"evnt":"pr_merged"}]'
case_run pr-untrack-no-yes - pr untrack 4 --repo acme/api
case_run pr-untrack-yes - pr untrack 4 --repo acme/api --yes
case_run pr-move-feature - feature create other --icon 🚀 --color blue @@ pr move-feature 3 --repo acme/api --feature other @@ pr move-feature 3 --repo acme/api --feature other
case_run pr-move-missing - pr move-feature 3 --repo acme/api --feature nope
case_run pr-stack - pr stack 3 --repo acme/api 2
case_run pr-stack-bad - pr stack 3 --repo acme/api x
case_run pr-mark-self - pr mark self-reviewed 1 --repo acme/api @@ pr mark self-reviewed 1 --repo acme/api --unset @@ pr mark self-reviewed 1 --repo acme/api --unset
case_run pr-mark-team - pr mark team-asked 2 --repo acme/api @@ pr mark team-asked 2 --repo acme/api
case_run pr-mark-unknown - pr mark nope 3
case_run pr-snooze-for - pr snooze 1 --repo acme/api --for 2h @@ pr unsnooze 1 --repo acme/api @@ pr unsnooze 1 --repo acme/api
case_run pr-snooze-until - pr snooze 1 --repo acme/api --until 2030-01-01T00:00:00Z
case_run pr-snooze-both - pr snooze 1 --repo acme/api --for 2h --until 2030-01-01T00:00:00Z
case_run pr-snooze-neither - pr snooze 1 --repo acme/api
case_run pr-snooze-bad-dur - pr snooze 1 --repo acme/api --for 3x
case_run pr-apply-defaults - pr apply-defaults 3 --repo acme/api
case_run feature-create-new - feature create newf --icon 🚀 --color blue
case_run feature-create-add - feature create newf --add $NEW --stack 0 --icon 🚀 --color blue
case_run feature-create-existing - feature create checkout --icon 🚀 --color blue --on-merged remove
case_run feature-create-archived - feature create old --icon 🚀 --color blue
case_run feature-archive-no-yes - feature archive checkout
case_run feature-archive-yes - feature archive checkout --yes @@ feature unarchive checkout
case_run feature-archive-already - feature archive old --yes
case_run feature-set-on-merged - feature set-on-merged checkout remove @@ feature set-on-merged checkout bogus @@ feature set-on-merged checkout keep
case_run feature-apply-defaults - feature apply-defaults checkout

# run-action: daemon liveness, then prepare, then the confirm gate, then enqueue.
case_run pr-run-action-no-daemon - pr add-action 3 --repo acme/api --name refresh --on pr --command 'echo r' @@ pr run-action 3 --repo acme/api refresh
case_run pr-run-action-no-daemon-bad-name - pr run-action 3 --repo acme/api nope
case_run_live pr-run-action - pr add-action 3 --repo acme/api --name refresh --on pr --command 'echo r' @@ pr run-action 3 --repo acme/api refresh
case_run_live pr-run-action-untracked - pr run-action 4 --repo acme/api refresh
case_run_live pr-run-action-missing-arg - pr run-action 3 --repo acme/api
case_run_live feature-run-action-confirm - feature add-action checkout --name ship --on feature --command 'echo s' --confirm @@ feature run-action checkout ship
case_run_live feature-run-action-yes - feature add-action checkout --name ship --on feature --command 'echo s' --confirm @@ feature run-action checkout ship --yes
case_run_live feature-run-action-unknown - feature run-action checkout nope

# GitHub commands: fake gh answers from cli-fixture/gh/github (synthetic PR 3 only).
case_run pr-open - pr open 3 --repo acme/api
case_run pr-open-untracked - pr open 4 --repo acme/api
case_run pr-diff - pr diff 3 --repo acme/api
case_run pr-approve github pr approve 3 --repo acme/api --body ok
case_run pr-approve-no-body github pr approve 3 --repo acme/api
case_run pr-comment github pr comment 3 --repo acme/api --body hi
case_run pr-comment-no-body github pr comment 3 --repo acme/api
case_run pr-comments comments pr comments 3 --repo acme/api
case_run pr-reply github pr reply 3 --repo acme/api --thread x --body hi
case_run pr-reply-no-thread github pr reply 3 --repo acme/api --body hi
case_run pr-re-request github pr re-request 3 --repo acme/api
case_run pr-merge-no-yes github pr merge 3 --repo acme/api
case_run pr-merge-ci-pending github pr merge 3 --repo acme/api --yes

# ---- CLI surface: root, help, version, commands, completion ------------------
case_run root-help - --help
case_run help - help
case_run help-flag - -h
case_run version-flag - --version
case_run version - version
case_run commands - commands
case_run commands-help - commands --help
case_run completion-bash - completion bash
case_run completion-zsh - completion zsh
case_run completion-fish - completion fish
case_run completion-missing - completion
case_run completion-unknown - completion nope
case_run bogus-command - bogus-cmd

# ---- skills, agent, notifications ----------------------------------------------
case_run skills - skills list
case_run skills-help - skills --help
case_run skills-search - skills search pr
case_run skills-read - skills read pr-manager
case_run skills-read-missing - skills read nope
case_run skills-add - skills add stacked-pr-review --dir skills-out @@ skills add stacked-pr-review --dir skills-out
case_run skills-add-force - skills add pr-manager --dir skills-out --force
case_run agent-help - agent --help
case_run agent-setup-help - agent setup --help
case_run agent-setup-dry - agent setup --file agent-out.md --dry-run
case_run agent-setup - agent setup --file agent-out.md @@ agent setup --file agent-out.md
case_run notifications-help - notifications --help
case_run notifications-list - notifications list
case_run notifications-unknown - notifications nope

# ---- config group ----------------------------------------------------------------
case_run config-help - config --help
case_run config-missing - config
case_run config-path - config path
case_run config-list-vars - config list-vars
case_run config-set-var - config set-var team alpha @@ config list-vars @@ config set-var team alpha @@ config unset-var team @@ config unset-var team
case_run config-set-var-list - config set-var owners a,b --as-list
case_run config-set-var-bad-key - config set-var 'bad key' x
case_run config-unset-var-missing-arg - config unset-var
case_run config-list-actions - config list-actions
case_run config-list-actions-feature - config list-actions --on feature
case_run config-add-action - config add-action --name refresh --on pr --command 'echo r' @@ config list-actions @@ config remove-action --name refresh @@ config list-actions
case_run config-remove-action-missing - config remove-action --name nope
case_run config-validate - config validate
case_run config-validate-strict - config validate --strict
case_run config-init - config init @@ config init @@ config init --force
case_run config-validate-extra - config validate extra

# ---- config defaults group -------------------------------------------------------
case_run defaults-help - config defaults --help
case_run defaults-missing - config defaults
case_run defaults-unknown - config defaults nope
case_run defaults-leaf-help - config defaults add-hook --help @@ config defaults add-hooks --help @@ config defaults remove-hook --help @@ config defaults list-hooks --help @@ config defaults add-schedule --help @@ config defaults add-schedules --help @@ config defaults add-schedule-action --help @@ config defaults remove-schedule-action --help @@ config defaults remove-schedule --help @@ config defaults list-schedules --help @@ config defaults set-var --help @@ config defaults set-vars --help @@ config defaults unset-var --help @@ config defaults list-vars --help
case_run defaults-hooks - config defaults add-hook pr_merged --command 'echo d' @@ config defaults list-hooks @@ config defaults remove-hook pr_merged @@ config defaults list-hooks
case_run defaults-hook-notify - config defaults add-hook pr_merged --notify-body 'done' --notify-title 'PR'
case_run defaults-add-hooks - config defaults add-hooks --hooks '[{"event":"pr_merged","command":"echo a"},{"event":"ci_failed","command":"echo b"}]' @@ config defaults list-hooks
case_run defaults-add-hooks-missing - config defaults add-hooks
case_run defaults-remove-hook-missing - config defaults remove-hook pr_merged
case_run defaults-schedules - config defaults add-schedule nightly --cron '0 9 * * *' --command 'echo tick' @@ config defaults list-schedules @@ config defaults add-schedule-action nightly --command 'echo two' @@ config defaults remove-schedule-action nightly --index 1 @@ config defaults remove-schedule nightly @@ config defaults list-schedules
case_run defaults-add-schedules - config defaults add-schedules --schedules '[{"name":"n","cron":"0 9 * * *","actions":[{"command":"echo y"}]}]' @@ config defaults list-schedules
case_run defaults-vars - config defaults set-var team alpha @@ config defaults set-vars --vars '[{"key":"owners","value":"a,b","as_list":true}]' @@ config defaults list-vars @@ config defaults unset-var team @@ config defaults unset-var team
case_run defaults-vars-bad-key - config defaults set-var 'bad key' x

# ---- doctor ----------------------------------------------------------------------
case_run doctor - doctor
case_run doctor-help - doctor --help

# ---- hooks group -----------------------------------------------------------------
case_run hooks-help - hooks --help
case_run hooks-missing - hooks
case_run hooks-unknown - hooks bogus
case_run hooks-list-help - hooks list --help
case_run hooks-list - hooks list
case_run hooks-log - hooks log
case_run hooks-log-pr - hooks log --pr 3 --repo acme/api --tail 2
case_run hooks-log-scope - hooks log --scope feature --feature checkout
case_run hooks-log-bad-tail - hooks log --tail 0
case_run hooks-log-repo-only - hooks log --repo acme/api
case_run hooks-log-help - hooks log --help
case_run hooks-test-pr - hooks test pr_merged --pr 3 --repo acme/api
case_run hooks-test-feature - hooks test all_ci_passed --feature checkout
case_run hooks-test-help - hooks test --help
case_run hooks-test-missing-event - hooks test
case_run hooks-test-unknown-event - hooks test bogus --feature checkout
case_run hooks-test-feature-event-no-feature - hooks test all_ci_passed --pr 3 --repo acme/api

# ---- daemon group ----------------------------------------------------------------
case_run daemon-help - daemon --help
case_run daemon-missing - daemon
case_run daemon-unknown - daemon nope
case_run daemon-run-help - daemon run --help
case_run daemon-run-extra - daemon run extra
case_run daemon-status - daemon status
case_run daemon-status-help - daemon status --help
case_run daemon-install - daemon install @@ daemon status @@ daemon uninstall @@ daemon status
case_run daemon-install-help - daemon install --help @@ daemon uninstall --help @@ daemon restart --help @@ daemon poll --help
case_run daemon-restart - daemon restart
case_run daemon-poll - daemon poll
case_run_live daemon-poll-live - daemon poll

# ---- text mode: the same commands without --json -----------------------------------
case_run_text text-config-list-vars - config set-var team alpha @@ config list-vars
case_run_text text-config-actions - config add-action --name refresh --on pr --command 'echo r' @@ config list-actions
case_run_text text-defaults-vars - config defaults set-var team alpha @@ config defaults list-vars
case_run_text text-hooks-list - hooks list
case_run_text text-hooks-log - hooks log --tail 3
case_run_text text-hooks-test-feature - hooks test all_ci_passed --feature checkout
case_run_text text-hooks-test-pr - hooks test pr_merged --pr 3 --repo acme/api
case_run_text text-notifications - notifications list
case_run_text text-daemon-status - daemon status
case_run_text text-doctor - doctor

# ---- synthetic hooks: run only into the temp config dir -----------------------
case_run_in "$exec_fixture" hooks-test-execute-feature - hooks test all_ci_passed --feature checkout --execute
case_run_in "$exec_fixture" hooks-test-execute-pr - hooks test pr_merged --pr https://github.com/acme/api/pull/3 --execute
case_run_in "$exec_fixture" hooks-test-schedule-dry - hooks test schedule nightly --feature checkout
case_run_in "$exec_fixture" hooks-test-schedule-execute - hooks test schedule nightly --feature checkout --execute
case_run_in "$exec_fixture" hooks-test-schedule-perpr - hooks test schedule perpr --feature checkout --execute
case_run_in "$exec_fixture" hooks-test-schedule-pr - hooks test schedule prsched --pr https://github.com/acme/api/pull/3 --execute
case_run_in "$exec_fixture" hooks-test-schedule-missing - hooks test schedule nope --feature checkout
case_run_in "$exec_fixture" hooks-test-schedule-scope - hooks test schedule nightly --feature checkout --scope feature
case_run_in "$exec_fixture" hooks-test-schedule-no-target - hooks test schedule nightly
case_run_text_in "$exec_fixture" text-hooks-test-execute - hooks test all_ci_passed --feature checkout --execute
case_run_text_in "$exec_fixture" text-hooks-test-schedule-execute - hooks test schedule nightly --feature checkout --execute
case_run_in "$exec_fixture" config-validate-valid - config validate
case_run_in "$invalid_fixture" config-validate-invalid - config validate
case_run_in "$invalid_fixture" config-validate-invalid-strict - config validate --strict
case_run_text_in "$invalid_fixture" text-config-validate-invalid - config validate

# ---- coverage: every command path in the Go catalog needs a case ---------------
# A leaf path needs a step that starts with its words. A group needs its own
# "<group> --help" step. The root (empty path) needs "--help" or "--version", because
# a bare invocation launches the TUI.
missing=0
while IFS='|' read -r cpath ceffect; do
  if [[ -z $cpath ]]; then
    grep -qxE -- '--(help|version)' "$tmp/covered" || { echo "  no case for the root command"; missing=1; }
  elif [[ $ceffect == group ]]; then
    grep -qxF -- "$cpath --help" "$tmp/covered" || { echo "  no case for group: $cpath --help"; missing=1; }
  else
    grep -qxF -- "$cpath" "$tmp/covered" || grep -q -- "^$cpath " "$tmp/covered" || { echo "  no case for: $cpath"; missing=1; }
  fi
done <"$tmp/catalog"
((missing == 0)) || { echo "CLI PARITY FAILED: catalog paths without a case"; exit 1; }

echo
if ((failures)); then
  echo "CLI PARITY FAILED: $failures of $cases cases"
  exit 1
fi
echo "CLI PARITY OK ($cases cases, $(wc -l <"$tmp/catalog" | tr -d ' ') catalog paths)"
