# SPEC: pr-manager — Personal PR Tracker TUI/CLI

> **Implementation note (2026-12-18):** the shipped product is the Rust cargo workspace in `rust/`: `prm` (CLI; bare `prm` opens the TUI), `prm-tui` and `prm-daemon` — see `README.md` Build. The behaviour contracts in this file are unchanged.
> **Rename amendment (2026-12-11, Task 15):** the tool formerly named `prtui` is renamed to `pr-manager` throughout (binary, Go module, repo `~/PycharmProjects/pr-manager`, config dir `~/.config/pr-manager`, launchd label `com.pr-manager.daemon`, env prefix `PR_MANAGER_`); SPEC v1.2 behaviour is otherwise unchanged, and `pr-manager completion <bash|zsh|fish>` is added.
>
> **Agent-setup amendment (2026-12-11, Task 16):** a hog-style "Setup for agents" surface is added — `pr-manager commands [--json]` (machine-readable catalog derived from the single completion-spec table: description, positional arguments as parsed, flags with `takes_value`, `effect`, `requires_yes`, plus global flags and exit codes), `pr-manager skills list|search|read|add` (two embedded skills, `pr-manager` and `stacked-pr-review`, in `skillsdata/*.md`; `add` copies to `<skills-root>/<name>/SKILL.md`, default root `.claude/skills` when `./.claude` exists else `.agents/skills`, existing file without `--force` is `already_exists` exit 1), and `pr-manager agent setup [--file <path>] [--dry-run]` (idempotent marked snippet block in `./AGENTS.md` by default). CLI+JSON remains the agent interface and there is deliberately no MCP server; GitHub access still rides the owner's `gh` login. SPEC v1.2 behaviour is otherwise unchanged.

> **v2 amendment (2026-12-12, stages a–d):** SPEC-HOOKS-V2 is promoted into this file as v2.0. Stage (a): per-entry `vars:`/`hooks:` at global/feature/PR scope, poll-time snapshot, unset-var skip (D13). Stage (b): D17 two-value dedup + seed-silently first observation (D15) for all events, 27 D17 PR dimensions (28 PR events including `reminder_due`, which is excluded from D17), `Check.startedAt` + reviewer identity/tie-breaks, terminal-poll dimension events (D25). Stage (c): nine feature aggregate events (§7.2, §5.3 of the design record), archived features stop fetching and unarchive reseeds (D19). Stage (d): schedules in `PollOnce` — latest due slot only, `expiry:` drop, older slots `superseded`, robfig/cron v3 pinned behaviour (§8.7) — plus schedule CLI, `hooks test schedule`, and `daemon status.next_schedule`. Schema stays v1 additive (no version bump); `docs/history/SPEC-HOOKS-V2.md` remains the historical design record and this file is normative.
>

> **Removal amendment (2026-12-15):** `derivation.review_request_count` is removed from `pr show` JSON and text (owner-accepted breaking change within `schema_version: 1`; schema stays 1). The count duplicates `snapshot.review_requests` — use its length. Section 19 records the exception.
>
> **Actions amendment (2026-12-12, SPEC-ACTIONS T1-T6):** hook and schedule list items are actions of exactly one kind - `command` (shell, via `sh -c`) or `notify` (built-in OS notification: macOS bundled `pr-manager-notify.app` helper preferred, `osascript` fallback, Linux `notify-send`) - promoted into §8.1-§8.7 below. Schedules carry `actions:` (breaking pre-release shape change: schedule-level `command:`/`timeout_seconds:` removed, §8.7). `notify` has no user timeout (§8.3). Strict global decode **errors** on duplicate keys (§8.6; SPEC-ACTIONS §5 corrected). Schema/log `schema_version` stays 1 (additive `omitempty` fields). On-device macOS notification check done 2026-12-12 (banner; bundled helper icon correct - SPEC-ACTIONS header).

> **Review amendment (2026-12-18, issue #37):** the daemon finds PRs by other authors that need my review and stores them in `review.yaml` (§4 table, §4.4, §6.1). The TUI shows them on a Review tab, the fifth and last tab (§9.6); the TUI writes only snooze into that file. A new global event `review_requested` fires once per new request (§7.5). `pr-manager review list [--json]` prints the Review rows (§10.2). A PR pending in Review is hidden from the other TUI tabs (§9.6); CLI output is unchanged. Tracked-PR schemas are unchanged.

- **Version:** 2.0 (2026-12-12; v2.0 promotes SPEC-HOOKS-V2 stages a–d, see amendment above; v1.2 (2026-12-11; v1.1 incorporated external review #1 — hook quoting, launchd PATH, GraphQL union/pagination, status/reminder/dedup/file-safety; v1.2 incorporates review #2 — vacuous-truth CR bypass, baseRefOid/StatusContext schema fixes, quote-state validation, CI-none event, log lock, key casing, SIGUSR1 async criterion))
- **Status:** Owner-confirmed intent. Pending external review for suggestions before build.
- **Working name:** `pr-manager` (rename freely; spec uses it throughout)
- **Owner/user:** Single user, single Mac. Local files only. No server, no sync, no multi-user.

---

## 1. Objective

Replace a browser tab-group used as a PR to-do list (~55 open PRs across 6 repos) and unreliable phone notifications with one local tool that:

1. Tracks owner-filed PRs in a collapsible **Feature > Repo > PR** tree, with per-PR status and CI state.
2. Watches tracked PRs in the background (daemon) and, on state transitions or reminder timeouts, **executes owner-configured actions** - shell commands (`sh -c`) or built-in OS notifications (`notify:`), plus anything the owner scripts (Orca/Slack pings via `command:`). The tool ships no built-in external posting beyond the `notify` OS-notification kind.
3. Supports the owner's flow end-to-end: raise PR → self-review → ask team → iterate to approval → wait for stacked base PRs → merge. GitHub cannot know "self-reviewed" or "team asked"; those are manual flags.
4. Is **CLI-first**: every TUI operation exists as a CLI command with `--json` output and stable exit codes, so agents, scripts, and Orca can drive it with no terminal interaction.

### Success criteria (v1 acceptance summary; see §17)

- Owner can file all current features/PRs by pasting URLs, then run the tool *instead of* the tab group for a week without reopening it out of missing information.
- With the TUI closed, an approval / changes-requested / CI failure on a tracked PR runs the owner's configured command within one poll interval.
- A PR awaiting review longer than the configured timeout fires `reminder_due`, repeats at the configured interval, and stops when state changes or the owner acts.
- An agent with only CLI access can create a feature, file a PR into it, mark it self-reviewed, and read its full status as JSON.
- Daemon and TUI idle memory stay within the budgets in §13.

### Non-goals (v1)

- Auto-discovery of the owner's PRs (`author:@me` import). Tracking is manual URL paste only.
- Checkout of PR branches (uses existing clones manually outside the tool). Candidate for v2.
- Team-shared state, sync, accounts, or any network service operated by this tool.
- Diff editing, line comments, or a full PR client. Viewing diffs is read-only; commenting is PR-level text.
- Built-in Slack/Orca/email notifications. Those exist only via owner-written `command` actions. The one built-in posting exception is the `notify` OS-notification kind (§8.1/§8.3).

---

## 2. Concepts

| Term | Meaning |
|---|---|
| **Feature** | Owner-created grouping (e.g. "Entity resolution", "Canon timezone"). Top level of the tree. |
| **Repo group** | Middle level, derived automatically from each PR's URL host/owner/name. Repos are predefined in config; group order follows config order. |
| **Tracked PR** | One PR URL filed under exactly one feature. Identity = canonical PR URL. |
| **Stack order** | Manual ordering of PRs *within one feature + repo*. Stored as an integer position per PR entry. Lower position = closer to base. A PR is *stack-blocked* while any lower-position PR in the same feature+repo is **open** (draft counts as open; merged does not block; **closed-unmerged does not block** — an abandoned PR must not wedge the stack above it, though it keeps its position until untracked). |
| **Manual flags** | `self_reviewed_at`, `team_asked_at`, `snoozed_until` — set by owner via TUI/CLI, never derived from GitHub. |
| **Snapshot** | Last-seen GitHub state for a tracked PR, written by the daemon to `state.yaml`. |
| **Hook** | Owner-configured action(s) bound to an event (§8): each list item is exactly one kind - `command` (shell via `sh -c`) or `notify` (built-in OS notification). Hooks/actions are the *only* way events produce side effects outside the tool. |
| **PRREF** | How a PR is addressed on the CLI (§10.3). |
| **Defaults template** (`defaults:` in `config.yaml`) | PR-shaped hooks/schedules/vars/stamps snapshot-copied onto each new PR entry at CLI add time (pr scope only, §8.6). It is **not** a firing scope: it never fires by itself, there is no `scope: defaults`, and later template edits never change existing PRs. |

---

## 3. Architecture

```
                ┌────────────────────────────────────────────┐
                │            pr-manager binaries (Rust)       │
                │                                            │
  pr-manager (TUI) ──┤  ┌─────────┐   ┌──────────────────────┐    │
  pr-manager <cmd> ──┼─►│  core   │──►│ yaml store (files)   │    │
  pr-manager daemon ─┤  │ commands│   │ config/tracking/     │    │
                │  └────┬────┘   │ state / actions.log  │    │
                │       │        └──────────────────────┘    │
                │  ┌────▼──────────────────────────────┐    │
                │  │ github client (gh + GraphQL)    │────┼──► gh binary (owner's auth)
                │  │ hooks runner (sh -c / notify)            │────┼──► owner's commands (Orca, osascript, …)
                │  │ engine (status, events, timers) │    │
                │  └─────────────────────────────────┘    │
                └────────────────────────────────────────────┘
```

- **One cargo workspace, three binaries**, three entry modes: TUI (`prm-tui`, ratatui), CLI commands (`prm`), `prm-daemon` loop. No other processes are spawned permanently; `gh` and hook commands are short-lived children.
- **Core layer rule:** every mutating/reading operation is a core function. TUI keypresses and CLI commands are two thin adapters over it. *Parity is enforced by construction (§10.1), not by discipline.*
- **Daemon** (`pr-manager daemon run`, installed via launchd, §6) is the only writer of `state.yaml` and the only executor of event hooks. The TUI and CLI read state; CLI/TUI writes go to `tracking.yaml` (owner data). Hooks fire only on daemon-detected events (`hooks test --execute` excepted); named custom actions (§8.8) are the separate manual path — the daemon is also their only executor, via the on-disk queue (§8.8), never the TUI/CLI process.
- **No SQLite, no server.** §4 defines the file layout. The earlier SQLite plan was rejected by the owner in favour of human-editable YAML everywhere.
- **Post-write freshness:** after any successful GitHub write (approve/comment/merge/re-request, §11), the writer best-effort sends `SIGUSR1` to the daemon PID recorded in `<config-dir>/daemon.pid` (§6), triggering an immediate poll+state rewrite so TUI/CLI don't show pre-write status for up to a poll interval. Signal failure is silently ignored (daemon may be absent); single-writer ownership of `state.yaml` is preserved because only the daemon ever writes it.

### Capability map and build order

| Module | Responsibility | Depends on |
|---|---|---|
| `store` | YAML load/save (atomic), locking, schema validation | — |
| `github` | `gh` GraphQL fetch per repo, review/CI/thread parsing | `store` (types only) |
| `engine` | Status derivation, stack computation, event detection/dedup, reminder timers | `store`, `github` |
| `hooks` | Placeholder/env rendering, `sh -c` command execution + direct `notify` execution, action log | `engine` (event context) |
| `core` | All operations (feature/pr/daemon/hooks commands) as functions | `store`, `github`, `engine`, `hooks` |
| `cli` | Flag parsing, JSON/text rendering, exit codes | `core` |
| `tui` | BubbleTea tree, panes, modals, composer | `core` |
| `daemon` | Poll loop, launchd install/uninstall | `engine`, `hooks`, `github` |

Build order: `store` → `github` → `engine` → `hooks` → `core`/`cli` → `daemon` → `tui`.

---

## 4. Files and configuration

All under one config dir (default `~/.config/pr-manager/`, overridable with `--config-dir` or `PR_MANAGER_CONFIG_DIR`):

| File | Written by | Human-editable | Contents |
|---|---|---|---|
| `config.yaml` | Owner (hand) | Yes | Repos, poll interval, reminder defaults, merge defaults, hooks, keybindings |
| `tracking.yaml` | TUI/CLI (atomic) | Yes | Features, PR entries, manual flags, stack positions |
| `state.yaml` | Daemon only | No (documented, not supported) | Last GitHub snapshot per PR, dedup keys, `waiting_since`, `last_reminded_at`, hook fire history. **Strictly single-writer: the daemon.** TUI/CLI write operations signal it (§3) instead of touching this file. |
| `review.yaml` | Daemon (discovery); TUI (snooze only) | No | PRs by other authors that need my review, with snapshot and snooze (§4.4). Every write is one locked read-modify-write. |
| `ui.yaml` | TUI only | No | View state only: `collapsed: [{feature, repo}]` entries (§9.1). Kept out of `state.yaml` so the daemon file stays single-writer and collapse toggles don't churn snapshot mtimes. |
| `actions.log` | Daemon (append JSONL) | No | One line per hook execution (§8.5) |
| `daemon.pid` | Daemon | No | PID of the running daemon; written at startup, removed on clean exit (§6) |
| `action-queue/` | TUI/CLI (enqueue), daemon (drain) | No | One JSON file per queued manual custom-action run or skip-marker (§8.8); `0600`, atomic write; drained at poll-cycle start |

Write rules:
- Every YAML write is **atomic**: write temp file in same dir, `fsync`, rename over target.
- Every YAML write is serialised through that file's lockfile (`<file>.lock`, `O_EXCL` create containing `pid` + timestamp) — this applies to `tracking.yaml` too, so parallel CLI/TUI writers (e.g. two agent calls) cannot interleave. A lock older than 10 s is broken **only if** its recorded PID is dead (`kill(pid, 0)` fails with ESRCH) or unparseable; a lock held by a live PID is waited on (with a 30 s total timeout → clean error). The PID check is what makes this safe across macOS sleep/wake, where wall-clock age alone would break a live lock on resume.
- Before any `tracking.yaml` write, re-read the file and compare mtime/hash against what the writer loaded. If it changed on disk (owner hand-edited), reload and re-apply the mutation on the fresh content; never blind-overwrite. If re-apply is impossible (e.g. the feature being archived was deleted by hand), fail with a clear error and change nothing. The lockfile closes the writer-vs-writer race; the hash check covers the human-editor case the lock cannot see.
- **`config.yaml` and `tracking.yaml` are edited via YAML node trees** (node-tree read-modify-write; Rust: `saphyr-parser` AST + `yamledit`), never by marshaling structs over the file. This preserves owner comments and formatting — critically the commented-out hook examples in a stock `config.yaml` — when the tool itself mutates these files (repo auto-add §4.1, any TUI flag toggle). `state.yaml`/`ui.yaml` are machine-only and may be struct-marshaled freely.
- A malformed hand-edited YAML must produce a precise error (`file:line`-style message from the parser) and a non-zero exit; the tool must never silently reset a user's file to defaults.

### 4.1 `config.yaml` schema (v1, plus v2 `vars:`)

```yaml
config_version: 1

poll_interval_seconds: 90        # daemon poll period; clamped to [15, 3600]

notifications_history_days: 3    # notification-history retention in days (issue #29); read-time filter on the live actions.log only (§8.5). Absent = 3. Present value must be an integer >= 1: 0, negative, float, or non-integer is a config error (§10.2 config validate, daemon startup, and the history readers) — never a silent fallback to 3. Note abc fails typed config decode like any int key.

repos:                           # predefined repo groups, display order = list order.
  - name: owner/my-app  # github.com <owner>/<repo> ONLY in v1 (no Enterprise hosts)
    require_ci: true             # false = PRs with zero checks are never ci_pending (§5/§7)
  - name: owner/my-web
  # …owner's remaining repos

reminder:
  timeout_hours: 48              # waiting-on-reviewer this long -> reminder_due
  repeat_hours: 24               # then repeat this often until state changes

merge:
  method: merge                  # merge | squash | rebase  (gh pr merge --<method>)
  delete_branch: false

hook_defaults:
  timeout_seconds: 30            # per-command-action timeout (command kind only, never notify); per-action override allowed

vars: {}                         # NEW in v2: global vars (G), any YAML value (SPEC-HOOKS-V2 §2.1). NOT environment: (§4.1 below)

hooks:                           # event -> ordered list of actions (command | notify, §8.1). Ships empty.
  # review_approved:
  #   - command: "terminal-notifier -title \"$PR_MANAGER_PR_NUMBER approved\" -open $PR_MANAGER_PR_URL"

defaults: {}                       # NEW (issue #11): template block (§8.6); PR-shaped hooks/schedules/vars/stamps copied per PR at CLI add time. Never fires by itself.

keybindings:                     # extra owner keys -> shell command, same context as hooks (§9.4)
  # G: "open -a Slack && echo watching {{pr_url}}"
```

- A PR URL whose repo is absent from `repos:` is still trackable: on add, the tool appends the repo to `repos:` (in TUI after a one-line confirm; in CLI automatically, reported in output as a warning field), editing via YAML node tree so existing comments survive (§4). Predefined means "never asked twice", not "closed set". New entries default `require_ci: true`.
- **`github.com` only in v1.** `repos:` names and tracked PR URLs must be `github.com/<owner>/<repo>`; a URL with any other host is rejected at add time (exit 2). Enterprise support would be a schema change to `host/owner/repo` — deferred (§18).
- Per-feature and per-PR reminder overrides: a feature entry may carry `reminder: {timeout_hours, repeat_hours}`; a PR entry may carry the same. Precedence: PR > feature > config.
- **Global `vars:` (v2, SPEC-HOOKS-V2 §2.1):** `config.yaml` may carry a global `vars:` map (scope G in §8.6) holding any YAML value; `ConfigSchema.vars` is `AllowAnyKeys` so validate does not warn "unknown key" on it. It is **not** `environment:` — that block feeds the launchd plist/daemon environment (§6) and does not reach hook child env (`PR_MANAGER_*` stripped), while `vars:` feeds hook rendering (`{{vars.<key>}}` / `$PR_MANAGER_VAR_<KEY>`, §8.2/§8.6). Validate warns if `environment:` keys start with `PR_MANAGER_VAR_` (confusable, no effect on hooks). `config unset-var` removing the last var deletes the `vars:` key entirely (no empty block, no null).
- **`defaults:` template block (issue #11, §8.6):** `config.yaml` may carry `defaults: {hooks, schedules, vars, stamps}` holding PR-shaped items (PR events only, no `mode:` anywhere, `schedule_due` nowhere). The CLI snapshot-copies it onto each newly added PR entry at **pr scope only** (`pr add`, `feature create --add`, unless `--skip-global-defaults`); the poll never reads it (it stays a separate `Config` field, §8.6 non-firing pin). Schema: `ConfigSchema.defaults` reuses the PR-scope dynamic schemas (additive in v1, no `config_version` bump); the stock config ships a commented exemplar (`defaults: {}`). Writers live under `config defaults ...` (node edits only, comments preserved); `stamps:` is hand-edit only in v1. Removing the last item of a subblock deletes the subkey; an emptied block deletes `defaults:` (mirroring `vars:`/`hooks:`).
- Optional daemon environment override: `environment: {PATH: "/opt/homebrew/bin:/usr/bin:/bin"}` — used verbatim in the launchd plist (§6) instead of the captured shell PATH. Other variables follow the same block shape.

`actions:` (issue #26, §8.8): a list of named custom actions — `{name, on: pr|feature, confirm?, command|notify, timeout_seconds?}` — global definitions live here; feature/PR-entry blocks live in `tracking.yaml` (§4.2). Nearest level wins on a name clash; `on:` gates row applicability. `review_actions:` (§8.8) is the same item shape for Review-tab rows, without `on:`.

### 4.2 `tracking.yaml` schema (v1, plus v2 dynamic blocks)

```yaml
tracking_version: 1
features:
  - name: Entity resolution        # unique, case-sensitive; the feature's identity
    archived: false
    on_merged: keep                 # optional: keep (default) | remove — see §4.2 bullet
    icon: "🚀"                        # optional: single emoji grapheme before the name in the TUI (issue #17)
    color: red                      # optional: preset TUI row background (red, orange, yellow, green, cyan, blue, magenta, gray)
    vars: {repo_path: /work/backend, reviewer_emails: [abc@x.com, pqr@x.com]}   # v2 dynamic block (§8.6)
    hooks:                          # v2 dynamic block; feature events here run once per feature
      all_ci_passed:
        - command: "..."            # mode defaults per_pr; mode: feature allowed (PR events)
        - notify: {body: "All green: {{feature_pr_count}} PRs"}  # no timeout_seconds on notify
    schedules:                      # v2 dynamic block (§8.7)
      morning_digest:
        cron: "0 9 * * 1-5"
        timezone: Asia/Kolkata
        mode: feature               # feature | per_pr (feature schedules only)
        expiry: 1h                  # slot dropped if evaluated >1h late; unset/0 = no expiry
        actions:                    # required, >=1 action; each item command XOR notify (§8.7)
          - notify: {body: "Digest: {{feature_open_count}} open"}
          - command: "..."
    reminder:                     # optional override block
      timeout_hours: 72
    prs:
      - url: https://github.com/owner/my-app/pull/7002
        stack: 1                  # position within this feature+repo; contiguous from 1
        vars: {orca_workspace_id: ws-123, preferred_ai: "claude sonnet 5.5 : medium",
               reviewer_slack_ids: ["U111", "U222"]}
        hooks:
          ci_failed:
            - command: "..."
              timeout_seconds: 60
        schedules:
          daily_nudge: {cron: "0 9 * * 1-5", actions: [{notify: {body: "Waiting: {{pr_url}}"}}]}
        self_reviewed_at: 2026-12-11T10:00:00Z   # optional
        team_asked_at: 2026-12-11T11:00:00Z      # optional
        snoozed_until: 2026-12-13T09:00:00Z      # optional
      - url: https://github.com/owner/my-app/pull/7003
        stack: 2
```

- Feature identity is its name (renaming a feature = hand-edit or future command; no rename command in v1, YAML is the escape hatch). **Name uniqueness includes archived features**: `feature create` with an archived feature's name is rejected (exit 2, hint: unarchive it) — silently resurrecting or shadowing an archived feature would corrupt the identity model.
- `stack` values within a feature+repo are always contiguous `1..N` after any mutation (add appends `max+1`; untrack/move renumbers).
- **`on_merged`** (feature-level only; no PR-level override): `keep` (default when absent) or `remove`. With `remove`, the daemon deletes a PR entry from tracking after its post-poll snapshot state is `MERGED` **and** that poll's hooks completed without error (§5, §7.2) — the entry, including its hooks/vars/schedules, is gone, siblings renumber, the feature stays even when empty, and the orphaned snapshot is pruned by the next poll's GC. Closed-unmerged PRs are never auto-removed. Baseline first-seen MERGED PRs are also removed (no hooks ever fired for them). **Bulk purge:** candidates scan retained snapshots, so flipping a feature from `keep` to `remove` deletes *all* its already-merged PRs on the next poll (their hooks fired long ago; dedup is spent) — same after unarchive for PRs merged while archived. Set via `feature create --on-merged` or `feature set-on-merged`; other values are a hard `config validate` error (exit 2); a non-scalar value is skipped at poll as keep (validate still flags it).
- **`icon` / `color` decorations (issue #17, feature-level only):** `icon` is an optional single emoji grapheme shown before the feature name in the TUI (any emoji, no preset list); `color` is an optional preset name — `red, orange, yellow, green, cyan, blue, magenta, gray` only, no hex — tinting the whole feature block background (feature header, repo rows, PR rows, and the table separator/rule lines under them — feature boundaries use a `▁` bottom hairline in the outgoing feature's colour instead of `─`; the heading rule above the first feature stays default). Both optional in `tracking.yaml` (absent = unset: no icon, default background), stored omitted when unset, set at creation via `feature create --icon/--color` (invalid values exit 2, the color error lists the presets), and changed afterwards only by hand-editing `tracking.yaml` (no CLI update command, no TUI editor). **Random assignment (issue #28):** on a NEW feature only, an omitted `--icon` picks one emoji at random from a small curated pool in code (`store.FeatureIconPool`, every entry passing `ValidIcon`) and an omitted `--color` picks one preset at random from `store.FeatureColorNames` excluding the distinct colors set on the first two non-archived features in tracking order (an unset color on those two excludes nothing; a shared color excludes once; the 8-preset pool is therefore never empty). Explicit flags win over randomization; on upsert of an existing feature an omitted flag keeps the stored value and a differing flag is still exit 2 — randomization never applies to an existing feature. Picks are stored in the same transaction as creation. Both are hard `config validate` errors when invalid (exit 2, following the `on_merged` precedent); rendering falls back to no icon / default background until fixed, and a non-scalar value is skipped at poll as unset. Selected rows override the preset background with the selection background, are bold, and carry a rose `▌` marker, so selection stays distinguishable on a colored row.
- **Feature order (issue #17):** the `features:` list order in `tracking.yaml` is the one persisted sequence for both the TUI tree and `feature list` (relative order only — no order numbers). In the TUI, `J`/`K` swap the selected row's feature one step down/up (from any row of the feature) and save immediately; plain `j`/`k` still only move the cursor, and a move at the top/bottom edge is a no-op. Existing files keep their list order as the starting sequence (no migration); new features append at the end.
- Duplicate URL anywhere in tracking is an error at load/add time (a PR lives in exactly one feature).
- **`pr move-feature` semantics:** the whole PR entry moves — `self_reviewed_at`, `team_asked_at`, `snoozed_until`, any per-PR reminder override, and any v2 `vars:`/`hooks:`/`schedules:` blocks are preserved (the whole entry moves) (they describe the PR, not the feature). In the destination it is appended at `max+1` for its feature+repo; the source feature+repo renumbers contiguously. Its `state.yaml` snapshot/fired-keys carry over unchanged (keyed by URL, §5).
- **Full-key completion on every save:** every entry the tool writes carries every v1 key — Active fields as real nodes, optional fields commented out when unset — so the owner never has to remember key names. This also covers hand-added entries and hand-deleted keys: the next tracking save restores missing keys (defaults for Active-with-default fields, commented template lines for optional fields, contiguous stack renumber). Keys with no default and no value (`name`, `url`) cannot be invented: a save that finds them missing fails precisely and writes nothing — for every tracking write, including unrelated ones, until the hand edit is fixed. Entries the current operation did not touch are completed too (keys added active-or-commented, pairs in spec order, stacks renumbered contiguous); non-template owner comments and values are preserved. Driven by one field registry (key order and commented template lines; Rust: `FEATURE_ORDER`/`PR_ORDER` in `service/mod.rs`): entry constructors, the unknown-key schema, and the completer all derive from it, so adding a future key is one registry entry and the template rule cannot drift. Read-only commands and the daemon never rewrite the file; completion happens on the next CLI/TUI tracking write.
- **Dynamic blocks `vars:` / `hooks:` / `schedules:` (v2, normative text promoted from SPEC-HOOKS-V2 §2.2–§2.3):** feature and PR entries may carry these opaque dynamic-map blocks (registry order: feature `name, archived, on_merged, icon, color, vars, hooks, schedules, reminder, prs`; PR `url, stack, vars, hooks, schedules, self_reviewed_at, team_asked_at, snoozed_until, reminder`). Per-scope allowed entry keys (validation is per scope, not one lumped set; unknown key in a scope's entry = validation error at that scope's bar, §8.6):

| Scope | `hooks:` entry keys | `schedules:` entry keys |
|---|---|---|
| global | `command` XOR `notify`, `timeout_seconds` (command only) | — (no **live** global schedules v1; `defaults:` schedules are PR-shape templates copied per PR, §8.6) |
| defaults template | global keys (PR events only, **no `mode:`**) | `cron`, `timezone`, `expiry`, `actions` (PR shape, **no `mode:`**) |
| feature | global keys + `mode` | `cron`, `timezone`, `mode`, `expiry`, `actions` |
| PR | global keys | `cron`, `timezone`, `expiry`, `actions` |

Schedule action items: `command` XOR `notify`, `timeout_seconds` (command only), **no `mode:`** — schedule-level `mode:` governs fan-out for all its actions. `notify:` value is a mapping `{title?, body}` only: `body` required (non-empty after trim), `title` optional (absent/empty = `pr-manager`, stored omitted when empty). Exactly one kind per item (§8.1/§8.6 guard).

  `vars:` rules: key charset `[A-Za-z0-9_-]+`; normalized env name (`upper`, `-`→`_`) must be **unique within the effective set for each scope** (checked at validate + `set-var` time; `a-b` and `a_b` collide → reject). Duplicate literal keys at one level = error (below). Size cap: rendered var value ≤128 KiB, total `PR_MANAGER_VAR_*` ≤256 KiB (validate error beyond).
  Registry/completer: `TrackingField` gains a **dynamic-map kind** for `vars`, `hooks`, `schedules` — schema `AllowAnyKeys` with per-scope elem validation (§2.2 table above), not fixed fields. The completer treats them as **opaque subtrees** — never recurse, reorder, strip comments, or delete pairs inside. Only: (a) commented template lines when the whole field is absent, (b) duplicate literal key check inside `vars:`, schedule names, **and hook event keys**, (c) empty block (`vars: {}`, `hooks: {}`, `schedules: {}`) → delete key, template returns (same rule as empty `reminder:` today). Consequence stated: a duplicate key inside these blocks fails **every** tracking save until hand-fixed (same class as missing `url`). Literal commented templates (absent field): `# vars:  # optional: custom variables passed to hook actions (PR > feature > global)`, `# hooks:  # optional: per-entry actions (command or notify) per event (run after global+feature scopes)`, `# schedules:  # optional: cron schedules owned by this entry; actions are command or notify (see SPEC section 8.7)`. Constructors emit Active fields only; the completer adds these Commented templates on save.

Entry `actions:` blocks (issue #26) sit in the §4.2 registry immediately after `schedules:` at both feature and PR level, as **Dynamic** fields (opaque to the completer like `hooks:`/`schedules:`; a sequence value, so the completer's empty-block rule deletes the key and duplicate *names* — values, not keys — never fail a save). Commented template line: `# actions:  # optional: named custom actions fired by hand from the TUI/CLI (on: pr|feature; see SPEC section 8.8)`.

### 4.3 `state.yaml` schema (v1 additive in v2, daemon-owned exclusively)

```yaml
state_version: 1
generated_at: 2026-12-11T12:00:00Z        # last successful poll
poll_error: ""                            # last poll error, "" if healthy
prs:
  "https://github.com/owner/my-app/pull/7002":
    snapshot: {…GitHub fields, §5…}
    baseline: false                       # first-ever snapshot already MERGED/CLOSED (§5)
    archived: false                       # stamped every poll (D19): feature archived in that poll's tracking; prior true→now false = unarchive reseed
    waiting_since: 2026-12-10T09:00:00Z   # reminder clock origin, §7.3 lifecycle
    last_reminded_at: 2026-12-12T09:00:00Z
    last_poll_at: 2026-12-12T09:00:00Z    # last poll that successfully fetched this PR (reviewer_removed, §7.2)
    unresolved_epoch: 0                   # increments whenever unresolved count decreases (§7.2)
    cr_reviewers: ["alice"]               # reviewers recorded as CHANGES_REQUESTED while reviewDecision was CR; removed on their APPROVED (§5)
    event_values:                         # v2 D17 two-value dedup (replaces v1 fired strings; both seed on first v2 poll)
      ci_failed: {observed: "head1:ci", fired: "head1:ci"}
      # …one entry per D17 dimension (27; reminder_due excluded, keeps last_reminded_at)…
    schedules:                            # v2 per-schedule slot state, keyed by schedule name
      daily_nudge: {last_fired_slot: 2026-12-11T09:00:00Z, cron: "0 9 * * 1-5", timezone: ""}
    fired:                                  # LEGACY v1 dedup keys, event -> key (§7.2 v1): ignored by v2 detection, kept for decode compat only
      review_approved: "ankushchavan1:2026-12-11T10:22Z"
features:                                 # v2 per-feature state, keyed by feature name
  "Entity resolution":
    aggregates: {all_ci_passed: false}    # feature-event bool per event (§7.2); absent entry = seed silently (D15)
    schedules:
      morning_digest: {last_fired_slot: 2026-12-11T09:00:00Z, cron: "0 9 * * 1-5", timezone: Asia/Kolkata}
```

- **v2 additions (additive within schema v1; `StateSchema` entries required for every key above):** per-PR `event_values` stores two strings per D17 dimension, `{observed, fired}` (presence is map-key presence — `""` is a legit value; migration: absent on upgrade = seed both to current on first v2 poll, D15; v1 `fired` strings are **not** converted and are ignored). For `self_reviewed`/`team_asked`/`status_changed`, `EventValues.observed` **is** the persisted last-seen value (flag timestamp / previous derived status) — there are no separate last-seen fields. `reminder_due` is excluded from D17 (§7.2) and keeps `last_reminded_at`. Per-PR `last_poll_at` advances only on successful fetch of that PR (global `generated_at` does not advance on partial polls). Per-feature `{aggregates: {event: bool}}` is **GC'd each poll** to names present in tracking (rename orphans collected; renamed feature re-seeds); accepted limitation: feature deleted+recreated with same name (or PR untrack+retrack) *within one poll interval* keeps old state (GC runs at poll; daemon is sole state writer) — same class as §5 PR GC. Archived features: state retained, not fetched (D19); the per-PR `archived` stamp is set every poll, and unarchive reseeds (stored aggregate bools cleared on the unarchive-detecting poll before re-seed; schedule slots re-baseline, §8.7). Per entry+schedule `{last_fired_slot, cron, timezone}` (no evaluated-at watermark, §8.7) is GC'd with PR untrack / feature delete / schedule removal (absent schedule name → dropped). Old binary reading new state ignores additions. Single atomic write per poll unchanged; the poll-time snapshot (§8.6) is built from the same tracking/config decode that produced the events.

`ui.yaml` (TUI-owned, separate file): `collapsed: [{feature: "Entity resolution", repo: null}, {feature: "Entity resolution", repo: "owner/my-app"}]` — **structured entries, never `"feature/repo"` path strings**, because feature names may contain `/`.

---

### 4.4 `review.yaml` schema (issue #37, daemon-owned except snooze)

```yaml
version: 1
me: ashwin                              # my login, cached by the daemon
teams: [acme/core]                      # my teams as org/slug, cached
teams_at: 2026-12-18T09:00:00Z          # last teams read
prs:
  "https://github.com/acme/api/pull/101":
    author: bob                         # search item user.login
    repo: acme/api
    title: Add rate limit               # from search; shown when there is no snapshot
    requested_at: 2026-12-18T08:00:00Z  # first seen by the daemon
    snoozed_until: 2026-12-19T08:00:00Z # optional; set by TUI snooze only
    last_poll_at: 2026-12-18T09:30:00Z
    snapshot: {...}                     # same encoding as the state.yaml snapshot
```

- A missing or empty file is an empty state. `version` above 1 is an error.
- The daemon replaces the `prs` set on every poll (§6.1). The TUI changes only `snoozed_until`.
- A corrupt file shows as an error on the Review tab. It never fails a poll or a tracked-PR screen.
- Writers hold the file lock (§4 write rules). Readers take no lock.

## 5. GitHub data

- Access is exclusively via the owner's `gh` CLI (existing auth). The tool stores **no tokens** and implements no HTTP GitHub client of its own.
- Per poll, per repo with ≥1 tracked *open* PR: **one** GraphQL query fetching all tracked open PR numbers for that repo (up to 100 PRs/query; chunked beyond).
- Merged/closed PRs are **not** re-fetched every poll. Fetch rule per tracked PR: fetch if it has **no snapshot yet** or its snapshot `state == OPEN`. The poll on which GitHub reports it merged/closed records the terminal snapshot, fires the terminal event, and stops fetching it. **Baseline rule:** a PR whose *first-ever* snapshot (no prior snapshot existed) is already MERGED/CLOSED records a silent baseline — no `pr_merged`/`pr_closed` event (the owner pasted a finished PR; nothing "happened"). Re-adding a merged PR URL is allowed; it renders as merged and is not polled.
- **Garbage collection:** each poll, the daemon prunes `state.yaml` PR entries whose URLs are no longer in `tracking.yaml`. Untrack-then-retrack therefore starts with a clean snapshot, `waiting_since`, and fired-keys (first snapshot after re-track follows the baseline rule above if terminal; if still open, events fire normally from the new baseline).
- **Merged auto-removal (`on_merged: remove`, §4.2):** the poll returns every tracked PR whose post-poll snapshot is `MERGED` in a `remove` feature (archived features excluded) as removal candidates; `PollOnce` never writes `tracking.yaml`. After the daemon runs that poll's hook snapshot **without error**, it deletes each candidate entry (store lock + atomic write, siblings renumbered) and logs it; the removal re-checks feature name, `on_merged: remove`, and non-archived against the freshest tracking content inside the mutation, so owner edits made while hooks ran win. When hooks were skipped (shutdown) or any hook failed, removal defers to the next poll (candidates recompute; the failed hooks never rerun — dedup is spent — but the window lets the owner intervene). A failed removal is daemon-logged and retried next poll. `feature_completed` still fires on the merge poll itself, computed before removal.
- Fields per PR: `number, title, url, state, isDraft, mergeable, reviewDecision, headRefOid, baseRefName, baseRefOid` (a **direct scalar field on PullRequest**, like `headRefOid` — there is no `baseRef { oid }` sub-selection to write; `baseRef` is a Ref whose oid lives under `target`), `headRefName, updatedAt, additions, deletions, changedFiles`, plus connections:
  - `statusCheckRollup.contexts` — a paginated connection of a **union**: `CheckRun {name, status, conclusion, completedAt, startedAt}` (`startedAt` added in v2, B3 — needed for a sane `ci_pending` value, §7.2) or legacy `StatusContext {context, state, createdAt}` (no `startedAt`; internal value stays zero). Normalise both into internal checks `{name, category, completedAt, startedAt}` per the mapping below; a StatusContext's `createdAt` maps into the internal `completedAt` (it has no `completedAt` of its own — §7.2 `ci_passed` dedup needs the mapped value). A null `statusCheckRollup` (0-check commits) normalises to an **empty check list**, never an error.
  - `latestReviews` (connection) `{author {login, __typename} (nullable — deleted users have null author; bots appear as normal logins; `__typename` lands in the snapshot as `authorKind`, v2 B3), state, submittedAt, commitOid}`
  - `reviewRequests` (connection) `{requestedReviewer}` — a **union of User `{login}` or Team `{slug}`**; both kinds are preserved distinctly (needed by §11 re-request).
  - **Reviewer identity + latest-review tie-break (v2, §7.2):** identity = `kind:lower(login|slug)` (kind/login/slug lowercased; `authorKind` + login from `latestReviews`, request kind from the union), sets sorted by identity string. Latest-review selection and `{{reviewer}}` derivation order by `submittedAt` **descending**, then identity **ascending**; missing/zero `submittedAt` sorts **last**; if still tied, state order `APPROVED < CHANGES_REQUESTED < COMMENTED < DISMISSED < PENDING` (earlier wins). One helper feeds reviewer selection and `{{reviewer}}`. Zero `startedAt`/`authorKind` marshal omitted (pre-v2 snapshots decode cleanly).
  - `reviewThreads` (connection) `{isResolved}` — only the count of unresolved is retained.
- **Pagination:** every connection above is fetched with `first: 100` and followed via `pageInfo {hasNextPage, endCursor}` until exhausted (hard cap 100 pages per connection per PR per poll — exceeding it records a `poll_error` warning, never a silent truncation). This applies to the rollup contexts as well; >100 checks on one commit must not read as "all green".
- Parse/derivation rules (all in `engine`, unit-tested). CI is categorised per check first:
  - CheckRun → **green** if `status == COMPLETED` and conclusion ∈ {`SUCCESS`, `SKIPPED`, `NEUTRAL`}; **failed** if conclusion ∈ {`FAILURE`, `TIMED_OUT`, `CANCELLED`, `STARTUP_FAILURE`, `STALE`} (cancelled-as-failed is deliberate, §18); **pending** otherwise (`QUEUED`/`IN_PROGRESS`/`WAITING`/`REQUESTED` statuses, or conclusion `ACTION_REQUIRED` — needs a human approval before it can run, so it blocks green but is not a failure).
  - StatusContext → **green** if `state == SUCCESS`; **failed** if `state` ∈ {`FAILURE`, `ERROR`}; **pending** if ∈ {`PENDING`, `EXPECTED`}.
  - **CI green:** ≥1 check and every check green. **CI failed:** any check failed. **CI pending:** any check pending and none failed, **or zero checks when the repo has `require_ci: true`** (§4.1) and the later of the head commit time and the PR creation time is under 10 minutes old (checks may not have started yet). **CI no_ci:** zero checks on a `require_ci: true` repo after that grace period (no workflow runs for this PR, e.g. a stacked base branch) — green-equivalent for *awaiting/ready* derivation and the §12 merge preflight, but never fires `ci_passed`. **CI none:** zero checks and `require_ci: false` — counts as green-equivalent for *awaiting/ready* derivation and for the §12 merge preflight (but any check that *does* exist and fails still fails CI). CI-none is **not** CI green for event purposes: it never fires `ci_passed` (§7.2); only a transition into actual green (≥1 check, all green) does. (If checks later appear and pass, that `none → green` transition does fire.)
  - **Changes requested (effective):** `reviewDecision == CHANGES_REQUESTED` is authoritative for the primary status (§7.1) — *except* the re-requested bypass below. `latestReviews` alone never clears or sets this status: a later COMMENTED review by the same person does not clear a CHANGES_REQUESTED decision (§18). The bypass covers one case — owner fixed feedback and pressed re-request (`r`), so the CR reviewer is pending again — and is defined over a **persisted reviewer set**, because `latestReviews` forgets: the engine maintains `cr_reviewers` per PR in `state.yaml` (§4.3): add any reviewer whose latest review is CHANGES_REQUESTED (while decision is CR); remove a reviewer only when their latest review becomes APPROVED. **Bypass condition:** `reviewDecision == CHANGES_REQUESTED` **AND** the CR set (current latest-CR reviewers ∪ persisted `cr_reviewers`) is **non-empty** AND **every** member of that set is currently in `reviewRequests`. The non-empty requirement is load-bearing: "all zero members are re-requested" is vacuously true and must never bypass — e.g. Alice CRs, then COMMENTEDs (her latest is no longer CR), owner has *not* re-requested: persisted set = {Alice}, Alice ∉ reviewRequests → no bypass, status stays `changes_requested` (§7.1 row 6). Only a genuine re-request of every recorded CR reviewer bypasses (→ `awaiting_review` with the re-review badge).
  - **Approved:** `reviewDecision == APPROVED` (GitHub's own rollup), used as-is.
  - **Unresolved threads:** count of `reviewThreads` with `isResolved == false`.
  - **Conflicting:** `mergeable == CONFLICTING`. (`UNKNOWN` mergeable = treat as pending, recheck next poll.)
- `gh` failure handling: record `poll_error` in `state.yaml` (with timestamp), keep serving last snapshot, double the poll interval per consecutive failure up to 15 min, reset on success. The tool must never crash because `gh` is missing/broken; `pr-manager doctor` (§10) diagnoses it.

---

## 6. Daemon

- `pr-manager daemon run` — foreground poll loop (used by launchd and by hand). On startup it writes `<config-dir>/daemon.pid`; removes it on clean exit. A second `daemon run` while the recorded PID is alive exits with a clear error naming the holder PID (single-instance).
- Signal handling: `SIGTERM`/`SIGINT` — finish current poll write atomically, exit 0. `SIGUSR1` — trigger an immediate poll now (queued if a poll is already running; never concurrent with itself). The triggering writer does **not** wait: the poll is asynchronous, so a script doing `pr-manager pr approve … && pr-manager pr show` may still read pre-poll state — callers needing freshness must poll `pr show` until `generated_at` advances past their write (timeout caller-side). CLI/TUI GitHub writes send `SIGUSR1` best-effort (§3).
- `pr-manager daemon install` — writes `~/Library/LaunchAgents/com.pr-manager.daemon.plist` (`RunAtLoad`, `KeepAlive`, logs to `~/.config/pr-manager/daemon.log`), loads it via `launchctl bootstrap`. Idempotent; reinstall replaces. **PATH:** launchd agents inherit a minimal `PATH` (`/usr/bin:/bin:/usr/sbin:/sbin`) in which `gh`, `terminal-notifier`, and `orca` (typically under `/opt/homebrew/bin` or `/usr/local/bin`) **do not exist** — a daemon installed naively polls nothing forever. `install` therefore captures the *installing shell's* `PATH`, appends the standard fallbacks (`/opt/homebrew/bin`, `/usr/local/bin`) deduplicated, and writes the result as the plist's `EnvironmentVariables.PATH`. An explicit `environment: {PATH: "…"}` block in `config.yaml` overrides the captured value verbatim.
- `pr-manager daemon uninstall` — unloads and removes the plist.
- `pr-manager daemon status` — launchd loaded?, PID (from `daemon.pid`), plist `PATH`, last poll time, last error, consecutive failures, next poll in, and (v2) `next_schedule`: the soonest upcoming schedule slot across all entries (`{name, scope, feature, pr_url, next_due}`; **absent** when no schedule can fire). `--json` supported.
- `pr-manager daemon restart` — `launchctl kickstart -k`.
- **Log rotation:** at startup, if `daemon.log` exceeds 10 MB it is renamed to `daemon.log.1` (older generations shifted/deleted, max 3 kept) before opening the new one. launchd itself never rotates; startup-time rotation bounds growth without in-flight file surgery.
- `pr-manager doctor` (§10.2) verifies the **launchd environment**, not just the interactive shell: it reads the installed plist's `EnvironmentVariables.PATH` and checks that the directory containing the `gh` resolved from the *current* shell's PATH is present in it; absence is a doctor failure naming the fix (`pr-manager daemon install` again).
- The TUI does **not** require the daemon: with no daemon, `state.yaml` simply goes stale and §9.3 staleness warning applies. `pr-manager` (TUI) offers `D` key / `daemon install` hint in that case but never auto-installs launchd entries silently.

---

### 6.1 Review discovery (issue #37)

Runs once per poll cycle, after the poll's state write and before hooks. It runs only when config and tracking load.

1. **Repos in scope:** the `owner/repo` of every PR in a non-archived feature in `tracking.yaml`, compared case-insensitively. With no such repo, no `gh` call is made and stored requests are cleared.
2. **Me:** `gh api user`, `login`. Cached in `review.yaml`; read again only when empty.
3. **Teams:** `gh api user/teams --paginate`, as `org/slug`. Re-read when `teams_at` is older than 1 hour. This needs the `read:org` scope. Without it the cached teams are kept, the daemon logs one line per refresh, and direct requests are still found.
4. **Searches** (REST `search/issues`, 100 per page, at most 3 pages; a partial list is an error). The login is used, not `@me`:
   - `is:pr is:open draft:false archived:false -author:<me> review-requested:<me>`
   - one per team: `is:pr is:open draft:false archived:false -author:<me> team-review-requested:<org>/<slug>`
5. **Filter:** drop hits whose repo is out of scope, and hits authored by me.
6. **Answered requests:** after the snapshot fetch (`fetch_prs`, per repo), drop a hit whose snapshot has a review by me and no open request for me. A team-only request does not count as open for me. A hit with no snapshot this poll is kept.
7. **Snapshot failure:** a repo whose fetch fails keeps its previous snapshot and logs one line.
8. **Merge** (one locked write). The result is exactly the kept hits:
   - An existing entry keeps `requested_at` and `snoozed_until`, and gets a fresh snapshot.
   - A new entry gets `requested_at` = now and no snooze. It fires `review_requested` (§7.5).
   - An entry absent from the result is removed. A later re-request is a new entry: it fires again and its snooze is cleared.
9. **Any identity or search error** leaves `review.yaml` unchanged and logs one line.

The first poll after this version fires `review_requested` for every request that already exists.

## 7. Engine: status, events, reminders

### 7.1 Derived per-PR status (precedence order, first match wins)

| # | Status | Condition |
|---|---|---|
| 1 | `merged` | state = MERGED |
| 2 | `closed` | state = CLOSED (unmerged) |
| 3 | `draft` | isDraft |
| 4 | `conflict` | mergeable = CONFLICTING |
| 5 | `ci_failed` | any check failed (§5) |
| 6 | `changes_requested` | *effective* changes-requested (§5): `reviewDecision == CHANGES_REQUESTED` and **not** all latest-CHANGES_REQUESTED reviewers currently re-requested. If they have been re-requested (`r`), this row is skipped and the PR falls through to `awaiting_review` with a `changes requested — awaiting re-review` badge, instead of being stuck here until the reviewer acts |
| 7 | `ci_pending` | CI pending (incl. zero-check PRs on `require_ci` repos) |
| 8 | `ready_to_merge` | reviewDecision = APPROVED, CI green (or none, §5), no conflict, zero unresolved threads, not stack-blocked, not draft |
| 9 | `approved` | reviewDecision = APPROVED (Ready condition above not met, e.g. stack-blocked or threads open). **Approved outranks `awaiting_review`:** remaining optional review *requests* do not demote an approved PR |
| 10 | `awaiting_review` | reviewRequests non-empty, or (team_asked_at set and not approved) |
| 11 | `pending_team_ask` | `self_reviewed_at` set, reviewRequests empty, and `team_asked_at` unset — i.e. "self-review done, yours to ask the team". Rows 1–10 still win (e.g. a fresh push shows `ci_pending` until CI settles). Unresolved threads and reviewer comments arriving during self-review do **not** suppress this row or return the PR to row 12; the threads badge carries "you owe a reply" |
| 12 | `self_review` | none of the above and `self_reviewed_at` unset — i.e. "yours to look at" |

The `ready_to_merge` **event** (§7.2) fires on transition into status 8. An approved, green, stack-clear PR with unresolved threads sits at status 9 with the thread badge until they clear.

Badges independent of primary status (shown alongside): unresolved-thread count (>0), `blocked-by-stack #<lowest blocking PR number>`, `snoozed until <time>`, `self-reviewed`, `team-asked <age>`, `waiting <age>`.

`pending_team_ask` is derived, never stored (the only persisted status string is the `status_changed` observed value): additive within schema v1, no migration. Strict consumers enumerating the former eleven values must accept the twelfth. An old binary reading a `pending_team_ask` observed value fires one honest transition back on its next poll. On upgrade from a build that stored a `status_changed` observed=`self_review`, each PR newly reaching row 11 fires one `status_changed` (`self_review` → `pending_team_ask`) on the first poll — silent thereafter; where no stored value exists (new PR, v1→v2 first poll) the §7.2 seeding applies and nothing fires.

### 7.2 Events (daemon-detected transitions only) — v2 catalog

**Dedup is D17 two-value for every dimension event** (promoted from SPEC-HOOKS-V2 D15–D17/D25): per PR per event, state stores `observed` (dimension value last poll) and `fired` (dimension value at last fire) in `event_values` (§4.3). Each poll: compute `cur`; **fire iff condition(`observed`→`cur`) holds AND `cur` ≠ `fired`**. Post-poll update, in order: (1) if fired, `fired = cur`; (2) if condition does **not** hold this poll (qualifying state exited, incl. silent-on-loss for gain-only set events), `fired = cur` silently; (3) `observed = cur` **every poll**. The reset in (2) is what makes oscillation refire (draft→ready→draft same head, conflict→clear→conflict, blocker A→B, pending on new head). **Seed-silently (D15):** when no stored value exists (new PR, v1→v2 first poll), both fields seed to current and nothing fires — for **all** events incl. the pre-v2 events (a newly tracked already-CI-failing PR does not fire `ci_failed` until a later transition into failed). `pr_added` is the only first-poll event. Accepted loss: a transition landing between the last v1 poll and first v2 poll is seeded away — one legitimate fire per affected event, one time. Migration from v1 `fired` strings: ignored, both fields seed on first v2 poll. **`reminder_due` is excluded from D17**: time-based, no dimension value, keeps its `last_reminded_at` throttle (§7.3). After firing (success or failure), state advances that poll — a failed hook is logged, *not* retried next poll (no silent double-send; owner can re-run via `hooks test --execute`).

**Coalescing (D16):** multi-actor events coalesce per poll — one event per PR; context carries the reviewer *set*; dedup by sorted set. Two comments by one author between polls = one event (documented loss). **Endpoint invisibility (all review events):** `latestReviews` is latest-per-author, so approve→comment→approve within one poll interval is invisible — documented for every review event, not just `reviewer_removed`. **Terminal poll (D25):** a poll where a PR merges/closes fires changed dimension events (draft/CI/review/title…) alongside the terminal event; OPEN-guarded events (`new_commits`, `ready_for_review`, `became_stack_blocked`) do not fire on a terminal poll. Baseline rule (§5) still suppresses terminal events for a first-ever MERGED/CLOSED snapshot.

The catalog is **27 D17 PR dimensions + `reminder_due` = 28 PR events, plus 9 feature events** (below). `schedule_due` is a schedule pseudo-event (§8.7), not bindable to any hook.

**Existing PR events (conditions unchanged from v1; dedup key material now feeds the D17 `cur` value):**

| Event | Fires when (condition `observed`→`cur`) | `cur` value material |
|---|---|---|
| `review_approved` | latest reviews gain an approver vs `observed` | approving reviewer(s) + latest approval `submittedAt` |
| `review_changes_requested` | a reviewer whose latest review becomes CHANGES_REQUESTED (gains member) | reviewer + that review's `submittedAt` + `commitOid` |
| `new_unresolved_comment` | unresolved-thread count increases vs `observed` | headOid + count + `unresolved_epoch`; the epoch increments every poll where count *decreases* (§4.3), so 1→2→1→2 on one head fires again instead of colliding with the first `oid:2` |
| `ci_passed` | CI category transitions into **actual green** (≥1 check, all green) from any non-green — pending, failed (a re-run of a flaky job on the same headOid fires), or none. CI-**none** itself never fires (§5) | headOid + latest check `completedAt` (StatusContext `createdAt` mapped in, §5) |
| `ci_failed` | failing-check **set gains a new member** vs `observed` on this head, or transitions non-failed→failed | headOid + sorted failing check names (with the gain-condition, `A` then `A+B` both fire) |
| `pr_conflicted` | mergeable becomes CONFLICTING | headOid + baseRefOid (main advancing changes baseRefOid, so conflict→clear→conflict again refires) |
| `pr_merged` | state becomes MERGED (terminal) | terminal, fires once ever per tracking entry |
| `pr_closed` | state becomes CLOSED unmerged (terminal) | terminal, fires once |
| `ready_to_merge` | Ready condition (§7.1 row 8) becomes true | headOid |
| `stack_unblocked` | was stack-blocked in `observed`, is not now (lower PR merged, closed, or untracked), while still open | headOid + blocking-PR number removed |
| `reminder_due` | §7.3 | n/a — throttled by `last_reminded_at` (excluded from D17) |

**New PR events (SPEC-HOOKS-V2 §5.2, verbatim conditions/values):**


All fire under D15 (absent stored values seed) + D16 (coalesce) + D17 (two stored values per
event, `observed` + `fired`; fire = condition(`observed`→`cur`) ∧ `cur` ≠ `fired`; silent reset of `fired` when condition exits).
Identity normalization (all reviewer sets): identity = `kind + ":" + login-or-slug`, kind/login/slug
lowercased (GitHub logins are case-insensitive; API returns canonical case). Sets are sorted by identity string.
Latest-review selection and `{{reviewer}}` derivation tie-break (deterministic): order by
`submittedAt` **descending**, then identity **ascending**; missing/zero `submittedAt` sorts **last**
(pending reviews have zero time and never outrank a submitted review); if still tied, state order
`APPROVED < CHANGES_REQUESTED < COMMENTED < DISMISSED < PENDING` (earlier wins). Same order feeds
feature fan-out `{{reviewer}}` (§7.2 feature events) and review-event actor selection.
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
| `reviewer_removed` | identity present last poll, absent now, **and** no review by that login with submittedAt after this PR's stored `last_poll_at` (per-PR, §4.3 — global `generated_at` does not advance on partial polls); request→review→remove between polls is indistinguishable (documented invisibility window; request+remove within one poll interval is invisible); team-request limitation: suppression compares the team slug to review author logins and therefore never suppresses for team requests (the snapshot has no team membership) | identity set |
| `threads_resolved` | unresolved count >0→0 | count |
| `conflict_resolved` | `mergeable` CONFLICTING→MERGEABLE (not UNKNOWN) | mergeable |
| `became_stack_blocked` | stack-blocked false→true (tracking-caused counts, D22) | blocker number |
| `ci_pending` | CI category enters pending (from green/failed/none) | headOid + latest `startedAt` among pending checks, falling back to latest `completedAt` when no pending check carries a `startedAt` (StatusContexts, pre-B3 snapshots) |
| `title_changed` | `title` differs | title |
| `base_retargeted` | `baseRefName` differs | baseRefName |
| `self_reviewed` / `team_asked` | flag timestamp differs from persisted last-seen — `EventValues.observed` IS that last-seen value (poll-detected; CLI never fires hooks directly) | timestamp |
| `status_changed` | derived status differs from persisted previous status — `EventValues.observed` IS that previous status (D23) | status |

Snapshot addition (shipped, B3): `Check.startedAt` (GraphQL `startedAt`, §5) — a StatusContext has no `startedAt` and leaves it zero, which is exactly the `ci_pending` fallback case in the table above. Query golden tests pin the field.

Deferred by name (need new snapshot fields, not v1): thread *replies* (only root count kept —
`received_comment` replies inside open threads fire nothing; needs per-thread
comment-count/updatedAt), comment bodies/authors, per-check completion events, force-push
detection, PR body edits, `pr_reopened` (D18).


**Feature events (SPEC-HOOKS-V2 §5.3):**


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


**Poll order (normative v2 replacement for the v1 ordering paragraph):** per PR in tracking order, PR events in this order — `pr_added`, terminal (`pr_merged`, `pr_closed`), `draft_entered`, `ready_for_review`, `new_commits`, `pr_conflicted`, `conflict_resolved`, `ci_failed`, `ci_pending`, `ci_passed`, `review_approved`, `review_changes_requested`, `review_commented`, `review_dismissed`, `reviewer_requested`, `reviewer_removed`, `new_unresolved_comment`, `threads_resolved`, `became_stack_blocked`, `stack_unblocked`, `ready_to_merge`, `title_changed`, `base_retargeted`, `self_reviewed`, `team_asked`, `reminder_due`, `status_changed` **last**. Then feature aggregates (in §7.2 feature-table order), then schedules (§8.7). `review_requested` is not in this order; it fires after the poll's events (§7.5). This order is pinned by a sync test (`config.KnownEvents` == engine constants == this list). `ready_to_merge` is evaluated after all PR snapshots and stack positions are recomputed for that poll. Hook failures never block other events in the same poll. `reminder_due` ordering vs others unchanged in effect (snooze suppresses only it; schedules ignore snooze — §8.7). Tracking-caused flips fire anyway (D22: untrack the red PR → `all_ci_passed` fires; same for stack events caused by tracking edits). Deferred by name (need new snapshot fields, not v2): thread *replies* (only root count kept), comment bodies/authors, per-check completion events, force-push detection, PR body edits, `pr_reopened` (terminal PRs are never refetched, §5 — invisible by construction).

### 7.3 Reminder logic

The clock is a small explicit lifecycle over `waiting_since` in `state.yaml` — **not** a restatement of primary status, because transient states (a 5-minute `ci_pending` after a rebase) must not restart a 48 h timer.

- **Clock starts** (`waiting_since` unset → set to now) when *all* of: PR open and not draft; not approved (`reviewDecision != APPROVED`); review is actually requested from someone (`reviewRequests` non-empty, users or teams) **or** `team_asked_at` is set; and the owner has *entered the ask-team phase*, defined as `self_reviewed_at` set **or** `team_asked_at` set. The owner's flow is self-review *first*, so CODEOWNERS auto-requests on PR-open do not start the clock before the owner has looked — the tool never nags about a PR the owner hasn't reached yet. (There is no "waiting_since exists" condition; the clock-start predicate is purely the conditions above.)
- **Clock resets to now** (and `last_reminded_at` clears) when the owner sets `team_asked_at` — manually marking "asked/re-asked" restarts the timeout from that moment, including after a re-request following changes-requested (§5 effective-changes-requested fall-through re-enters this lifecycle).
- **Clock is preserved across:** transient `ci_pending`/`ci_failed` primary status (underlying review-requests still stand), a `pending_team_ask` primary status (reviewer responded and requests cleared while `team_asked_at` is still unset: the clock neither runs nor clears, and no reminder fires — pressing `T` resets it per the rule above), and **snooze** — snoozing suppresses *firing* only; the clock keeps running, so when snooze expires past the timeout the reminder fires on the next poll. Snooze never erases elapsed waiting time.
- **Clock clears** (`waiting_since` unset) only on: approved/ready (`reviewDecision == APPROVED`), *effective* changes-requested (§5 — the ball is back with the owner), entering draft, merged, or closed. On clearing, a later re-entry starts a fresh clock.
- `reminder_due` fires when the clock is running, `now - waiting_since >= timeout` (PR > feature > config, §4.1), the PR is not snoozed, and (`last_reminded_at` unset or `now - last_reminded_at >= repeat`). On fire: update `last_reminded_at = now` *before* running commands (a crash mid-hook cannot double-fire within the repeat window).
- Each poll evaluates reminder conditions against the *current* snapshot, so a PR approved minutes ago never receives a stale reminder. Other events still fire during snooze; only `reminder_due` is suppressed.

### 7.4 Rollups

- Repo row: worst primary status among its PRs by precedence reversed (merged/closed are neutral-terminal, displayed as counts, never "worst"), plus counts per status.
- Feature row: same over all its PRs, plus `n/m merged` progress. A feature with ≥1 PR and zero open PRs is **Done** (auto-derived display state; §9.2). Archived features are hidden from the default tree regardless.
- By precedence, `pending_team_ask` (row 11) is the worst status over `self_review` (row 12): asking the team is the owner's next move, ahead of a sibling still awaiting self-review.

---

### 7.5 Review requests: `review_requested` (issue #37)

- Fires once when a request appears in `review.yaml` (§6.1 step 8). Context: `event`, `pr_url`, `pr_number`, `title`, `repo`. There is no `author` placeholder in this version.
- **Global hooks only**, under `hooks:` in `config.yaml`. Feature scope and PR scope are refused (`review_requested is global-only (config.yaml hooks)`), in `add-hook`, `defaults:` and `tracking.yaml`.
- Snooze does not stop or re-fire the event.
- Hook failures do not block other events in the cycle.
- Global default schedules for review PRs are not in this version.

## 8. Hooks (owner-defined event actions)

### 8.1 Configuration

```yaml
hooks:
  review_changes_requested:
    - notify: {body: "#{{pr_number}} changes requested by {{reviewer}}"}   # title absent = "pr-manager"
    - command: "terminal-notifier -title \"$PR_MANAGER_PR_NUMBER changes requested\" -message \"$PR_MANAGER_REVIEWER requested changes on $PR_MANAGER_TITLE\" -open $PR_MANAGER_PR_URL"
    - command: "\"$PR_MANAGER_CONFIG_DIR/notify.sh\" changes-requested"   # owner's own scripts welcome
      timeout_seconds: 60
  reminder_due:
    - command: "orca slack post '#team' --message \"Friendly ping: $PR_MANAGER_PR_URL waiting on $PR_MANAGER_REVIEWERS for $PR_MANAGER_WAITING_HOURS hours\""
  ci_failed:
    - command: "terminal-notifier -title \"CI failed $PR_MANAGER_PR_NUMBER\" -message \"$PR_MANAGER_FAILING_CHECKS\""
```

- Shipped `config.yaml` (from `pr-manager config init`) contains **all hooks commented out** except examples in comments. Default behaviour with zero hooks configured: daemon still detects events, updates state, and logs `event-detected (no hooks configured)` lines — visible in `pr-manager hooks log`, so behaviour is never mysterious.
- **v2 scopes:** this block is the **global** scope. Global `hooks:` may bind feature events (D21, §8.6) and, per D4, a global hook may use feature/PR vars (resolved from the event context at run time). Per-entry `hooks:` live in `tracking.yaml` (§4.2 allowed-keys table; PR entries bind PR events only, `schedule_due` binds nowhere).
- **Action kinds (registry): `command` | `notify`, exactly one per list item.** Kind-specific fields nest under the kind key; per-run fields are siblings. No generic `action:` wrapper level. Item keys: command = `command`, `timeout_seconds?`, `mode?` (feature hooks only); notify = `notify {title?, body}`, `timeout_seconds` **forbidden**, `mode?` (feature hooks only). Both/neither kind is invalid (validate §8.6 + snapshot guard).
- Multiple actions per event run sequentially in list order. Each is independent: failure/timeout of one is logged and the next still runs.

### 8.2 Context: placeholders and environment

Placeholders (substituted in the command string **only as bare, unquoted tokens**):

`{{event}} {{pr_url}} {{pr_number}} {{title}} {{repo}} {{feature}} {{reviewer}}` (actor for review events; empty otherwise) `{{reviewers}}` (comma-joined pending reviewers, users and teams) `{{failing_checks}}` `{{unresolved_count}} {{waiting}}` (whole hours waiting, reminder events) `{{status}}` (derived primary status) `{{stack_position}} {{blocked_by}}` (PR number or empty) `{{config_dir}}` `{{author}}` (PR author; Review-tab rows only, env `PR_MANAGER_AUTHOR`, empty otherwise).

**Quoting rule (normative, injection-critical):** a placeholder is replaced by its value wrapped as a single shell-escaped token (`'value'` with embedded `'` escaped as `'\''`). This is only safe if the placeholder stands *bare* in the command (`-open {{pr_url}}`, `--flag={{title}}`, `{{config_dir}}/notify.sh` all work — shell word concatenation handles the quoting). A placeholder **anywhere inside single or double quotes** (`'{{title}}'`, `"{{title}}"`, and equally `"Hello {{title}}"` / `'branch: {{title}}'` — adjacency to the quote char is not the test) is *rejected at config validation*: the escaping would close the owner's quote and re-expose the (possibly text-prefixed) value to command substitution (a title like `x' $(id)` would execute). Validation therefore runs a small shell quote-state scanner over the command (states: unquoted / single-quoted / double-quoted; backslash escapes the next character in unquoted and double-quoted states, is literal in single-quoted state) and errors on any placeholder token encountered while not unquoted. Inside your own quoted strings, use the environment variables instead — `"$PR_MANAGER_TITLE"` inside double quotes is safe because the shell, not string substitution, expands it. `config validate` (§10) and daemon startup both enforce this; the error names the offending command.

Environment variables mirror placeholders: `PR_MANAGER_EVENT`, `PR_MANAGER_PR_URL`, `PR_MANAGER_PR_NUMBER`, `PR_MANAGER_TITLE`, `PR_MANAGER_REPO`, `PR_MANAGER_FEATURE`, `PR_MANAGER_REVIEWER`, `PR_MANAGER_REVIEWERS`, `PR_MANAGER_FAILING_CHECKS`, `PR_MANAGER_UNRESOLVED_COUNT`, `PR_MANAGER_WAITING_HOURS`, `PR_MANAGER_STATUS`, `PR_MANAGER_STACK_POSITION`, `PR_MANAGER_BLOCKED_BY`, plus `PR_MANAGER_CONFIG_DIR`.

Additional v2 placeholders (additive; promoted from SPEC-HOOKS-V2 §7): `{{schedule_name}}` (empty outside schedules), `{{feature_pr_count}}` (all tracked PRs in feature), `{{feature_open_count}}` (`state == OPEN`, universe B), `{{feature_merged_count}}`, `{{prs}}` (comma-joined universe-A URLs, tracking order), `{{from_status}}`/`{{to_status}}` (`status_changed` only, else empty). Env mirrors added: `PR_MANAGER_SCHEDULE_NAME`, `PR_MANAGER_FEATURE_*_COUNT`, `PR_MANAGER_PRS`, `PR_MANAGER_FROM_STATUS`, `PR_MANAGER_TO_STATUS`, plus `PR_MANAGER_VAR_*`. `{{scope}}` has **no placeholder — env only** (`PR_MANAGER_SCOPE` = `global|feature|pr|keybinding|none`). Feature counts/`{{prs}}` are stamped unconditionally (PR-event contexts too).

**Notify plain render (belongs here):** `notify` title/body are *not* shell text - no `ScanCommand`, no shell escaping, no heredoc rules. A dedicated plain scanner (never the shell quote/heredoc scanners, §8.6): scan left-to-right; `\` is a literal char (no escape semantics - a `{{` after `\` still opens a token); `{{` opens, the next `}}` closes (no close = validation error); inner text `TrimSpace`d (empty inner = error); `vars.<key>` inner must pass `IsValidVarKey` (`{{vars.}}`/`{{vars.a.b}}` = error); any other inner must be a known fixed placeholder (unknown = error). Literal text outside tokens - quotes, `$`, `$PR_MANAGER_*`, single `{`, stray `}}` - copies verbatim; quoted placeholders are allowed (they are text). `RenderPlain`/`RenderPlainPair` substitute **raw unescaped** values. Runtime parity: a hand-edited unknown fixed placeholder that passed strict decode returns the render error - **no log record, nothing executes** (`hooks test` exit 2). Unset-var/empty-body rules for notify: §8.6.

**Vars rendering (D13, §8.6):** var values render from their `yaml.Node` verbatim (preserves `007`, `1.0`, dates): scalar → node string value; sequence → comma-joined rendered elements (null element → empty element, producing consecutive commas; nested maps → compact JSON element); mapping → compact JSON with keys in **file order**; null → empty. A referenced var **unset in the resolved set skips that command run** (never renders empty — `rm -rf {{vars.repo_path}}/build` with unset var must never execute; set-but-empty `""`/`null` renders empty on purpose). See §8.6 for extraction/skip logging.

Unknown placeholder in a command — or in notify text, via the plain grammar above — is a config validation error at load (`pr-manager config validate`, and daemon refuses to start), never a silently-broken action at fire time.

### 8.3 Execution

- Via `sh -c <rendered>` with the owner's full user privileges — **by design**: hooks are owner code, and `config.yaml` is therefore trusted code (same trust class as shell rc files). Stated plainly in `config init` output and §14.
- Working directory: config dir. `stdin`: closed. Per-command timeout from hook or `hook_defaults` (default 30s, **command kind only** - never applies to notify, §8.6 pin); on timeout the process group is killed, logged as `timeout`.
- **Notify kind: executed directly, no `sh -c`** (§8.6 timeout pin: snapshot `TimeoutSeconds = 0`). macOS: prefers the bundled `pr-manager-notify.app` helper (own bundle icon, built by `scripts/build-notify-app.sh` from `notifyapp/`; lookup: `PR_MANAGER_NOTIFY_HELPER` env executable, else `<exe-dir>/pr-manager-notify.app/Contents/MacOS/pr-manager-notify`, else osascript fallback - argv exactly `[<helper>]` with text only in env, bundle registered once via `lsregister -f`) - falling back to argv exactly `[osascript -e <const>]` with the constant script `display notification (system attribute "PR_MANAGER_NOTIFY_BODY") with title (system attribute "PR_MANAGER_NOTIFY_TITLE")`; user text travels **only** in child env `PR_MANAGER_NOTIFY_TITLE`/`PR_MANAGER_NOTIFY_BODY` (appended after scope env, never in argv/script). Helper notes: bundle must live in a stable folder (e.g. `~/Applications/`, beside the binary) - temp-dir copies are translocated and authorization silently fails; first run needs the user to allow notifications for pr-manager in System Settings (owner-verified 2026-12-12: icon correct, banner style). Linux: argv exactly `[notify-send -a pr-manager <title> <body>]` (a title/body starting with `-` may misparse in some versions - documented limitation, no `--`). Other GOOS: `notify unsupported on <GOOS>` error record (unreachable in today's unix-only binary). Missing tool: `notify: osascript not found in PATH` / `notify-send not found in PATH`, exit `-1` record, siblings still run, daemon never crashes. Real exec mirrors the command path (own process group `Setpgid`, kill group on ctx done - not `exec.CommandContext` alone). **Internal 10s safety cap** (caller child ctx honoured by the seam/`ExecNotify`) is not a user timeout: cap-kill -> `Error: notify timed out after 10s`; parent cancel -> `notify aborted: context canceled`; exit `-1` both, `timed_out` always `false` for notify, stdout/stderr tails always `""`. Non-zero notifier exit records the code with `Error` unset. Persistence (banner vs alert) is decided by the OS/System Settings - not guaranteed by code (SPEC-ACTIONS A10; on-device owner check pending).
- **Poll-time snapshot (v2, §8.6):** the daemon executes the immutable run snapshot `PollOnce` resolved for that poll (scope, kind + payload, timeout, resolved vars, context) **without reloading config** — a mid-poll tracking/config edit cannot change what fires for already-spent events (at-most-once). The no-hooks synthesised record is written **only when no scope had actions** for that event+PR/feature, tagged `scope: none` (§8.6).
- **No built-in confirmation for event hooks** — the owner configured them to fire unattended. Manual (keypress/CLI) actions that write to GitHub have their own safeguards (§12); hooks fired by `hooks test --execute` print the rendered command and require `--execute` (dry-run is the default).

### 8.4 `hooks test`

`pr-manager hooks test <event> (--pr <PRREF> | --feature <name>) [--repo <owner/repo>] [--scope global|feature|pr|all] [--execute]` — `--pr` builds context from the PR's current snapshot (or, if never polled, an explicitly degraded context with empty GitHub fields listed in output; vars G+F+P, global+feature+pr scopes) and renders every command for the event; `--feature` is the pure feature context (no PR, PR placeholders empty, vars G+F) and is required for feature events; `--pr` and `--feature` together exit 2; `--scope` (default `all`) limits the run to one scope. Without `--execute`: prints only, runs nothing, exit 0. With `--execute`: runs them exactly as the daemon would (logged to `actions.log` with `via: hooks-test`). Whole-test failure (render error other than unset-var, exit 2) fires only on a non-unset render error; `--execute` exit 2 iff any result carries `Error` (notify spawn failures included).

**Schedule form (v2/D5):** `pr-manager hooks test schedule <name> (--pr <PRREF> | --feature <name>) [--repo <owner/repo>] [--execute] [--json]` — the literal first positional `schedule` is special-cased **before** the known-event gate (exit 2 otherwise; there is no `--schedule` flag form). It renders/runs **each of that schedule's actions in list order** (kind dispatch as for hooks: command via `sh -c`, notify direct - a degraded-PR `--execute` notify sends a real notification, same consent meaning as degraded command execution today; no new refusal) with `{{event}}`/`PR_MANAGER_EVENT` = `schedule_due` and `{{schedule_name}}` set; per-action JSON gains `scope` and `schedule`. Notify JSON/text: `timeout_seconds: 0` / `timeout=0s`, text `notify: <effective rendered title> - <rendered body>` (effective title `pr-manager` when rendered title trims empty); skip lines print raw templates (`notify: <raw title or pr-manager> - <raw body> (skipped_unset_var: <var>)` / `(skipped_empty)`). Feature `per_pr` test form excludes never-polled (and non-OPEN/draft) PRs silently - never rendered degraded - contexts x actions in pinned order (tracking order, then list order). `--scope` is **rejected** with the schedule form (a schedule carries its own scope). `--pr`+`--feature` together = exit 2; neither = exit 2. Missing schedule name = exit 2 listing that entry's schedule names. Feature `per_pr` schedules fan out over universe-A PRs as of evaluation (§8.7). Unset-var schedules skip+log exactly like hooks (D13) and never execute with `--execute` (warned in output). Degraded context (never-polled PR) renders with empty GitHub fields listed (§8.6).

### 8.5 Action log

Append-only JSONL, one object per action execution:
`{ts, event, pr_url, command, rendered_command, exit_code, timed_out, duration_ms, stdout_tail, stderr_tail, via, scope, feature, schedule}` (v2 additions: `scope` `global|feature|pr|none|keybinding` — missing `scope` in old lines reads as `global`; `feature`; `schedule` on schedule runs. **Actions additions (all `omitempty`):** `kind`, `notify_title`, `notify_body`, `rendered_notify_title`, and (issue #26) `action` — the custom-action name on manual runs (`via: "action"`, scope = winning level); `action` is absent on every daemon/test/keybinding record — command records emit none and stay byte-identical; missing `kind` on read = `command` (`normalizeKind`); `schema_version` stays 1; (issue #29) `source` (`omitempty`, absent on every pre-existing record kind): `completion` on the daemon completion-notification record (§8.8) only) — tails capped at 4 KiB each. For notify executed records: `command` is `""` (the `command` field stays non-omitempty in `CommandResult` — notify results emit `"command":""`), `rendered_command` holds the rendered **body**, `rendered_notify_title` the **effective** title (`pr-manager` when the rendered title trims empty), raw templates in `notify_title`/`notify_body`, `timed_out` always `false`, tails always `""`. Spawn failure / missing tool / cap-kill / unsupported OS: the log entry **is** appended (exit `-1`, rendered fields set, `timed_out: false`) — the error string lives only in `CommandResult.Error`; `LogEntry` has no error field. Render error (cycle/depth/size): **no record** (existing rule). Three non-run records share the file: `outcome: skipped_unset_var` (D13: `{var: <first missing key>, command: <unrendered template>, scope, event, feature/pr identity}` for command kind; raw `notify_title`/`notify_body` for notify, rendered fields empty; no rendered command); `outcome: stale_snapshot` / `outcome: expired` (issue #26 queue outcomes, §8.8: row gone/archived at drain, entry older than the 24 h bound — logged, never executed); `outcome: skipped_empty` (notify only: rendered body trims empty; `var: ""`; raw templates set; `rendered_notify_title` set only when the title rendered non-empty); and the one-per-schedule-per-poll dropped-slots summary (§8.7, D27). `hooks log` text for notify records prints `notify: <RenderedNotifyTitle> — <RenderedCommand>`; `--json` emits the new fields. Command records unchanged. `pr-manager hooks log [--pr <PRREF>] [--tail N] [--json]` reads it **by reverse-chunked scanning from EOF** (last N matching lines without loading the whole file; no `grep`-subprocess dependency). The log is the audit trail for "what did my automation do at 3am".
- **Rotation:** when `actions.log` exceeds 10 MB at append time, it is renamed to `actions.log.1` (shifting `.1→.2→.3`, oldest deleted) and a fresh file started. `hooks log` reads the live file only (rotated files are an owner `cat` away, deliberately out of the command surface). `hooks log --pr` excludes `scope=none` feature-event records (`pr_url` empty by construction); `--scope`/`--feature` filters added in v2 (missing scope = global).
- **Notification history (issue #29):** `pr-manager notifications list` (§10) and the TUI `N` pane (§9.2) read the **live file only** (same rule as `hooks log`; rotated `.1/.2/.3` files are never read) and include exactly the records `IsFiredNotification` accepts: `kind=notify` (missing kind reads `command`), no `outcome`, `exit_code=0`, not timed out, and `via != hooks-test` (owner foreground test fires are excluded). Command-kind records are excluded even when the shell command itself notifies. Failed/skipped/empty attempts stay visible only in `hooks log`/`L`. The window is `notifications_history_days` (§4.1, default 3) applied at read time as `ts >= now - N*24h` (exact boundary included; future `ts` included, zero `ts` excluded) — a filter, never deletion. Newest first, global across PRs/features.
- **Locking:** every append **and** rotation is guarded by `actions.log.lock` using the §4 pattern (`O_EXCL`, recorded PID, broken only on dead PID). This covers daemon appends and `pr-manager hooks test --execute` appends alike — a manual test run can never race a daemon rotation mid-rename.

### 8.6 Per-entry hooks, vars, snapshot, and validation (v2 normative)

Promoted from SPEC-HOOKS-V2 §3/§4/§7. Stage (a) summary text is superseded by this section.

**Scopes, precedence, run order (§3 of the design record):**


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
  keys §4.2 — so global feature-event runs are **always** once-per-feature) + feature-entry
  runs **always once-per-feature, feature context, G+F** — `per_pr` fan-out for feature
  events is **cut from v1** (owner round 12); a `mode: per_pr` on a feature-event hook entry
  is rejected at validate/add-hook. (`per_pr` remains for feature hooks bound to *PR* events
  and for feature *schedules*.) PR-scope binding of feature events is rejected at `add-hook`
  (§10.2 matrix) and never runs.
- Schedules: the schedule's own `actions:` are the only runs (plus global feature-event hooks
  do **not** apply — `schedule_due` is not bindable, D21).
- Keybindings: PR row = PR run vars/context; feature/repo row = G+F of that row's feature, feature context (D26).
- `pr list-vars` shows effective vars **per scope column** (G / G+F / G+F+P), not one merge.

Poll order (normative; replaces the v1 §7.2 ordering paragraph): per PR in tracking order, PR events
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
(snooze suppresses only it; schedules ignore snooze — D14/§8.7).


**Hook snapshot at poll time (§4):**


`PollOnce` resolves, **at poll start**, for every event it returns: the immutable ordered
list of runs (scope, kind + payload - `Command`, or raw `NotifyTitle`/`NotifyBody` templates - timeout, vars) + merged vars. Runner executes exactly that snapshot.
Plumbing (normative, as implemented): (a) a **tolerant decode** of
tracking hooks/schedules/vars from the node tree with explicit units — **decode unit = one
var key/value pair, one hook action entry (per event key), one schedule action item (per schedule name), or one schedule entry (per
schedule name)**. Bad cron in schedule `daily_nudge` skips only that schedule; a malformed
`hooks:` block (wrong type) skips only that entry's hooks; sibling schedules/hooks/vars on
the same entry decode and run normally. **Duplicate keys:** tolerant tracking decode is **first-wins** (`MappingGet`; the completer separately rejects duplicate literal keys inside `vars:`/schedule names/hook event keys on every save); **strict global config decode errors on duplicate keys** - yaml.v3 `DecodeConfig` rejects the file and the whole config load fails (not last-wins; pinned by the T1 test in `internal/store` - this corrects SPEC-ACTIONS §5). Cron-string validation is owned by the scheduler
(§8.7), which skips+logs bad-cron schedules per §8.6 validation — a bad cron *string* therefore
decodes at this layer and is only rejected when the scheduler evaluates it.
Structural errors outside these blocks (YAML parse
failure, `features` not a list, PR entry not a mapping, missing `url`) abort the poll wholesale. Each skipped unit logs **one `daemon.log` line** naming entry (feature/PR URL),
block, item name/event, and reason; no `actions.log` record (nothing ran); skipped units are
also surfaced by `config validate` (§8.6 bar). **One exception — silent by design:** invalid-var drops in **feature context** (`resolveFeature` for feature events, `resolveScheduleFeature` for feature-mode schedules) record **no** `SkippedUnit` and no `daemon.log` line. This is the dedupe contract: exactly one drop record per bad var per poll, recorded in PR context (a feature-context record would duplicate it with `PRURL ""`); if a feature event/schedule is the only event for that feature this poll, the bad var drops with no record at all — acceptable because the runner's unset-var skip still logs the execution-time skip in `actions.log` (`outcome: skipped_unset_var`, D13). PR-context var drops record normally. Vars decode from nodes verbatim, so a bad var
*value* cannot fail decode — only bad key charset/collision/oversize (§4.2) drops that key. (b) the **scheduler runs inside
`PollOnce`** — slots spent in the same single state write, runs returned in `Result`
alongside events, snapshot-built from the same decode; (c) `runCycle` executes returned runs
**without reloading config** (delay computation may still reload interval).
A tracking/config edit mid-poll therefore cannot change what fires for already-spent events.
Applies to schedules too (actions from poll-time tracking). Run record (`actions.log`)
carries `scope` (`global|feature|pr|none`), `feature`, `schedule` fields; missing `scope`
in old lines reads as `global` (back-compat for `hooks log --scope`).

No-hooks synthesised record: written **only when no scope had commands** for that
event+PR/feature, tagged `scope: none` (fixes M13; never lies when a hook ran).
Responsibility: the **runner** synthesises it when the snapshot run list for an event is
empty (same spot as today's `RunEvent` no-hooks path); PollOnce does not emit runner records.

Worst case (review L4): scopes multiply sequential hook time in the single-threaded daemon
loop (e.g. 60s timeouts × commands × events delays next poll/schedules). Documented
owner-beware; no per-poll budget in v1.


**Snapshot kind dispatch + guard:** the kind guard runs **before** any `mode:` guard - a kind-invalid item never reaches mode logic. Both/neither kind skips that run with one `SkippedUnit` (reason names the ordinal and which kind broke, ending `: skipped`): hooks `Block: "hooks"`, `Item: <event>` (global/feature set `Feature` only, PR sets `Feature`+`PRURL`, mirroring mode-guard units); schedule actions `Block: "schedules"`, `Item: <schedule name>`, `Feature` set, no `PRURL` - so a kind-invalid schedule action logs **once per poll per (feature, schedule, ordinal)** even under `per_pr` fan-out. **Timeout pin:** notify runs carry `TimeoutSeconds = 0` at every snapshot site (hooks + schedules - snapshot sites must not call `EffectiveTimeoutSeconds`/`hook_defaults` for notify) and at every `hooks test` resolution site (`HookTestRunsFor*`, `scheduleTestRun`); runner dispatch by kind happens before timeout coercion in both `runResolved` and legacy `runOne`. Schedule expansion: contexts first (`per_pr` fan-out in tracking order), then actions in list order inside each context; scope/feature/schedule/context/merged vars identical across a schedule's actions.

**Vars, contexts, rendering, validation (§7, D13/D26):**


New fixed placeholders (additive): `{{scope}}` is **env-only** (`PR_MANAGER_SCOPE`, no
placeholder — picked per review L2). Placeholders: `{{schedule_name}}` (empty outside
schedules), `{{feature_pr_count}}` (all tracked PRs in feature), `{{feature_open_count}}`
(`state == OPEN`), `{{feature_merged_count}}`, `{{prs}}` (comma-joined universe-A URLs,
tracking order), `{{from_status}}`/`{{to_status}}` (status_changed; else empty).
Env mirrors added: `PR_MANAGER_SCOPE`, `PR_MANAGER_SCHEDULE_NAME`, `PR_MANAGER_FEATURE_*_COUNT`,
`PR_MANAGER_PRS`, `PR_MANAGER_FROM_STATUS`, `PR_MANAGER_TO_STATUS`, plus `PR_MANAGER_VAR_*`.

Vars rendering (from `yaml.Node`, verbatim — preserves `007`, `1.0`, dates; review M4):
scalar → node string value; sequence → comma-joined rendered elements (null element → empty
element, producing consecutive commas; nested maps → compact JSON element); mapping →
compact JSON with keys in **file order** (deterministic); null → empty. Caps per §4.2.

Scanner: scope-aware grammar — `{{vars.<key>}}` and `$PR_MANAGER_VAR_<KEY>` syntax/quote
checks everywhere (both forms). **Unset referenced var ⇒ the command run is skipped and
logged, never rendered empty (D13)** — this replaces the earlier render-empty rule: the
runner extracts referenced var keys (placeholders anywhere bare; env refs only in
expandable context — single-quoted `$PR_MANAGER_VAR_X` does not count, shell never expands
it there), checks them against the run's resolved var set (§8.6 scopes), and on any miss skips that
one command with an `actions.log` record `{outcome: skipped_unset_var, var: <first missing
key>, command: <unrendered template>, scope, event, feature/pr identity}` (no rendered
command exists). Other commands in the same run still execute. Global *config* commands
additionally get a validate-time known-key check against G+all entry var keys present in
tracking (a var defined nowhere = validate error; a var defined per-entry = runtime-resolved
per D4, missing on this event = skip+log). Entry/keybinding commands: validate warns per
entry vs its effective set + `hooks test` warning (both forms). The validator already
computes per-entry effective sets for collision checks (§4.2).
`Render` takes the per-run vars map and refuses (error, no execution) when a referenced var
is absent — signature change ripples to keybindings + `hooks test` pre-render (budgeted).

Heredocs (rejection rule, normative): placeholders and `PR_MANAGER_*` references **must not appear in heredoc bodies at all** — shell heredoc expansion ignores quoting, so a `{{placeholder}}` or `$PR_MANAGER_X` on a heredoc body line (bare, `<<EOF` / `<<-EOF` forms included) is **rejected at scan time** by `ScanCommand` (validation error naming the token, delimiter, and command), quoted delimiter (`<<'EOF'`) or not. `ReferencedVars` never extracts references from heredoc bodies, and the runner's `Render` re-gates on `ScanCommand` (error, no execution) — a hand-edited command that bypassed validation still cannot render a heredoc-body placeholder. Use env vars in a following command line instead; do not put placeholders in heredoc bodies.

Secrets (D10, widened): validate warns on keys matching
`token|password|secret|api_key|apikey|auth|session|webhook|bearer|credential|private` (substring,
case-insensitive; false positives like `author`, `token_count` accepted — warn-only). §14 trust text (v2): **tracking.yaml is trusted-code-equivalent**
(CLI can plant daemon-executed commands; rendered var values land in `actions.log`, daemon.log
command dumps, `hooks test` stdout, `pr show` JSON). **Notify extension (§14):** notify actions plain-render var values onto the OS notification surface (title/body) - var values in notify text are likewise **not secrets** and may be visible in, and persisted by, the OS notification UI.

Validation bar table (one rule per cell — fixes review H8):

| Error class | CLI write | `config validate` | daemon start | per-poll |
|---|---|---|---|---|
| bad cron/tz, unknown event, quoted placeholder, unknown fixed placeholder (in config/global) | reject | error exit 2 | refuse start | — |
| same classes in tracking entries | reject | reported (exit 0 warn; `--strict` exit 2) | skip item + log | skip item |
| bad var key / env collision / oversize var **in tracking entry** | reject at set time | reported as above | drop **only the offending key** (commands referencing it then skip+log per D13 in `actions.log`); other vars unaffected. **Note:** feature-context drops (`resolveFeature`/`resolveScheduleFeature`) are silent by design — no `daemon.log` line/`SkippedUnit` (dedupe contract: one drop record per bad var per poll, in PR context; runner unset-var skip still logs in `actions.log`) | same |
| bad var key / collision / oversize **in config.yaml global `vars:`** | reject at set time | error exit 2 | **refuse start** (config bar wins; no drop-key — a global hook may reference it, and silently dropping would change/skips runs opaquely) | — |
| hand-written bindable-matrix break in tracking entry (feature event on PR hook, `schedule_due` hook, `per_pr` on feature-event hook) | reject at add-hook time | reported (warn; `--strict` exit 2) | **skip item + `daemon.log` line** — never silently never-fire | skip item |
| referenced var unset at runtime (any scope) | n/a | warn (entry) / error only if var defined nowhere (global commands) | skip command + `actions.log` `skipped_unset_var` (D13) | same |


**Actions validation bars (shared validator, §3 of SPEC-ACTIONS):** exactly one kind per item (both: `hook entry must have either command or notify, not both`; neither: `hook entry must have command or notify`); notify `body:` required scalar non-empty after trim, `title:` optional (`TrimSpace` empty = absent), plain grammar §8.2, **no `ScanCommand`** on notify text; `timeout_seconds:` on a notify item = error (`timeout_seconds is not allowed on notify actions`); on command items positive-int unchanged. Bars: global hooks = load/validate **error**; entry hooks and schedule actions = warn-first under D24 (`--strict` = error) via `validateTrackingScheduleActions` (missing/empty `actions:`, plus every rule above per item; cron/tz validation stays **absent** - poll-skip bar, §8.7). Unknown keys inside `notify:` follow the file's schema-walk bar (global error; tracking warn-first/`--strict`). `mode:` inside a schedule action = unknown-key error at that scope, not re-reported by the action validator. Notify var bars mirror hooks: global var defined nowhere = existing load-bar error; entry unknown var = warning; refs extracted with the plain extractor, **title refs before body refs**, left-to-right inside each. Schedule var-bar effective set mirrors hooks (PR schedule G+F+P; feature `mode: feature` G+F; feature `per_pr` G+F + union of the feature's PR var keys). Runtime bars: all-missing check first across title+body (first missing var wins -> `skipped_unset_var`), then render errors title-first (no record, §8.2); set-but-empty var renders empty, and a rendered-empty body -> `skipped_empty`; a var dropped as invalid by snapshot `DropInvalidVars` is simply unset -> `skipped_unset_var`.

Degraded-context guards (v2): degraded rendering exists **only in `hooks test`** — a never-polled PR renders there with empty GitHub fields explicitly listed (`empty_fields`), never fabricated values (§8.4). The poll itself never fires with a degraded env: PR schedules (and feature `per_pr` fan-out runs) whose fetched PR has **no derived result this poll** (`derivedByURL` missing — the never-polled-through-detection case) are **skip+recorded** (one `SkippedUnit`, reason "fetched PR has no derived result this poll (degraded never-polled): schedule skipped"). For a PR schedule the guard runs before evaluation, so the slot is **not spent** (`last_fired_slot` does not advance) and evaluation is reconsidered next poll; for a feature `per_pr` fan-out the shared slot has already advanced once before fan-out (§8.7), so only that PR's run is skipped (at-most-once, slot stays spent). PR schedules otherwise skip merged/closed and fire draft/open (D23, §8.7). Archived entries fire nothing (§8.7/D19). With schedule actions the guard semantics are per context: PR schedule - guard before evaluation, whole schedule skipped, slot not spent, reconsidered next poll; feature-context schedule - no PR-derived guard, fires normally; feature `per_pr` - shared slot already advanced, guard per PR after slot advance, only that PR's actions skipped+recorded, other PRs still run. Keybinding runs (D26) resolve selected-row vars (PR row G+F+P, feature/repo row G+F), are exempt from the global known-var load check, skip+log on unset var, and show a transient TUI status-bar `unset var: <key>` (first missing) — the skip writes only to `actions.log`.

**Defaults template (`defaults:` in `config.yaml`, issue #11):** a template block holding PR-shaped `hooks:`/`schedules:`/`vars:` plus a hand-edit-only `stamps:` subblock (`self_reviewed: bool`, `snooze:` relative duration only — absolute RFC3339 rejected). It is **not a fourth firing scope** (no `scope: defaults`, no `--scope defaults`): the poll reads exactly three firing sources (live global `hooks:`, feature, PR), and `defaults:` stays a separate `Config` field never read by poll and never merged into `Hooks` at load. Copy destination is the **PR entry only** (copying to the feature entry would double-fire feature + PR hooks per PR).

- **Copy (CLI only, §10.4):** `pr add` / `feature create --add` snapshot-copy the template onto each added PR at pr scope in the creation transaction, unless `--skip-global-defaults` (all-or-nothing: hooks + schedules + vars + stamps). Later `defaults:` edits never change existing PRs. Command-hook timeouts are **materialized at copy** (template timeout -> `hook_defaults` -> 30s, stamped into the entry; notify unchanged), so later `hook_defaults` edits never retune copied PRs either. Copied vars land in **P** (they shadow feature/global per key and stop following later global `vars:` edits) and are cloned as YAML nodes verbatim (mapping/int/date values survive). A hook identical in both live `hooks:` and `defaults:` fires **twice** per PR (global + copied) — known trap, accepted; validate stays silent.
- **Collisions (add never fails over a defaults collision):** explicit flags win. Hooks: an explicit item suppresses the default on the coarse key `(event, kind, normalized payload)` ignoring timeout/mode (two explicit items keep the deliberate twice-run pattern). Schedules: same name suppresses the default entirely (no action merge). Vars: same literal key -> explicit stored, default dropped; a defaults var colliding with an explicit var on normalized env name (`a-b`/`a_b`) is skipped + reported, add still exit 0. Suppressions/skips are reported per URL in `defaults_applied` (reasons `explicit_wins` / `already_present` / `env_collision`).
- **Validation bar (strict, the live-global bar):** writers reject at write time, `config validate` errors, the daemon refuses to start, and copy (`pr add` / `feature create` / `apply-defaults`) fails atomically with nothing written — a feature event, `schedule_due`, any `mode:` (hook, schedule, or action), bad cron/actions, bad vars (charset/collision/oversize, incl. two defaults vars colliding on env name), or an absolute/invalid stamp snooze in `defaults:` is a hard error. A bad hand-edited template bricks the daemon until hand-fixed (consistent with live global hooks). Stamps draw validate **warnings** naming both effects: a default `self_reviewed` makes every copied PR reminder-eligible before the owner looks at it and fires `self_reviewed` on first poll; a default snooze delays first reminders (copied schedules ignore snooze). Explicit `--self-reviewed`/`--snooze`/`--snooze-until` on add suppress the default stamp.
- **Noop-add (§10.6):** a same-feature already-tracked URL plus a non-empty template is a noop-add receiving the template fill-missing (vars-like treatment, reported `defaults_applied` per URL with `noop: true`), never strict-add treatment; stamps on noop-add fill-missing only and never reset an existing `self_reviewed_at`. Different-feature duplicate stays exit 2, nothing written; multi-URL add stays all-or-none.
- **Backfill:** `pr apply-defaults <PRREF>` / `feature apply-defaults <name>` copy the current template onto existing PRs (whole feature in one transaction), fill-missing only, idempotent (second run noop, exit 0), never overwriting divergent values; stamps included fill-missing only (`self_reviewed_at` stamped only if unset — an old PR stamped at backfill time can fire `self_reviewed` on next poll, accepted; snooze applied only if not currently snoozed, starting at backfill time). Archived target (or PR in an archived feature) exits 2, nothing written. No auto-backfill on poll. `apply-defaults` is not confirm-gated (§10.6).
- **Writers (§10.2):** `config defaults add-hook|add-hooks|remove-hook|list-hooks`, `add-schedule|add-schedules|add-schedule-action|remove-schedule-action|remove-schedule|list-schedules`, `set-var|set-vars|unset-var|list-vars` — distinct from flat `config set-var` (live global vars). Bulk forms take one strict JSON array (fields mirror the `defaults:` block shape, atomic all-or-none per call; bulk hooks/schedules are strict-duplicate like `pr add --hook/--schedule`, single add-hook/add-schedule-action keep identical = noop). Node-tree edits only; comments preserved (§4).

### 8.7 Schedules (v2 normative, stage d)

Promoted from SPEC-HOOKS-V2 §6 (D6/D14/D19/D21/D23/D27), pinned by `internal/cronparse` tests, **as amended by SPEC-ACTIONS A4/A5 (T6): schedules carry `actions:`** (D3/D21-schedule-half superseded there):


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
  validation error per §8.6): evaluated against `now - slot_time` at evaluation time, uniformly
  — no exemption for the latest slot, so `expiry` shorter than the real poll gap (interval +
  hook runtime + backoff) can drop an on-time slot (accepted, owner's config; this replaces
  the wrong "fresh ≤ poll interval" rule — no interval arithmetic anywhere in §8.7). No run cap
  exists to bound anything now: at most **one slot** per schedule per poll by construction (its actions may be several runs).
  Enumeration cost: iterating `Next()` over a year of every-minute slots is ~525k steps;
  implementation iterates slot-by-slot from `last_fired_slot` bounded by elapsed time.
- Dropped/superseded logging: **one summary record per schedule per poll** iff
  `expired + superseded > 0` — `{event: schedule_due, outcome: dropped, expired: E,
  superseded: S, schedule: name, scope, feature/pr identity}`, not a run, no rendered
  command (D27). Examples: (1) daemon wakes after **two missed daily slots, no expiry** →
  `superseded: 1`, and the latest slot fires. (2) daemon wakes **one slot late, `expiry: 1h`**
  (slot age >1h) → `expired: 1`, and nothing fires.
- Suppressed polls (repo-failure below, archived D19) do not move `last_fired_slot`:
  their slots stay due and are reconsidered next evaluated poll, subject to expiry above.
- **Form (breaking, pre-release):** schedule keys are `cron`, `timezone?`, `mode?` (feature only), `expiry?`, `actions` - **no top-level `command:`, no top-level `timeout_seconds:`**. `actions:` is required with >=1 valid action; each item follows §8.1 (command XOR notify, no `mode:` inside, `timeout_seconds` command-only). Per-site old-shape behaviour: `config validate` flags old keys unknown; poll tolerant decode drops an actions-less schedule + one skip/log line (no `actions:` decode, no kind-guard unit - zero items, zero runs); `actions:` not a sequence -> skip whole schedule + log; item not a mapping/bad item (incl. scalar/list `notify:`) -> skip that item + log, valid siblings survive; zero valid actions -> schedule unit dropped. Both-present items (`command:` + valid `actions:`): poll runs `actions:` only and silently ignores the orphan `command:` (tolerant walk ignores unknown keys; validate flags it) - accepted pre-release behaviour, do not "fix" differently in the two decoders. Evaluation identity is per **schedule**, unchanged: a fired slot runs all its actions in list order. **All-invalid interactions (accepted, mirrors bad-cron):** every action dropped by tolerant decode -> schedule unit disappears and `pruneScheduleStates` GCs its slot state (fixing the file later re-baselines silently); actions survive decode but every one fails the §8.6 kind guard -> empty-but-non-nil run list, runner synthesises the no-hooks record, slot spent. `config validate` catches both statically.
- Changing `actions` or `expiry` does **not** reset baseline (next evaluation uses new
  values - intended). Changing `cron`/`timezone` resets (above).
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
  validation error per §8.6 — `TestCronTZ_InvalidZone_Rejected`; blank =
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
- PR schedules skip merged/closed and fire draft/open (D23), but **never fire with a degraded env in the poll**: a fetched PR with no derived result this poll (`derivedByURL` missing) is skip+recorded for that schedule/fan-out run (PR-schedule slot not spent; fan-out shared slot already spent, §8.6 degraded-context guards). Degraded-context rendering (empty GitHub fields listed) exists only in `hooks test schedule`/`hooks test` (§8.4).
  Feature `per_pr` schedules fan out over the §7.2 universe-A set **as of evaluation time** (PRs
  added after the slot instant are included if in universe now). One schedule = one slot
  (`last_fired_slot` shared across fan-out; crash mid-fan-out loses remaining PR runs,
  at-most-once). Archived skipped (D19).
  Snooze does **not** suppress schedules.
- First evaluation of a schedule baselines from now (no retroactive slots).

Morning-digest example (feature mode): env has counts + `{{prs}}`; per-PR status lines are
the script's job via `pr-manager pr list --json` (documented escape hatch, D-round-9).



### 8.8 Named custom actions (manual hooks, issue #26)

Owner-defined shell commands fired **by hand** from a TUI row menu (`u`, §9.2) or the CLI (`pr|feature run-action`), executed by the **daemon in the background** — never by the TUI/CLI process. Definition shape mirrors a hook action item exactly (`command` XOR `notify`; `timeout_seconds` on command items only), plus `name` (`[A-Za-z0-9_-]+`), required `on: pr|feature`, and optional `confirm` (absent = false).

**Levels and precedence.** Global (`config.yaml actions:`), feature entry, PR entry. On a PR row the effective set is `on: pr` actions with PR > feature > global nearest-wins per name; on a feature row, `on: feature` actions with feature > global. Only the winning definition is offered/run. `on: feature` at PR-entry level is unreachable and rejected at write time. Invalid definitions (bad name/on, kind-invalid) are never offered; a nearest definition whose `on:` is absent/bogus still shadows lower levels on that name (only a valid `on:` for the *other* row type does not). Menu/list order is alphabetical by name; `list-actions` shows the effective set with the winning level per name. `pr show`/`feature show` gain an additive `actions` field (present only when the row's effective set is non-empty). No `defaults:` template copy in v1. `keybindings:` (§9.4) are unchanged — a separate, menu-less system.

**Context.** Exactly like hooks (§8.2): PR row = G+F+P vars + full PR placeholders from the last polled snapshot; feature row = G+F vars, PR placeholders empty. Pseudo-event `action` (`{{event}}`/`PR_MANAGER_EVENT=action`, deliberately not in `KnownEvents`); `PR_MANAGER_SCOPE` = winning level. Manual `{{reviewer}}` = first pending reviewer (snapshot `ReviewRequests` order, login-or-slug; never `cr_reviewers`); `{{reviewers}}` = comma-joined pending list; empty when none pending. A never-polled (degraded) PR may still run from tracked fields + vars with GitHub placeholders empty — the confirm overlay is the guardrail (with `confirm: false` there is none, by the owner's own flag). Not offered/refused (exit 2): merged/closed PR rows, repo rows, archived features.

**Delivery: owner-local queue + existing poll wake.** The writer renders at confirm/enqueue time (below), writes one JSON file per run into `<config-dir>/action-queue/` (atomic rename, `0600` — rendered plaintext incl. var values, §8.6 D10 warning applies), then triggers the daemon via the existing poll path (`daemon poll`/`SIGUSR1`, §6 post-write freshness) — no new IPC. The daemon **drains the queue at the start of every poll cycle, before that cycle's poll**: entries run in `(enqueued_at, action name)` order; each file is removed only after its `actions.log` record is written — except a run whose execution succeeded but whose log append failed: the entry is still consumed (never re-executed; duplicate side effects are worse than an audit gap) and the gap is daemon-logged. Drain outcome precedence: stale > expired > skip-marker. A non-run entry whose outcome record cannot be appended stays queued and retries each cycle (audit over expiry — the 24 h bound applies once appends succeed again). An entry enqueued during a poll drains at the next cycle; a wake during wait drains promptly. A failed wake leaves the entry queued (the enqueue receipt already said `queued: true`). Queue entry types live in `internal/daemon` (imported by both the fat binary and the lean `pr-manager-daemon`); resolution lives in the writer, never in the lean daemon. Entries older than **24 h** expire: dropped unexecuted at drain/startup, logged (`outcome: expired`), and surfaced by `doctor` (`action queue` check lists queued/expired/undecodable counts — required because an old daemon binary holding the pidfile never drains). Daemon shutdown mid-run kills the process group as today; the aborted run keeps its enqueue-time record (no completion notification — `doctor`/log tail shows the gap).

**Snapshot-at-enqueue.** The queue entry freezes: kind, rendered payload (command, or notify title+body), raw template(s), effective timeout (`timeout_seconds` → `hook_defaults` → 30 s; notify carries none), full event context, resolved var values (`map[string]string` — env-form `"$PR_MANAGER_VAR_X"`/`"$PR_MANAGER_TITLE"` commands expand from child env at run time), action name, winning level, row identity (pr_url/feature), `enqueued_at`. The daemon executes the snapshot **verbatim through a pre-rendered seam — no re-render, no re-reading of definitions** (re-rendering would double-substitute literal `{{...}}` arriving via var values); edits between enqueue and drain do not affect the run. If the row is untracked or archived at drain, the run is skipped and logged `stale_snapshot`, never executed against a ghost row. Unset var at enqueue (`skipped_unset_var`) and notify rendered-empty (`skipped_empty`) create **no execution entry**: the writer enqueues a skip-marker (outcome + first missing var + identity) and shows the skip notice immediately; the daemon logs the record at drain (`via: "action"`). With the daemon down the liveness check runs first: the whole attempt (run or marker) refuses `daemon_not_running` (exit 2, hint `pr-manager daemon start`) and nothing is logged. No in-process fallback run, ever.

**CLI confirm gate (conditionally gated).** `run-action` with a winning `confirm: true` action and no `--yes` exits **4 `confirmation_required`** without enqueueing (skip-marker previews — unset var / rendered-empty — are exempt: nothing executes, the marker enqueues and the skip surfaces immediately): `--json` stdout stays empty; the stderr envelope is `message: action "<name>" requires confirmation`, `hint: re-run with --yes to execute: <rendered>` (§10.5/§10.6 — the catalog's static `requires_yes` cannot express the conditional gate; entry text states it). Success receipt (`--json`): `{action, level, pr_url|feature, queued: true}` (+ `outcome`/`var` for a skip-marker). Error codes: `daemon_not_running` (2), `action_not_found` (2), `confirmation_required` (4). TUI: `confirm: true` shows the rendered payload in the confirm overlay (mouse never confirms, §9.5); `confirm: false` runs at once.

**Audit and completion notification.** Every run (and skip/stale/expired outcome) lands in `actions.log` (§8.5) with `via: "action"`, `action: <name>`, `scope` = winning level, `command` = raw template, `rendered_command` = rendered payload; `hooks log --scope/--feature` filters cover manual runs. The daemon sends a completion notification via the existing notify machinery: command-kind on completion and on failure/timeout/spawn-error (text names the action + exit/timed-out); notify-kind sends **no** second notification on success (its own notification is the signal), except on failure. (issue #29) A **successfully fired** completion notification appends one `actions.log` record before the queue entry is removed: `kind=notify, source=completion, via=action, action=<name>, event=action, scope=<winning level>, pr_url/feature` from the queued snapshot, `notify_title`/`rendered_notify_title` = `pr-manager action <name>`, `notify_body`/`rendered_command` = `action "<name>" finished (<detail>)`, `exit_code=0` — so it renders in `hooks log` exactly like a notify record and appears once in notification history (§8.5). A failed completion fire (missing tool, non-zero notifier exit, timeout, unsupported OS) appends **no** record and keeps only a daemon-log line (non-zero-exit fires log `exit <n>`; spawn errors log the error text). If the append itself fails after a successful fire, the gap is daemon-logged as a WARNING and the queue entry is still consumed (never re-run). Notify-kind success produces exactly one history entry (its own record). Double-firing the same action = two queued runs, two log entries — allowed.

**Validation bars per level** (mirroring §8.6): global — hard error (`config validate` rejects; writers reject; unset var defined nowhere = error there; daemon startup stays config-only per D24, so an unset-var-nowhere global action warns at start exactly like a global hook — `config validate` is the hard gate). Feature/PR entry — writers reject; `config validate` warn-first D24 (`--strict` = error); runtime never offers invalid definitions, first duplicate name wins within a block. Duplicate names in one global block = hard error; entry-level duplicates warn and must not fail unrelated tracking saves. `add-action` with an existing name at the same level = exit 2 unless identical (noop); `remove-action` is by `--name`, first match; removing the last action deletes the `actions:` key. **Safety:** `add-action` at any level plants a daemon-executed command (same trust class as `add-hook` — owner-confirmation rule applies, notify forms included).

**Review actions (`review_actions:`).** `config.yaml` may carry a `review_actions:` list for Review-tab rows (§9.6). Items are `{name, command | notify, confirm?, timeout_seconds?}`; there is no `on:`. Global only: no feature or PR level and no cascade. Placeholders: global vars and `{{author}}` (PR author, env `PR_MANAGER_AUTHOR`). A quoted placeholder is rejected (use `$PR_MANAGER_PR_URL` inside double quotes). The queue entry has an empty feature. It goes stale only when the PR leaves `review.yaml`. Runs only by hand: TUI `u` on a Review row, or `review run-action`. Never auto-fired. The confirm gate and validation bars match §8.8, and `config validate` checks the list.

## 9. TUI

BubbleTea app. Layout: full-height tree (main pane) + optional bottom/right detail pane (`v` toggles; shows title, status derivation reasons, waiting age, flags, stack neighbours, unresolved count) + overlay stack for prompts/modals/composer/help.

### 9.1 Tree rendering

```
▾ Entity resolution                                          ● 2 need you · 1 waiting
  ▾ owner/my-app                                    ● 1 conflict
      #7002  email/meeting APIs v2            [CHANGES REQ]  ⚠3 threads  stack 1/3
      #7003  models + migrations              [CI FAIL]     stack 2/3  blocked-by #7002
      #7004  handlers                         [SELF-REVIEW] stack 3/3  blocked-by #7002
  ▸ owner/my-web                                   ✓ all green
▾ Canon timezone                                    ✓ Done — 4/4 merged
```

- PR row shows: number, title (truncated to pane width, ellipsis), primary-status badge, CI glyph, stack `k/N` within feature+repo, blocked-by, unresolved count, waiting age (`2d waiting`, only when waiting), snooze/self-reviewed/team-asked glyphs. Colour is redundant encoding only — every state also has a text badge (colour-blind/SSH safe).
- Feature and repo rows are collapsible; collapse state persists in `ui.yaml` (§4.3) across restarts.
- Archived features hidden from the default tree. View/unarchive via CLI (`pr-manager feature list --archived`, `pr-manager feature unarchive <name>`) or by hand-editing `tracking.yaml: archived: false`. (A TUI toggle for archived visibility is deferred — §18.) Done features auto-collapse on becoming Done (once; user can re-expand, and that choice then persists in `ui.yaml`'s collapsed list).

### 9.2 Keymap (v1 defaults; `?` shows this table in-app)

| Key | Action | CLI equivalent (§10.4) |
|---|---|---|
| `j/k` ↑/↓ | Move selection | — (navigation only) |
| `h/l`, `Enter`, `Space` | Collapse / expand | — (view state) |
| `o` | Open PR in browser | `pr-manager pr open` |
| `v` | Toggle detail pane | `pr-manager pr show` |
| `d` | Toggle diff pane (`gh pr diff`, read-only, scrollable, `r` refreshes) | `pr-manager pr diff` |
| `r` | Re-request review from previous reviewers (§12); in the TUI a confirm dialog comes first (key and footer click alike; CLI `pr re-request` stays unconfirmed) | `pr-manager pr re-request` |
| `a` | Approve (opens composer, prefilled empty; submit = approve with optional comment) | `pr-manager pr approve` |
| `c` | Comments drawer (live chat timeline, oldest top / latest bottom, composer pinned at bottom; `Ctrl+S` sends top-level or thread reply, `Esc` scroll mode) | `pr-manager pr comments` / `pr reply` |
| `m` | Merge (confirm modal, §12) | `pr-manager pr merge` |
| `S` / `Shift+S` | Toggle self-reviewed / unset | `pr-manager pr mark self-reviewed [--unset]` |
| `T` | Mark team-asked now (resets reminder clock; timestamp shown) | `pr-manager pr mark team-asked` |
| `z` | Snooze menu (1h / 1d / 1w / custom days; when snoozed, menu also offers **Unsnooze**) | `pr-manager pr snooze` / `pr unsnooze` |
| `n` | New feature: prompt name, then multi-line URL paste (blank line ends) | `pr-manager feature create` + `pr-manager pr add` |
| `p` | Add PR URL(s) to selected feature (same multi-line prompt) | `pr-manager pr add` |
| `f` | File selected PR into another feature (list picker; semantics §4.2) | `pr-manager pr move-feature` |
| `x` | Untrack PR (confirm; GitHub untouched) | `pr-manager pr untrack` |
| `A` | Archive/unarchive selected feature (confirm) | `pr-manager feature archive/unarchive` |
| `[/]` | Move stack position up/down (renumbers, §4.2) | `pr-manager pr stack <PRREF> <position>` |
| `J`/`K` (Shift+`j`/`k`) | Move the selected row's feature down/up one visible step in the persisted feature order, saved immediately (issue #17; works from any row of the feature; no-op at the top/bottom edge) | — (ordering is TUI-only by design, §4.2; `feature list` order follows) |
| `D` | Daemon menu (status; install hint if absent) | `pr-manager daemon …` |
| `L` | Action log pane (tail of `actions.log` for selected PR) | `pr-manager hooks log` |
| `N` | Notification history pane (global: successfully fired notifications in the `notifications_history_days` window, newest first; `j`/`k` choose, `Enter` opens the entry's PR by URL even if since untracked, read-only — no provenance on the row, no read/unread state) | `pr-manager notifications list` |
| `u` | Custom-actions menu for the selected row (named actions, §8.8; `confirm: true` shows the rendered command in a confirm overlay first; daemon executes). On a Review row: the `review_actions:` menu | `pr-manager pr\|feature run-action`; Review rows: `pr-manager review run-action` |
| `?` | Help overlay | `pr-manager --help` |
| `q` | Quit; in the TUI a confirm dialog comes first at every site where `q` quits (inside an overlay `q` still just closes it; `ctrl+c` stays an instant emergency quit) | — |
| Mouse | Click a tree row to select it (PR row: select + open detail, click again closes; feature/repo row: select + toggle collapse on one click); wheel moves the tree selection or scrolls the detail/diff/comments pane under the pointer; footer hints act exactly like their keys (`r`/`q` open their confirms — the affirmative `y` stays a keypress, mouse never submits or confirms a write) | — (navigation only) |

### 9.3 Freshness and failure display

- TUI tails `state.yaml` mtime and re-renders on change; also `r` in diff pane / global refresh re-reads files. If `generated_at` is older than 3× `poll_interval_seconds` (or `poll_error` non-empty), a persistent banner shows: `⚠ daemon stale — last poll 12m ago (gh error: …)`. Stale data is labelled, never silently presented as fresh.
- If `tracking.yaml` changes on disk while the TUI is open (hand edit), the TUI reloads it on next render and shows a transient `tracking.yaml reloaded` notice. Unsaved composer/prompt text is preserved across reloads.

### 9.4 Custom keybindings

Config `keybindings:` maps a key to a shell command, executed exactly like a hook command (§8.3 rules, context = selected PR; on a feature/repo row, PR context fields are empty and `PR_MANAGER_FEATURE` is set when a feature is known). **Valid key strings:** a single printable ASCII character (case-sensitive — `S` ≠ `s`), `f1`–`f12`, or `ctrl+<lowercase letter>` — BubbleTea `KeyMsg.String()` spellings, which are lowercase (`f1`, not `F1`; `ctrl+x`, not `ctrl+X`). Config values are **normalised at load** by lowercasing the named-key forms (`F5`→`f5`, `ctrl+X`→`ctrl+x`) before validation/storage, so config, validation, and runtime matching can never disagree on casing; single printable characters are not case-folded. **Reserved (rejected at validation):** every built-in in §9.2 (`j k h l q ? o v d r a c m S T z n p f x A [ ] D L . J K u N` (`u` reserved for the §8.8 custom-actions menu, issue #26; `N` reserved for the notification-history pane, issue #29), arrows, `enter`, `space`, `esc`) plus `ctrl+s` (composer submit) and `ctrl+c`. Built-in keys cannot be rebound in v1 (remapping built-ins is a v2 candidate); validation collisions are config errors (§10.2 `config validate`).

### 9.5 Composer and prompts

- Comment/approve composer: multi-line textarea overlay; submit `Ctrl+S`, cancel `Esc`. Body written to a temp file and passed via `gh … --body-file` — never interpolated into a shell string.
- Merge confirm modal (§12) and all destructive confirms (`x`, `A`) are modal overlays requiring an explicit affirmative keypress; `Esc` always cancels. There is no keypress that merges without the modal.

---

### 9.6 Review tab (issue #37)

- The fifth and last tab. Rows are grouped by author (case-insensitive), oldest request first. Each row shows number, title and repo. With a snapshot it also shows checks, reviews and derivation, as on the PR screen. With no snapshot it shows the title only.
- `enter` opens the PR screen: Overview, Diff and Comments. Approve, comment and reply work for a Review PR. Tracking-only actions (mark, move, merge, and the rest) are refused with `not available for review PRs`. Custom actions are not refused: `u` runs the review actions.
- `u` opens the `review_actions:` menu (§8.8). With none configured it shows a notice, not an empty menu. A `confirm: true` action opens the confirm overlay first.
- `z` snoozes a row (writes `snoozed_until`). Snoozed rows are hidden and counted. `/` searches author, title and repo.
- **Dedupe:** a PR visible in Review is hidden from the other TUI tabs (Home, feature tree, counts) while it is visible there. Snoozed-in-Review PRs are not hidden. This applies to the TUI only. CLI output (`pr list`, `feature show`) is unchanged.

## 10. CLI

### 10.1 Parity rule

Every TUI action in §9.2 with a CLI equivalent **must** exist as a command calling the same core function. Navigation/view keys (`j/k`, collapse, panes) plus `J`/`K` feature ordering (issue #17, §4.2 — the TUI is where the order is felt) are the only TUI-only behaviour. The parity matrix (§10.4) is part of the spec and is covered by contract tests (§16).

### 10.2 Command surface

Global flags (all commands): `--json`, `--config-dir <path>`, `--yes` (skip confirmations; required for destructive ops when non-interactive), `--override-stack` (merge only, §12). `--help` on every command.

```
pr-manager version
pr-manager doctor [--json]                       # gh present+authed, config valid, daemon status, plist PATH contains gh's dir (§6), stale check
pr-manager config init [--force]                 # write starter config.yaml (hooks commented)
pr-manager config validate [--strict] [--json]   # YAML keys, placeholders (incl. quoting rule §8.2), keybinding collisions, repo URLs/hosts. Default: unknown keys are warnings (exit 0, listed); --strict makes them exit 2
pr-manager config path

pr-manager daemon run | install | uninstall | restart | status [--json]

pr-manager feature list [--archived] [--json]
pr-manager feature create <name> [--add <url> ...] [--var k=v ...] [--as-list k=a,b ...] [--stack <n>] [--hook '[...]'] [--schedule '[...]'] [--self-reviewed] [--snooze <dur>|--snooze-until <RFC3339>] [--on-merged keep|remove] [--icon <emoji>] [--color <name>] [--skip-global-defaults] [--json]   # upsert: existing non-archived feature merges new items (archived = exit 2); JSON extras in same transaction, strict duplicates; --on-merged sets/changes merged-PR handling (§4.2); --icon (one emoji grapheme) / --color (preset name, §4.2) are creation-time only — a value differing from an existing feature's stored decoration is exit 2 (same value = noop); on a new feature an omitted flag is randomized (issue #28: pool icon; preset color excluding the top two non-archived features' colors), an explicit flag always wins
pr-manager feature set-on-merged <name> keep|remove [--json]   # set merged-PR handling (same value = noop; archived = exit 2)
pr-manager feature show <name> [--json]
pr-manager feature archive <name> [--yes] [--json]
pr-manager feature unarchive <name> [--json]
pr-manager feature set-var <name> <key> <value> [--as-list] [--json]   # v2, §8.6
pr-manager feature unset-var <name> <key> [--json]
pr-manager feature list-vars <name> [--json]
pr-manager feature add-hook <name> <event> (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"]) [--mode per_pr|feature] [--json]
pr-manager feature remove-hook <name> <event> [--index N] [--json]
pr-manager feature list-hooks <name> [--json]
pr-manager feature add-schedule <name> <sname> --cron "<expr>" [--mode feature|per_pr] [--tz <zone>] [--expiry <dur>] (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"] | --actions '[...]') [--json]   # v2 (§8.7); creates schedule with ONE initial action (--timeout lands on it, command kind only; schedule-level --timeout removed) or 1+ actions via --actions JSON (not both); existing name = exit 2; --mode feature default (stored without mode field)
pr-manager feature add-schedule-action <name> <sname> (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"]) [--json]   # actions; identical action present = noop exit 0; unknown schedule = exit 2
pr-manager feature remove-schedule-action <name> <sname> [--index N] [--json]   # actions; --index optional iff exactly 1 action, required iff >1, out-of-range = exit 2; removing the last action = exit 2 (remove the schedule instead)
pr-manager feature remove-schedule <name> <sname> [--json]   # v2; absent name = exit 2
pr-manager feature list-schedules <name> [--json]   # v2; next-due + last fired slot (effective mode shown)
pr-manager feature apply-defaults <name> [--json]   # issue #11: backfill defaults template onto every PR (fill-missing only)

pr-manager pr list [--feature <name>] [--repo <owner/repo>] [--status <s>] [--open-only] [--json]
pr-manager pr show <PRREF> [--json]
pr-manager pr add <url> ... [--feature <name>] [--var k=v ...] [--as-list k=a,b ...] [--stack <n>] [--hook '[...]'] [--schedule '[...]'] [--self-reviewed] [--snooze <dur>|--snooze-until <RFC3339>] [--skip-global-defaults] [--json]     # feature required if stdin not a TTY; vars+marks land on every PR; JSON hooks/schedules same transaction (strict duplicates); defaults template copied at pr scope unless --skip-global-defaults (§8.6)
pr-manager pr untrack <PRREF> [--yes] [--json]
pr-manager pr move-feature <PRREF> --feature <name> [--json]  # TUI 'f'
pr-manager pr stack <PRREF> <position> [--json]
pr-manager pr mark self-reviewed <PRREF> [--unset] [--json]
pr-manager pr mark team-asked <PRREF> [--json]
pr-manager pr snooze <PRREF> (--for <dur> | --until <RFC3339>) [--json]
pr-manager pr unsnooze <PRREF> [--json]
pr-manager pr open <PRREF>                       # xdg/open browser; exit 0 after spawn
pr-manager pr diff <PRREF> [--json]              # text: raw diff; json: {patch, additions, deletions, files}
pr-manager pr re-request <PRREF> [--json]        # no --yes: re-requesting review is idempotent and low-risk (§12); the command itself is the confirmation
pr-manager pr approve <PRREF> [--body <text> | --body-file <path>] [--json]
pr-manager pr comment <PRREF> (--body <text> | --body-file <path>) [--json]
pr-manager pr comments <PRREF> [--json]     # live conversation, oldest first (drawer read parity)
pr-manager pr reply <PRREF> --thread <id> (--body <text> | --body-file <path>) [--json]
pr-manager pr merge <PRREF> [--method merge|squash|rebase] [--delete-branch] [--yes] [--override-stack] [--json]
pr-manager pr set-var <PRREF> <key> <value> [--as-list] [--repo <owner/repo>] [--json]   # v2, §8.6
pr-manager pr unset-var <PRREF> <key> [--repo <owner/repo>] [--json]
pr-manager pr list-vars <PRREF> [--repo <owner/repo>] [--json]
pr-manager pr add-hook <PRREF> <event> (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"]) [--repo <owner/repo>] [--json]
pr-manager pr remove-hook <PRREF> <event> [--index N] [--repo <owner/repo>] [--json]
pr-manager pr list-hooks <PRREF> [--repo <owner/repo>] [--json]
pr-manager pr add-schedule <PRREF> <name> --cron "<expr>" [--tz <zone>] [--expiry <dur>] (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"] | --actions '[...]') [--repo <owner/repo>] [--json]   # v2 (§8.7); ONE initial action as feature form, or 1+ via --actions JSON (not both); existing name = exit 2; PR schedules have no --mode
pr-manager pr add-schedule-action <PRREF> <name> (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"]) [--repo <owner/repo>] [--json]   # actions; identical present = noop exit 0; unknown schedule = exit 2
pr-manager pr remove-schedule-action <PRREF> <name> [--index N] [--repo <owner/repo>] [--json]   # actions; --index rules as feature form
pr-manager pr remove-schedule <PRREF> <name> [--repo <owner/repo>] [--json]   # v2; absent name = exit 2
pr-manager pr list-schedules <PRREF> [--repo <owner/repo>] [--json]   # v2; next-due + last fired slot; bad stored cron/tz = per-entry error field, non-fatal
pr-manager pr apply-defaults <PRREF> [--repo <owner/repo>] [--json]   # issue #11: backfill defaults template fill-missing (§8.6)

pr-manager config set-var <key> <value> [--as-list] [--json]   # v2: global vars (§8.6)
pr-manager config unset-var <key> [--json]
pr-manager config list-vars [--json]
pr-manager config defaults add-hook|add-hooks|remove-hook|list-hooks|add-schedule|add-schedules|add-schedule-action|remove-schedule-action|remove-schedule|list-schedules|set-var|set-vars|unset-var|list-vars   # issue #11: defaults template writers (§8.6); bulk --hooks/--schedules/--vars take one strict JSON array

pr-manager hooks list [--json]                   # GLOBAL scope only (v2 clarification): configured events + their commands (owner's own config, shown in full); per-entry hooks via pr|feature list-hooks
pr-manager hooks test <event> (--pr <PRREF> | --feature <name>) [--repo <owner/repo>] [--scope global|feature|pr|all] [--execute] [--json]
pr-manager hooks test schedule <name> (--pr <PRREF> | --feature <name>) [--repo <owner/repo>] [--execute] [--json]   # v2 (§8.4): 'schedule' special-cased before the known-event gate; --scope rejected; missing name = exit 2 listing the entry's schedule names; no --schedule flag form
pr-manager hooks log [--pr <PRREF>] [--scope <scope>] [--feature <name>] [--tail N] [--json]
pr-manager notifications list [--json]   # issue #29 (§8.5): global history of successfully fired notifications in the notifications_history_days window, newest first; --json rows carry timestamp/title/body/pr_url?/feature?/source/action?/event/scope/schedule?/via (snake_case, additive in schema_version 1); empty = exit 0 with an empty list. Completion records carry source=completion.

pr-manager completion <bash|zsh|fish>            # static shell completion script (Task 15 rename amendment); unknown shell exits 2
pr-manager review list [--json]                  # PRs that need my review (review.yaml), grouped by author; snoozed ones are counted, not listed (issue #37)
pr-manager review list-actions [--json]          # global review_actions: entries from config.yaml (§8.8)
pr-manager review run-action <PRREF> <action> [--yes] [--json]  # queue a review action for a Review PR (§8.8); confirm: true needs --yes (exit 4); daemon down = exit 2
```

Notes:
- Duration syntax (`--for`): `30m`, `24h`, `2d`, `1w` (and combos like `1h30m`).
- `pr add` with multiple URLs is atomic: all validate (parseable GitHub PR URL, not already tracked) or none is added; output lists each result.
- `feature create --add` applies the same atomic rule per URL set.
- **Defaults copy (issue #11, §8.6):** CLI `pr add` / `feature create --add` copy a non-empty `defaults:` template onto each added PR (pr scope, same transaction, `defaults_applied` reported per URL) unless `--skip-global-defaults`; TUI `p`/`n` never copy (§10.4). Explicit flags win per the §8.6 collision keys; a defaults collision never fails the add, an invalid template fails it atomically before anything is written.
- **One-command extras (issue #4):** `pr add`/`feature create` accept `--hook '<JSON array>'` and `--schedule '<JSON array>'` (strict decode, unknown fields exit 2; one item per action mirroring the YAML item shape `{"command": ..., "timeout_seconds": ...}` XOR `{"notify": {"title": ..., "body": ...}}`; per-item `"scope": "pr"|"feature"`, default `pr` on `pr add` / `feature` on `feature create`), plus `--self-reviewed` and `--snooze`/`--snooze-until`. All land in the creation transaction: any invalid item, or any duplicate (inside the array or already present on the target), fails the whole command with nothing written (`duplicate_hook`/`duplicate_schedule`/`duplicate_schedule_action`/`duplicate_var`, schedules reuse `schedule_exists`). Result JSON gains additive `hooks_applied`/`schedules_applied`. `feature create` on an existing non-archived feature upserts (new items only); archived stays exit 2. `add-schedule` gains `--actions '<JSON array>'` as an alternative to the single-action flags. Existing commands and their identity laws (e.g. `add-hook` identical = noop) are unchanged.
- `pr list` default output is the same tree as the TUI in plain text (respecting archived filtering, no colours when piped). `--json` returns the machine structure (§10.5).
- `pr diff --json` emits the patch as a JSON string (callers must expect large output; no pagination in v1).
- **v2 vars/hooks/schedules notes:** all `pr` commands above accept `--repo` (existing PRREF rule, §10.3). No confirm gates on the new removes (`requires_yes: false`, catalogued explicitly — confirm-gated ops are still exactly §10.6's list). `pr add --var/--as-list` vars land on **every** added PR; on the same-feature already-tracked noop-URL path they **apply** to that PR (set-var semantics) and output reports `vars_applied` per URL — never silently ignored; a different-feature duplicate stays exit 2 atomic (no vars applied anywhere). `hooks log` gains `--scope`/`--feature` (missing scope = global). `pr show`/`feature show` JSON gains additive `vars` (per scope), `hooks`, and `schedules` views. `daemon status` JSON gains `next_schedule` (§6). `list-schedules` next-due = `Next` after `max(now, last fired slot)`; an actions-less/old-shape schedule is **omitted** from `list-schedules` (tolerant list decode - no empty `actions:`, no error field), and `remove-schedule` on an old-shape/malformed node **succeeds** (recovery path); `add-schedule-action` on an old-shape/malformed node exits 2 (`<file>_invalid`, byte-identical file - remove + re-add to recover).
- **Actions flag matrix + codes** (`add-hook`/`add-schedule`/`add-schedule-action`; all exit 2 unless ok): `--command` only = ok; `--command` + any `--notify-*` = `conflicting_hook_kinds`; `--notify-body` (+ optional `--notify-title`) = ok notify; `--notify-title` without body, or empty/whitespace body = `invalid_notify_body`; plain-grammar title error = `invalid_notify_title`; `--timeout` with notify kind or non-positive timeout = `invalid_timeout`; `--notify-title ""` = absent title (ok with body); neither kind = missing-command/`invalid_hook_command`/`invalid_schedule_command` bar. `remove-schedule-action` codes: `schedule_action_index_required` (>1 action, no `--index`), `schedule_action_not_found` (out-of-range), `last_schedule_action` (last remaining action). JSON shapes: `HookMutationResult`/`HookListEntry` gain `kind?/notify_title?/notify_body?` (`command` now `omitempty`; command-kind JSON unchanged); `ScheduleMutationResult` reports the **affected** action per command (add-schedule = initial, add-schedule-action = added, remove-schedule-action = removed, remove-schedule = first action as it stood before removal; zero-action old-shape removal = all affected fields empty, timeout omitted) with `timeout_seconds` omitted for notify; `ScheduleListEntry` replaces top-level command/timeout with `actions[]` entries `{kind?, command?, notify_title?, notify_body?, timeout_seconds}` where `timeout_seconds` is **always present** (`0` for notify - list views show stored state, result objects omit). `pr show`/`feature show` embed the hook fields via `HooksView`. Node writer contract: `hookEntryNode` writes kind key first (notify writes `title` only when non-empty, then `body`); `scheduleEntryNode` writes `cron, timezone?, mode?, expiry?, actions:`.

### 10.3 PRREF resolution

Accepted, in order: full PR URL; `<number>` with `--repo <owner/repo>`; `<owner/repo>#<number>`; `<feature>/<repo>#<number>` disambiguation is unnecessary — owner/repo#number is globally unique in tracking because duplicate URLs are rejected (§4.2). Ambiguous or unknown PRREF → exit 2 with candidate list in the error. PRREFs always resolve against *tracking*, never against live GitHub search.

### 10.4 Parity matrix (normative)

`open→pr open`, `diff→pr diff`, `re-request→pr re-request`, `approve→pr approve`, `comment→pr comment`, `merge→pr merge`, `S→pr mark self-reviewed`, `T→pr mark team-asked`, `z→pr snooze/unsnooze`, `n→feature create (+pr add)`, `p→pr add`, `f→pr move-feature`, `x→pr untrack`, `A→feature archive/unarchive`, `[/]→pr stack`, `D→daemon *`, `L→hooks log`, `N→notifications list` (issue #29), `u→pr|feature run-action`, and on a Review row `u→review run-action` (§8.8), `?→--help`. (§9.4 owner keybindings have no CLI parity requirement — they are arbitrary shell.) **CLI-only in v1: vars/hooks/schedules management (no TUI editor) + the `defaults:` template copy and `config defaults ...` writers / `pr|feature apply-defaults` backfill (issue #11) — TUI `p`/`n` adds create entries with no copied defaults; CLI `pr add`/`feature create --add` of the same PR do copy (same PR via TUI vs CLI therefore differs by design, known and accepted)** — `pr|feature|config set-var/unset-var/list-vars`, `pr|feature add-hook/remove-hook/list-hooks`, and **v2 `pr|feature add-schedule/add-schedule-action/remove-schedule-action/remove-schedule/list-schedules` + `hooks test schedule`** (§8.6–§8.7, §8.4) have no TUI equivalent; the TUI shows the resulting state (unset-var notice, §8.6) but editing these blocks is CLI/hand-edit only. This is a named exception category, not a parity gap (parity rule is TUI→CLI; new core ops called CLI-only are declared here, not silent). `daemon status.next_schedule` is output-only (no TUI row required). Verified still accurate at v2 promotion: no TUI key or pane exists for vars/hooks/schedules editing. `J`/`K` feature ordering is the reverse exception (`TUI→CLI` partner does not exist, issue #17): a TUI-only persisted-order mutation by design (§4.2) — `feature list` output follows the order the TUI leaves behind, so no CLI command is missing.

### 10.5 Output and exit codes

- Success envelope (`--json`): `{"schema_version": 1, "ok": true, "data": …}`. Errors: `{"schema_version": 1, "ok": false, "error": {"code": "<machine_code>", "message": "…", "hint": "…"}}` to **stderr**, exit non-zero. Text mode mirrors the same fields human-readably. Warning conditions on success (e.g. repo auto-added, §4.1) appear as `data.warnings: […]` in JSON and a `warning:` line in text mode — never by corrupting stdout in JSON mode.
- Exit codes: `0` success (including idempotent no-ops, §10.6) · `2` usage/config/validation error · `3` GitHub/`gh` failure (auth, network, API) · `4` blocked by safeguard (§12; machine codes: `already_merged`, `already_closed`, `ci_not_green`, `conflicting`, `unresolved_threads`, `stack_blocked`, `confirmation_required`) · `5` daemon stale (only for commands whose `--json` output asserts freshness — `pr list/show` include `data.freshness`; exit stays 0 but `freshness.stale: true` unless `--require-fresh` is passed, which makes it exit 5).
- JSON schemas for `pr list/show`, `feature show`, `daemon status`, `hooks log` are defined by the implementation's types and locked by golden-file contract tests (§16); field names are snake_case and additive-only within `schema_version: 1` (sole exception: §19).

### 10.6 Idempotency and non-interactivity

- Re-marking an already-set flag (`self-reviewed` when set, `team-asked` within the same minute, archive an archived feature, add an already-tracked URL *by the same command that would add it again*) → exit 0, `data.noop: true`. Different-feature duplicate URL on `pr add` is **not** a no-op: exit 2 naming the owning feature.
- **Defaults noop-add identity (issue #11):** a same-feature already-tracked URL on `pr add` with a non-empty `defaults:` template (and no strict one-command extras) is a noop-add (`data.noop: true`) that still receives the template fill-missing per URL, reported as `defaults_applied` — the vars rule above, not strict-add treatment. Stamps fill-missing only (never reset `self_reviewed_at`). `pr|feature apply-defaults` run twice: second run is a noop, exit 0, no duplicates.
- **Hook/schedule-action noop identity:** identity = (kind, payload, timeout, mode) with effective-title normalization - absent title, empty title, and explicit `pr-manager` are the same action (stored title omitted when empty), so re-adding an identical hook or schedule action (incl. `add-schedule-action`) is exit 0 with `data.noop: true`. `remove-schedule-action` mirrors `remove-hook` index rules (§10.2 codes).
- When `--json` is set or stdin or stdout is not a TTY: never prompt. Missing `--yes` for a **confirm-gated** op → exit 4 `confirmation_required`. Confirm-gated ops are exactly: `pr merge`, `pr untrack`, `feature archive` — plus `pr|feature run-action` and `review run-action` **conditionally** (§8.8): only when the winning action carries `confirm: true` (the catalog states the conditional gate in the command text; static `requires_yes` stays false). (Approve/comment/re-request are not confirm-gated — the explicit command/flags are the intent; the TUI composer/modal still guard them interactively.) Missing required flags → exit 2. Editor-based input never occurs; `--body/--body-file` only.
- All mutating commands print the resulting entity (or its URL/name list) in `--json` mode, so callers never need a follow-up read to confirm effect.

---

## 11. GitHub write operations

All writes go through `gh` (owner auth). Exact mechanisms:

| Op | Mechanism |
|---|---|
| Open in browser | `gh pr view <n> --repo <r> --web` |
| Diff | `gh pr diff <n> --repo <r>` |
| Re-request review | One `gh api` POST per reviewer kind: users → `repos/{owner}/{repo}/pulls/{n}/requested_reviewers -X POST -f reviewers[]=<login>…`; teams → same endpoint with `-f team_reviewers[]=<slug>…` (reviewer kind comes from the `reviewRequests` union, §5 — a team slug passed as a user login is a 422). Reviewer set = current `reviewRequests` (users+teams); if empty, falls back to logins of past reviewers from `latestReviews` (users only, deduplicated, excluding the owner). Empty result → error "no reviewers to re-request", exit 2. |
| Approve | `gh pr review <n> --repo <r> --approve [--body-file <tmp>]` |
| Comment | `gh pr review <n> --repo <r> --comment --body-file <tmp>` (PR-level review comment; creates a pending review submitted immediately — documented behaviour). Side effect (accepted, §18): it adds a COMMENTED entry to `latestReviews`; derivation is insulated because effective-changes-requested keys off `reviewDecision`, not `latestReviews` (§5) |
| Comments list / drawer top-level / reply | Live GraphQL (`comments`, `reviews`, `reviewThreads` incl. bodies + thread ids; fetched on open like diff, never polled into `state.yaml`); top-level send `gh pr comment --body-file`; thread reply `addPullRequestReviewThreadReply` mutation (body in stdin JSON variables, never argv) |
| Merge | `gh pr merge <n> --repo <r> --<method> [--delete-branch]` |

Composer bodies are written to a `0600` temp file and passed by path; deleted after the call. Bodies are never shell-interpolated (§9.5).

---

## 12. Merge/approve safeguards

Shared by TUI modal and CLI (CLI: preflight runs identically; failures exit 4 with the machine code; modal-only warnings become required flags):

**Hard blocks** (merge refused, `pr-manager` will not call `gh pr merge`):
- `already_merged` / `already_closed` — live PR state is MERGED / CLOSED at preflight. This is the sole hard block when it holds; the checks below are not evaluated on a finished PR. (An empty live state — older fakes/snapshots only; `gh` always returns OPEN, MERGED, or CLOSED — is treated as open.)
- `ci_not_green` — CI failed or pending at merge time (fresh snapshot required: preflight re-fetches this one PR live via `gh` regardless of daemon state, so a stale `state.yaml` can never green-light a merge). Exception: a `require_ci: false` repo (§4.1) with **zero** checks does not trip this block; any check that exists and is failed/pending still does.
- `conflicting` — mergeable = CONFLICTING live.
- `unresolved_threads` — unresolved count > 0 live.

**Warnings** (shown in modal / require `--override-stack` on CLI):
- `stack_blocked` — a lower stack sibling in the same feature+repo is open/unmerged. TUI modal: explicit "Merge anyway?" second confirm. CLI: `--override-stack` required, else exit 4.

**Informational in modal/output:** reviewDecision, draft state (gh will refuse draft merges; tool surfaces gh's error as exit 3 if attempted), check summary, merge method, delete-branch setting.

Approve has no preflight blocks (approving is always safe to attempt; gh failures surface as exit 3). Re-request has no blocks beyond the empty-reviewer error (§11).

---

## 13. Performance and memory budgets

Hard requirements, verified in acceptance testing (§17) with `/usr/bin/time -l` (peak RSS) on the owner's machine:

- `pr-manager daemon run` idle (between polls): **peak RSS < 25 MB**.
- `pr-manager` TUI idle at a 55-PR tree: **peak RSS < 40 MB**.
- Poll of 55 PRs across 6 repos: ≤ 6 GraphQL requests, completes < 10 s on a healthy network (budget, not a guarantee of GitHub's latency).
- YAML files re-parsed only on mtime change; state snapshot held in memory as plain structs (no ORM, no embedded DB).
- Consequence: a compiled, low-memory implementation is required. A Python/Textual implementation was considered and rejected on memory grounds; the stack is otherwise not a requirement — any implementation meeting §13 and §16 contracts is acceptable.

---

## 14. Security and trust boundaries

- `config.yaml` hook actions (`command` via `sh -c`; `notify` direct to the OS notification surface) and keybindings execute with the owner's privileges, unattended, from the daemon. This is the tool's defining feature and its main risk surface; it is mitigated only by: placeholder shell-escaping (§8.2), bodies-never-interpolated (§11), `0600` temp files, a complete append-only action log (§8.5), and the fact that the config can be written only by someone who already has local file access as the owner. **Since stage (a) (§8.6), `tracking.yaml` is trusted-code-equivalent too:** per-entry `hooks:` there are daemon-executed actions (shell commands or OS notifications) and per-entry/global `vars:` feed them, so anyone who can write `tracking.yaml` (or run `add-hook`/`set-var`) controls code the daemon runs unattended — same trust class as `config.yaml` and shell rc files. **v2 schedules extend this:** per-entry `schedules:` actions in `tracking.yaml` are likewise daemon-executed unattended (anyone who can write `tracking.yaml` or run `add-schedule`/`add-schedule-action` - **including `--notify-*` forms: notify-only adds are NOT exempt from the owner-confirmation rule, and skill/agent safety text names the `--notify-*` forms explicitly** - plants them), and rendered var values land in `actions.log`, `daemon.log` command dumps, `hooks test` stdout, and `pr show` JSON (§8.6 secrets warning: var keys matching `token|password|secret|api_key|apikey|auth|session|webhook|bearer|credential|private` warn at validate - vars are **not** secrets, D10). **Notify renders var values to the OS notification surface:** title/body text (including rendered var values) may be visible in, and persisted by, the OS notification UI - the vars-not-secrets warning extends to notify text; never put a secret in a var referenced by a notify body/title. Keybindings remain owner code in `config.yaml` (same class). **Issue #11 extends this class, not its membership:** every `config defaults ...` writer and `pr|feature apply-defaults` plants template actions that the daemon later executes unattended once copied onto PR entries — and plain CLI `pr add` / `feature create --add` with a non-empty `defaults:` block does so **implicitly** (no per-add flag names the copy; `--skip-global-defaults` opts out). Agent/skill safety text names all of these (`add-hook`-class rule, notify forms included).
- Shipped defaults execute **nothing** external (hooks empty/commented). `pr-manager config init` prints this explicitly.
- The tool never accepts PR URLs, titles, or any GitHub-sourced string as a command, path, or shell fragment except through the escaped-placeholder/env channels (§8.2).
- No telemetry, no crash reporting, no network destination other than `gh`'s own GitHub API traffic and the owner's hook commands.
- Merge preflight (§12) always re-reads live GitHub state; tracking/state files can never be hand-edited into causing an unsafe merge beyond GitHub's own protections.

---

## 15. Error handling summary

| Situation | Behaviour |
|---|---|
| Malformed YAML (hand edit) | Precise parse error, exit 2 (CLI) / daemon logs and keeps polling with last-good in-memory config, banner in TUI; files never auto-reset |
| `gh` missing / unauthenticated | `doctor` diagnoses; daemon records `poll_error`, backs off (§5); writes fail exit 3 |
| Daemon down | TUI/CLI keep working on last snapshot with staleness labelling (§9.3, §10.5) |
| Hook command fails/times out | Logged (§8.5), dedup state still advances (§7.2 D17), other hooks/events unaffected. Schedule slot is spent in the same state write before running (at-most-once, §8.7); dropped slots log one summary record/poll/schedule (D27) |
| Hand-edit races a TUI save | Reload-and-reapply or clean failure (§4) |
| Lockfile held by a live PID (incl. across sleep/wake) | Wait up to 30 s, then clean error; broken only if PID is dead (§4) |
| Duplicate/unknown feature or PRREF | Exit 2 with candidates (§10.3) |
| Merge safeguard trips | Exit 4, machine code, `gh pr merge` never invoked (§12) |

---

## 16. Testing strategy

- **Unit (table-driven):** status derivation (§7.1 precedence), CI green/pending/failed/**none** rules (§5), effective-changes-requested bypass incl. the vacuous-truth case (CR → COMMENTED, not re-requested: no bypass) and its re-requested counterpart (§5), stack-blocked computation, reminder timing with an injected fake clock (§7.3), dedup-key construction per event (§7.2), placeholder shell-escaping against hostile titles **and** the quote-state scanner (`"Hello {{title}}"` rejected, bare tokens accepted, §8.2), PRREF resolution, stack renumbering, keybinding normalisation (`F5`/`ctrl+X` → lowercase, §9.4), `actions.log` lock/rotation under concurrent append (§8.5).
- **Fake-`gh` harness:** tests put a stub `gh` script first on `PATH` serving canned GraphQL JSON and recording write calls. No test touches real GitHub. The stub is also how §12 preflight and §11 write mechanisms are verified (assert exact `gh` argv).
- **CLI contract tests:** golden JSON for `pr list/show` at `schema_version: 1`; exit-code table (§10.5); non-TTY behaviour (no prompts, `confirmation_required`); idempotent no-ops (§10.6).
- **TUI tests:** ratatui `TestBackend` scripts for tree navigation, modal flows (merge blocked path must never reach the write call), composer submit/cancel.
- **Daemon integration test:** fake-`gh` sequence (pending → approved → merged) across polls asserting event order, dedup (no refire on re-poll), and action-log contents.
- Run: `cargo test --manifest-path rust/Cargo.toml` (build; see `README.md`) — implementation-phase detail of exact commands lives in the plan, not this spec.

---

## 17. Acceptance criteria (v1 done when all hold)

1. `config init` + hand-edit `tracking.yaml` with the owner's real features/PRs → TUI tree renders Feature > Repo > PR with correct repo grouping, stack order, and statuses matching GitHub.
2. Daemon under launchd survives reboot; within one poll interval of a real review/CI transition on a tracked PR, the owner's configured hook command runs and appears in `hooks log`.
3. `reminder_due` fires at configured timeout, repeats at configured interval, stops on approval/snooze/re-ask; verified once against a real waiting PR and in fake-`gh` tests.
4. Stack behaviour: lower PR merged → `stack_unblocked` fires for the next PR; merge of a stack-blocked PR via CLI without `--override-stack` exits 4; via TUI requires the second confirm.
5. Merge hard blocks (§12) verified in fake-`gh` tests for each machine code; live preflight re-fetch verified by stub argv assertions.
6. Every §10.4 parity row has a working CLI command producing `--json` per §10.5; an agent-scripted sequence (create feature → add PR → mark self-reviewed → show) completes non-interactively.
7. Memory budgets (§13) measured and recorded on the owner's Mac.
8. `doctor` clean: gh authed, config validates, daemon loaded, state fresh, and the launchd plist's `PATH` contains `gh`'s directory (§6) — verified by simulating the launchd environment, not the interactive shell's.
9. No SQLite file, no server process, no token anywhere on disk (only YAML/JSONL/log files in the config dir).
10. Post-write freshness (asynchronous): after `pr-manager pr approve` (or TUI `a`), the daemon **begins** polling immediately on `SIGUSR1` — `state.yaml generated_at` advances (or a poll is observably in flight) within seconds, not after a full poll interval. The criterion does **not** assert synchronous completion: `approve && show` in one script may legitimately read pre-poll state (§6), and the test polls `show` with a timeout until `generated_at` passes the write.

---

## 18. Deferred / explicitly open for reviewer suggestions

These were decided or consciously deferred during owner grilling; a reviewer may challenge them, but each has a recorded owner decision behind it:

- **Checkout** of PR branches — owner cut from v1 (existing clones used manually).
- **Auto-discovery** of `author:@me` PRs / Unfiled bucket — owner chose manual paste only.
- **Stack linking** is manual order — GitHub base/head auto-detection was proposed and rejected by owner.
- **Feature rename/delete CLI commands** — YAML hand-edit is the v1 path.
- **Rebinding built-in keys** — fixed keymap in v1; owner keys are additive only.
- **Cancelled CI = failed** (§5) — retained deliberately: conservative for merge safety, and the `STARTUP_FAILURE`/`STALE` (failed) vs `ACTION_REQUIRED` (pending) mapping keeps non-green conclusions from ever reading as green. Known cost: manually-cancelled workflows on the latest head can fire `ci_failed` hooks.
- **PR-level `--comment` review semantics** (§11) — retained. Its COMMENTED `latestReviews` side effect is neutralised for derivation by keying effective-changes-requested off `reviewDecision` (§5): a COMMENTED review after CHANGES_REQUESTED does not clear the status.
- **GitHub Enterprise hosts** — `github.com` only in v1 (§4.1); host-qualified repo names are a schema change, deferred.
- **Binary name** `pr-manager` is a placeholder.
- **TUI archived-features toggle** — archived features are CLI/YAML-managed in v1 (§9.1).

## 19. Schema versioning

`config_version`, `tracking_version`, `state_version`, JSON `schema_version` all start at 1. The issue #11 `defaults:` block is registered in `ConfigSchema` (PR-scope dynamic schemas + fixed `stamps` keys) as an additive v1 field — no `config_version` bump. Rules: readers reject higher major versions with a clear error; within v1, fields are additive-only; unknown YAML keys are a validation **warning** (not silent ignore, not fatal) by default — implemented by walking the `yaml.Node` tree against known schema keys (strict decoding alone is fatal-only) — and a hard error under `pr-manager config validate --strict` (§10.2), for CI/scripted checks. Exception (2026-12-15): `derivation.review_request_count` removed from `pr show` output (see top amendment); derivation-block duplication of `snapshot.review_requests` dropped.
