# TASKS: SPEC-HOOKS-V2 implementation

> **COMPLETE (2026-12-12, ticket D6 closeout).** Commits `df5876e` (spec) … `c4d5019` (D5) on `feat/hook-variables-schedules`, plus the D6 docs/catalog closeout (uncommitted at time of writing): catalog/completion audit for D5 commands, SPEC promotion (`SPEC-HOOKS-V2.md` → `SPEC.md` v2.0; design record preserved), starter-template schedule examples, skill/README schedule lines, full suite + race run. All tickets A1–A10, B1–B7, C1–C4, D1–D6 done. This file is kept as the implementation record.
>
> Source spec: `SPEC-HOOKS-V2.md` (committed `df5876e`, branch `feat/hook-variables-schedules`).
> Order: stages (a)→(d) per spec §10. Each ticket: spec refs, done criteria, tests.
> Global rules per ticket: `go vet ./...` clean, `gofmt -l` clean,
> `go test ./... -count=1` green, fake-`gh` only (never real GitHub in tests),
> additive schema only (no version bump), one ticket = one commit-ready change.

---

## Stage (a): vars + per-entry hooks

### A1. Store: dynamic-map registry fields

- Spec: §2.2, §2.3. Register `vars`, `hooks`, `schedules` as opaque dynamic-map
  subtrees in `TrackingField` (new kind) + derived schema (`AllowAnyKeys`, per-scope elem).
- Order: feature `name, archived, vars, hooks, schedules, reminder, prs`;
  PR `url, stack, vars, hooks, schedules, self_reviewed_at, team_asked_at, snoozed_until, reminder`.
- Completer: opaque (no recurse/reorder/strip inside); commented template when absent
  (literal lines §2.3); empty block (`vars: {}` etc.) → key deleted, template returns;
  duplicate literal keys inside `vars:`/schedule names/hook event keys → save error.
- Structs: `Vars map[string]*yaml.Node` (or decoded `any` + node retention — decide in
  ticket, rendering needs verbatim nodes §7), entry `Hooks map[string][]HookConfig`
  (`HookConfig.Mode`), `Schedules map[string]ScheduleConfig` (shape lands in (d), struct now).
- Tests: completer opacity (comments/order/dup inside blocks preserved or error),
  empty-block deletion, template restore after last-key removal,
  hand-added partial blocks untouched, duplicate var key fails save.

### A2. Config: global `vars:` + schema

- Spec: §2.1, §7. `Config.Vars`, `ConfigSchema.vars` AllowAnyKeys.
- Tests: decode round-trip; unknown-var warning does not fire on `vars:`.

### A3. Tolerant per-entry decode

- Spec: §4(a). Decode unit = one var pair / one hook entry / one schedule entry.
  Bad unit → skip + one `daemon.log` line (entry, block, item, reason); siblings unaffected.
  Structural errors (parse fail, `features` not list, PR not mapping, missing `url`) keep
  today's wholesale poll abort.
- Tests: bad cron field type in one schedule skips only it; bad cron string decodes
  (stage d validates); malformed `hooks:` skips only hooks; missing `url` still aborts;
  log line shape asserted.

### A4. Poll-time snapshot + daemon no-reload

- Spec: §4(b/c), §3. `PollOnce` resolves immutable ordered runs (scope, command,
  timeout, resolved vars) per event into `Result`; `daemon.runCycle` executes snapshot
  without reloading config (delay may reload interval).
- Run order global→feature→PR; `mode: feature` key = (feature, event, hook ordinal),
  once per poll, triggered by first matching PR event in tracking order.
- Tests: tracking edit mid-poll does not change fired commands; untracked-mid-poll PR
  fires from snapshot (documented at-most-once semantics); failure isolation per scope.

### A5. Runner: vars resolution + unset-var skip

- Spec: §3 table, D4/D13, §7. Resolve G+F+P (PR context) / G+F (feature context) per run
  by nearer-wins. Referenced-var extraction (`{{vars.*}}` bare + `$PR_MANAGER_VAR_*` in
  expandable context only); any missing key → skip that command, `actions.log` record
  `outcome: skipped_unset_var` + var + unrendered template; siblings still run.
  Key exists (`""`/`null`) = set, renders empty.
- `Render` takes per-run vars map, refuses absent referenced var.
- Tests: `rm -rf {{vars.repo_path}}/build` with unset var never executes (assert no
  side-effect file/command log), set-but-empty renders, single-quoted env ref ignored,
  nearer-wins precedence per scope/context.

### A6. Scanner/validation: vars grammar + validation table

- Spec: §7. Scope-aware `ScanCommand` (`vars.<key>` token, `PR_MANAGER_VAR_<KEY>` env),
  quote rules unchanged. Rows: config bad var key/collision/oversize = refuse start;
  tracking bad var key = drop key only; matrix breaks (feature event on PR,
  `schedule_due` hook, `per_pr` on feature-event hook) = skip item + log at daemon,
  warn/strict-error at validate. Env-name collision check per effective set
  (`a-b` vs `a_b` reject). Size caps (§2.2).
- Heredoc bodies: reject `{{...}}` placeholders inside heredoc bodies at scan time
  (shell heredoc expansion ignores quoting — known limitation documented in SPEC §7
  until this bullet lands; cover bare, quoted-delimiter, and `<<-` forms in tests).
- Tests: table-driven per row; collision cases; quoted `{{vars.x}}` rejected;
  global command referencing var defined nowhere = validate error.

### A7. Keybindings runtime vars + TUI notice

- Spec: D26, §3. Keybinding runs resolve selected-row vars (PR row G+F+P,
  feature/repo row G+F), exempt from global known-var check, unset ⇒ skip+log.
  TUI status-bar transient `unset var: <key>` (first missing).
- Tests: keybinding with feature var runs; unset var shows status message, no execution;
  `PR_MANAGER_SCOPE=keybinding` in env/log.

### A8. CLI: vars management

- Spec: §9 vars block. `pr add --var/--as-list` (all URLs; same-feature noop URL applies
  vars + reports), `feature create --var/--as-list`, `pr|feature set-var/unset-var/list-vars`
  (noop exit 0 on same-value/missing-key), `config set-var/unset-var/list-vars`
  (node edit + lock; last-var removal deletes `vars:` key). `--repo` on all PR commands.
- Tests: every command `--json` + exit codes; atomicity (different-feature dup = exit 2,
  no vars anywhere); catalog drift test green (see A10).

### A9. CLI: per-entry hooks + `hooks test` scopes

- Spec: §9 hooks block + testing. `pr|feature add-hook/remove-hook/list-hooks`
  (identity = command+timeout+mode; duplicate = noop; remove index 0-based,
  required when >1, absent/out-of-range = exit 2; bindable matrix enforced exit 2).
  `hooks test --scope`, `--feature` form (`--pr` optional only then, mutual exclusion),
  schedule form lands in (d). `hooks log --scope/--feature` (missing scope = global).
- Tests: matrix rejections; identity/noop cases; `hooks test` dry-run renders per scope
  + unset-var warnings; golden JSON updated additively.

### A10. Stage (a) closeout: catalog/docs/state-schema

- `completionSpec` + takes-value + usage + `commands` catalog + SPEC §10.4 parity
  amendment (CLI-only exception category) for A8/A9 commands; drift tests pass.
- `pr show`/`feature show` JSON: additive `vars` (resolved), `hooks` views.
- `StateSchema`/`ConfigSchema` entries for all (a) keys; starter template
  (`StockConfigText` commented `vars:` + tracking trust line); embedded skill safety
  text for `add-hook`/`set-var`; README hooks section.
- Migration test: pre-v2 fixtures load, unknown keys preserved, zero behaviour change
  with no new keys present.

**Stage (a) gate:** real-file smoke on a copy of `~/.config/pr-manager/` — add feature
var + PR hook via CLI, poll with fake daemon run, observe scoped logs; existing
global-only configs byte-identical behaviour.

---

## Stage (b): D17 dedup + new PR events

### B1. State: two-value per-event storage

- Spec: D17, §8. Per PR per event `{observed, fired}` string values; v1 `fired` ignored.
  Seed both = current on absent. `reminder_due` excluded (keeps `last_reminded_at`).
- Tests: state round-trip; upgrade fixture seeds silently (zero events on identical snapshot).

### B2. Engine: D17 detection rewrite

- Spec: D17 update order (fire → silent reset on condition exit → observed every poll).
  Condition table per event (§5.2/§5.1 rows). Applies to existing 11 (conditions unchanged,
  dedup replaced, first observation seeds — §5.1 explicit).
- Tests: oscillation suites (draft↔ready same head, conflict↔clear same base,
  blocker A→B, pending on new head, ready_to_merge refire); silent-on-loss sets.

### B3. Snapshot: `startedAt` + identity normalization

- Spec: §5.2 snapshot additions. GraphQL `startedAt` → `Check.StartedAt`; query goldens
  updated. Identity = `kind:lower(login|slug)`, sorted sets; latest-review tie-break
  (`submittedAt` desc, identity asc, zero last, state order) as one helper used by
  reviewer selection + `{{reviewer}}`.
- Tests: golden query; tie-break table (equal timestamps, zero timestamps, user-vs-team
  same name); `ci_pending` value uses startedAt when present.

### B4. New PR events batch 1: lifecycle

- `pr_added` (`Previous==nil && !baseline`, OPEN), `draft_entered`, `ready_for_review`,
  `new_commits`, `title_changed`, `base_retargeted`, `conflict_resolved`,
  `became_stack_blocked`. Terminal-poll rule D25 (dimension events fire too).
- Tests: fake-gh sequences per event incl. first-poll seeding (no flood), terminal poll
  co-firing, `pr_added` never on upgrade.

### B5. New PR events batch 2: review activity

- `review_commented`, `review_dismissed`, `reviewer_requested`, `reviewer_removed`
  (per-PR `last_poll_at` in state, §8), `threads_resolved`, `ci_pending`.
  Coalescing D16 (one event, reviewer set in context); endpoint-invisibility documented.
- Tests: two reviewers between polls = one coalesced event; request→review→remove
  invisibility; dismissed-via-absence; same-author double-comment = one event.

### B6. Manual-flag + status events

- `self_reviewed`, `team_asked` (persisted last-seen timestamps, poll-detected),
  `status_changed` (persisted previous derived status; from/to honest incl.
  flag/stack-caused; fires last in poll order §3).
- Tests: mark/unmark via CLI fires next poll only; upgrade seeds current flags/status
  (no fire); status chain `self_review→…` from/to correct.

### B7. Event wiring: catalog, ordering, hooks test

- Extend both event lists (`config.KnownEvents` + engine constants, sync test),
  poll order §3 normative, `hooks test`/`hooks list` ordering for new names,
  `KnownPlaceholders` unchanged here (`from_status`/`to_status` §7 placeholders land here).
- B4 review (MED-2/MED-3, M1/L5): B7 must reconcile poll order with §3 —
  B4 kept the existing relative order and fitted §3 placements around it
  (e.g. `ready_to_merge` still before `stack_unblocked`; §3 puts it after),
  so B7 either reorders the engine dimensions to §3 exactly or amends §3
  to the implemented order. Also reconcile `KnownEvents` order with engine
  constants / poll order and add the sync test (B4 appended the 8 new names
  at the end of `KnownEvents`, preserving existing order).
- Tests: ordering golden (multi-event poll), list/test for every new event name.

**Stage (b) gate:** upgrade-day test with real pre-v2 `state.yaml` fixture = zero
spurious events; bulk-add of 10 historical open PRs fires only `pr_added` ×10.

---

## Stage (c): feature aggregates

### C1. Feature state + GC

- Spec: §8. Per-feature `{aggregates: {event: bool}}` keyed by name; poll GC to tracking
  names; delete+recreate same-name within one poll interval = accepted limitation (doc).
- Tests: GC on delete/rename; rename reseeds.

### C2. Aggregate detection

- Spec: §5.3. Bool flip only (no fingerprint). Universes A/B per row. `feature_completed`
  = ≥1 tracked, all `state == MERGED`. Suppression: any tracked non-terminal PR in
  feature not fetched this poll. Tracking-caused flips fire (D22, documented).
- Tests: last-PR-transition fires; break+restore refires; empty universe never fires;
  partial-repo failure suppresses; untrack-red-PR flip fires (documented behaviour test).

### C3. Feature-event hook runs

- Spec: §3 feature events. Global + feature-entry runs, always once-per-feature,
  feature context, G+F vars; `per_pr` on feature-event hooks rejected (validate/add-hook).
  Placeholders `{{feature_*_count}}`, `{{prs}}` (universe A, tracking order).
- Tests: global `all_ci_passed` hook fires with empty PR placeholders; matrix rejection;
  counts correctness incl. drafts in B-set rows.

### C4. Archived suppression mechanics

- Spec: D19. Poll stops fetching archived features' PRs (repo of only-archived PRs not
  fetched); no PR/feature events or schedules while archived; unarchive = first-poll
  seed-all (fresh fetch), aggregate bools cleared then reseeded.
- Tests: archived PR changes produce no events and no fetches (fake-gh call count);
  unarchive after merge interim = silent seed, no `pr_merged` fire; `pr show` staleness
  documented in test comment.

**Stage (c) gate:** feature with 3 PRs: `all_ci_passed` fires exactly on last-PR green
transition, once; repo-failure poll suppresses; archive/unarchive cycle silent.

---

## Stage (d): schedules

### D1. Cron dependency spike (test-first)

- Spec: §6. `go get github.com/robfig/cron/v3`. Pin by test before schedule code:
  `CRON_TZ=` prefix parse; `0 0 L * *` expected **error**; `@every 30s` rejected by our
  pre-check; 6-field rejected; dom/dow OR; DST spring-gap skipped, fall-repeat once;
  descriptors (`@daily`) accepted. Spec text amended if library differs.
- Exit criteria: green test file `cron_test.go` recording every pinned behaviour.

### D2. Schedule structs + state

- Spec: §2.2 keys (`cron, timezone, mode, command, timeout_seconds, expiry`),
  §8 per-entry+schedule `{last_fired_slot, cron, timezone}`; GC on untrack/remove;
  cron/tz change resets baseline.
- Tests: state round-trip; expr-change reset (no retroactive flood); GC.

### D3. Scheduler in `PollOnce`

- Spec: §6 evaluation (expiry drop → latest fires → older `superseded`), summary
  `actions.log` record `{outcome: dropped, expired, superseded}` (D27), suppressed polls
  don't move `last_fired_slot`, partial-poll suppression per repo, archived skip (D19),
  snooze does not suppress. Runs returned in `Result` snapshot (§4).
- Tests: two-missed-slots example; one-late+expiry example; expiry < poll gap drops
  on-time slot (documented); repo-failure suppression then expiry on recovery;
  enumeration over long gap terminates.

### D4. Schedule contexts/modes

- Spec: §6/§3. PR schedule = PR context (skip merged/closed, fire draft/open,
  degraded env never-polled D23). Feature schedule `mode: feature` (default) once;
  `mode: per_pr` fan-out over universe A as of evaluation, one slot shared.
  `{{schedule_name}}`/`PR_MANAGER_SCHEDULE_NAME`; `{{event}}` = `schedule_due`.
- Tests: fan-out count + shared slot crash-loss (at-most-once); terminal skip;
  never-polled degraded render.

### D5. CLI: schedules + test + status

- Spec: §9 schedules block. `pr|feature add-schedule/remove-schedule/list-schedules`
  (existing name = exit 2; `list-schedules` shows next-due + last slot; bad stored
  cron/tz = per-entry `error` field, non-fatal). `hooks test schedule <name>` parser
  special-case before `IsKnownEvent`. `daemon status` soonest next slot.
- Tests: parser special-case; duplicate-name exit 2; next-due across DST fall;
  daemon status with zero schedules.

### D6. Stage (d) closeout

- Catalog/completion/docs for D5 commands; starter template schedule examples;
  skill text for `add-schedule`; SPEC.md §4.2/§7/§8 amended from SPEC-HOOKS-V2
  (spec promotion), README schedules section, migration note in release notes.
- Full-suite + race run; real-file smoke: morning-digest schedule on copied config,
  sleep/wake misfire behaviour observed.

---

## Cross-stage notes

- Ticket order inside a stage is dependency order; stage gates are hard stops
  (no stage (b) code before (a) gate passes).
- Every stage: `internal/store/schema.go` `StateSchema`/`ConfigSchema` updated in the
  same ticket that adds keys (no orphan unknown-key warnings).
- Rollout is additive (no flag); the only behaviour changes are D15 (first-observation
  seeding), D19 (archived fetch stop), D17 (dedup), each landed in its stage with the
  migration test named there.
- Effort shape: (a) largest (10 tickets), (b) 7, (c) 4, (d) 6 incl. spike.
