# SPEC: pr-manager — Personal PR Tracker TUI/CLI

> **Rename amendment (2026-12-11, Task 15):** the tool formerly named `prtui` is renamed to `pr-manager` throughout (binary, Go module, repo `~/PycharmProjects/pr-manager`, config dir `~/.config/pr-manager`, launchd label `com.pr-manager.daemon`, env prefix `PR_MANAGER_`); SPEC v1.2 behaviour is otherwise unchanged, and `pr-manager completion <bash|zsh|fish>` is added.
>
> **Agent-setup amendment (2026-12-11, Task 16):** a hog-style "Setup for agents" surface is added — `pr-manager commands [--json]` (machine-readable catalog derived from the single completion-spec table: description, positional arguments as parsed, flags with `takes_value`, `effect`, `requires_yes`, plus global flags and exit codes), `pr-manager skills list|search|read|add` (two embedded skills, `pr-manager` and `stacked-pr-review`, in `skillsdata/*.md`; `add` copies to `<skills-root>/<name>/SKILL.md`, default root `.claude/skills` when `./.claude` exists else `.agents/skills`, existing file without `--force` is `already_exists` exit 1), and `pr-manager agent setup [--file <path>] [--dry-run]` (idempotent marked snippet block in `./AGENTS.md` by default). CLI+JSON remains the agent interface and there is deliberately no MCP server; GitHub access still rides the owner's `gh` login. SPEC v1.2 behaviour is otherwise unchanged.

- **Version:** 1.2 (2026-12-11; v1.1 incorporated external review #1 — hook quoting, launchd PATH, GraphQL union/pagination, status/reminder/dedup/file-safety; v1.2 incorporates review #2 — vacuous-truth CR bypass, baseRefOid/StatusContext schema fixes, quote-state validation, CI-none event, log lock, key casing, SIGUSR1 async criterion)
- **Status:** Owner-confirmed intent. Pending external review for suggestions before build.
- **Working name:** `pr-manager` (rename freely; spec uses it throughout)
- **Owner/user:** Single user, single Mac. Local files only. No server, no sync, no multi-user.

---

## 1. Objective

Replace a browser tab-group used as a PR to-do list (~55 open PRs across 6 repos) and unreliable phone notifications with one local tool that:

1. Tracks owner-filed PRs in a collapsible **Feature > Repo > PR** tree, with per-PR status and CI state.
2. Watches tracked PRs in the background (daemon) and, on state transitions or reminder timeouts, **executes shell commands the owner configured** — macOS notifications, Orca/Slack pings, anything. The tool ships no built-in external posting.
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
- Built-in Slack/Orca/email notifications. Those exist only if the owner writes them as hook commands.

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
| **Hook** | Owner-configured shell command(s) bound to an event (§8). Hooks are the *only* way events produce side effects outside the tool. |
| **PRREF** | How a PR is addressed on the CLI (§10.3). |

---

## 3. Architecture

```
                ┌────────────────────────────────────────────┐
                │              pr-manager binary (Go)             │
                │                                            │
  pr-manager (TUI) ──┤  ┌─────────┐   ┌──────────────────────┐    │
  pr-manager <cmd> ──┼─►│  core   │──►│ yaml store (files)   │    │
  pr-manager daemon ─┤  │ commands│   │ config/tracking/     │    │
                │  └────┬────┘   │ state / actions.log  │    │
                │       │        └──────────────────────┘    │
                │  ┌────▼──────────────────────────────┐    │
                │  │ github client (gh + GraphQL)    │────┼──► gh binary (owner's auth)
                │  │ hooks runner (sh -c)            │────┼──► owner's commands (Orca, osascript, …)
                │  │ engine (status, events, timers) │    │
                │  └─────────────────────────────────┘    │
                └────────────────────────────────────────────┘
```

- **One Go binary**, three entry modes: TUI (BubbleTea), CLI commands, `daemon` loop. No other processes are spawned permanently; `gh` and hook commands are short-lived children.
- **Core layer rule:** every mutating/reading operation is a core function. TUI keypresses and CLI commands are two thin adapters over it. *Parity is enforced by construction (§10.1), not by discipline.*
- **Daemon** (`pr-manager daemon run`, installed via launchd, §6) is the only writer of `state.yaml` and the only executor of event hooks. The TUI and CLI read state; CLI/TUI writes go to `tracking.yaml` (owner data). Hook commands fired from manual CLI actions do not exist — hooks fire only on daemon-detected events (`hooks test --execute` excepted).
- **No SQLite, no server.** §4 defines the file layout. The earlier SQLite plan was rejected by the owner in favour of human-editable YAML everywhere.
- **Post-write freshness:** after any successful GitHub write (approve/comment/merge/re-request, §11), the writer best-effort sends `SIGUSR1` to the daemon PID recorded in `<config-dir>/daemon.pid` (§6), triggering an immediate poll+state rewrite so TUI/CLI don't show pre-write status for up to a poll interval. Signal failure is silently ignored (daemon may be absent); single-writer ownership of `state.yaml` is preserved because only the daemon ever writes it.

### Capability map and build order

| Module | Responsibility | Depends on |
|---|---|---|
| `store` | YAML load/save (atomic), locking, schema validation | — |
| `github` | `gh` GraphQL fetch per repo, review/CI/thread parsing | `store` (types only) |
| `engine` | Status derivation, stack computation, event detection/dedup, reminder timers | `store`, `github` |
| `hooks` | Placeholder/env rendering, `sh -c` execution, action log | `engine` (event context) |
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
| `ui.yaml` | TUI only | No | View state only: `collapsed: [{feature, repo}]` entries (§9.1). Kept out of `state.yaml` so the daemon file stays single-writer and collapse toggles don't churn snapshot mtimes. |
| `actions.log` | Daemon (append JSONL) | No | One line per hook execution (§8.5) |
| `daemon.pid` | Daemon | No | PID of the running daemon; written at startup, removed on clean exit (§6) |

Write rules:
- Every YAML write is **atomic**: write temp file in same dir, `fsync`, rename over target.
- Every YAML write is serialised through that file's lockfile (`<file>.lock`, `O_EXCL` create containing `pid` + timestamp) — this applies to `tracking.yaml` too, so parallel CLI/TUI writers (e.g. two agent calls) cannot interleave. A lock older than 10 s is broken **only if** its recorded PID is dead (`kill(pid, 0)` fails with ESRCH) or unparseable; a lock held by a live PID is waited on (with a 30 s total timeout → clean error). The PID check is what makes this safe across macOS sleep/wake, where wall-clock age alone would break a live lock on resume.
- Before any `tracking.yaml` write, re-read the file and compare mtime/hash against what the writer loaded. If it changed on disk (owner hand-edited), reload and re-apply the mutation on the fresh content; never blind-overwrite. If re-apply is impossible (e.g. the feature being archived was deleted by hand), fail with a clear error and change nothing. The lockfile closes the writer-vs-writer race; the hash check covers the human-editor case the lock cannot see.
- **`config.yaml` and `tracking.yaml` are edited via YAML node trees** (Go `yaml.Node` read-modify-write), never by marshaling structs over the file. This preserves owner comments and formatting — critically the commented-out hook examples in a stock `config.yaml` — when the tool itself mutates these files (repo auto-add §4.1, any TUI flag toggle). `state.yaml`/`ui.yaml` are machine-only and may be struct-marshaled freely.
- A malformed hand-edited YAML must produce a precise error (`file:line`-style message from the parser) and a non-zero exit; the tool must never silently reset a user's file to defaults.

### 4.1 `config.yaml` schema (v1)

```yaml
config_version: 1

poll_interval_seconds: 90        # daemon poll period; clamped to [15, 3600]

repos:                           # predefined repo groups, display order = list order.
  - name: delightiq/diq-backend  # github.com <owner>/<repo> ONLY in v1 (no Enterprise hosts)
    require_ci: true             # false = PRs with zero checks are never ci_pending (§5/§7)
  - name: delightiq/diq-frontend
  # …owner's remaining repos

reminder:
  timeout_hours: 48              # waiting-on-reviewer this long -> reminder_due
  repeat_hours: 24               # then repeat this often until state changes

merge:
  method: merge                  # merge | squash | rebase  (gh pr merge --<method>)
  delete_branch: false

hook_defaults:
  timeout_seconds: 30            # per-command timeout; per-hook override allowed

hooks:                           # event -> ordered list of commands (§8). Ships empty.
  # review_approved:
  #   - command: "terminal-notifier -title \"$PR_MANAGER_PR_NUMBER approved\" -open $PR_MANAGER_PR_URL"

keybindings:                     # extra owner keys -> shell command, same context as hooks (§9.4)
  # G: "open -a Slack && echo watching {{pr_url}}"
```

- A PR URL whose repo is absent from `repos:` is still trackable: on add, the tool appends the repo to `repos:` (in TUI after a one-line confirm; in CLI automatically, reported in output as a warning field), editing via YAML node tree so existing comments survive (§4). Predefined means "never asked twice", not "closed set". New entries default `require_ci: true`.
- **`github.com` only in v1.** `repos:` names and tracked PR URLs must be `github.com/<owner>/<repo>`; a URL with any other host is rejected at add time (exit 2). Enterprise support would be a schema change to `host/owner/repo` — deferred (§18).
- Per-feature and per-PR reminder overrides: a feature entry may carry `reminder: {timeout_hours, repeat_hours}`; a PR entry may carry the same. Precedence: PR > feature > config.
- Optional daemon environment override: `environment: {PATH: "/opt/homebrew/bin:/usr/bin:/bin"}` — used verbatim in the launchd plist (§6) instead of the captured shell PATH. Other variables follow the same block shape.

### 4.2 `tracking.yaml` schema (v1)

```yaml
tracking_version: 1
features:
  - name: Entity resolution        # unique, case-sensitive; the feature's identity
    archived: false
    reminder:                     # optional override block
      timeout_hours: 72
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1                  # position within this feature+repo; contiguous from 1
        self_reviewed_at: 2026-12-11T10:00:00Z   # optional
        team_asked_at: 2026-12-11T11:00:00Z      # optional
        snoozed_until: 2026-12-13T09:00:00Z      # optional
      - url: https://github.com/delightiq/diq-backend/pull/7003
        stack: 2
```

- Feature identity is its name (renaming a feature = hand-edit or future command; no rename command in v1, YAML is the escape hatch). **Name uniqueness includes archived features**: `feature create` with an archived feature's name is rejected (exit 2, hint: unarchive it) — silently resurrecting or shadowing an archived feature would corrupt the identity model.
- `stack` values within a feature+repo are always contiguous `1..N` after any mutation (add appends `max+1`; untrack/move renumbers).
- Duplicate URL anywhere in tracking is an error at load/add time (a PR lives in exactly one feature).
- **`pr move-feature` semantics:** the whole PR entry moves — `self_reviewed_at`, `team_asked_at`, `snoozed_until` and any per-PR reminder override are preserved (they describe the PR, not the feature). In the destination it is appended at `max+1` for its feature+repo; the source feature+repo renumbers contiguously. Its `state.yaml` snapshot/fired-keys carry over unchanged (keyed by URL, §5).
- **Full-key completion on every save:** every entry the tool writes carries every v1 key — Active fields as real nodes, optional fields commented out when unset — so the owner never has to remember key names. This also covers hand-added entries and hand-deleted keys: the next tracking save restores missing keys (defaults for Active-with-default fields, commented template lines for optional fields, contiguous stack renumber). Keys with no default and no value (`name`, `url`) cannot be invented: a save that finds them missing fails precisely and writes nothing — for every tracking write, including unrelated ones, until the hand edit is fixed. Entries the current operation did not touch are completed too (keys added active-or-commented, pairs in spec order, stacks renumbered contiguous); non-template owner comments and values are preserved. Driven by one registry (`TrackingField` specs in `internal/store/schema.go`): entry constructors, the unknown-key schema, and the completer all derive from it, so adding a future key is one registry entry and the template rule cannot drift. Read-only commands and the daemon never rewrite the file; completion happens on the next CLI/TUI tracking write.
- **Dynamic blocks `vars:` / `hooks:` / `schedules:` (stage a, SPEC-HOOKS-V2 §2.2–§2.3):** feature and PR entries may carry these opaque dynamic-map blocks (order: after `archived`/`stack`, before `reminder`/`prs`). The completer never recurses into, reorders, or strips comments inside them; absent renders one commented template line, an empty block deletes the key, duplicate literal keys inside fail the save. `schedules:` shape lands in stage (d); it decodes tolerantly until then (§8.6).

### 4.3 `state.yaml` schema (v1, daemon-owned exclusively)

```yaml
state_version: 1
generated_at: 2026-12-11T12:00:00Z        # last successful poll
poll_error: ""                            # last poll error, "" if healthy
prs:
  "https://github.com/delightiq/diq-backend/pull/7002":
    snapshot: {…GitHub fields, §5…}
    waiting_since: 2026-12-10T09:00:00Z   # reminder clock origin, §7.3 lifecycle
    last_reminded_at: 2026-12-12T09:00:00Z
    unresolved_epoch: 0                   # increments whenever unresolved count decreases (§7.2)
    cr_reviewers: ["alice"]               # reviewers recorded as CHANGES_REQUESTED while reviewDecision was CR; removed on their APPROVED (§5)
    fired:                                  # dedup keys, event -> key (§7.2)
      review_approved: "ankushchavan1:2026-12-11T10:22Z"
```

`ui.yaml` (TUI-owned, separate file): `collapsed: [{feature: "Entity resolution", repo: null}, {feature: "Entity resolution", repo: "delightiq/diq-backend"}]` — **structured entries, never `"feature/repo"` path strings**, because feature names may contain `/`.

---

## 5. GitHub data

- Access is exclusively via the owner's `gh` CLI (existing auth). The tool stores **no tokens** and implements no HTTP GitHub client of its own.
- Per poll, per repo with ≥1 tracked *open* PR: **one** GraphQL query fetching all tracked open PR numbers for that repo (up to 100 PRs/query; chunked beyond).
- Merged/closed PRs are **not** re-fetched every poll. Fetch rule per tracked PR: fetch if it has **no snapshot yet** or its snapshot `state == OPEN`. The poll on which GitHub reports it merged/closed records the terminal snapshot, fires the terminal event, and stops fetching it. **Baseline rule:** a PR whose *first-ever* snapshot (no prior snapshot existed) is already MERGED/CLOSED records a silent baseline — no `pr_merged`/`pr_closed` event (the owner pasted a finished PR; nothing "happened"). Re-adding a merged PR URL is allowed; it renders as merged and is not polled.
- **Garbage collection:** each poll, the daemon prunes `state.yaml` PR entries whose URLs are no longer in `tracking.yaml`. Untrack-then-retrack therefore starts with a clean snapshot, `waiting_since`, and fired-keys (first snapshot after re-track follows the baseline rule above if terminal; if still open, events fire normally from the new baseline).
- Fields per PR: `number, title, url, state, isDraft, mergeable, reviewDecision, headRefOid, baseRefName, baseRefOid` (a **direct scalar field on PullRequest**, like `headRefOid` — there is no `baseRef { oid }` sub-selection to write; `baseRef` is a Ref whose oid lives under `target`), `headRefName, updatedAt, additions, deletions, changedFiles`, plus connections:
  - `statusCheckRollup.contexts` — a paginated connection of a **union**: `CheckRun {name, status, conclusion, completedAt}` or legacy `StatusContext {context, state, createdAt}`. Normalise both into internal checks `{name, category, completedAt}` per the mapping below; a StatusContext's `createdAt` maps into the internal `completedAt` (it has no `completedAt` of its own — §7.2 `ci_passed` dedup needs the mapped value). A null `statusCheckRollup` (0-check commits) normalises to an **empty check list**, never an error.
  - `latestReviews` (connection) `{author {login} (nullable — deleted users have null author; bots appear as normal logins), state, submittedAt, commitOid}`
  - `reviewRequests` (connection) `{requestedReviewer}` — a **union of User `{login}` or Team `{slug}`**; both kinds are preserved distinctly (needed by §11 re-request).
  - `reviewThreads` (connection) `{isResolved}` — only the count of unresolved is retained.
- **Pagination:** every connection above is fetched with `first: 100` and followed via `pageInfo {hasNextPage, endCursor}` until exhausted (hard cap 100 pages per connection per PR per poll — exceeding it records a `poll_error` warning, never a silent truncation). This applies to the rollup contexts as well; >100 checks on one commit must not read as "all green".
- Parse/derivation rules (all in `engine`, unit-tested). CI is categorised per check first:
  - CheckRun → **green** if `status == COMPLETED` and conclusion ∈ {`SUCCESS`, `SKIPPED`, `NEUTRAL`}; **failed** if conclusion ∈ {`FAILURE`, `TIMED_OUT`, `CANCELLED`, `STARTUP_FAILURE`, `STALE`} (cancelled-as-failed is deliberate, §18); **pending** otherwise (`QUEUED`/`IN_PROGRESS`/`WAITING`/`REQUESTED` statuses, or conclusion `ACTION_REQUIRED` — needs a human approval before it can run, so it blocks green but is not a failure).
  - StatusContext → **green** if `state == SUCCESS`; **failed** if `state` ∈ {`FAILURE`, `ERROR`}; **pending** if ∈ {`PENDING`, `EXPECTED`}.
  - **CI green:** ≥1 check and every check green. **CI failed:** any check failed. **CI pending:** any check pending and none failed, **or zero checks when the repo has `require_ci: true`** (§4.1) — including on the very first snapshot (no one-poll grace period, no fall-through to `self_review`). **CI none:** zero checks and `require_ci: false` — counts as green-equivalent for *awaiting/ready* derivation and for the §12 merge preflight (but any check that *does* exist and fails still fails CI). CI-none is **not** CI green for event purposes: it never fires `ci_passed` (§7.2); only a transition into actual green (≥1 check, all green) does. (If checks later appear and pass, that `none → green` transition does fire.)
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
- `pr-manager daemon status` — launchd loaded?, PID (from `daemon.pid`), plist `PATH`, last poll time, last error, consecutive failures, next poll in. `--json` supported.
- `pr-manager daemon restart` — `launchctl kickstart -k`.
- **Log rotation:** at startup, if `daemon.log` exceeds 10 MB it is renamed to `daemon.log.1` (older generations shifted/deleted, max 3 kept) before opening the new one. launchd itself never rotates; startup-time rotation bounds growth without in-flight file surgery.
- `pr-manager doctor` (§10.2) verifies the **launchd environment**, not just the interactive shell: it reads the installed plist's `EnvironmentVariables.PATH` and checks that the directory containing the `gh` resolved from the *current* shell's PATH is present in it; absence is a doctor failure naming the fix (`pr-manager daemon install` again).
- The TUI does **not** require the daemon: with no daemon, `state.yaml` simply goes stale and §9.3 staleness warning applies. `pr-manager` (TUI) offers `D` key / `daemon install` hint in that case but never auto-installs launchd entries silently.

---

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
| 11 | `self_review` | none of the above and `self_reviewed_at` unset — i.e. "yours to look at" |

The `ready_to_merge` **event** (§7.2) fires on transition into status 8. An approved, green, stack-clear PR with unresolved threads sits at status 9 with the thread badge until they clear.

Badges independent of primary status (shown alongside): unresolved-thread count (>0), `blocked-by-stack #<lowest blocking PR number>`, `snoozed until <time>`, `self-reviewed`, `team-asked <age>`, `waiting <age>`.

### 7.2 Events (daemon-detected transitions only)

An event fires when the freshly polled snapshot differs from stored snapshot in the event's dimension **and** its dedup key (§ below) differs from `state.yaml`'s stored key for that PR+event. After firing (success or failure of commands), the key is updated — a failed hook is logged, *not* retried on the next poll (no silent double-send; owner can re-run via `hooks test --execute`).

| Event | Fires when | Dedup key material |
|---|---|---|
| `review_approved` | reviewDecision transitions to APPROVED | approving reviewer(s) + latest approval `submittedAt` |
| `review_changes_requested` | a reviewer whose latest review becomes CHANGES_REQUESTED | reviewer + that review's `submittedAt` + `commitOid` |
| `new_unresolved_comment` | unresolved-thread count increases vs. previous snapshot | headOid + count + `unresolved_epoch`; the epoch increments every poll where count *decreases* (§4.3), so 1→2→1→2 on one head fires again instead of colliding with the first `oid:2` |
| `ci_passed` | CI category transitions into **actual green** (≥1 check, all green) from any non-green category — pending, failed (a re-run of a flaky job on the same headOid fires), or none (checks appear already-passing). CI-**none** itself never fires this (§5) | headOid + latest check `completedAt` (StatusContext `createdAt` mapped in, §5; a rerun has a new completion time, so failed→green→failed→green refires) |
| `ci_failed` | failing-check **set gains a new member** vs. previous poll on this head, or transitions non-failed→failed | headOid + sorted failing check names (with the gain-condition, `A` then `A+B` both fire; the key alone would have suppressed the second) |
| `pr_conflicted` | mergeable becomes CONFLICTING | headOid + baseRefOid (main advancing changes baseRefOid, so conflict→clear→conflict again refires) |
| `pr_merged` | state becomes MERGED (terminal) | terminal, fires once ever per tracking entry |
| `pr_closed` | state becomes CLOSED unmerged (terminal) | terminal, fires once |
| `ready_to_merge` | Ready condition (§7.1) becomes true | headOid |
| `stack_unblocked` | PR was stack-blocked last poll, is not now (lower PR merged, closed, or untracked), while still open | headOid + blocking-PR number removed |
| `reminder_due` | §7.3 | n/a — throttled by `last_reminded_at` |

Ordering within one poll: process PRs in tracking order; for each, evaluate in table order; `stack_unblocked`/`ready_to_merge` are evaluated **after** all PR snapshots and stack positions are recomputed for that poll. Hook failures never block other events in the same poll.

### 7.3 Reminder logic

The clock is a small explicit lifecycle over `waiting_since` in `state.yaml` — **not** a restatement of primary status, because transient states (a 5-minute `ci_pending` after a rebase) must not restart a 48 h timer.

- **Clock starts** (`waiting_since` unset → set to now) when *all* of: PR open and not draft; not approved (`reviewDecision != APPROVED`); review is actually requested from someone (`reviewRequests` non-empty, users or teams) **or** `team_asked_at` is set; and the owner has *entered the ask-team phase*, defined as `self_reviewed_at` set **or** `team_asked_at` set. The owner's flow is self-review *first*, so CODEOWNERS auto-requests on PR-open do not start the clock before the owner has looked — the tool never nags about a PR the owner hasn't reached yet. (There is no "waiting_since exists" condition; the clock-start predicate is purely the conditions above.)
- **Clock resets to now** (and `last_reminded_at` clears) when the owner sets `team_asked_at` — manually marking "asked/re-asked" restarts the timeout from that moment, including after a re-request following changes-requested (§5 effective-changes-requested fall-through re-enters this lifecycle).
- **Clock is preserved across:** transient `ci_pending`/`ci_failed` primary status (underlying review-requests still stand), and **snooze** — snoozing suppresses *firing* only; the clock keeps running, so when snooze expires past the timeout the reminder fires on the next poll. Snooze never erases elapsed waiting time.
- **Clock clears** (`waiting_since` unset) only on: approved/ready (`reviewDecision == APPROVED`), *effective* changes-requested (§5 — the ball is back with the owner), entering draft, merged, or closed. On clearing, a later re-entry starts a fresh clock.
- `reminder_due` fires when the clock is running, `now - waiting_since >= timeout` (PR > feature > config, §4.1), the PR is not snoozed, and (`last_reminded_at` unset or `now - last_reminded_at >= repeat`). On fire: update `last_reminded_at = now` *before* running commands (a crash mid-hook cannot double-fire within the repeat window).
- Each poll evaluates reminder conditions against the *current* snapshot, so a PR approved minutes ago never receives a stale reminder. Other events still fire during snooze; only `reminder_due` is suppressed.

### 7.4 Rollups

- Repo row: worst primary status among its PRs by precedence reversed (merged/closed are neutral-terminal, displayed as counts, never "worst"), plus counts per status.
- Feature row: same over all its PRs, plus `n/m merged` progress. A feature with ≥1 PR and zero open PRs is **Done** (auto-derived display state; §9.2). Archived features are hidden from the default tree regardless.

---

## 8. Hooks (owner-defined event actions)

### 8.1 Configuration

```yaml
hooks:
  review_changes_requested:
    - command: "terminal-notifier -title \"$PR_MANAGER_PR_NUMBER changes requested\" -message \"$PR_MANAGER_REVIEWER requested changes on $PR_MANAGER_TITLE\" -open $PR_MANAGER_PR_URL"
    - command: "\"$PR_MANAGER_CONFIG_DIR/notify.sh\" changes-requested"   # owner's own scripts welcome
      timeout_seconds: 60
  reminder_due:
    - command: "orca slack post '#team' --message \"Friendly ping: $PR_MANAGER_PR_URL waiting on $PR_MANAGER_REVIEWERS for $PR_MANAGER_WAITING_HOURS hours\""
  ci_failed:
    - command: "terminal-notifier -title \"CI failed $PR_MANAGER_PR_NUMBER\" -message \"$PR_MANAGER_FAILING_CHECKS\""
```

- Shipped `config.yaml` (from `pr-manager config init`) contains **all hooks commented out** except examples in comments. Default behaviour with zero hooks configured: daemon still detects events, updates state, and logs `event-detected (no hooks configured)` lines — visible in `pr-manager hooks log`, so behaviour is never mysterious.
- Multiple commands per event run sequentially in list order. Each is independent: failure/timeout of one is logged and the next still runs.

### 8.2 Context: placeholders and environment

Placeholders (substituted in the command string **only as bare, unquoted tokens**):

`{{event}} {{pr_url}} {{pr_number}} {{title}} {{repo}} {{feature}} {{reviewer}}` (actor for review events; empty otherwise) `{{reviewers}}` (comma-joined pending reviewers, users and teams) `{{failing_checks}}` `{{unresolved_count}} {{waiting}}` (whole hours waiting, reminder events) `{{status}}` (derived primary status) `{{stack_position}} {{blocked_by}}` (PR number or empty) `{{config_dir}}`.

**Quoting rule (normative, injection-critical):** a placeholder is replaced by its value wrapped as a single shell-escaped token (`'value'` with embedded `'` escaped as `'\''`). This is only safe if the placeholder stands *bare* in the command (`-open {{pr_url}}`, `--flag={{title}}`, `{{config_dir}}/notify.sh` all work — shell word concatenation handles the quoting). A placeholder **anywhere inside single or double quotes** (`'{{title}}'`, `"{{title}}"`, and equally `"Hello {{title}}"` / `'branch: {{title}}'` — adjacency to the quote char is not the test) is *rejected at config validation*: the escaping would close the owner's quote and re-expose the (possibly text-prefixed) value to command substitution (a title like `x' $(id)` would execute). Validation therefore runs a small shell quote-state scanner over the command (states: unquoted / single-quoted / double-quoted; backslash escapes the next character in unquoted and double-quoted states, is literal in single-quoted state) and errors on any placeholder token encountered while not unquoted. Inside your own quoted strings, use the environment variables instead — `"$PR_MANAGER_TITLE"` inside double quotes is safe because the shell, not string substitution, expands it. `config validate` (§10) and daemon startup both enforce this; the error names the offending command.

Environment variables mirror placeholders: `PR_MANAGER_EVENT`, `PR_MANAGER_PR_URL`, `PR_MANAGER_PR_NUMBER`, `PR_MANAGER_TITLE`, `PR_MANAGER_REPO`, `PR_MANAGER_FEATURE`, `PR_MANAGER_REVIEWER`, `PR_MANAGER_REVIEWERS`, `PR_MANAGER_FAILING_CHECKS`, `PR_MANAGER_UNRESOLVED_COUNT`, `PR_MANAGER_WAITING_HOURS`, `PR_MANAGER_STATUS`, `PR_MANAGER_STACK_POSITION`, `PR_MANAGER_BLOCKED_BY`, plus `PR_MANAGER_CONFIG_DIR`.

Unknown placeholder in a command → config validation error at load (`pr-manager config validate`, and daemon refuses to start), never a silently-broken command at fire time.

### 8.3 Execution

- Via `sh -c <rendered>` with the owner's full user privileges — **by design**: hooks are owner code, and `config.yaml` is therefore trusted code (same trust class as shell rc files). Stated plainly in `config init` output and §14.
- Working directory: config dir. `stdin`: closed. Per-command timeout from hook or `hook_defaults` (default 30s); on timeout the process group is killed, logged as `timeout`.
- **No built-in confirmation for event hooks** — the owner configured them to fire unattended. Manual (keypress/CLI) actions that write to GitHub have their own safeguards (§12); hooks fired by `hooks test --execute` print the rendered command and require `--execute` (dry-run is the default).

### 8.4 `hooks test`

`pr-manager hooks test <event> (--pr <PRREF> | --feature <name>) [--repo <owner/repo>] [--scope global|feature|pr|all] [--execute]` — `--pr` builds context from the PR's current snapshot (or, if never polled, an explicitly degraded context with empty GitHub fields listed in output; vars G+F+P, global+feature+pr scopes) and renders every command for the event; `--feature` is the pure feature context (no PR, PR placeholders empty, vars G+F) and is required for feature events; `--pr` and `--feature` together exit 2; `--scope` (default `all`) limits the run to one scope. Without `--execute`: prints only, runs nothing, exit 0. With `--execute`: runs them exactly as the daemon would (logged to `actions.log` with `via: hooks-test`).

### 8.5 Action log

Append-only JSONL, one object per command execution:
`{ts, event, pr_url, rendered_command, exit_code, timed_out, duration_ms, stdout_tail, stderr_tail, via}` — tails capped at 4 KiB each. `pr-manager hooks log [--pr <PRREF>] [--tail N] [--json]` reads it **by reverse-chunked scanning from EOF** (last N matching lines without loading the whole file; no `grep`-subprocess dependency). The log is the audit trail for "what did my automation do at 3am".
- **Rotation:** when `actions.log` exceeds 10 MB at append time, it is renamed to `actions.log.1` (shifting `.1→.2→.3`, oldest deleted) and a fresh file started. `hooks log` reads the live file only (rotated files are an owner `cat` away, deliberately out of the command surface).
- **Locking:** every append **and** rotation is guarded by `actions.log.lock` using the §4 pattern (`O_EXCL`, recorded PID, broken only on dead PID). This covers daemon appends and `pr-manager hooks test --execute` appends alike — a manual test run can never race a daemon rotation mid-rename.

### 8.6 Per-entry hooks, vars, and schedules (stage a summary)

Stage (a) only — full v2 normative text is `SPEC-HOOKS-V2.md` (stages b–d pending; this section is not a v2 promotion). Summary:

- **Scopes:** a hook for an event runs global (`config.yaml hooks:`) → feature (`hooks:` on the feature entry) → PR (`hooks:` on the PR entry), in that order. Feature-entry hooks carry `mode: per_pr` (default, stored without a field) or `mode: feature` (once per feature per poll, triggered by the first matching PR event; feature events always run once per feature (stage c; not yet fired in stage a)). PR entries bind PR events only; `schedule_due` binds nowhere until stage (d).
- **Snapshot:** each poll resolves an immutable ordered snapshot of runs (scope, command, timeout, resolved vars) before executing any of them; the daemon executes the snapshot without reloading config, so a mid-poll tracking edit cannot change commands already resolved for that poll (at-most-once semantics, SPEC-HOOKS-V2 §4).
- **Vars:** `vars:` blocks at global (`config.yaml`), feature, and PR level; nearer scope wins (G+F+P in PR context, G+F in feature context). Commands reference them as bare `{{vars.<key>}}` or `$PR_MANAGER_VAR_<KEY>` (expandable context only, §7 of SPEC-HOOKS-V2).
- **Unset-var skip:** a run referencing a var defined in no scope is **skipped, never executed**, logged `outcome: skipped_unset_var`; siblings still run. A var set to `""`/`null` counts as set and renders empty. Keybindings get the same skip plus a transient TUI `unset var: <key>` notice.

---

## 9. TUI

BubbleTea app. Layout: full-height tree (main pane) + optional bottom/right detail pane (`v` toggles; shows title, status derivation reasons, waiting age, flags, stack neighbours, unresolved count) + overlay stack for prompts/modals/composer/help.

### 9.1 Tree rendering

```
▾ Entity resolution                                          ● 2 need you · 1 waiting
  ▾ delightiq/diq-backend                                    ● 1 conflict
      #7002  email/meeting APIs v2            [CHANGES REQ]  ⚠3 threads  stack 1/3
      #7003  models + migrations              [CI FAIL]     stack 2/3  blocked-by #7002
      #7004  handlers                         [SELF-REVIEW] stack 3/3  blocked-by #7002
  ▸ delightiq/diq-frontend                                   ✓ all green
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
| `r` | Re-request review from previous reviewers (§12) | `pr-manager pr re-request` |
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
| `D` | Daemon menu (status; install hint if absent) | `pr-manager daemon …` |
| `L` | Action log pane (tail of `actions.log` for selected PR) | `pr-manager hooks log` |
| `?` | Help overlay | `pr-manager --help` |
| `q` | Quit | — |

### 9.3 Freshness and failure display

- TUI tails `state.yaml` mtime and re-renders on change; also `r` in diff pane / global refresh re-reads files. If `generated_at` is older than 3× `poll_interval_seconds` (or `poll_error` non-empty), a persistent banner shows: `⚠ daemon stale — last poll 12m ago (gh error: …)`. Stale data is labelled, never silently presented as fresh.
- If `tracking.yaml` changes on disk while the TUI is open (hand edit), the TUI reloads it on next render and shows a transient `tracking.yaml reloaded` notice. Unsaved composer/prompt text is preserved across reloads.

### 9.4 Custom keybindings

Config `keybindings:` maps a key to a shell command, executed exactly like a hook command (§8.3 rules, context = selected PR; on a feature/repo row, PR context fields are empty and `PR_MANAGER_FEATURE` is set when a feature is known). **Valid key strings:** a single printable ASCII character (case-sensitive — `S` ≠ `s`), `f1`–`f12`, or `ctrl+<lowercase letter>` — BubbleTea `KeyMsg.String()` spellings, which are lowercase (`f1`, not `F1`; `ctrl+x`, not `ctrl+X`). Config values are **normalised at load** by lowercasing the named-key forms (`F5`→`f5`, `ctrl+X`→`ctrl+x`) before validation/storage, so config, validation, and runtime matching can never disagree on casing; single printable characters are not case-folded. **Reserved (rejected at validation):** every built-in in §9.2 (`j k h l q ? o v d r a c m S T z n p f x A [ ] D L`, arrows, `enter`, `space`, `esc`) plus `ctrl+s` (composer submit) and `ctrl+c`. Built-in keys cannot be rebound in v1 (remapping built-ins is a v2 candidate); validation collisions are config errors (§10.2 `config validate`).

### 9.5 Composer and prompts

- Comment/approve composer: multi-line textarea overlay; submit `Ctrl+S`, cancel `Esc`. Body written to a temp file and passed via `gh … --body-file` — never interpolated into a shell string.
- Merge confirm modal (§12) and all destructive confirms (`x`, `A`) are modal overlays requiring an explicit affirmative keypress; `Esc` always cancels. There is no keypress that merges without the modal.

---

## 10. CLI

### 10.1 Parity rule

Every TUI action in §9.2 with a CLI equivalent **must** exist as a command calling the same core function. Navigation/view keys (`j/k`, collapse, panes) are the only TUI-only behaviour. The parity matrix (§10.4) is part of the spec and is covered by contract tests (§16).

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
pr-manager feature create <name> [--add <url> ...] [--var k=v ...] [--as-list k=a,b ...] [--json]
pr-manager feature show <name> [--json]
pr-manager feature archive <name> [--yes] [--json]
pr-manager feature unarchive <name> [--json]
pr-manager feature set-var <name> <key> <value> [--as-list] [--json]   # stage (a), §8.6
pr-manager feature unset-var <name> <key> [--json]
pr-manager feature list-vars <name> [--json]
pr-manager feature add-hook <name> <event> --command "<shell>" [--mode per_pr|feature] [--timeout <s>] [--json]
pr-manager feature remove-hook <name> <event> [--index N] [--json]
pr-manager feature list-hooks <name> [--json]

pr-manager pr list [--feature <name>] [--repo <owner/repo>] [--status <s>] [--open-only] [--json]
pr-manager pr show <PRREF> [--json]
pr-manager pr add <url> ... [--feature <name>] [--var k=v ...] [--as-list k=a,b ...] [--json]     # feature required if stdin not a TTY; vars land on every PR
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
pr-manager pr set-var <PRREF> <key> <value> [--as-list] [--repo <owner/repo>] [--json]   # stage (a), §8.6
pr-manager pr unset-var <PRREF> <key> [--repo <owner/repo>] [--json]
pr-manager pr list-vars <PRREF> [--repo <owner/repo>] [--json]
pr-manager pr add-hook <PRREF> <event> --command "<shell>" [--timeout <s>] [--repo <owner/repo>] [--json]
pr-manager pr remove-hook <PRREF> <event> [--index N] [--repo <owner/repo>] [--json]
pr-manager pr list-hooks <PRREF> [--repo <owner/repo>] [--json]

pr-manager config set-var <key> <value> [--as-list] [--json]   # stage (a): global vars (§8.6)
pr-manager config unset-var <key> [--json]
pr-manager config list-vars [--json]

pr-manager hooks list [--json]                   # configured events + their commands (owner's own config, shown in full)
pr-manager hooks test <event> (--pr <PRREF> | --feature <name>) [--scope global|feature|pr|all] [--execute] [--json]
pr-manager hooks log [--pr <PRREF>] [--scope <scope>] [--feature <name>] [--tail N] [--json]

pr-manager completion <bash|zsh|fish>            # static shell completion script (Task 15 rename amendment); unknown shell exits 2
```

Notes:
- Duration syntax (`--for`): `30m`, `24h`, `2d`, `1w` (and combos like `1h30m`).
- `pr add` with multiple URLs is atomic: all validate (parseable GitHub PR URL, not already tracked) or none is added; output lists each result.
- `feature create --add` applies the same atomic rule per URL set.
- `pr list` default output is the same tree as the TUI in plain text (respecting archived filtering, no colours when piped). `--json` returns the machine structure (§10.5).
- `pr diff --json` emits the patch as a JSON string (callers must expect large output; no pagination in v1).

### 10.3 PRREF resolution

Accepted, in order: full PR URL; `<number>` with `--repo <owner/repo>`; `<owner/repo>#<number>`; `<feature>/<repo>#<number>` disambiguation is unnecessary — owner/repo#number is globally unique in tracking because duplicate URLs are rejected (§4.2). Ambiguous or unknown PRREF → exit 2 with candidate list in the error. PRREFs always resolve against *tracking*, never against live GitHub search.

### 10.4 Parity matrix (normative)

`open→pr open`, `diff→pr diff`, `re-request→pr re-request`, `approve→pr approve`, `comment→pr comment`, `merge→pr merge`, `S→pr mark self-reviewed`, `T→pr mark team-asked`, `z→pr snooze/unsnooze`, `n→feature create (+pr add)`, `p→pr add`, `f→pr move-feature`, `x→pr untrack`, `A→feature archive/unarchive`, `[/]→pr stack`, `D→daemon *`, `L→hooks log`, `?→--help`. (§9.4 owner keybindings have no CLI parity requirement — they are arbitrary shell.) **CLI-only in v1: vars/hooks management (no TUI editor)** — `pr|feature|config set-var/unset-var/list-vars` and `pr|feature add-hook/remove-hook/list-hooks` (§8.6, stage a) have no TUI equivalent; the TUI shows the resulting state (unset-var notice, §8.6) but editing these blocks is CLI/hand-edit only. This is a named exception category, not a parity gap.

### 10.5 Output and exit codes

- Success envelope (`--json`): `{"schema_version": 1, "ok": true, "data": …}`. Errors: `{"schema_version": 1, "ok": false, "error": {"code": "<machine_code>", "message": "…", "hint": "…"}}` to **stderr**, exit non-zero. Text mode mirrors the same fields human-readably. Warning conditions on success (e.g. repo auto-added, §4.1) appear as `data.warnings: […]` in JSON and a `warning:` line in text mode — never by corrupting stdout in JSON mode.
- Exit codes: `0` success (including idempotent no-ops, §10.6) · `2` usage/config/validation error · `3` GitHub/`gh` failure (auth, network, API) · `4` blocked by safeguard (§12; machine codes: `ci_not_green`, `conflicting`, `unresolved_threads`, `stack_blocked`, `confirmation_required`) · `5` daemon stale (only for commands whose `--json` output asserts freshness — `pr list/show` include `data.freshness`; exit stays 0 but `freshness.stale: true` unless `--require-fresh` is passed, which makes it exit 5).
- JSON schemas for `pr list/show`, `feature show`, `daemon status`, `hooks log` are defined by the implementation's types and locked by golden-file contract tests (§16); field names are snake_case and additive-only within `schema_version: 1`.

### 10.6 Idempotency and non-interactivity

- Re-marking an already-set flag (`self-reviewed` when set, `team-asked` within the same minute, archive an archived feature, add an already-tracked URL *by the same command that would add it again*) → exit 0, `data.noop: true`. Different-feature duplicate URL on `pr add` is **not** a no-op: exit 2 naming the owning feature.
- When `--json` is set or stdin or stdout is not a TTY: never prompt. Missing `--yes` for a **confirm-gated** op → exit 4 `confirmation_required`. Confirm-gated ops are exactly: `pr merge`, `pr untrack`, `feature archive`. (Approve/comment/re-request are not confirm-gated — the explicit command/flags are the intent; the TUI composer/modal still guard them interactively.) Missing required flags → exit 2. Editor-based input never occurs; `--body/--body-file` only.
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
- Consequence: Go is retained *because* of these budgets. A Python/Textual implementation was considered and rejected on memory grounds; the stack is otherwise not a requirement — any implementation meeting §13 and §16 contracts is acceptable, but v1 is planned in Go for this reason.

---

## 14. Security and trust boundaries

- `config.yaml` hook commands and keybindings execute with the owner's privileges, unattended, from the daemon. This is the tool's defining feature and its main risk surface; it is mitigated only by: placeholder shell-escaping (§8.2), bodies-never-interpolated (§11), `0600` temp files, a complete append-only action log (§8.5), and the fact that the config can be written only by someone who already has local file access as the owner. **Since stage (a) (§8.6), `tracking.yaml` is trusted-code-equivalent too:** per-entry `hooks:` there are daemon-executed shell commands and per-entry/global `vars:` feed them, so anyone who can write `tracking.yaml` (or run `add-hook`/`set-var`) controls code the daemon runs unattended — same trust class as `config.yaml` and shell rc files.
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
| Hook command fails/times out | Logged (§8.5), dedup key still advances (§7.2), other hooks/events unaffected |
| Hand-edit races a TUI save | Reload-and-reapply or clean failure (§4) |
| Lockfile held by a live PID (incl. across sleep/wake) | Wait up to 30 s, then clean error; broken only if PID is dead (§4) |
| Duplicate/unknown feature or PRREF | Exit 2 with candidates (§10.3) |
| Merge safeguard trips | Exit 4, machine code, `gh pr merge` never invoked (§12) |

---

## 16. Testing strategy

- **Unit (table-driven):** status derivation (§7.1 precedence), CI green/pending/failed/**none** rules (§5), effective-changes-requested bypass incl. the vacuous-truth case (CR → COMMENTED, not re-requested: no bypass) and its re-requested counterpart (§5), stack-blocked computation, reminder timing with an injected fake clock (§7.3), dedup-key construction per event (§7.2), placeholder shell-escaping against hostile titles **and** the quote-state scanner (`"Hello {{title}}"` rejected, bare tokens accepted, §8.2), PRREF resolution, stack renumbering, keybinding normalisation (`F5`/`ctrl+X` → lowercase, §9.4), `actions.log` lock/rotation under concurrent append (§8.5).
- **Fake-`gh` harness:** tests put a stub `gh` script first on `PATH` serving canned GraphQL JSON and recording write calls. No test touches real GitHub. The stub is also how §12 preflight and §11 write mechanisms are verified (assert exact `gh` argv).
- **CLI contract tests:** golden JSON for `pr list/show` at `schema_version: 1`; exit-code table (§10.5); non-TTY behaviour (no prompts, `confirmation_required`); idempotent no-ops (§10.6).
- **TUI tests:** BubbleTea `teatest` scripts for tree navigation, modal flows (merge blocked path must never reach the write call), composer submit/cancel.
- **Daemon integration test:** fake-`gh` sequence (pending → approved → merged) across polls asserting event order, dedup (no refire on re-poll), and action-log contents.
- Run: `go test ./...` (build) — implementation-phase detail of exact commands lives in the plan, not this spec.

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

`config_version`, `tracking_version`, `state_version`, JSON `schema_version` all start at 1. Rules: readers reject higher major versions with a clear error; within v1, fields are additive-only; unknown YAML keys are a validation **warning** (not silent ignore, not fatal) by default — implemented by walking the `yaml.Node` tree against known schema keys (strict decoding alone is fatal-only) — and a hard error under `pr-manager config validate --strict` (§10.2), for CI/scripted checks.
