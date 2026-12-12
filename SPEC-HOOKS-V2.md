# SPEC-HOOKS-V2 (REVISED DRAFT): Per-entry hooks, variables, schedules, feature events

> Status: REVISED after independent review (13 HIGH / 17 MEDIUM / 7 LOW) + owner rounds 6-9.
> No code yet. Branch: `feat/hook-variables-schedules`. Open questions left: §11 only.
> Base: SPEC v1.2 (§4 files, §5 GitHub data, §7 events, §8 hooks, §10 CLI) + §4.2 completion.

## 0. Locked decisions

| # | Decision |
|---|---|
| D1 | Hook scopes: **global** (`config.yaml: hooks:`), **feature**, **PR** (entry scopes new). |
| D2 | All matching scopes run, order **global → feature → PR**, separate run/context/vars each. Failure never blocks next scope. |
| D3 | Actions = **shell commands only** in v1 (`sh -c`, existing runner). No built-in action types. |
| D4 | Free **`vars:`** map at global, feature, PR level. Any YAML value. Vars resolve from the **event context for every scope** (nearer wins per key): PR-event runs (global/feature/PR scope alike) = G+F+P; feature-event and feature-mode runs = G+F. A global hook may use feature/PR vars — no per-feature copies needed. See §3 table. (Supersedes earlier scope-filtered rule.) |
| D5 | Vars reach actions as `{{vars.<key>}}` (bare, escaped) + env `PR_MANAGER_VAR_<KEY>`. |
| D6 | Schedules: **5-field cron via robfig/cron v3** (`CRON_TZ=` prefix for `timezone:`; `@every` rejected — §6) + optional `timezone:`. **No misfire policy, no `schedule_defaults`, no `fire_all`**: evaluation fires the **latest** due slot only (subject to `expiry:`), older due slots counted `superseded`. Per-schedule **`expiry:`** (duration): slot older than expiry dropped forever, **no run cap**. |
| D7 | Feature aggregates fire on **false→true flip** in a poll, bool persisted in state (no fingerprint). |
| D9 | CLI-first: vars, hooks, schedules all manageable from CLI (§9). Hand YAML works. No TUI editor v1. |
| D10 | Vars are **not secrets**: validate warns on secret-looking keys (widened list §7). No encryption/redaction v1. |
| D11 | Event catalog §5 ships only what the snapshot can detect; the rest is deferred by name, not faked. |
| D12 | Feature hooks: `mode: per_pr` (default) = per-PR run with PR context; `mode: feature` = once-per-poll-per-feature run on PR events (first PR event in tracking order triggers), pure feature context. Feature schedules default `mode: feature`. |
| D13 | Referenced var **unset in the resolved set = skip that command run and log it** — never render empty. **"Set" = key exists in the resolved map**: `x: ""` and `x: null` count as set and render empty **on purpose**; only a **missing key** skips. (Empty render of `rm -rf {{vars.repo_path}}/build` would run `rm -rf ''/build` = `/build`.) Applies to `{{vars.x}}` and to `$PR_MANAGER_VAR_X`/`${...}` references the scanner sees in expandable context (not single-quoted). Global commands: unknown var is additionally a **load error** at validate/start (global G statically known — but see D4: entry vars resolve at runtime, so global commands referencing entry-only vars validate with the §7 entry rule, not load error). `hooks test` warns. Log record: `outcome: skipped_unset_var`, var name, unrendered template (see §4/§7). |
| D14 | No schedule condition DSL: plain fan-out, shell filters via env. Bad entry items at daemon load: **skip + log**, daemon keeps running. |
| D15 | **Seed-silently when no stored value exists** (trigger = absent stored value in state, *not* `Previous == nil`): records current value, fires nothing. Applies per event to new PR events, aggregates, manual-flag events, and upgrade day. `pr_added` is the exception: keyed on `Previous == nil && !baseline`. Accepted loss (owner-confirmed): a transition landing between the last v1 poll and first v2 poll is seeded away — one legitimate fire per affected event, one time. `status_changed` seed on upgrade = current derived status (prior flags unrecoverable). Applies to **all events, existing 11 included** (owner-confirmed change from v1): a newly tracked, already-CI-failing PR does **not** fire `ci_failed` on its first poll — it seeds, and fires on the next transition into failed. `pr_added` is the only first-poll event. Every poll stores the **last observed** dimension value (D17). |
| D16 | Multi-actor events **coalesce per poll**: one event per PR; context carries the reviewer *set*; dedup by sorted set. Two comments by one author between polls = one event (documented loss). |
| D17 | Dedup rule (all events, new and existing): per PR (or feature) per event, state stores **two distinct values**: `observed` (dimension value last poll) and `fired` (dimension value at last fire). Detection each poll: compute `cur`; **fire iff condition(`observed`→`cur`) holds AND `cur` ≠ `fired`**. Post-poll update, in order: (1) if fired, `fired = cur`; (2) if condition does **not** hold this poll (qualifying state exited, incl. silent-on-loss for gain-only set events), `fired = cur` silently; (3) `observed = cur` **every poll**. Why two fields: `observed` alone suppresses returns to a previously fired value (draft→ready→draft same head); `fired` alone cannot express silent-on-loss or transitions. The reset in (2) is what makes oscillation refire: exit resets `fired` to the non-qualifying value, so re-entry differs. Fixes draft/conflict/blocker-A→B/new-head-pending collisions. Seed (D15): both fields = current value (absent ⇒ seed both, fire nothing). Migration from v1 `fired` strings: ignored, both fields seed on first v2 poll. Each §5.2 row states condition + value; update rule is this D17 for all rows. Existing `ready_to_merge` flaw included in the fix. **`reminder_due` is excluded from D17**: it is time-based, has no dimension value, and keeps its `last_reminded_at` throttle (§7.3 base spec). |
| D18 | `pr_reopened` **dropped**: terminal PRs are never refetched (SPEC §5 fetch rule), so reopen is invisible. Closed PRs also stay stale for aggregates — documented limitation, revisit needs a terminal-recheck design. |
| D19 | **Archived features suppress everything and are not fetched**: no PR events, feature events, or schedules; poll skips archived PRs entirely (no gh calls; a repo with only archived PRs is not fetched). State records are retained but go stale while archived — `pr show` on an archived PR may display pre-archive status (documented). Unarchive: first poll treats each PR as first observation (D15 seed, fresh fetch, interim changes never fire) and re-seeds aggregates + schedule slots. *Behaviour change vs v1 (today archived PR events fire and are fetched).* |
| D20 | ~~Feature-scope `per_pr` runs see G+F only~~ **Superseded by D4 revision**: every run resolves vars from its event context (PR event ⇒ G+F+P at all scopes; feature event/mode ⇒ G+F). §3 table normative. |
| D21 | Global `hooks:` may bind **feature events** (feature context, PR placeholders empty). `schedule_due` is **not** a hook-bindable event at any scope — schedules carry their own command. No double-fire trap. |
| D22 | Tracking-caused flips **fire anyway** (untrack the red PR → `all_ci_passed` fires). Documented, accepted. Same for stack events caused by tracking edits. |
| D23 | PR schedules: **skip merged/closed, fire draft** and open. Never-polled PR fires with degraded empty GitHub env. Prev-derived-status stored for honest `status_changed` from/to (includes flag- and stack-caused transitions; no suppression vs specific events — owner configuring both gets both). |
| D24 | `config validate` on tracking.yaml: **warn-first** (exit 0, listed); errors only under `--strict`. Daemon start never refuses on tracking content. |
| D25 | **Terminal poll fires dimension events too** (owner choice): a poll where a PR merges/closes fires changed dimension events (draft/CI/review/title…) alongside the terminal event. No suppression except `reminder_due` lifecycle rules. |
| D26 | Keybindings use **runtime vars** (selected row: PR row G+F+P, feature/repo row G+F of that feature) and are **exempt from the global known-var load check** (unset var ⇒ skip+log D13). `PR_MANAGER_SCOPE=keybinding` on those runs. A skipped keybinding writes only to `actions.log`, invisible in the TUI — so the TUI shows a transient status-bar message `unset var: <key>` (first missing key) on skip. |
| D27 | Dropped/superseded schedule slots are logged as **one summary record per schedule per poll** in `actions.log` (`event: schedule_due`, outcome `dropped`, separate counts `expired` (expiry filter) and `superseded` (older due slot behind the latest); not a run, no rendered command). See §6. |

## 1. Current support (v1, corrected against code)

- Global `hooks: <event> → [{command, timeout_seconds}]`; daemon-only firing; sequential;
  timeout default 30s; `actions.log` audit (`internal/hooks`).
- 11 PR events (SPEC §7.2) with at-most-once: dedup persisted in the single `state.yaml`
  write *before* hooks run. Current dedup = one key string per event (`Fired map[string]string`).
- First-seen OPEN snapshot today fires dimension events against zero-value previous; only
  first-seen terminal is silent. **D15 changes this for new events/aggregates/flags.**
- 15 fixed placeholders / `PR_MANAGER_*` env vars. Unknown = load error. Quoted placeholders rejected.
- **Tracking unknown keys are invisible today**: `config validate` walks config only;
  `UnknownTrackingKeys` is test-only; decode ignores unknowns, completer preserves them.
  (§10 D24 staging exists because of this.)
- Daemon polls `poll_interval_seconds` (clamp 15–3600, default 90) + backoff ≤900s. No cron.
- `tracking.yaml` registry keys (feature: `name/archived/reminder/prs`; PR:
  `url/stack/self_reviewed_at/team_asked_at/snoozed_until/reminder`). No CLI sets free fields.
- Snapshot keeps `title`, `baseRefName`, checks (no `startedAt`), reviews, reviewRequests
  (kind+login/slug, no timestamps), unresolved thread *count* only.
- Archived features are **not** skipped by poll today (D19 changes this).
- `environment:` in config feeds the launchd plist env wholesale; it does **not** reach hook
  child env (`PR_MANAGER_*` stripped from inherited env). Distinct from `vars:` (§2.1).

## 2. Schema additions

### 2.1 `config.yaml`

```yaml
vars:                      # NEW: global vars (G). NOT environment: (plist/daemon env, §1).
  team_slack_channel: "#team-alerts"
hooks:                     # existing = global scope; may now bind feature events (D21)
  all_ci_passed:
    - command: "..."
```

Validate warns if `environment:` keys start with `PR_MANAGER_VAR_` (confusable, no effect on hooks).
`ConfigSchema` gains a `vars` (AllowAnyKeys) field or validate would
warn "unknown key" on the new keys. `config unset-var` removing the last var deletes the
`vars:` key entirely (no empty block, no null).

### 2.2 `tracking.yaml` entries

```yaml
  - name: Entity resolution
    archived: false
    vars: {repo_path: /work/backend, reviewer_emails: [abc@x.com, pqr@x.com]}
    hooks:
      all_ci_passed:
        - command: "..."        # feature entry: mode defaults per_pr; mode: feature allowed
    schedules:
      morning_digest:
        cron: "0 9 * * 1-5"
        timezone: Asia/Kolkata
        mode: feature           # feature | per_pr (schedules only)
        expiry: 1h              # slot dropped if evaluated >1h late; unset = no expiry
        command: "..."
    reminder: {timeout_hours: 72}
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
        vars: {orca_workspace_id: ws-123, preferred_ai: "claude sonnet 5.5 : medium",
               reviewer_slack_ids: ["U111", "U222"]}
        hooks:
          ci_failed:
            - command: "..."
              timeout_seconds: 60
        schedules:
          daily_nudge: {cron: "0 9 * * 1-5", command: "..."}
```

Per-scope allowed keys (validation is per scope, not one lumped set):

| Scope | `hooks:` entry keys | `schedules:` entry keys |
|---|---|---|
| global | `command`, `timeout_seconds` | — (no global schedules v1) |
| feature | `command`, `timeout_seconds`, `mode` | `cron`, `timezone`, `mode`, `command`, `timeout_seconds`, `expiry` |
| PR | `command`, `timeout_seconds` | `cron`, `timezone`, `command`, `timeout_seconds`, `expiry` |

Unknown key in a scope's entry = validation error at that scope's bar (§8).

`vars:` rules: key charset `[A-Za-z0-9_-]+`; normalized env name (`upper`, `-`→`_`) must be
**unique within the effective set for each scope** (checked at validate + `set-var` time;
`a-b` and `a_b` collide → reject). Duplicate literal keys at one level = error (see §2.3).
Size cap: rendered var value ≤128 KiB, total `PR_MANAGER_VAR_*` ≤256 KiB (validate error beyond).

### 2.3 Registry/completer build requirements (blocking, from review H7)

`TrackingField` today recurses/reorders/strips inside fixed children — wrong for dynamic maps.
Extend the registry with a **dynamic-map kind** for `vars`, `hooks`, `schedules`:

- Schema: `AllowAnyKeys` with per-scope elem validation (§2.2), not fixed fields.
- Completer: treat as **opaque subtree** — never recurse, reorder, strip comments, or delete
  pairs inside. Only: (a) commented template lines when the whole field is absent,
  (b) duplicate literal key check inside `vars:`, schedule names, **and hook event keys**,
  (c) empty block (`vars: {}`, `hooks: {}`, `schedules: {}`) → delete key, template returns (same rule as
  empty `reminder:` today). Consequence stated: a duplicate key inside these blocks fails
  **every** tracking save until hand-fixed (same class as missing `url`).
- Literal commented templates (absent field): feature/PR each get
  `# vars:  # optional: custom variables passed to hook actions (PR > feature > global)`,
  `# hooks:  # optional: per-entry shell commands per event (run after global+feature scopes)`,
  `# schedules:  # optional: cron jobs owned by this entry (see SPEC-HOOKS-V2 §6)`.
  (`commentedLinesFor` renders these as fixed lines — dynamic maps have no `Children` to derive from.)
- Registry order: feature `name, archived, vars, hooks, schedules, reminder, prs`;
  PR `url, stack, vars, hooks, schedules, self_reviewed_at, team_asked_at, snoozed_until, reminder`.
- Constructors emit Active fields only (today's rule); the completer adds these Commented
  templates on save.

## 3. Scopes, precedence, run order

One PR event in a poll runs, in order, each independent (failure never blocks next):

| Run | Context | Vars (resolved from event context, D4) |
|---|---|---|
| global | PR context | G+F+P (this event's feature+PR) |
| feature `per_pr` | PR context (this PR) | G+F+P |
| feature `mode: feature` | feature context, **PR placeholders empty** | G+F |
| PR | PR context | G+F+P |

Vars differ by **context kind**, not scope: any PR-context run sees the merged G+F+P of its
PR; any feature-context run sees G+F. A global hook referencing a feature var therefore
validates and runs without per-feature copies. Unset referenced var
in the resolved set ⇒ skip run + log (D13), never empty render.

- `mode: feature` on a PR event: fires **once per poll per (feature, event, hook entry)** —
  key = feature name + event name + ordinal of the command in that entry's list for the event
  (two distinct commands both fire once each; other PR events same poll do not re-fire the
  same entry). Triggered by the first matching PR event in **tracking order**.
  Context carries no single PR identity (fixes review M8 hybrid).
- Feature events: global run (feature context; global hooks carry no `mode:` key — allowed
  keys §2.2 — so global feature-event runs are **always** once-per-feature) + feature-entry
  runs **always once-per-feature, feature context, G+F** — `per_pr` fan-out for feature
  events is **cut from v1** (owner round 12); a `mode: per_pr` on a feature-event hook entry
  is rejected at validate/add-hook. (`per_pr` remains for feature hooks bound to *PR* events
  and for feature *schedules*.) PR-scope binding of feature events is rejected at `add-hook`
  (§9 matrix) and never runs.
- Schedules: the schedule's own `command` is the only run (plus global feature-event hooks
  do **not** apply — `schedule_due` is not bindable, D21).
- Keybindings: PR row = PR run vars/context; feature/repo row = G+F of that row's feature, feature context (D26).
- `pr list-vars` shows effective vars **per scope column** (G / G+F / G+F+P), not one merge.

Poll order (normative v2 replacement for §7.2 ordering): per PR in tracking order, PR events
in this order — `pr_added`, terminal (`pr_merged`, `pr_closed`), `draft_entered`,
`ready_for_review`, `new_commits`, `pr_conflicted`, `conflict_resolved`, `ci_failed`,
`ci_pending`, `ci_passed`, `review_approved`, `review_changes_requested`, `review_commented`,
`review_dismissed`, `reviewer_requested`, `reviewer_removed`, `new_unresolved_comment`,
`threads_resolved`, `became_stack_blocked`, `stack_unblocked`, `ready_to_merge`,
`title_changed`, `base_retargeted`, `self_reviewed`, `team_asked`, `reminder_due`,
`status_changed` **last**. Then feature aggregates, then schedules. Terminal polls fire
dimension events whose conditions naturally hold (D25); OPEN-guarded events (`new_commits`,
`ready_for_review`, `became_stack_blocked`) do not fire on a terminal poll.
`reminder_due` ordering vs others unchanged in effect
(snooze suppresses only it; schedules ignore snooze — D14/§6).

## 4. Hook snapshot at poll time (fixes review H6)

`PollOnce` resolves, **at poll start**, for every event it returns: the immutable ordered
list of runs (scope, command, timeout) + merged vars. Runner executes exactly that snapshot.
Plumbing (today's code reloads config *after* `PollOnce` in `daemon.runCycle` and `PollOnce`
aborts wholesale on any tracking decode error — both change): (a) a **tolerant decode** of
tracking hooks/schedules/vars from the node tree with explicit units — **decode unit = one
var key/value pair, one hook command entry (per event key), or one schedule entry (per
schedule name)**. Bad cron in schedule `daily_nudge` skips only that schedule; a malformed
`hooks:` block (wrong type) skips only that entry's hooks; sibling schedules/hooks/vars on
the same entry decode and run normally. Cron-string validation lands with the scheduler
(stage (d)), which must skip+log bad-cron schedules per §7 — a bad cron *string* therefore
decodes at this layer and is only rejected when the scheduler evaluates it.
Structural errors outside these blocks (YAML parse
failure, `features` not a list, PR entry not a mapping, missing `url`) keep today's wholesale
poll abort. Each skipped unit logs **one `daemon.log` line** naming entry (feature/PR URL),
block, item name/event, and reason; no `actions.log` record (nothing ran); skipped units are
also surfaced by `config validate` (§7 bar). Vars decode from nodes verbatim, so a bad var
*value* cannot fail decode — only bad key charset/collision/oversize (§2.2) drops that key. (b) the **scheduler runs inside
`PollOnce`** — slots spent in the same single state write, runs returned in `Result`
alongside events, snapshot-built from the same decode; (c) `runCycle` executes returned runs
**without reloading config** (delay computation may still reload interval). Build order §10
names all three.
A tracking/config edit mid-poll therefore cannot change what fires for already-spent events.
Applies to schedules too (command from poll-time tracking). Run record (`actions.log`)
gains `scope` (`global|feature|pr|none`), `feature`, `schedule` fields; missing `scope`
in old lines reads as `global` (back-compat for `hooks log --scope`).

No-hooks synthesised record: written **only when no scope had commands** for that
event+PR/feature, tagged `scope: none` (fixes M13; never lies when a hook ran).
Responsibility: the **runner** synthesises it when the snapshot run list for an event is
empty (same spot as today's `RunEvent` no-hooks path); PollOnce does not emit runner records.

Worst case (review L4): scopes multiply sequential hook time in the single-threaded daemon
loop (e.g. 60s timeouts × commands × events delays next poll/schedules). Documented
owner-beware; no per-poll budget in v1.

## 5. Event catalog

### 5.1 Existing PR events (conditions unchanged; dedup becomes D17 two-value; **first observation now seeds silently for all events incl. these** — D15 owner-confirmed change from v1 zero-prev firing: a newly tracked already-failing PR does not fire `ci_failed` until a later transition into failed)

`review_approved`, `review_changes_requested`, `new_unresolved_comment`, `ci_passed`,
`ci_failed`, `pr_conflicted`, `pr_merged`, `pr_closed`, `ready_to_merge`,
`stack_unblocked`, `reminder_due`.

### 5.2 New PR events

All fire under D15 (absent stored values seed) + D16 (coalesce) + D17 (two stored values per
event, `observed` + `fired`; fire = condition(`observed`→`cur`) ∧ `cur` ≠ `fired`; silent reset of `fired` when condition exits).
Identity normalization (all reviewer sets): identity = `kind + ":" + login-or-slug`, kind/login/slug
lowercased (GitHub logins are case-insensitive; API returns canonical case). Sets are sorted by identity string.
Latest-review selection and `{{reviewer}}` derivation tie-break (deterministic): order by
`submittedAt` **descending**, then identity **ascending**; missing/zero `submittedAt` sorts **last**
(pending reviews have zero time and never outrank a submitted review); if still tied, state order
`APPROVED < CHANGES_REQUESTED < COMMENTED < DISMISSED < PENDING` (earlier wins). Same order feeds
feature fan-out `{{reviewer}}` (§5.3) and review-event actor selection.
Endpoint invisibility (all review events): `latestReviews` is latest-per-author, so
approve→comment→approve within one poll interval is invisible — documented for every review event, not just `reviewer_removed`.
Reviewer identity = `kind:login-or-slug` (User `alice` ≠ Team `alice`).

| Event | Fires when (snapshot-diff terms) | Value stored |
|---|---|---|
| `pr_added` | `Previous == nil && !baseline` and snapshot OPEN (exempt from D15 seeding — this *is* the seed event; on upgrade `Previous` exists for all tracked PRs, so it does not fire) | URL (once per entry) |
| `draft_entered` | `isDraft` false→true | bool |
| `ready_for_review` | `isDraft` true→false | bool |
| `new_commits` | `headOid` changes while OPEN | headOid |
| `review_commented` | set of (reviewer, submittedAt) with latest state COMMENTED gains a member (member leaving set = silent update, D17) | sorted set |
| `review_dismissed` | reviewer previously in approving/CR set now absent from latestReviews or DISMISSED (GitHub may drop the review entirely — absence is the signal); value includes submittedAt so approve→dismiss→approve-same-reviewer refires correctly | (reviewer, submittedAt) set |
| `reviewer_requested` | identity in `reviewRequests` absent last poll | identity set |
| `reviewer_removed` | identity present last poll, absent now, **and** no review by that login with submittedAt after this PR's stored `last_poll_at` (per-PR, §8 — global `generated_at` does not advance on partial polls); request→review→remove between polls is indistinguishable (documented invisibility window; request+remove within one poll interval is invisible); team-request limitation: suppression compares the team slug to review author logins and therefore never suppresses for team requests (the snapshot has no team membership) | identity set |
| `threads_resolved` | unresolved count >0→0 | count |
| `conflict_resolved` | `mergeable` CONFLICTING→MERGEABLE (not UNKNOWN) | mergeable |
| `became_stack_blocked` | stack-blocked false→true (tracking-caused counts, D22) | blocker number |
| `ci_pending` | CI category enters pending (from green/failed/none) | category |
| `title_changed` | `title` differs | title |
| `base_retargeted` | `baseRefName` differs | baseRefName |
| `self_reviewed` / `team_asked` | flag timestamp differs from persisted last-seen (poll-detected; CLI never fires hooks directly) | timestamp |
| `status_changed` | derived status differs from persisted previous status (D23) | status |

Snapshot additions required: `Check.startedAt` (GraphQL `startedAt`) — needed for a sane
`ci_pending` value; until shipped, `ci_pending` value = category+headOid only. Query golden
tests update accordingly.

Deferred by name (need new snapshot fields, not v1): thread *replies* (only root count kept —
`received_comment` replies inside open threads fire nothing; needs per-thread
comment-count/updatedAt), comment bodies/authors, per-check completion events, force-push
detection, PR body edits, `pr_reopened` (D18).

### 5.3 Feature events (D7 bool-flip; empty set = false. Two universes, stated per row: **A** = open non-draft PRs; **B** = open PRs incl. drafts. `feature` schedules in `per_pr` mode fan out over A.)

| Event | Set | True when |
|---|---|---|
| `all_ci_passed` | A | ≥1 A PR, all CI-green |
| `all_approved` | A | ≥1 A PR, all `reviewDecision == APPROVED` |
| `all_ready_to_merge` | A | ≥1 A PR, all ready (SPEC §7.1 row 8) |
| `all_self_reviewed` | B | ≥1 B PR, all B have `self_reviewed_at` |
| `all_team_asked` | B | ≥1 B PR, all B have `team_asked_at` |
| `feature_completed` | tracked | ≥1 currently tracked PR and **every** tracked PR has `state == MERGED` (closed-unmerged blocks; no ever-tracked history stored). Renamed from draft `all_merged`, which misleadingly counted closed-unmerged as done. |
| `any_ci_failed` / `any_changes_requested` / `any_conflict` | B | ≥1 B PR in that state |

Rules: seed-silently when stored bool absent (D15); suppress feature
detection for a poll in which **any tracked, non-terminal PR in the feature was not fetched
this poll** (repo failure → mixed fresh/stale must not flip; universe A/B membership itself
comes from snapshots, so a failed fetch has unknown draft state and must suppress by this
wider rule); tracking-caused flips fire (D22); archived suppresses (D19).

## 6. Schedules

- Evaluated each poll cycle after events. Identity/state per entry+name:
  `{last_fired_slot, cron, timezone}` — cron/tz **change resets baseline to now** (no
  retroactive flood, review H9). Unarchive also resets (D19).
- **No misfire policies** (cut): due slots are those with `last_fired_slot < slot_time ≤ now`
  — the stored `last_fired_slot` is the only watermark (suppressed polls do not move it, so
  their slots stay due; there is no second evaluated-at watermark). Evaluation:
  (1) drop due slots older than `expiry` (counted `expired`); (2) fire the **latest** remaining
  due slot once, if any; (3) every older remaining due slot is **superseded** (counted
  `superseded`, never fires). A slot counts in exactly one bucket. `last_fired_slot` then
  advances to the latest due slot overall (fired, superseded, and expired all consumed).
- Expiry (per schedule, duration like `1h`; unset **or `0` = no expiry**; negative/bad =
  validation error per §7): evaluated against `now - slot_time` at evaluation time, uniformly
  — no exemption for the latest slot, so `expiry` shorter than the real poll gap (interval +
  hook runtime + backoff) can drop an on-time slot (accepted, owner's config; this replaces
  the wrong "fresh ≤ poll interval" rule — no interval arithmetic anywhere in §6). No run cap
  exists to bound anything now: at most **one** run per schedule per poll by construction.
  Enumeration cost: iterating `Next()` over a year of every-minute slots is ~525k steps;
  implementation iterates slot-by-slot from `last_fired_slot` bounded by elapsed time.
- Dropped/superseded logging: **one summary record per schedule per poll** iff
  `expired + superseded > 0` — `{event: schedule_due, outcome: dropped, expired: E,
  superseded: S, schedule: name, scope, feature/pr identity}`, not a run, no rendered
  command (D27). Examples: (1) daemon wakes after **two missed daily slots, no expiry** →
  `superseded: 1`, and the latest slot fires. (2) daemon wakes **one slot late, `expiry: 1h`**
  (slot age >1h) → `expired: 1`, and nothing fires.
- Suppressed polls (repo-failure §6 below, archived D19) do not move `last_fired_slot`:
  their slots stay due and are reconsidered next evaluated poll, subject to expiry above.
- Changing `command` or `expiry` does **not** reset baseline (next evaluation uses new
  values — intended). Changing `cron`/`timezone` resets (above).
- Slot marked spent in the single state write *before* running (at-most-once; crash between
  write and fan-out loses the run — stated plainly, same as events).
- Partial poll: schedules for entries whose repo failed this poll are **suppressed** that
  poll (no stale-env fires); others run.
- Cron = robfig/cron v3.0.1, **pinned by D1 spike tests** (`internal/cronparse`,
  test names below; reality recorded, not expected): parse via the 5-field standard
  parser with descriptors (the `cron.New()` parser options, via `cronparse.Parse`).
  **Timezone via `CRON_TZ=<zone>` prefix**:
  parse string is `"CRON_TZ=" + tz + " " + expr` fed to the parser — **not**
  `SpecSchedule{Location}` (which cannot represent `@every` anyway). **Default timezone
  (when `timezone:` unset or blank): omit the prefix entirely** — pinned nuance
  (`TestNoTZ_FollowsInputTimeLocation`): a no-prefix schedule's `Location` is the
  `time.Local` sentinel, which `Next(t)` treats as "use `t.Location()`"; production
  passes `time.Now()`, so the daemon process local zone (under launchd, the system
  zone) applies. A **set** `timezone:` is trimmed and validated with
  `time.LoadLocation` in `cronparse.Parse` before the prefix is built (unknown zone =
  validation error per §7 — `TestCronTZ_InvalidZone_Rejected`; blank =
  unset — `TestCronTZ_BlankIsUnset`); a valid name is used verbatim in the prefix.
  An embedded `CRON_TZ=`/`TZ=` prefix inside `cron:` itself is **rejected** by
  `cronparse.Parse` (`TestEmbeddedTZPrefix_Rejected`) — the `timezone:` field is the
  only way to set a zone.
  **`@every` rejected** by `cronparse.Parse` before parse — pinned split
  (`TestEvery_LibraryAccepts_HelperRejects`): the library parser **accepts** `@every`
  as a `ConstantDelaySchedule`, so the rejection must stay in our pre-check (a duration
  schedule conflicts with poll-cadence evaluation). Seconds field (6 fields) **rejected**
  by the 5-field parser (`TestSixFieldSeconds_Rejected`).
  `L`, `W`, `#` are **not** in v3's standard parser — confirmed:
  `0 0 L * *`, `0 9 * * 1#2`, `0 9 15W * *` all parse-error
  (`TestL_Rejected`, `TestHashAndW_Rejected`).
  `JAN`/`MON` names, lists, `*/15` steps, and range-steps (`2/5` = 2-max step 5)
  accepted (`TestNamesStepsLists`); descriptors `@daily`/`@midnight`/`@weekly`
  accepted (`TestDescriptors_Accepted`). **dom/dow: OR when both restricted** —
  confirmed (`TestDomDow_OR`: `0 0 13 * 5` fires Fridays and on the 13th).
  DST behaviour **pinned**: spring-forward nonexistent slot is **skipped**
  (`TestDST_SpringForward_SlotSkipped`: `30 2` on 2026-03-08 NY → next is Mar 9
  02:30 EDT, not shifted); fall-back repeated hour fires **twice** —
  `TestDST_FallBack_SlotRepeats` (D1 correction of the v2 draft's "once" claim):
  `30 1` on 2026-11-01 NY yields both 01:30 EDT and 01:30 EST, two distinct
  instants, hence two distinct slot identities under the instant rule below.
  Effective minimum cadence = poll gap (interval + hook runtime). Slot identity = scheduled
  instant in its zone (RFC3339 with offset).
- Order: tracking order of entries, then schedule **name sorted** (deterministic; §3 decode
  loses file order in maps — no order promise beyond this).
- PR schedules skip merged/closed, fire draft/open, degraded env if never polled (D23).
  Feature `per_pr` schedules fan out over the §5.3 universe **as of evaluation time** (PRs
  added after the slot instant are included if in universe now). One schedule = one slot
  (`last_fired_slot` shared across fan-out; crash mid-fan-out loses remaining PR runs,
  at-most-once). Archived skipped (D19).
  Snooze does **not** suppress schedules.
- First evaluation of a schedule baselines from now (no retroactive slots).

Morning-digest example (feature mode): env has counts + `{{prs}}`; per-PR status lines are
the script's job via `pr-manager pr list --json` (documented escape hatch, D-round-9).

## 7. Context, rendering, validation

New fixed placeholders (additive): `{{scope}}` is **env-only** (`PR_MANAGER_SCOPE`, no
placeholder — picked per review L2). Placeholders: `{{schedule_name}}` (empty outside
schedules), `{{feature_pr_count}}` (all tracked PRs in feature), `{{feature_open_count}}`
(`state == OPEN`), `{{feature_merged_count}}`, `{{prs}}` (comma-joined universe URLs,
tracking order), `{{from_status}}`/`{{to_status}}` (status_changed; else empty).
Env mirrors added: `PR_MANAGER_SCOPE`, `PR_MANAGER_SCHEDULE_NAME`, `PR_MANAGER_FEATURE_*_COUNT`,
`PR_MANAGER_PRS`, `PR_MANAGER_FROM_STATUS`, `PR_MANAGER_TO_STATUS`, plus `PR_MANAGER_VAR_*`.

Vars rendering (from `yaml.Node`, verbatim — preserves `007`, `1.0`, dates; review M4):
scalar → node string value; sequence → comma-joined rendered elements (null element → empty
element, producing consecutive commas; nested maps → compact JSON element); mapping →
compact JSON with keys in **file order** (deterministic); null → empty. Caps per §2.2.

Scanner: scope-aware grammar — `{{vars.<key>}}` and `$PR_MANAGER_VAR_<KEY>` syntax/quote
checks everywhere (both forms). **Unset referenced var ⇒ the command run is skipped and
logged, never rendered empty (D13)** — this replaces the earlier render-empty rule: the
runner extracts referenced var keys (placeholders anywhere bare; env refs only in
expandable context — single-quoted `$PR_MANAGER_VAR_X` does not count, shell never expands
it there), checks them against the run's resolved var set (§3), and on any miss skips that
one command with an `actions.log` record `{outcome: skipped_unset_var, var: <first missing
key>, command: <unrendered template>, scope, event, feature/pr identity}` (no rendered
command exists). Other commands in the same run still execute. Global *config* commands
additionally get a validate-time known-key check against G+all entry var keys present in
tracking (a var defined nowhere = validate error; a var defined per-entry = runtime-resolved
per D4, missing on this event = skip+log). Entry/keybinding commands: validate warns per
entry vs its effective set + `hooks test` warning (both forms). The validator already
computes per-entry effective sets for collision checks (§2.2).
`Render` takes the per-run vars map and refuses (error, no execution) when a referenced var
is absent — signature change ripples to keybindings + `hooks test` pre-render (budgeted).

Known limitation (heredocs): placeholders inside heredoc bodies are shell-expanded by
heredoc rules despite quoting — the quote-state scanner does not model heredocs, so a
`{{placeholder}}` on a heredoc body line is treated as bare and rendered even when the
heredoc delimiter is quoted (`<<'EOF'`). Rejection of heredoc-body placeholders is tracked
for A6 (see TASKS-HOOKS-V2.md A6); until then, do not put placeholders in heredoc bodies.

Secrets (D10, widened): validate warns on keys matching
`token|password|secret|api_key|apikey|auth|session|webhook|bearer|credential|private` (substring,
case-insensitive; false positives like `author`, `token_count` accepted — warn-only). SPEC §14 trust text amended: **tracking.yaml becomes trusted-code-equivalent**
(CLI can plant daemon-executed commands; rendered var values land in `actions.log`, daemon.log
command dumps, `hooks test` stdout, `pr show` JSON).

Validation bar table (one rule per cell — fixes review H8):

| Error class | CLI write | `config validate` | daemon start | per-poll |
|---|---|---|---|---|
| bad cron/tz, unknown event, quoted placeholder, unknown fixed placeholder (in config/global) | reject | error exit 2 | refuse start | — |
| same classes in tracking entries | reject | reported (exit 0 warn; `--strict` exit 2) | skip item + log | skip item |
| bad var key / env collision / oversize var **in tracking entry** | reject at set time | reported as above | drop **only the offending key** (commands referencing it then skip+log per D13); other vars unaffected | same |
| bad var key / collision / oversize **in config.yaml global `vars:`** | reject at set time | error exit 2 | **refuse start** (config bar wins; no drop-key — a global hook may reference it, and silently dropping would change/skips runs opaquely) | — |
| hand-written bindable-matrix break in tracking entry (feature event on PR hook, `schedule_due` hook, `per_pr` on feature-event hook) | reject at add-hook time | reported (warn; `--strict` exit 2) | **skip item + `daemon.log` line** — never silently never-fire | skip item |
| referenced var unset at runtime (any scope) | n/a | warn (entry) / error only if var defined nowhere (global commands) | skip command + `actions.log` `skipped_unset_var` (D13) | same |

## 8. State.yaml additions (schema v1 additive; `StateSchema` entries required)

- Per PR: last-seen `self_reviewed_at`/`team_asked_at`, previous derived `status`,
  per-event **two values** (`observed` + `fired`, D17) for D17 (replaces/augments `fired`
  strings; migration: both absent on upgrade = seed both to current on first v2 poll, D15 —
  v1 `fired` strings are not converted), per-PR `last_poll_at` (last poll that fetched this PR; advances only on
  successful fetch of that PR — used by `reviewer_removed`).
  `EventValues.observed` for self_reviewed/team_asked/status_changed IS the persisted
  last-seen value (D17) — no separate fields.
- Per feature: `{aggregates: {event: bool}}` keyed by feature name; **GC** each poll to
  names present in tracking (rename orphans collected; renamed feature re-seeds).
  Accepted limitation: feature deleted+recreated with same name (or PR untrack+retrack)
  *within one poll interval* keeps old state (GC runs at poll; daemon is sole state writer,
  CLI cannot GC) — same class as SPEC §5 PR GC wording.
- Archived features: state retained, not fetched (D19); unarchive reseeds per D19 (stored
  aggregate bools cleared on unarchive-detecting poll before re-seed).
- Per entry+schedule: `{last_fired_slot, cron, timezone}` (no evaluated-at watermark — §6); GC with PR
  untrack / feature delete / schedule removal (absent schedule name → dropped).
- Old binary reading new state ignores additions (fine, one line in §10 docs).
- Single atomic write per poll unchanged; poll-time snapshot (§4) is built from the same
  tracking/config decode that produced the events.

## 9. CLI surface (new)

Vars (scalar default; `--as-list` comma-splits — one name everywhere, replaces draft `--list`/`--var-list`):

```
pr-manager pr add <url> ... [--var k=v]... [--as-list k=a,b]...   # vars land on EVERY added PR; atomicity unchanged.
    # Same-feature already-tracked URL (noop exit 0 path): --var APPLIES to that PR (set-var
    # semantics) and output reports vars_applied per URL — never silently ignored. Different-feature
    # duplicate stays exit 2 atomic (no vars applied anywhere).
pr-manager feature create <name> [--add url]... [--var k=v]... [--as-list k=a,b]...
pr-manager pr set-var <PRREF> <key> <value> [--as-list] [--json]  # same value again = noop exit 0
pr-manager pr unset-var <PRREF> <key> [--json]                    # missing key = noop exit 0
pr-manager pr list-vars <PRREF> [--json]                          # per-scope columns (§3)
pr-manager feature set-var|unset-var|list-vars <name> ...         # same rules
pr-manager config set-var <key> <value> [--as-list]               # config.yaml node edit, lock + comments preserved
pr-manager config unset-var <key>                                 # missing = noop exit 0
pr-manager config list-vars [--json]
```

All `pr` commands accept `--repo` (existing PRREF rule). No confirm gates on new removes
(`requires_yes: false`, catalogued explicitly).

Hooks/schedules per entry:

```
Bindable matrix (enforced at add-hook time, exit 2 on violation): PR events bindable at
global/feature/PR scope; feature events at global+feature only (`pr add-hook <PR> all_ci_passed`
= exit 2, would never fire); `schedule_due` bindable nowhere. Event-name source: extend both
`config.KnownEvents` and engine event constants, validate via `config.IsKnownEvent` (single
check, two lists kept in sync by test).

```
pr-manager pr add-hook <PRREF> <event> --command "<shell>" [--timeout <s>]
    # identity = (command, timeout_seconds, mode); identical triple present = noop exit 0;
    # same command different timeout/mode = append (runs twice — owner's choice)
pr-manager pr remove-hook <PRREF> <event> [--index N]
    # index is 0-based into that event's list; required when >1 entries; out-of-range or
    # absent event key = exit 2 (unlike unset-var noop — removal target must exist)
pr-manager pr list-hooks <PRREF> [--json]               # effective, grouped by scope
pr-manager feature add-hook <name> <event> --command "<shell>" [--mode per_pr|feature] [--timeout <s>]
pr-manager feature remove-hook <name> <event> [--index N]
pr-manager feature list-hooks <name> [--json]
pr-manager pr add-schedule <PRREF> <name> --cron "<expr>" [--tz <zone>] [--expiry <dur>] [--timeout <s>] --command "<shell>"
    # existing name = exit 2 (no silent overwrite)
pr-manager pr remove-schedule <PRREF> <name>; pr-manager pr list-schedules <PRREF> [--json]  # + next-due computed, last fired slot
pr-manager feature add-schedule <name> <sname> --cron "<expr>" [--mode feature|per_pr] ...
pr-manager feature remove-schedule <name> <sname>; pr-manager feature list-schedules <name> [--json]
```

Testing: `hooks test` gains `--scope global|feature|pr|all` (default `all`), `--feature <name>`
for feature events (PR placeholders empty; counts from state, degraded listed). `--pr` becomes
optional only with `--feature`; `--pr`+`--feature` together = exit 2 (mutual exclusion, both forms).
Schedule test is the literal subcommand `hooks test schedule <name> --pr <PRREF>` /
`--feature <name>`: parser special-cases positional `schedule` **before** the `IsKnownEvent`
gate (exit 2 otherwise), renders `{{event}}`/`PR_MANAGER_EVENT` as `schedule_due`, missing
schedule name = exit 2 listing that entry's schedule names. No `--schedule` flag form exists.
Output JSON gains per-command `scope`. `hooks list` stays **global-only** (SPEC §10.2 text
amended to say so); `hooks log` gains `--scope`/`--feature` filters (missing scope = global).

Build bookkeeping (non-optional): `completionSpec` + takes-value tables + usage lines +
`commands` catalog + SPEC §10.4 parity matrix amendment for every new command; drift tests
in `agent_cmd_test.go` must pass. `pr show`/`feature show` JSON gains additive
`vars` (per scope), `hooks`, `schedules` views. `daemon status` gains next upcoming
schedule slot (global soonest) in v1 (resolves §11 Q-C; the earlier "may defer" wording is deleted).
`list-schedules` with an invalid stored tz/cron reports that entry with an `error` field
(not fatal to the listing). `hooks log --pr` excludes scope=none feature-event records
(`pr_url` empty by construction).

## 10. Build sketch / rollout

Staged on this branch, each stage mergeable-green on its own (scope-risk decision, round 12):

- **(a) Vars + per-entry hooks**: registry dynamic maps for `vars:`/`hooks:` (§2.3), structs,
  tolerant per-entry decode (§4a), poll snapshot + `runCycle` no-reload (§4b/c), runner vars
  resolution + unset-var skip (§3/§7), `{{vars.*}}` scanner, vars CLI + add/remove/list-hook
  CLI (§9 vars/hooks parts), validation table rows for vars/matrix.
- **(b) D17 dedup + new PR events**: two-value state (§8), seed-all (D15), coalescing (D16),
  snapshot `startedAt`, all §5.2 new events with pinned ordering/tie-breaks, terminal-poll rule (D25).
- **(c) Feature aggregates**: §5.3 rows + universes A/B, bool state + GC, partial-poll + archived suppression (D19 fetch stop lands here or (a) — poll loop change, either stage, stated at build).
- **(d) Schedules**: robfig/cron v3 + `CRON_TZ=` (§6, parser/DST tests first), scheduler inside
  `PollOnce`, expiry/latest/superseded semantics, schedule CLI + `hooks test schedule`, daemon-status next slot.

Within stages order: store → decode → engine/poll → runner → validation → CLI →
docs/catalog/completion **plus**: starter template
(`StockConfigText` commented `vars:` + trust line covering tracking.yaml),
embedded skill (`skillsdata/pr-manager`) safety rules extended to `add-hook`/`add-schedule`/
`set-var` (agent must not plant daemon-executed commands without owner ask), agent-setup
snippet, README. SPEC §10.4 parity matrix amendment adds an explicit exception category:
"CLI-only in v1 (no TUI editor): vars/hooks/schedules management" (parity rule is TUI→CLI;
new core ops called CLI-only are declared, not silent). Catalog `effect` per new command
stated at build (mirrors existing mutation/read values).

Rollout: additive schema, no flag. Upgrade day = seed-silently everywhere (D15) — migration
test with real pre-v2 fixtures asserting **zero** spurious events on first v2 poll.
Tests: fake-gh sequences per new event incl. oscillation, coalescing, partial-failure
suppression, cron DST spring/fall + expr-change reset + expiry drop/fire windows, env-collision reject,
completer opacity (comments/order/duplicates inside dynamic maps), poll-snapshot race
(edit mid-poll does not change fired commands).

## 11. Remaining open questions

- Q-A. ~~`fire_all` cap~~ **Resolved: no cap, no `fire_all`/`on_miss`/`schedule_defaults` at all — latest due slot only + per-schedule `expiry:` (§6, D6, round-12 cuts).**
- Q-B. ~~`status_changed`~~ **Resolved: ships, opt-in (D23).**
- Q-C. ~~`daemon status` next-slot~~ **Resolved: include soonest next slot in v1 (§9).**
- Q-D. ~~robfig/cron v3~~ **Resolved: accepted as the one new dependency (D6).**
- Q-E. ~~Digest escape hatch~~ **Resolved: script calls `pr list --json`; no `{{pr_lines}}` (§6).**
- Q-F. ~~Second-review owner questions~~ **Resolved round 10-11: D17 two-value rule (`observed`+`fired`, silent reset on condition exit); upgrade-gap loss accepted; terminal poll fires dimension events (D25); archived = stop fetching + unarchive reseed (D19); dropped slots = one summary record/poll/schedule in `actions.log` with separate `expired`/`superseded` counts (D27, §6); keybindings = runtime vars, load-check exempt (D26).**
- Q-G. ~~Must-fix round~~ **Resolved round 12: unset var = skip+log, never empty render (D13); no poll-interval freshness anywhere (§6); global runs resolve vars from event context (D4 revision, D20 superseded); seed-silently for ALL events incl. existing 11 (D15, §5.1 explicit answer: already-failing newly tracked PR does not fire `ci_failed` on first poll); validation rows for config bad var key (refuse start) and hand-written matrix breaks (skip+log) (§7); `all_merged` → `feature_completed` requiring every tracked PR MERGED (§5.3); per-row universes A/B (§5.3); `mode: feature` key = (feature,event,hook ordinal) (§3); `reminder_due` excluded from D17 (§0); robfig claims downgraded to build-pinned tests with `CRON_TZ=` prefix, `@every` rejected, `L/W/#` expected-error (§6); schedules cut to latest+expiry, feature-event `per_pr` fan-out cut (§3, §6); branch split (a)-(d) in §10. Round-13 leftovers fixed: `last_evaluated_at` deleted, state = `{last_fired_slot, cron, timezone}` (§6/§8); §6 examples replaced with the two-case version; unset timezone = omit `CRON_TZ=` prefix (daemon local/system zone), set timezone validated via `time.LoadLocation` (§6); feature suppression = any tracked non-terminal PR in feature not fetched (§5.3); var "set" = key exists incl. `""`/`null` (D13); keybinding skip shows TUI status-bar `unset var: <key>` (D26).**
