# pr-manager

Personal PR tracker for one Mac: a BubbleTea TUI, a scriptable CLI, and a
background launchd daemon that polls your tracked PRs via `gh` and runs
**your own configured shell commands** (hooks) when things change —
approvals, CI failures, conflicts, merges, stack unblocks, or a review
that has been waiting too long. Stacked PRs are ordered per feature +
repo; manual flags (`self-reviewed`, `team-asked`, snooze) track the
parts GitHub cannot know.

Local files only. No server, no database, no stored tokens: all GitHub
access goes through your existing `gh` auth, and the only other network
activity is whatever your own hook commands do. Spec: `SPEC.md` (v1.2);
build history and acceptance checklist: `tasks/todo.md`.

## Build

Requires Go (macOS 14+ assumed) and an authed `gh` at runtime.

```sh
go build -o pr-manager .
./pr-manager --help
```

Shell completion (generated from the command table):

```sh
# bash
source <(pr-manager completion bash)
# fish
pr-manager completion fish | source
# zsh: install as a completion file on your fpath (do NOT source/eval it:
# the script registers via #compdef when compinit loads _pr-manager)
mkdir -p ~/.zsh/completions
pr-manager completion zsh > ~/.zsh/completions/_pr-manager
# ensure ~/.zsh/completions is on $fpath before compinit in ~/.zshrc, then:
autoload -Uz compinit && compinit
```

## First run: config

```sh
./pr-manager config init        # writes ~/.config/pr-manager/config.yaml (hooks commented out)
./pr-manager doctor             # gh present/authed + config validity
```

All state lives in one config dir (default `~/.config/pr-manager/`,
override with `--config-dir <path>` or `PR_MANAGER_CONFIG_DIR`):

| File | Written by | What |
|---|---|---|
| `config.yaml` | you (hand-edit) | repos, poll interval, reminder/merge defaults, hooks |
| `tracking.yaml` | TUI/CLI (atomic, comments preserved) | features, PR URLs, stack positions, manual flags |
| `state.yaml` | daemon only | last GitHub snapshot per PR, reminder clocks, dedup keys |
| `ui.yaml` | TUI only | collapsed tree rows |
| `actions.log` | daemon / `hooks test --execute` | one JSON line per hook execution — the audit trail |
| `daemon.pid`, `daemon.log` | daemon | running PID; launchd stdout/stderr |

Edit `config.yaml`/`tracking.yaml` by hand any time — both are plain
YAML v1, malformed edits fail loudly (never silently reset), and the
tool's own writes go through YAML node trees so your comments survive.

## Tracking your PRs

```sh
./pr-manager feature create "Entity resolution"
./pr-manager pr add https://github.com/delightiq/diq-backend/pull/7002 --feature "Entity resolution"
./pr-manager pr mark self-reviewed delightiq/diq-backend#7002
./pr-manager pr mark team-asked delightiq/diq-backend#7002
./pr-manager pr list            # text tree, same information as the TUI
./pr-manager pr list --json     # {"schema_version": 1, "ok": true, "data": ...}
```

Or hand-write `tracking.yaml` (a PR lives under exactly one feature;
a URL whose repo is not in `config.yaml` `repos:` auto-appends it):

```yaml
tracking_version: 1
features:
  - name: Entity resolution
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1        # position within this feature+repo, contiguous from 1
```

Dogfood tip used for the first real install: file each repo's existing
open PRs under one `Unfiled — <owner/repo>` feature per repo, in
`createdAt`-ascending order with stack `1..N`, poll once, then regroup
into real features in the TUI with `f` (or `pr-manager pr move-feature` —
manual flags move with the PR). Until regrouped, the oldest PR in each
Unfiled bucket stack-blocks everything above it; that is the manual
stack order working as designed, not a bug.

In the TUI (`./pr-manager` with no command): `j/k` move, `h/l`/`Enter`
collapse, `v` detail, `d` diff, `a`/`c` approve/comment composer,
`m` merge (confirm modal; hard blocks are enforced live, §12 of the
spec), `S` self-reviewed, `T` team-asked, `z` snooze, `n`/`p` new
feature/add PR, `f` move-feature, `[/]` restack, `x` untrack, `A`
archive feature, `D` daemon status, `L` action log, `?` help, `q` quit.

## Daemon

```sh
./pr-manager daemon install     # launchd agent; captures your PATH so gh resolves
./pr-manager daemon status      # loaded?, PID, plist PATH, last poll, next poll
./pr-manager daemon restart
./pr-manager daemon uninstall   # removes the plist and unloads the agent
./pr-manager doctor             # re-checks config, gh auth, and the plist PATH
```

`daemon run` polls immediately, then per `poll_interval_seconds`
(clamped 15–3600, doubling on `gh` failure up to 15 min). GitHub
writes from the TUI/CLI signal it (`SIGUSR1`) for an immediate re-poll.
With no daemon installed the TUI/CLI still work on the last snapshot,
labelled stale.

## Hooks (your commands, your privileges)

Hooks are the only side effects outside the tool. They ship **empty —
nothing external runs until you uncomment/add a command** — and
commands you add run via `sh -c` with your privileges, so treat
`config.yaml` like a shell rc file. Use environment variables inside
your own quotes (`"$PR_MANAGER_TITLE"`); `{{placeholders}}` must stand bare
(unquoted) and are shell-escaped for you. Test safely first:
`pr-manager hooks test <event> --pr <PRREF>` renders without running;
add `--execute` to run and log it (`via=hooks-test`).

macOS notification on approval (built-in `osascript`, nothing to install):

```yaml
hooks:
  review_approved:
    - command: 'osascript -e "display notification \"#$PR_MANAGER_PR_NUMBER approved\" with title \"pr-manager\""'
```

Orca/Slack ping on a long-waiting review (commented — set your channel):

```yaml
# hooks:
#   reminder_due:
#     - command: "orca slack post '#team' --message \"Friendly ping: $PR_MANAGER_PR_URL waiting on $PR_MANAGER_REVIEWERS for $PR_MANAGER_WAITING_HOURS hours\""
```

Events: `review_approved`, `review_changes_requested`,
`new_unresolved_comment`, `ci_passed`, `ci_failed`, `pr_conflicted`,
`pr_merged`, `pr_closed`, `ready_to_merge`, `stack_unblocked`,
`reminder_due`. With no hooks configured the daemon still records
`event-detected (no hooks configured)` lines in `actions.log`
(`pr-manager hooks log`).

## CLI cheat-sheet

`pr-manager --help`, plus `--help` on every subcommand, is the full surface:
`config init|validate|path`, `doctor`, `feature create|list|show|archive|unarchive`,
`pr list|show|add|untrack|move-feature|stack|mark|snooze|unsnooze|open|diff|re-request|approve|comment|merge`,
`hooks list|test|log`, `daemon run|install|uninstall|restart|status`,
`completion bash|zsh|fish`.
Every command supports `--json` (envelope above) with stable exit codes
(0 ok · 2 usage/config · 3 `gh` failure · 4 safeguard-blocked ·
5 stale when `--require-fresh` is passed), so agents and scripts can
drive the whole tool non-interactively.

## Budgets (measured on the owner's Mac, 2026-12-11)

Daemon idle peak RSS **7.7 MB** (`/usr/bin/time -l`, budget < 25 MB);
TUI idle at a synthetic 55-PR tree **13.1 MB** peak sampled RSS
(budget < 40 MB). One poll of the real 54 tracked PRs across 6 repos:
6 GraphQL requests, ~10 s on a healthy network.
