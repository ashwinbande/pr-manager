---
name: pr-manager
description: Use the pr-manager CLI safely from an agent: discover commands with --json, resolve config and PRREFs, check freshness, and honour exit codes and owner-confirmation rules.
---

# Using pr-manager safely

pr-manager is a local CLI/TUI for tracking the owner's stacked PRs (features >
repos > PRs, with manual flags GitHub cannot know). All GitHub access rides the
owner's existing `gh` login; the tool stores no tokens and runs no server.
There is deliberately no MCP server: the CLI plus `--json` is the agent
interface.

## Hard safety rules

- Never run github-write commands (`pr approve`, `pr comment`, `pr merge`,
  `pr re-request`) or `hooks test --execute` unless the owner explicitly asked
  for that specific action on that specific PR in the current conversation.
- Never run `add-hook`/`add-schedule`/`add-schedule-action`, the
  `--hook`/`--schedule`/`--actions` JSON forms on
  add/create/upsert/add-schedule (including `--notify-*` forms inside
  them), or `set-var`/`unset-var`
  (`pr`/`feature`/`config` forms, and `--var` on add/create) unless the owner
  explicitly asked for that specific action in the current conversation:
  `add-hook`/`add-schedule`/`add-schedule-action` (including `--notify-*`
  forms) plant daemon-executed actions — notify-only adds are NOT exempt
  from the owner-confirmation rule — and the var commands change the
  inputs hooks render with, so both change what the daemon runs later,
  unattended. The same rule covers every `config defaults ...` writer
  (`add-hook`/`add-hooks`/`add-schedule`/`add-schedules`/
  `add-schedule-action`/`set-var`/`set-vars`/`unset-var`),
  `pr apply-defaults` / `feature apply-defaults`, and plain CLI
  `pr add` / `feature create --add` while a non-empty `defaults:`
  template exists: without `--skip-global-defaults` they implicitly
  copy template hooks/schedules/vars/stamps onto new PR entries,
  planting daemon-executed actions. Use `--skip-global-defaults` for a
  plain add that must not copy.
- Never run `add-action` (`config`/`feature`/`pr` forms, including
  `--notify-*` forms) unless the owner explicitly asked for that
  specific action in the current conversation: `add-action` plants a
  daemon-executed command — the same trust class as `add-hook` — and
  notify-only adds are NOT exempt. (`run-action` itself only queues
  an owner-defined action for the daemon; a `confirm: true` action
  still needs `--yes`, exit 4 `confirmation_required` otherwise.)
- `--yes` and `--override-stack` only on explicit owner confirmation for that
  specific action on that specific PR — never add them on your own initiative.
- Explore/read freely, ask before outside changes. Reads (`pr list`,
  `pr show`, `feature list/show`, `daemon status`, `doctor`, `hooks list/log`,
  `commands`, `skills list/search/read`) and local tracking writes the owner
  asked for are fine; anything that posts to GitHub or executes hooks needs the
  explicit owner ask above.
- `review list [--json]` (read only): PRs that need your review, grouped by author.
- `review list-actions [--json]` (read only) lists `review_actions:`. `review run-action <PRREF> <action> [--yes]` queues one for a Review PR: same confirm gate as `pr run-action`, and it needs an owner ask.

## Discover before you drive

- Always pass `--json` for machine work. Success prints
  `{"schema_version": 1, "ok": true, "data": ...}` to stdout; errors print
  `{"schema_version": 1, "ok": false, "error": {"code", "message", "hint"}}`
  to stderr with a non-zero exit. Text mode mirrors the same fields.
- Discover the surface from the tool itself, never from memory:
  `pr-manager commands --json` lists every command path with its description,
  positional arguments as parsed, every flag with whether it takes a value,
  its effect (`group`/`read`/`local-write`/`github-write`/`local-action`),
  and whether it is confirm-gated (`requires_yes`). `pr-manager <cmd> --help`
  gives the same command's usage in text.
- Errors carry a `hint` naming the next command to run. Follow the hint
  instead of guessing (for example `daemon status`, `doctor`, `skills list`,
  a `--help` line, or re-running with `--yes` after owner confirmation).

## Config dir resolution

State lives in one config dir (`config.yaml`, `tracking.yaml`, daemon-owned
`state.yaml`, `actions.log`): explicit `--config-dir <path>` beats
`$PR_MANAGER_CONFIG_DIR`, which beats `~/.config/pr-manager`. A leading `~/`
in an explicit or env value expands to `$HOME`. Confirm what you resolved
with `pr-manager config path --json` before touching a non-default dir.
Never hand-edit `state.yaml` (the daemon is its only writer; snapshots are
labelled stale instead of invented). `config.yaml` and `tracking.yaml` are
hand-editable YAML, but prefer the CLI so locks and repo auto-append apply.

## PRREF forms (as actually resolved)

PRREFs resolve against tracking only, never live GitHub search, in these
forms: a full URL `https://github.com/<owner>/<repo>/pull/<number>`;
`<owner>/<repo>#<number>`; or a bare `<number>` only together with
`--repo <owner>/<repo>`. A bare number without `--repo` is rejected.
Ambiguous or unknown references exit 2 with the candidate list in the
message — pick a candidate from the error or check
`pr-manager pr list --json`; do not guess a number.

## Freshness is part of the answer

`pr list`/`pr show` (and additively `feature list/show --json`) always carry
a `freshness` block: `generated_at`, `poll_error`, `poll_interval_seconds`,
and `stale` (true when a poll error is recorded, nothing has ever polled
successfully, or `generated_at` is older than 3x the poll interval).
Pass `--require-fresh` on `pr list`/`pr show` for machine reads that assert
current state: exit 5 means stale. On exit 5, check
`pr-manager daemon status --json` and `pr-manager doctor --json` — never
present stale state as current, and never merge on stale. To refresh
now, run `pr-manager daemon poll` (queues an immediate poll via SIGUSR1;
async — re-check freshness or `daemon status` last poll after).

## Stacks

Numbered stacks are contiguous `1..N` per feature+repo; stack `0` is
independent (never blocks, never blocked, shown as `—` in the TUI).
`pr add` / `feature create --add` determine the stack from the base
branch by default (stacked above a tracked sibling whose head branch is
the new PR's base; otherwise `0`); `--stack 0` forces independent and
`--stack <n>=1` inserts at a 1-based position (single URL only).
`pr stack <PRREF> 0` unstacks an existing PR.

## One-command add/create/upsert

`pr add` and `feature create` (which upserts into an existing
non-archived feature; archived = exit 2) accept `--hook '[...]'` and
`--schedule '[...]'` — one strict JSON array each, one item per
action, mirroring the `tracking.yaml` item shape. Items land in the
same transaction as the PR/feature: any invalid or duplicate item
fails the whole command, writing nothing. Duplicates are strict on
these paths (inside the array, or already present on the target).

```sh
pr-manager pr add https://github.com/owner/my-analytics/pull/219 --feature "Other PRs" \
  --hook '[{"event":"draft_entered","scope":"feature","notify":{"body":"#{{pr_number}} went draft — {{pr_url}}"}},{"event":"ready_for_review","scope":"feature","notify":{"body":"#{{pr_number}} ready — {{pr_url}}"}},{"event":"review_approved","scope":"feature","notify":{"body":"#{{pr_number}} approved — {{pr_url}}"}}]'
pr-manager feature create "X" --add <url> --var ws=one \
  --schedule '[{"name":"daily","cron":"0 9 * * *","actions":[{"notify":{"body":"standup {{pr_number}}"}}]}]' \
  --self-reviewed --snooze 24h
pr-manager pr add-schedule <PRREF> daily --cron "0 9 * * *" \
  --actions '[{"command":"echo one"},{"notify":{"body":"hi {{pr_number}}"}}]'
```

Item fields: `event`, `scope` (`pr` default on `pr add`, `feature`
default on `feature create`), `command` XOR
`notify:{title,body}`, `timeout_seconds`, `mode` (feature hooks).
Schedules: `name`, `cron`, `timezone`, `expiry`, `mode`, `scope`,
`actions`. Unknown fields exit 2. Results report additive
`hooks_applied`/`schedules_applied`. `--snooze <dur>` and
`--snooze-until <RFC3339>` are mutually exclusive.

## Derived statuses (SPEC section 7.1, first match wins)

`merged`, `closed`, `draft`, `conflict`, `ci_failed`, `changes_requested`,
`ci_pending`, `ready_to_merge` (approved, CI green/none/no_ci, no conflict, zero
unresolved threads, not stack-blocked, not draft), `approved` (approved but
`ready_to_merge` not met), `awaiting_review`, `pending_team_ask`
(self-reviewed, no requests outstanding, team not yet asked),
`self_review`. Reads add
`unknown` for a tracked PR with no snapshot yet (never fabricated: empty
title, `snapshot_present: false`). Badges/fields alongside the primary
status carry unresolved-thread count, `blocked_by`/`blocking_prs`,
manual-flag timestamps, and waiting/snooze state — read `pr show --json`
for the derivation inputs instead of inferring from the badge alone.

## Exit codes (SPEC section 10.5)

- `0` success, including idempotent no-ops (`data.noop: true` in JSON).
- `1` `already_exists` — only `skills add` without `--force` on an existing
  skill file; re-run with `--force` after owner confirmation.
- `2` usage/config/validation error (unknown command, bad PRREF, bad flags).
- `3` GitHub/`gh` failure (auth, network, API).
- `4` blocked by a safeguard — machine codes `ci_not_green`, `conflicting`
  (merge hard blocks, never overridable),
  `stack_blocked` (needs owner-confirmed `--override-stack`), or
  `confirmation_required` (confirm-gated op without `--yes`; the hint names
  the flag — pass it only on explicit owner confirmation).
- `5` daemon stale, only when `--require-fresh` is passed and freshness is
  stale (output is still printed, labelled stale).

Confirm-gated operations are exactly `pr merge`, `pr untrack`, and
`feature archive` (SPEC section 10.6): non-interactive runs never prompt,
so without `--yes` they exit 4. `pr approve`/`pr comment`/`pr re-request`
are not confirm-gated, but the hard safety rules above still apply to them.

## Merged-PR handling per feature (`on_merged`)

Each feature has `on_merged: keep|remove` (default keep; shown as
`on_merged` in feature JSON). Set it with `feature create
--on-merged remove|keep` or `feature set-on-merged <name> remove|keep`
(local writes, not confirm-gated; bad values exit 2, and
`config validate` rejects bad hand-edited values). With `remove`,
the daemon deletes the PR's tracking entry after its `pr_merged`
hooks complete on the merge poll (next poll prunes the snapshot) —
the entry's hooks/vars/schedules go with it, with no undo. Empty
features stay visible; closed-unmerged PRs are never auto-removed.
Flipping `keep`→`remove` purges that feature's already-merged
PRs on the next poll.
A merged PR that vanished from `pr list` under `remove` is
expected behaviour, not data loss on GitHub.

## Feature icon, row colour, and order

Each feature may carry `icon:` (a single emoji grapheme, any emoji)
and `color:` (a preset row background: `red`, `orange`, `yellow`,
`green`, `cyan`, `blue`, `magenta`, `gray` — preset names only, no
hex). The icon shows before the name on the TUI feature row; the
colour tints the whole feature block (header, repo rows, PR rows,
separator/rule lines, with a `▁` hairline at feature boundaries;
selection still wins on a selected row — bold text with a rose
`▌` marker).
Set them at creation with `feature create --icon "🚀" --color red`;
invalid values exit 2 (the colour error lists the presets). Omit a
flag on a new feature and it is randomized: `icon:` gets a random
emoji from a small built-in pool, `color:` gets a random preset
that excludes the colors of the first two non-archived features.
Explicit flags win, and upserts of an existing feature never
re-randomize (a differing flag still exits 2). There is
no CLI update command and no TUI editor: change them by hand-editing
`tracking.yaml` (bad hand edits are hard `config validate` errors and
render as unset until fixed).

Feature order is the `features:` list order in `tracking.yaml` — the
one sequence behind both the TUI tree and `feature list`. In the TUI,
`J`/`K` move the selected feature one row down/up and save at once
(plain `j`/`k` still only move the cursor; ends are no-ops). New
features append at the end.

## Triage order when something looks wrong

1. `pr-manager doctor --json` — gh presence/auth, config validity, plist PATH.
2. `pr-manager daemon status --json` — loaded?, PID, last poll / `poll_error`.
3. `pr-manager hooks log --json` — what hooks actually ran (`actions.log`).

Start there before editing YAML or re-running writes: doctor failures exit
2/3 by class, a stale daemon explains exit 5, and the action log is the
audit trail for hook executions.
