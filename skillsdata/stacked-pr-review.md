---
name: stacked-pr-review
description: Run the owner's stacked-PR workflow end to end with pr-manager: create a feature, add PRs in stack order, mark self-reviewed and team-asked, read status, and merge only through the preflight with an owner-confirmed stack override.
---

# Stacked PR review workflow

The owner's flow: raise a stack of PRs for one feature, self-review bottom-up,
ask the team, iterate to approval, then merge bottom-up once lower PRs land.
GitHub cannot know "self-reviewed" or "team asked" — pr-manager tracks those
manual flags, the stack order, and the derived status. Always drive it with
`--json` (discover flags with `pr-manager commands --json` first).

## Hard safety rules

- Never run github-write commands (`pr approve`, `pr comment`, `pr merge`,
  `pr re-request`) or `hooks test --execute` unless the owner explicitly asked
  for that specific action on that specific PR in the current conversation.
- Never run `add-hook`/`add-schedule`/`add-schedule-action` (including
  `--notify-*` forms) or `set-var`/`unset-var`
  (`pr`/`feature`/`config` forms, and `--var` on add/create) unless the owner
  explicitly asked for that specific action in the current conversation:
  `add-hook`/`add-schedule`/`add-schedule-action` (including `--notify-*`
  forms) plant daemon-executed actions — notify-only adds are NOT exempt
  from the owner-confirmation rule — and the var commands change the
  inputs hooks render with, so both change what the daemon runs later,
  unattended.
- `--yes` and `--override-stack` only on explicit owner confirmation for that
  specific action on that specific PR — never add them on your own initiative.
- Explore/read freely, ask before outside changes.

## 1. Create the feature, then add PRs

```sh
pr-manager feature create "<feature>" --json
pr-manager pr add <url>... --feature "<feature>" --json
```

`pr add` is atomic: every URL must validate (canonical
`https://github.com/<owner>/<repo>/pull/<number>`, not already tracked
anywhere) or none is added. An unknown repo is appended to `config.yaml`
`repos:` automatically and reported as a warning in the output.

## 2. Set stack order, lowest first

Numbered stack positions are contiguous `1..N` within one feature+repo;
lower means closer to the base (merge first). Stack `0` means independent:
the PR never blocks and is never blocked. On `pr add` / `feature create
--add`, the stack is determined by base branch by default (a PR whose base
branch is a tracked sibling's head branch lands directly above that
sibling; otherwise stack `0`). Force it with `--stack 0` (independent) or
`--stack <n>=1` (1-based position, single URL only). Fix order explicitly
when filing out of order, or unstack with position `0`:

```sh
pr-manager pr stack <PRREF> <position> --json
```

A PR is stack-blocked while any lower-position PR in the same
feature+repo is open (draft counts as open; merged does not block;
closed-unmerged does not block, though it keeps its position until
untracked). Reads expose this as `stack_blocked` with `blocked_by` /
`blocking_prs` (lowest blocker first) — stack-blocked is a merge warning
(see step 5), not a status by itself.

## 3. Mark self-reviewed, then team-asked

```sh
pr-manager pr mark self-reviewed <PRREF> --json          # --unset clears it
pr-manager pr mark team-asked <PRREF> --json
```

The reminder clock (`waiting_since`) starts only when the PR is open and not
draft, is not approved, review is actually requested from someone (or
`team_asked_at` is set), and the owner has entered the ask-team phase
(`self_reviewed_at` set or `team_asked_at` set) — CODEOWNERS auto-requests
alone never start it. Marking team-asked sets `team_asked_at` to now and
resets the clock: `waiting_since` restarts from that moment and
`last_reminded_at` clears, including after a re-request. The clock is
preserved across transient `ci_pending`/`ci_failed` and across snooze:
snoozing (`pr snooze <PRREF> --for <dur>|--until <RFC3339>`) suppresses only
the `reminder_due` hook firing — the clock keeps running, snooze never
erases elapsed waiting time, and if the timeout passes during a snooze the
reminder fires on the next poll after expiry. Other events still fire while
snoozed. The clock clears on approved/ready, effective changes-requested,
draft, merged, or closed. Timeout/repeat resolve PR > feature > config
(`reminder.timeout_hours` / `repeat_hours`; the starter config ships
48h / 24h). Re-marking team-asked within the same minute is an idempotent
no-op (exit 0, `data.noop: true`).

## 4. Read status before you act

```sh
pr-manager pr list --json --require-fresh
pr-manager pr show <PRREF> --json --require-fresh
```

Exit 5 means stale: check `pr-manager daemon status --json` /
`pr-manager doctor --json`, and never present stale state as current or
merge on stale. In `pr show`, read the derivation block (status, CI
category, failing checks, unresolved count, `stack_blocked`/`blocked_by`,
effective changes-requested) rather than guessing from the badge.
`ready_to_merge` means approved, CI green (or none), no conflict, zero
unresolved threads, not stack-blocked, and not draft.

## 5. Merge only through the preflight

`pr merge` runs a live preflight (it re-fetches the PR regardless of daemon
state) before any `gh pr merge` call:

- Hard blocks — NEVER overridable, there is no flag for them, exit 4:
  `ci_not_green` (CI failed or pending; sole exception: a
  `require_ci: false` repo with zero checks), `conflicting` (live
  CONFLICTING), `unresolved_threads` (unresolved count > 0). Fix the cause
  (or let the owner fix it), re-read status, and only then reconsider.
- `stack_blocked` is the only overridable block: exit 4 unless
  `--override-stack` is passed, and that only on an owner-confirmed stack
  override for that specific PR. Ask first; merge the lower PR instead
  whenever the owner has not confirmed.
- Merge is confirm-gated: non-interactive runs also need `--yes`, again
  only on explicit owner confirmation. Ordering is hard blocks first, then
  `stack_blocked`, then `confirmation_required` — a `confirmation_required`
  answer never implies the hard blocks passed on a later attempt; re-check.

Example shape once the owner has confirmed that specific merge (and, if
stack-blocked, the override):

```sh
pr-manager pr merge <PRREF> --method <merge|squash|rebase> --yes --json
pr-manager pr merge <PRREF> --method <merge|squash|rebase> --yes --override-stack --json
```

A successful GitHub write best-effort signals the daemon (`SIGUSR1`) for an
immediate re-poll, but asynchronously: poll `pr show --json` until
`freshness.generated_at` advances past the write before claiming the new
state is reflected.
