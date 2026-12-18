# pr-manager

Personal PR tracker for one Mac: a terminal UI (Rust, ratatui), a scriptable CLI, and a
background launchd daemon that polls your tracked PRs via `gh` and runs
**your own configured shell commands** (hooks) when things change —
approvals, CI failures, conflicts, merges, stack unblocks, or a review
that has been waiting too long. Stacked PRs are ordered per feature +
repo; manual flags (`self-reviewed`, `team-asked`, snooze) track the
parts GitHub cannot know.

Local files only. No server, no database, no stored tokens: all GitHub
access goes through your existing `gh` auth, and the only other network
activity is whatever your own hook commands do. Spec: `SPEC.md` (v2.0);
build history and acceptance checklist: `docs/history/todo.md`.

## Build

The product is the cargo workspace in `rust/`. Requires a Rust
toolchain (1.85+, edition 2024; macOS 14+ assumed) and an authed `gh` at
runtime. It builds `prm` (CLI; bare `prm` opens the TUI), `prm-tui` and
`prm-daemon`.

```sh
cargo build --release --manifest-path rust/Cargo.toml
cargo test --manifest-path rust/Cargo.toml
rust/target/release/prm --help
```

Notifications: `rust/scripts/build-notify-app.sh <dir>/pr-manager-notify.app`
builds the native notify bundle (requires swiftc + iconutil, Xcode CLT).
The daemon looks for it next to its own binary; without it, it falls
back to osascript with a generic icon.

One-shot install/reinstall: builds the release binaries, copies
`prm`, `prm-tui`, `prm-daemon` and the notify bundle into the prefix
(temp name, then rename: never overwrite a running daemon binary in
place, which launchd can SIGKILL), links `pr-manager -> prm` and
`pr-manager-daemon -> prm-daemon`, then runs `prm daemon install`
(launchd plist points at `prm-daemon`):

```sh
scripts/install.sh                          # PREFIX=$HOME/.local/bin
SKIP_DAEMON_INSTALL=1 scripts/install.sh    # binaries only
```

Releases are SemVer tags (`vX.Y.Z`, first: `v1.0.0`) with
Rust binary tarballs for darwin arm64/amd64 on the GitHub
Release page — verify the tarball against `sha256sums.txt`,
unpack everything side by side into your prefix (binaries, symlinks
and `pr-manager-notify.app`), then run `pr-manager daemon install`.
See `docs/releasing.md` for bump rules.

Homebrew (tap repo `ashwinbande/homebrew-tap`):

```sh
brew tap ashwinbande/tap
brew trust ashwinbande/tap   # recent brew: only if install refuses untrusted tap
brew install pr-manager
pr-manager daemon install
```

`--version` on both commands prints the crate version (`pr-manager 0.1.0`,
`pr-manager-daemon 0.1.0`). `daemon install`/`daemon status` print the chosen
daemon binary path (and warn when falling back to the main binary),
and `doctor` fails when the installed plist's program binary does
not exist.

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
./pr-manager pr add https://github.com/owner/my-app/pull/7002 --feature "Entity resolution"
./pr-manager pr mark self-reviewed owner/my-app#7002
./pr-manager pr mark team-asked owner/my-app#7002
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
      - url: https://github.com/owner/my-app/pull/7002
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
collapse, `v` detail, `d` diff, `a` approve composer, `c` comments drawer (chat timeline + reply),
`m` merge (confirm modal; hard blocks are enforced live, §12 of the
spec), `S` self-reviewed, `T` team-asked, `z` snooze, `n`/`p` new
feature/add PR, `f` move-feature, `[/]` restack, `x` untrack, `A`
archive feature, `D` daemon status, `.` poll daemon now, `L` action log, `?` help, `q` quit.

## Review tab

PRs by other people that need your review are on the Review tab (the last tab). The daemon finds them with GitHub search and stores them in `review.yaml`. `z` snoozes a row. A PR in Review is hidden from the other tabs while it is visible there. `pr-manager review list [--json]` prints the same rows. Team requests need the `read:org` scope; without it, only direct requests are found.

`review_requested` fires once per new request. Bind it under `hooks:` in `config.yaml` only. See SPEC §4.4, §6.1, §7.5 and §9.6.

### Review actions

Add `review_actions:` to `config.yaml`. Press `u` on a Review row to run one, or run `pr-manager review run-action <PRREF> <action>`. Items take `command` or `notify`, plus `confirm` and `timeout_seconds`. There is no `on:`. Global only. Placeholders are the global vars and `{{author}}`. Quote `$PR_MANAGER_PR_URL` inside double quotes, not `{{pr_url}}`. See SPEC §8.8.

```yaml
review_actions:
  - name: orca-security-review
    command: orca worktree create --repo {{repo}} --pr {{pr_number}} --run "security review"
  - name: slack-approved
    confirm: true
    command: slack-dm {{author}} "Approved $PR_MANAGER_PR_URL"
```

## Daemon

```sh
./pr-manager daemon install     # launchd agent; captures your PATH so gh resolves
./pr-manager daemon status      # loaded?, PID, plist PATH, last poll, next poll
./pr-manager daemon restart
./pr-manager daemon poll        # queue an immediate poll (SIGUSR1; async)
./pr-manager daemon uninstall   # removes the plist and unloads the agent
./pr-manager doctor             # re-checks config, gh auth, plist PATH, and the plist binary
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

PR events (28 incl. `reminder_due`; 27 D17 dimensions — full catalog,
poll order, and dedup rules in SPEC §7.2): `pr_added`, `pr_merged`,
`pr_closed`, `draft_entered`, `ready_for_review`, `new_commits`,
`pr_conflicted`, `conflict_resolved`, `ci_failed`, `ci_pending`,
`ci_passed`, `review_approved`, `review_changes_requested`,
`review_commented`, `review_dismissed`, `reviewer_requested`,
`reviewer_removed`, `new_unresolved_comment`, `threads_resolved`,
`became_stack_blocked`, `stack_unblocked`, `ready_to_merge`,
`title_changed`, `base_retargeted`, `self_reviewed`, `team_asked`,
`reminder_due`, `status_changed`. Feature events (SPEC §7.2):
`all_ci_passed`, `all_approved`, `all_ready_to_merge`,
`all_self_reviewed`, `all_team_asked`, `feature_completed`,
`any_ci_failed`, `any_changes_requested`, `any_conflict`.
`schedule_due` is a schedule pseudo-event, bindable nowhere.
Global event (SPEC §7.5): `review_requested`, once per new review request; global hooks only.
With no hooks configured the daemon still records
`event-detected (no hooks configured)` lines in `actions.log`
(`pr-manager hooks log`).

Per-entry hooks and vars (stage a): a feature or PR entry in
`tracking.yaml` may carry its own `hooks:` (run after the global ones,
in global → feature → PR order) and `vars:` blocks; `config.yaml` may
carry global `vars:`. Nearer vars win, and a hook referencing a var
that is set nowhere is **skipped, never executed**
(`outcome: skipped_unset_var` in `hooks log`). Manage them from the
CLI — `pr|feature add-hook|remove-hook|list-hooks`,
`pr|feature|config set-var|unset-var|list-vars`, plus `--var` on
`pr add` / `feature create` — or by hand-editing `tracking.yaml`
(trusted code: its hooks run unattended). `hooks test` gained
`--feature` and `--scope`. Full design: `SPEC.md` v2.0 (design record:
`docs/history/SPEC-HOOKS-V2.md`).

Schedules (stage d): a feature or PR may carry named cron `schedules:`
in `tracking.yaml` (five-field cron, optional `timezone:`/`expiry:`).
Manage them with `pr|feature add-schedule|add-schedule-action|remove-schedule-action|remove-schedule|list-schedules`
(existing name = exit 2; `list-schedules` shows next-due + last fired
slot), render one with `pr-manager hooks test schedule <name> --pr <PRREF>`
(or `--feature <name>`), and see the soonest upcoming slot as
`next_schedule` in `daemon status --json`. At most one slot fires per
schedule per poll (latest due; older are dropped as `superseded`,
slots older than `expiry:` as `expired` — see SPEC §8.7).

Actions - `command` and `notify`: every hook list item and every
schedule action is exactly one kind. `command:` is a shell command
(existing behaviour: `sh -c`, `timeout_seconds:` allowed). `notify:` is
a built-in OS notification - `notify: {title: ..., body: ...}` (`body`
required, `title` defaults to `pr-manager`; placeholders plain-render
raw - quotes and `$` are literal text, no shell escaping). Platforms:
macOS via the bundled `pr-manager-notify.app` helper when present
(own app icon; build with `./scripts/build-notify-app.sh <dir>`, keep
the bundle in a stable folder like `~/Applications/` or beside the
binary, and allow pr-manager in System Settings → Notifications on
first run), else via `osascript` (Script Editor icon); Linux via
`notify-send` if present (missing tool = logged error record,
siblings still run; other platforms unsupported). **No `timeout_seconds:` on notify** - not in YAML, not via
CLI `--timeout`, and `hook_defaults` never applies (an internal 10s
safety cap only). Banner-vs-alert persistence is the OS's call (macOS
System Settings per app); the tool cannot force a sticky notification.

```yaml
hooks:
  review_approved:
    - notify: {body: "#{{pr_number}} approved {{vars.abc}}"}
    - command: "echo ok"
schedules:  # on a feature/PR entry in tracking.yaml
  daily_nudge:
    cron: "0 9 * * 1-5"
    actions:
      - notify: {body: "Waiting: {{pr_url}}"}
      - command: "echo due"
        timeout_seconds: 30
```

Manage actions from the CLI with the same XOR flag matrix everywhere:
`pr|feature add-hook|add-schedule|add-schedule-action` take
`--command <shell>` XOR `--notify-body <text> [--notify-title <title>]`
(`--timeout` lands on command actions only). Add/remove extra schedule
actions with `pr|feature add-schedule-action|remove-schedule-action`
(`--index` required when a schedule has more than one action; the last
action cannot be removed that way - remove the schedule instead).

**Breaking schedule shape change (v1.0.0; no migration from pre-releases):**
schedules no longer carry top-level `command:`/`timeout_seconds:` -
they moved into `actions:` items. An old-shape schedule fails
`config validate` (unknown keys) and is dropped at poll; remove and
re-add the schedule (or hand-edit it to `actions:`) to migrate.

## Merged PRs: keep or remove

By default (`on_merged: keep`) a merged PR stays tracked. Set
`on_merged: remove` on a feature — `feature create --on-merged remove`
or `feature set-on-merged <name> remove` — and after a PR merges
and its `pr_merged` hooks have run, the daemon deletes its
tracking entry (hooks/vars included, stack renumbered). The
feature itself stays, even when empty. Closed-unmerged PRs are
never auto-removed. Note: flipping a feature to `remove` also
deletes its already-merged PRs on the next poll.

## Feature icon, row colour, and order

A feature can carry an emoji `icon:` (one grapheme, shown before its
name in the TUI) and a preset `color:` block tint (whole feature
block: header, repo rows, PR rows, separator/rule lines (`▁`
hairline at feature boundaries); `red`, `orange`,
`yellow`, `green`, `cyan`, `blue`, `magenta`, `gray`; no hex), set at
creation with `feature create --icon "🚀" --color red` and changed by
hand-editing `tracking.yaml`. Omit a flag on a new feature and you
get a random one instead: a random pool emoji for `icon:`, and a
random preset for `color:` that never matches the first two
(non-archived) features' colors. Explicit flags win; upserts of an
existing feature never re-randomize. Feature order is the `features:` list
order in `tracking.yaml`; in the TUI, `J`/`K` move the selected
feature one row down/up and save immediately.

## CLI cheat-sheet

`pr-manager --help`, plus `--help` on every subcommand, is the full surface:
`config init|validate|path|set-var|unset-var|list-vars`, `doctor`, `feature create|list|show|archive|unarchive|set-on-merged|set-var|unset-var|list-vars|add-hook|remove-hook|list-hooks|add-schedule|add-schedule-action|remove-schedule-action|remove-schedule|list-schedules`,
`pr list|show|add|untrack|move-feature|stack|mark|snooze|unsnooze|set-var|unset-var|list-vars|add-hook|remove-hook|list-hooks|add-schedule|add-schedule-action|remove-schedule-action|remove-schedule|list-schedules|open|diff|re-request|approve|comment|comments|reply|merge`,
`review list`, `hooks list|test|log`, `daemon run|install|uninstall|restart|status|poll`,
`completion bash|zsh|fish`, `commands`, `skills list|search|read|add`,
`agent setup`.
Commands support `--json` (envelope above; exceptions: `version` and `completion` print plain text) with stable exit codes
(0 ok · 2 usage/config · 3 `gh` failure · 4 safeguard-blocked ·
5 stale when `--require-fresh` is passed), so agents and scripts can
drive the whole tool non-interactively.

## Setup for agents

Agents only use this CLI if told to. The setup surface (modelled on
PostHog's `hog` "Setup for agents" docs, adapted for a local-only tool)
tells them it exists, lets them discover every command, and gives them
step-by-step guides on demand:

```sh
./pr-manager agent setup                 # installs the snippet into ./AGENTS.md
./pr-manager agent setup --file CLAUDE.md --dry-run   # preview; writes nothing
./pr-manager commands --json             # discover commands/flags/effects/exit codes
./pr-manager skills list --json          # the built-in guides (name + description)
./pr-manager skills read pr-manager      # read one guide in full before using the CLI
./pr-manager skills add pr-manager       # copy a guide into the folder your agent reads
./pr-manager skills add stacked-pr-review
```

`agent setup` maintains one marked block
(`<!-- pr-manager:agent-setup:start -->` … `<!-- pr-manager:agent-setup:end -->`):
it creates `./AGENTS.md` (or `--file <path>` — e.g. `CLAUDE.md`) when missing,
appends the block (one blank line separator, existing bytes preserved) when
there is none, replaces the block in place when there is one, and reports
`unchanged` without rewriting when the block is already current. Malformed
markers are an error and leave the file untouched. `--dry-run` prints the
target path, action (`create|update|append`), and block, and writes nothing.

`commands --json` is the discovery contract: every command path (including
the root no-args TUI launch) with its description, positional arguments as
parsed, every flag with whether it takes a value, its effect
(`group`/`read`/`local-write`/`github-write`/`local-action`), and whether it
gates on confirmation (`requires_yes`: only `pr merge`, `pr untrack`,
`feature archive`) — plus the global flags and exit codes, in the usual
`schema_version: 1` envelope. It is generated from the same command table
as shell completion, so the two cannot drift.

`skills` ships two embedded guides (no network, no repo checkout needed):
`pr-manager` (using the CLI safely: `--json` always, config-dir resolution,
PRREF forms, `--require-fresh`/exit 5, derived statuses, exit codes,
doctor → daemon status → hooks log triage) and `stacked-pr-review` (the
owner's workflow end to end: create → add → stack order → self-reviewed →
team-asked/snooze clock → status → merge preflight). `skills search <kws…>`
requires ALL keywords to match (no keywords: exit 2; zero hits: empty list,
exit 0). `skills add` writes `<skills-root>/<name>/SKILL.md` — default root
is `.claude/skills` when `./.claude` exists, else `.agents/skills` (override
with `--dir`); an existing file is `already_exists` (exit 1) unless `--force`.

Safety rules (in the snippet and the pr-manager skill): never run the
github-write commands (`pr approve`, `pr comment`, `pr merge`,
`pr re-request`) or `hooks test --execute` unless the owner explicitly asked
for that specific action on that specific PR in the current conversation,
and never run `add-hook`/`add-schedule`/`add-schedule-action`/`add-action` (including `--notify-*` forms - notify-only adds are NOT exempt from the owner-confirmation rule) / `set-var`/`unset-var`/`--var` (they plant daemon-executed actions /
change hook inputs) without an explicit owner ask for that action;
`--yes`/`--override-stack` only on explicit owner confirmation; explore/read
freely, ask before outside changes. Errors carry a `hint` naming the next
command — agents should follow it instead of guessing.

Deliberately **no MCP server**: unlike `hog`, pr-manager does not offer an
MCP interface — CLI+JSON is the agent interface (the snippet, the
`commands` catalog, and the skills are the whole setup), and GitHub access
rides your existing `gh` login, so there is no auth/scopes/OIDC to configure.

## Budgets (measured on the owner's Mac, 2026-12-18)

Daemon idle `ps` RSS **9.2 MB** (budget < 25 MB), sampled across a
full poll with 17 tracked PRs.
TUI idle at a synthetic 54-PR tree **6.8 MB** sampled RSS
(budget < 40 MB). One poll: one batched GraphQL request per repo
(6 for a 6-repo, 54-PR stack), ~10 s on a healthy network
(owner measurement 2026-12-11).
