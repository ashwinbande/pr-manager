# Task List: prtui — plan only, spike skipped (owner decision 2026-12-11)

Source of truth for behaviour: `../SPEC.md` v1.2. Every acceptance criterion below cites the governing SPEC section. Build commands per task: `go test ./...` and `go build -o prtui .` (finalised in Task 1).

## Task 0: Owner decision — repo home, name, module path

**Description:** Decide where the code lives before Task 1 writes anything: new GitHub repo (e.g. under `delightiq`) vs local-only repo on this Mac; final binary name (SPEC placeholder: `prtui`); Go module path; minimum macOS version.
**DECIDED 2026-12-11 (owner, in chat):** NOT delightiq — personal space. Local-only repo at `/Users/gyaan/PycharmProjects/prtui` (initiated: git init + SPEC/plan/tasks copied), binary and Go module name `prtui`, macOS 14+ assumed floor.
**Acceptance:**
- [x] Repo location, binary name, module path, macOS floor recorded here by owner decision.
**Verification:** Owner confirms in chat; recorded on item 57.
**Dependencies:** None. **Size:** XS (decision only). **Files:** this file.

## Phase 1 — Foundation

## Task 1: Binary skeleton + `store` (YAML files, locks, atomic writes)

**Description:** `main` with subcommand dispatch (help/version stubs), internal package layout; `store` package: load/save `config.yaml`/`tracking.yaml` via `yaml.Node` trees, `state.yaml`/`ui.yaml` via structs; atomic temp+rename writes; `O_EXCL` lockfiles with PID + dead-PID breaking (§4); hash/mtime reload-and-reapply guard for `tracking.yaml`; unknown-key detection by Node walk (§19).
**Acceptance:**
- [ ] A hand-commented `tracking.yaml` survives a flag toggle byte-for-byte outside the edited node (comment-preservation test).
- [ ] Concurrent writers serialise on the lockfile; a lock with a dead PID is broken, a live PID's lock is waited on (sleep-safe, §4).
- [ ] Malformed YAML yields a precise parse error and modifies nothing.
**Verification:** `go test ./internal/store/...`, full `go test ./...` green; `go build` succeeds.
**Dependencies:** Task 0. **Files:** `main.go`, `internal/store/*.go`, `internal/store/*_test.go`. **Size:** M.

## Task 2: `config init` / `config validate [--strict]` / path + `doctor` (subset)

**Description:** Starter `config.yaml` generator (hooks commented, §8.1/§14); validator covering schema keys, github.com-only hosts + `require_ci` shape (§4.1), hook placeholder existence + quote-state scanner (§8.2), keybinding format/reserved set + lowercase normalisation (§9.4); unknown keys warn by default, exit 2 under `--strict` (§19). `doctor` reports `gh` presence/auth and config validity (launchd-PATH check lands in Task 10).
**Acceptance:**
- [x] `config validate` rejects `'{{title}}'` and `"Hello {{title}}"` (quote-state), accepts bare `{{title}}` and `"$PRTUI_TITLE"`.
- [x] `--strict` turns an unknown-key warning into exit 2; without it, exit 0 with the warning listed.
**Verification:** `go test ./...`; manual: init into a temp `--config-dir`, validate, introduce a typo'd key.
**Dependencies:** Task 1. **Files:** `internal/config/*`, CLI wiring for these commands. **Size:** M.

### Checkpoint: Foundation (Tasks 0–2)
- [ ] Tests pass, binary builds, `config init/validate` work end-to-end. Human review before Phase 2.

## Phase 2 — GitHub reads + derivation engine

## Task 3: Fake-`gh` harness + GraphQL client

**Description:** Stub-`gh` test harness (script on PATH serving canned GraphQL JSON, recording write argv — SPEC §16); `github` package: per-repo batched query over tracked PR numbers, union normalisation (`CheckRun`/`StatusContext` incl. `createdAt→completedAt`, null rollup→empty), pagination `first:100`+cursor with 100-page cap, reviewer union (User login / Team slug), author-null tolerance (§5). One manual read-only run against a real PR to confirm the query shape.
**Acceptance:**
- [x] Stub fixtures cover: pagination across 2 pages, legacy StatusContext, null rollup, team reviewRequest, null author.
- [x] Manual read-only verification against one real PR recorded (query + raw output skimmed, no writes).
**Manual proof (2026-12-11):** built client run once against `delightiq/diq-backend#7146` (owner PR via `gh pr list --author @me`): parsed OK — CheckRun union, pagination fields, `baseRefOid`, 0 reviews, 2 user reviewRequests, 0 unresolved threads. Read-only; no writes. Note: GitHub has no `commitOid` scalar on `PullRequestReview`, so the query aliases `commitOid: commit { oid }` (same field name/semantics).
**Verification:** `go test ./internal/github/...` with stub on PATH.
**Dependencies:** Task 2. **Files:** `internal/github/*`, `testdata/fakegh/*`, `internal/github/*_test.go`. **Size:** M.

## Task 4: Derivation engine — CI categories, status precedence, stack, CR set

**Description:** Pure functions in `engine`: per-check category mapping (§5), CI green/failed/pending/none, `require_ci` handling, status precedence incl. effective-changes-requested with persisted `cr_reviewers` + non-empty bypass guard (§5/§7.1), stack-blocked (open-only blockers, §2), rollups (§7.4). Fake clock injected.
**Acceptance:**
- [x] Table tests: CR→COMMENTED-not-re-requested stays `changes_requested`; CR→re-requested falls to `awaiting_review`; approved + leftover requests = `approved`/`ready_to_merge`; closed lower sibling does not block; zero-check `require_ci:false` repo never `ci_pending`.
- [x] Open lower sibling blocks with lowest blocker reported (numeric `BlockedBy` plus `LowestPositionBlocker`); zero-check `require_ci:true` is `ci_pending`; `ACTION_REQUIRED` blocks green without failing; precedence conflicts resolve conflict > ci_failed > changes_requested; empty CR set never bypasses (vacuous-truth guard tested explicitly); repo/feature rollups with worst status, per-status counts, feature n/m merged and Done.
**Notes (2026-12-11):** Engine is pure functions only (`Derive`/`DeriveWithClock` over snapshot + tracking entry + require_ci + persisted `cr_reviewers` + waiting_since + siblings; minimal `Clock`/`FakeClock`, explicit `now` in `Derive`). No persistence or reminder lifecycle (Tasks 5/8). No changes to `internal/github` — Task 3 types sufficed. Decisions where SPEC is silent: self-reviewed with no requests/team-ask falls through to `self_review` (flag carried in `Derived.SelfReviewed`); rollup worst = earliest §7.1 row among open statuses rows 3–11; bogus/unknown check values categorise pending; CR login matching is case-insensitive and the bypass set is the maintained set ∪ current latest-CR (an approver is removed before the bypass check).
**Verification:** `go test ./internal/engine/...`.
**Dependencies:** Task 3. **Files:** `internal/engine/derive*.go`, tests. **Size:** M.

## Task 5: Daemon state writer — poll, baseline, GC, errors

**Description:** One-shot poll function (later wrapped by Task 10's loop): fetch rule no-snapshot-or-open (§5), silent baseline for first-seen terminal PRs, terminal-stop-fetching, GC of untracked state entries, `poll_error` + backoff bookkeeping, `cr_reviewers`/`waiting_since` persistence hooks, atomic `state.yaml` write.
**Acceptance:**
- [x] Stub sequence open→merged fires snapshot terminal exactly once; re-poll does not refetch merged PRs (stub call-count asserted).
- [x] Untracked URL pruned next poll; re-track starts clean.
**Notes (2026-12-11):** One-shot poll lives in new `internal/poll` (`Poller.PollOnce`, later wrapped by Task 10's loop), not `internal/engine` — Task 4's engine stays pure derivation; poll orchestrates store+github+engine. Additive schema v1 fields only: per-PR `baseline` (true when the first-ever snapshot was MERGED/CLOSED; Task 8 must never fire terminal events for baselined PRs) and poll bookkeeping `poll_error_at` / `consecutive_poll_failures` / `next_poll_delay_seconds` (per failed poll, not per repo; delay = clamped interval doubled per consecutive failure, cap 15 min; 0 = use config interval). `generated_at` advances only on a fully successful poll (SPEC §4.3 "last successful poll"); partial failures keep prior snapshots for the bad repo, update good repos, and set `poll_error` ("<RFC3339>: repo: message; …"). Snapshots are stored as `github.PR` values; yaml tags added to `internal/github` types (additive) name snapshot keys after the §5 GraphQL fields so they round-trip. `waiting_since`/`last_reminded_at`/`unresolved_epoch`/`fired` are preserved untouched (Task 8 lifecycle); `cr_reviewers` maintained via `engine.UpdateCRReviewers`. `Result` returns Fetched/Baseline/Pruned counts, per-repo Failures, and state Transitions for Task 8/10. No CLI in this task.
**Verification:** `go test ./...` (engine/github/store integration with stub).
**Dependencies:** Tasks 3–4. **Files:** `internal/poll/*` (+ additive `internal/store` state fields/schema, yaml tags in `internal/github/types.go`). **Size:** M.

### Checkpoint: Reads work (Tasks 3–5)
- [x] Stub-driven poll produces correct `state.yaml` across a scripted lifecycle. Human review. (Coordinator accepted 2026-12-11, at Task 6 start.)

## Phase 3 — CLI (first usable increment)

## Task 6: CLI tracking writes — features, PRs, manual flags

**Description:** Core functions + CLI: `feature create/list/show/archive/unarchive`, `pr add` (atomic multi-URL, repo auto-append via Node edit, github.com-only, duplicate rules incl. archived-name collision §4.2), `pr untrack`, `pr move-feature` (flags preserved, stack renumber both sides), `pr stack`, `pr mark self-reviewed/team-asked`, `pr snooze/unsnooze`. PRREF resolution (§10.3). Confirm-gated set = merge/untrack/archive (§10.6).
**Acceptance:**
- [x] Agent sequence works non-interactively: create feature → add PR → mark self-reviewed → show; duplicate/other-feature errors exit 2 with candidates.
- [x] Hand-edited `tracking.yaml` reloaded-and-reapplied correctly on next write (§4).
**Notes (2026-12-11):** Core lives in new `internal/core` (Service over `internal/store`; CLI adapters `feature_cmd.go`/`pr_cmd.go`/`tracking_cmd.go` in package main, mirroring Task 2's `internal/config` + `config_cmd.go` split). All tracking writes are Node edits via `UpdateTracking` (lock + hash reload-and-reapply); repo auto-append edits `config.yaml` Node tree with warning (`require_ci: true`). Confirm-gating (untrack/archive, §10.6) is enforced in core (`confirmed` arg; exit 4 `confirmation_required`) with the TTY prompt in the CLI adapter — core is what the TUI will call after its modal. Idempotency choices (all exit 0 with `data.noop: true`, no write): re-mark self-reviewed / unset-unset preserves or stays unset; team-asked re-mark within 1 minute preserves timestamp (§10.6), later updates; archive-archived (no confirmation needed) and unarchive-unarchived; snooze reapply of the identical instant; unsnooze when unset; stack to current effective position; move-feature to current feature. Decisions where SPEC is silent: duplicate URL on `pr add`/`feature create --add` is exit 2 naming the owning feature **even when the owner is the target feature** (Task 6 brief: "duplicate URL anywhere rejected"); `feature list --archived` lists archived only (default lists active only); bare PR number without `--repo` is rejected per §10.3 strict forms (candidates named); adding/moving into an archived feature is rejected (unarchive first), while flag/snooze edits on PRs in archived features still work; snooze durations accept only w/d/h/m groups (no seconds, no fractional/duplicate units) and `--until` must be future RFC3339; a missing `config.yaml` is created minimal (`config_version` + auto-appended `repos`) on repo auto-append so the agent sequence works in a bare dir, while a missing `tracking.yaml` reads as empty and is created on first write. `state.yaml` is never written here: move-feature carries snapshots over by URL keying (§4.2), untrack leaves GC to the next poll (§5). No `pr list`/`pr show` (Task 7) and no GitHub writes (Task 11); `pr` unknown-subcommand handling updated the old unknown-command test to a nonsense command.
**Verification:** `go test ./...` (core + CLI tests incl. atomic-failure byte-unchanged checks, non-TTY exit 4, PRREF variants/ambiguity, snooze table); manual binary sequence in temp dirs (bare-dir create/add/mark/show, move/stack renumber, auto-append warnings, exit codes).
**Dependencies:** Task 5 (state shape), Task 2 (validation). **Files:** `internal/core/*`, `internal/cli/*`. **Size:** L — split within the task if it threatens one session (features first, then PR ops).

## Task 7: CLI reads + output contract

**Description:** `pr list` (text tree + `--json`), `pr show`, `feature show/list --archived`, `--freshness` + `--require-fresh` (exit 5), JSON envelopes + error shape, exit-code table (§10.5), idempotent no-ops (§10.6), non-TTY behaviour (no prompts, `confirmation_required` exit 4).
**Acceptance:**
- [x] Golden-JSON contract tests at `schema_version: 1`; every exit code in §10.5 exercised.
- [x] `pr list` text mode output matches the TUI tree information content (§9.1) when piped.
**Notes (2026-12-11):** Reads live in new `internal/core/read.go` (`ListPRs`/`ShowPR`/`Freshness` over tracking+state+config via `engine.Derive`; no GitHub calls — `poll.SnapshotPR` only decodes stored snapshots) with thin CLI adapters in `pr_read_cmd.go`. Locked schema v1 shapes: `pr list` data = `{features: [{name, archived, done, pr_count, open_count, merged_count, closed_count, unknown_count, worst_status?, status_counts (all 11 §7.1 statuses + unknown, always present), repos: [{repo, prs, counts..., worst_status?, status_counts}]}], freshness}` where each PR carries url/number/title/repo/feature, `status` (derived primary, or `unknown` when never polled — explicit `snapshot_present: false`, `ci_category: "unknown"`, `title: ""`, never fabricated), `ci_category`, `unresolved_count`, `stack`/`stack_total` (full feature+repo group, filter-independent), `blocked_by`/`blocking_prs`/`stack_blocked`, manual-flag timestamps, `snoozed` (active-at-now, tracking-derived so it works pre-snapshot), `waiting_since`. `pr show` data adds the flat tracking entry plus `snapshot` (null when absent; state/draft/mergeable/review_decision, CI category + per-check name/category/kind/raw fields, latest reviews with `changes_requested` identification, review requests with user `login` vs team `slug` distinct, unresolved count), `derivation` (status + effective/bypassed changes-requested, CR + persisted CR sets, approved/ready/conflicting, require_ci, failing checks, stack blocking), and `stack_neighbors` (nearest lower/higher in feature+repo). Text tree mirrors §9.1 information (status badges, ci token, threads, stack k/N, blocked-by, snoozed/self-reviewed/team-asked/waiting ages, Done features as `✓ Done — n/m merged`, stale banner + freshness footer) with no colour ever emitted. Freshness (list/show, and additively feature list/show JSON): `generated_at` (null if never polled), `poll_error`, `stale` (age > 3× clamped poll interval, poll_error set, or never polled), `poll_interval_seconds`; missing config defaults (90s, require_ci true), malformed state/config exits 2. `--require-fresh` prints the labelled output then exits 5 when stale (JSON `ok: true` envelope with `freshness.stale: true`); without it stale exits 0. Decisions where SPEC is silent: `--status` accepts the 11 §7.1 values plus `unknown` (case-insensitive input, exit 2 listing valid values otherwise); `--open-only` excludes merged/closed only (unknown/no-snapshot PRs stay); rollups/Done are computed over the *visible* (post-filter) set while stack totals/blocking use the full group; archived features are excluded from `pr list` except when `--feature` explicitly names one (`pr show` resolves PRs in archived features likewise); invalid `--repo` exits 2, a valid-but-absent repo returns an empty list. Additive-only changes to earlier surfaces: `feature list --json` gains `data.freshness`, `feature show --json` gains `data.freshness` on the feature object (Task 6 keys unchanged, text unchanged), and `store.ReminderConfig` gained snake_case JSON tags (`timeout_hours`/`repeat_hours` — Task 6 had leaked PascalCase there; never golden-locked before this task). CLI clock is injectable (`runWithClock`, mirroring `Poller.Now`/`Service.Now`) solely so goldens are deterministic; production behaviour unchanged. Exit 4 remains the Task 6 confirm-gated paths (untrack/archive, untouched, still covered by `TestCLINonTTYConfirmGatedExit4`); exit 3 stays doctor/gh territory — no gh calls added. Goldens live in `testdata/golden/` (regenerate with `PRTUI_UPDATE_GOLDEN=1 go test . -run Golden`); the Task 6 usage-error test's `pr list` case became `pr show` (missing PRREF).
**Verification:** `go vet ./...` clean, `go test ./... -count=1` green (core read tests + CLI golden/contract tests: text+JSON goldens for list/show, no-snapshot both modes, filters, invalid status exit 2, stale/require-fresh exit 5 incl. poll_error variant, feature freshness/snake_case); manual smoke in temp config dirs with hand-written tracking/state fixtures (fresh tree, `--json`, no-snapshot PR, stale `--require-fresh` exit 5).
**Dependencies:** Task 6. **Files:** `internal/cli/*`, golden files. **Size:** M.

### Checkpoint: CLI usable (Tasks 6–7) — first genuinely useful increment
- [x] Full tracking workflow scriptable against a stub-backed config; JSON contract locked. Human review — this is the parity foundation the TUI must not outgrow. (Coordinator accepted 2026-12-11 under Task 7 delegation, on the worker report.)

## Phase 4 — Events, hooks, daemon

## Task 8: Event detection — transitions, dedup, reminder lifecycle

**Description:** In `engine`: previous-vs-current comparison per SPEC §7.2 table (unresolved epoch, `ci_failed` set-gain, `ci_passed` completion-time key incl. reruns, `pr_conflicted` baseRefOid, terminal-once, `stack_unblocked` post-recompute ordering); reminder lifecycle exactly per §7.3 (start conditions incl. self-reviewed gate, reset on `team_asked_at`, preserve across `ci_pending`/snooze, clear set).
**Acceptance:**
- [x] Table tests replay every review-round scenario: 1→2→1→2 unresolved refires; check A then A+B both fire `ci_failed`; conflict→clear→conflict refires; snooze past timeout fires on expiry; trivial rebase (`ci_pending` blip) does not restart the 48h clock.
- [x] All SPEC 7.2 events implemented in pure `engine.Detect` with exact dedup keys (approver(s)+submittedAt, CR reviewer+submittedAt+commitOid, unresolved head+count+epoch, ci_passed head+latest completedAt incl. StatusContext createdAt mapping, ci_failed head+sorted failing names, pr_conflicted head+baseRefOid, terminal once-ever, ready headOid, stack_unblocked head+removed blocker); CI-none never fires `ci_passed`; baseline first-seen terminal snapshots are silent (no events at all); ordering = tracking order per PR, table order within a PR, ready/stack evaluated after all snapshots recomputed.
- [x] Reminder lifecycle exactly per 7.3 (start gates incl. self-reviewed/team-asked phase, reset, preserve across ci_pending/ci_failed/snooze, clear set, PR > feature > config per field) with injected clock; `poll.PollOnce` runs detection for fetched PRs only, persists all lifecycle/dedup state in the same single atomic `state.yaml` write as the snapshots, and returns events additively in `Result.Events` (no hook execution — Task 9/10).
**Notes (2026-12-11):** Detection is pure `engine.Detect(DetectInput, now)` (`internal/engine/events.go`): previous snapshot + lifecycle (fired/waiting/last_reminded/epoch + persisted cr_reviewers), fresh snapshot, tracking entry, before/after stack siblings, repo `require_ci` + reminder chain, and `LastPollAt` (prior successful `generated_at`) in; events (with full SPEC 8.2 `EventContext` for Task 9: PR url/number/title/repo/feature, reviewer + pending reviewers, failing checks, unresolved count, whole waiting hours, derived status, stack position, blocked_by) plus updated lifecycle out. Decisions where SPEC is silent: (1) first-seen OPEN snapshots evaluate against zero-value previous dimensions, so dimension events that already hold fire; only first-seen terminal snapshots are silent (SPEC 5). (2) `review_changes_requested` fires once per poll for the latest CR reviewer (state stores one key per event); a `ci_failed` on a new headOid is a fresh episode. (3) `ready_to_merge` requires transition into derived *status* row 8, so merged snapshots cannot fire it. (4) Fresh `team_asked_at` = flag set AND (`LastPollAt` nil OR flag > LastPollAt) AND (waiting_since nil OR flag > waiting_since); a fresh mark resets `waiting_since` to the *flag timestamp* (not poll now) and clears `last_reminded_at` — fires exactly once, and the waiting clause stops a second reset after partial-failure polls that did not advance `generated_at`. Clock clear (approved/effective-CR/draft/merged/closed) also clears `last_reminded_at` so a stale repeat throttle cannot suppress a fresh clock's first reminder; reminder due additionally requires the start conditions against the current snapshot. Absent reminder chain defaults to 48h/24h per field. (5) `last_reminded_at` handoff: `Detect` stamps it =now for due reminders and the poll persists it (and every dedup key) in the poll's single `state.yaml` write, before Task 10 runs any hooks — events are at-most-once (failed/crashed hooks never roll keys back); a crash after the write loses that hook run but a reminder's next due is exactly one repeat interval later, and a crash mid-hooks cannot double-fire within the window. (6) Additive schema-v1 state field `stack_blocked_by` (lowest-position blocker as of the last detection poll, open PRs only) so `stack_unblocked` still fires when the blocker was untracked/moved between polls, which current tracking alone can no longer show; `stack_unblocked` context `blocked_by` carries the removed blocker. Poll integration tests (`internal/poll/poll_events_test.go`) drive the fake-gh harness through reminder/repeat/approval, lower-merge stack unblock (merged PR never refetched), and team-asked reset via prior `generated_at`; the Task 5 CR-reviewers poll test now asserts the Task 8 clock-clearing on effective-CR/approval instead of preservation.
**Verification:** `go vet ./...` clean, `go test ./... -count=1` green (engine table/replay tests with fake clock + poll fake-gh integration), `go build` succeeds.
**Dependencies:** Task 5. **Files:** `internal/engine/events*.go`, reminder tests. **Size:** M.

## Task 9: Hooks runner, action log, `hooks test/list/log`

**Description:** Command rendering (bare-placeholder shell-escaping + `PRTUI_*` env, §8.2), `sh -c` execution with timeouts/process-group kill, sequential multi-command, failure isolation; `actions.log` JSONL append + 10 MB rotation under `actions.log.lock`; `hooks test` (dry-run default, `--execute`), `hooks list`, `hooks log` reverse-chunked tail (§8.4–8.5).
**Acceptance:**
- [x] Hostile title (`x' $(id)`) in a bare placeholder cannot inject (stub-recorded execution in a temp dir proves quoting: the rendered output file holds the literal hostile string and no injected command ran); quoted/unknown/unterminated placeholders fail safe (error, no execution, no log record) before any run.
- [x] Concurrent daemon append + `hooks test --execute` never interleave or corrupt rotation (separate LogWriter/store instances on one path, goroutine appends across a forced-rotation threshold: every retained line in live/.1/.2/.3 parses whole, lock released).
- [x] `hooks test` dry-run (default) prints rendered commands and runs nothing (temp marker absent, no actions.log); `--execute` runs exactly like the daemon (temp marker created) and logs `via=hooks-test`; degraded never-polled context lists its empty GitHub fields explicitly in output.
- [x] Daemon-facing `hooks.Runner.RunEvents(ctx, []engine.Event)` (Task 10 calls it after `PollOnce`): sequential per event in given order, per-command results (exit code/timeout/duration/tails capped 4 KiB), events with no configured hooks append the synthesised `event-detected (no hooks configured)` record (§8.1) with `NoHooks=true`.
**Notes (2026-12-11):** New `internal/hooks` (`Render`/`EnvFor`/`Runner`/`LogWriter`/`ReadTail`) + `internal/core.HookContextForTest` (test context via the `ShowPR` join: snapshot fields, latest-actor reviewer for review events, waiting-since hours; never-polled PR ⇒ `degraded` with `empty_fields` in placeholder order and `status: unknown`, mirroring `pr show`) + thin CLI `hooks_cmd.go` (package main, following the Task 6/7 split). Decisions where SPEC is silent: (1) no-hooks events DO append the synthesised record (rendered_command `event-detected (no hooks configured)`, `exit_code: -1`, via daemon/hooks-test) so they are visible in `hooks log` per §8.1; (2) reviewers/failing_checks placeholders and env join with `,`; `blocked_by` renders empty (`''`, env `""`) when 0 per §8.2 "PR number or empty", other numerics render `0`; (3) timeout resolution hook → `hook_defaults` → 30s, exit_code `-1` whenever a command did not exit normally (killed/render/spawn failure); a render failure writes NO log record (nothing executed to audit, §8.5) but is surfaced in the result, while spawn failures are logged; (4) log-append failure never crashes the runner — it is surfaced as the command result's `error`; (5) `hooks test --execute` exit codes: render failure (pre-rendered for ALL commands first, nothing executes) and spawn/log errors exit 2, a hook that ran and exited non-zero/timed out exits 0 with the result as data; (6) `hooks log` default `--tail` 20, missing log reads empty, unparseable lines skipped, `--pr` resolves against tracking (§10.3) to the exact pr_url filter; (7) runner `Config` is a snapshot — Task 10 must reload config per poll (construct/update the Runner with the fresh config before `RunEvents`); `Event.Name` is authoritative over a stale context event. Additive store exports: `ActionsLogPath()` and `AcquireLock` (the §4 lockfile protocol reused for actions.log append/rotation). Stdout/stderr tails retain only the last 4 KiB in memory (bounded for chatty hooks).
**Verification:** `go vet ./...` clean, `go test ./... -count=1` green (hooks injection/env/timeout/failure-isolation/tail-cap/stdin tests, log append/tail-across-chunks/rotation-shifts/concurrent-append tests, core context tests, CLI list/test/log tests), `go build` succeeds; manual smoke in a temp config dir (list, dry-run executes nothing, `--execute` echo-to-tempfile hook writes the literal hostile title, `hooks log` shows via=hooks-test, unknown event exit 2).
**Dependencies:** Task 8 (event contexts). **Files:** `internal/hooks/*`, `internal/cli/hooks*.go`. **Size:** M.

## Task 10: Daemon loop + launchd + SIGUSR1 + doctor completion

**Description:** `daemon run` loop (poll interval from config, failure backoff §5, single-instance via `daemon.pid`, SIGTERM clean exit, SIGUSR1 queued async poll §6); `daemon install/uninstall/restart/status` with captured-PATH plist + `environment.PATH` override (§4.1/§6); startup log rotation; `doctor` launchd-PATH check completed.
**Acceptance:**
- [ ] Installed plist's `PATH` contains `gh`'s directory; daemon under launchd polls successfully (stub `gh` on that PATH in test; one real poll manually).
- [ ] `SIGUSR1` begins a poll within seconds (acceptance #10 phrasing); second `daemon run` refuses with holder PID named.
**Verification:** `go test ./...`; manual install → status → restart via launchctl, realtime checks on the owner's Mac.
**Dependencies:** Tasks 8–9. **Files:** `internal/daemon/*`, CLI daemon commands. **Size:** M.

### Checkpoint: Autonomous (Tasks 8–10)
- [ ] Stub-driven lifecycle (pending→approved→merged, reminder_due) fires hooks end-to-end with daemon running. Human review.

## Phase 5 — GitHub writes + safeguards

## Task 11: Write operations + merge preflight

**Description:** `pr open`, `pr diff` (text + JSON), `pr re-request` (users `reviewers[]` / teams `team_reviewers[]`, fallback set §11 — no `--yes`), `pr approve` / `pr comment` (body/body-file, `0600` temp files, never interpolated), `pr merge` with live preflight: hard blocks `ci_not_green` (with `require_ci:false` zero-check exception) / `conflicting` / `unresolved_threads`, stack warning → `--override-stack`, blocked = exit 4 machine code, `gh pr merge` never invoked when blocked (§12). Post-write best-effort `SIGUSR1` (§3).
**Acceptance:**
- [ ] Stub-argv assertions for every write op; blocked merge leaves stub write-log empty for each machine code.
- [ ] Re-request against a team-reviewer fixture uses `team_reviewers[]`.
**Verification:** `go test ./...`; manual read-only `pr diff` against a real PR (no writes manually — writes verified via stub only until dogfood).
**Dependencies:** Task 10 (SIGUSR1), Task 7 (exit contract). **Files:** `internal/github/write*.go`, `internal/core/write*.go`, CLI. **Size:** M.

## Phase 6 — TUI

## Task 12: TUI tree, detail/diff panes, staleness

**Description:** BubbleTea tree (Feature > Repo > PR, rollups, badges §9.1, collapse persisted to `ui.yaml` structured entries), navigation/expand keys, detail pane (`v`), read-only diff pane (`d`, `gh pr diff` via core), `state.yaml` mtime watch + stale banner (§9.3), hand-edit reload notice. Navigation/view only — no write actions yet beyond existing core calls.
**Acceptance:**
- [ ] `teatest` script: navigate, collapse (persisted across restart), toggle panes.
- [ ] Stale daemon banner appears when `generated_at` exceeds 3× poll interval (fixture).
**Verification:** `go test ./internal/tui/...`; manual run against stub-backed config.
**Dependencies:** Task 11 (diff core op). **Files:** `internal/tui/*`. **Size:** L — split tree/panes from diff pane if needed.

## Task 13: TUI actions — composer, merge modal, prompts, custom keybindings

**Description:** Remaining §9.2 keys wired to core: composer for approve/comment (temp-file bodies), merge confirm modal with hard-block display + stack second-confirm (blocked path never calls write), snooze menu incl. Unsnooze, new-feature/add-PR multi-line URL prompts, move-feature picker, archive/untrack confirms, help overlay, daemon menu (`D`), log pane (`L`); owner keybindings with lowercase normalisation (§9.4).
**Acceptance:**
- [ ] Parity matrix (§10.4) fully covered — every TUI action has its CLI twin already shipping from Phases 3–5.
- [ ] `teatest`: blocked merge modal cannot reach the stub write call; composer cancel discards.
**Verification:** `go test ./...`; manual full-keymap pass against stub config.
**Dependencies:** Task 12. **Files:** `internal/tui/*`. **Size:** L — split modals/composer from prompts/pickers if needed.

### Checkpoint: Feature-complete vs stub (Tasks 11–13)
- [ ] Entire §9.2 keymap + §10 CLI surface working against fake-`gh`. Human review before touching real GitHub writes.

## Phase 7 — Hardening + dogfood

## Task 14: Acceptance pass, budgets, docs, dogfood migration

**Description:** Run SPEC §17 acceptance #1–10 as a checklist (real GitHub, owner-witnessed for writes); measure idle RSS daemon/TUI (`/usr/bin/time -l`) vs §13 budgets; README (install, config init, launchd, hook examples); migrate owner's real features/PRs into `tracking.yaml`; dogfood on ~5 PRs with notify-only hooks before full migration and tab-group retirement.
**Acceptance:**
- [ ] §17 criteria 1–10 each evidenced (test output, timing/RSS numbers, or witnessed real-PR event) — gaps recorded as follow-up tasks, not silently waived.
- [ ] Owner confirms tab groups can be retired.
**Verification:** §17 checklist sign-off recorded here; `go test ./...` clean.
**Dependencies:** Task 13. **Files:** `README.md`, this file's checklist. **Size:** M (mostly verification).

### Checkpoint: Complete
- [ ] SPEC §17 satisfied; v1.0 tag/release decision to owner.
