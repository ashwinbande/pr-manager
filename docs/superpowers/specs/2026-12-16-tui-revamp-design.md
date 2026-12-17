# pr-manager in Rust, with a new inbox-first TUI

Status: draft, waiting for owner approval. 2026-12-16.

Owner's decision: rewrite in Rust (TUI, core, daemon, then CLI). No separate
prototype to measure first; build the real thing and judge that.

## Why

The current TUI is a feature tree drawn as a full grid. Half the table lines are
separators, the columns are cryptic, there are ~30 single-letter keys, and nothing
says what the owner must do now. The owner wants a new look and feel, and wants
the first screen to answer: **what needs me now?**

## Goals

- Opens on `Needs me`.
- Calm list: no borders, no grid. Space and color do the grouping.
- Actions live in a `ctrl+k` command palette.
- **Every feature of the current TUI exists in the new one.** Keys may change.

## Memory budget

Target: as low as Rust gives us (owner hopes for 3-6 MB; not measured yet).
10-12 MB is acceptable. Hard ceiling 20 MB. Metric: macOS physical footprint, the
"Memory" column in Activity Monitor (`footprint -p <pid>`).

For reference, the current Go TUI on real data measures 15-17 MB.

- The Rust TUI never starts the Go binary; data and actions come from the Rust core.
- Cap the size of a diff held in memory; past the cap, show a notice and offer
  Open in browser.
- Keep only the open PR's diff and comments; drop them on `esc`.
- Syntax colors in comment code blocks stay, unless they alone break the ceiling.
- Every PR reports the measured footprint of the real app.

## Non-goals

- New PR capabilities, new settings, new CLI commands.
- Changes to events, hooks, reminders or status derivation. The port keeps
  today's behavior, except the Reply data described below.

## Failure even if it works

- A feature of the old TUI is missing.
- The inbox fills with things that need nothing from the owner
  (red CI that automation will fix, one ready PR in a blocked feature,
  threads the owner already answered).

## Approaches

| | Approach | For | Against |
|---|---|---|---|
| **A (owner picked)** | New code (Rust) in its own directory, next to the old one | Old TUI untouched and usable all the time. Cutover is one switch. | Two TUIs in the repo until cutover. |
| B | Restructure `internal/tui` in place | No duplicate code | Half-old, half-new for weeks. |
| C | One big branch that replaces everything | One cutover | Huge review, nothing to try until the end. |

## Screens

### Home

```
  Needs me 3     Waiting 12     Features 3                 polled 2m ago


  Reply
  ● Add rate limiting                        #142    3 threads     6d

  Ping
  ● Billing · api                            4 PRs   no review     5d
  ● Dark mode toggle                         #157    no review     3d

  Ship
  ● Onboarding · web                         4 PRs   all approved  6d


  enter open    ctrl+k commands    ? help
```

`tab` / `shift+tab` switch tabs, on Home and on the PR screen.

### PR (enter on a PR row)

```
  ← Add rate limiting  #142                        acme/api    · stack 2/4

  Overview    Diff    Comments 3


  Status     approved
  CI         ● passing
  Reviewers  alice ✓   bob    
  Blocked by #141


  tab switch    ctrl+k commands    esc back
```

`Overview` = old detail pane. `Diff` = old diff pane. `Comments` = old drawer,
with composer and thread reply.

### Command palette (ctrl+k)

```
  > sno_

    Snooze…
    Unsnooze
```

Lists only the commands valid for the selected row. Fuzzy filter, enter runs.
Confirms, composers and pickers stay as they are today.

## Inbox rules

Evaluated on open, non-draft, non-snoozed PRs.

1. **Reply**: at least one unresolved review thread whose last comment is not by
   the PR author, or changes are requested. CI state does not matter, so this
   reads the effective changes-requested flag and not `status` (`ci_failed` and
   `conflict` outrank `changes_requested`).
   Builder's assumption: tracked PRs are the owner's own, so "not by the PR
   author" means "not by me".
2. **Ping**: not in Reply, and the existing reminder clock has passed
   `reminder.timeout_hours` (default 48h, existing per-feature and per-PR
   overrides apply).
3. **Ship**: a feature, or a feature+repo group, in which *every* open PR is
   `ready_to_merge` or `approved`, with CI green or no checks, and 0 unresolved
   threads. A draft or snoozed PR in the group blocks Ship. If the whole feature
   qualifies, show the feature row and not its repo rows.

Grouping: within Reply and Ping, PRs of the same stack (same feature + repo,
stack > 0) collapse into one expandable row. Stack 0 PRs are single rows.

`Waiting` = every other open PR, including red CI, conflicts, drafts and snoozed.

`Features` = today's tree (feature → repo → PR) in the new style, including
merged/closed PRs. Feature icon stays; feature color becomes a colored dot.

## Where each old feature goes

| Today | New |
|---|---|
| `j` `k` arrows | same |
| `h` `l` `enter` `space` collapse | same, on group rows |
| `/` search (tree) | `/`, filters the current tab |
| `v` detail | `enter` → Overview |
| `d` diff, `r` refresh diff | `enter` → Diff; palette: Refresh |
| `c` comments, new comment, thread reply, refresh | `enter` → Comments |
| `o` open in browser | palette: Open in browser |
| `r` re-request review | palette: Re-request review |
| `a` approve | palette: Approve |
| `m` merge, with preflight and stack override | palette: Merge |
| `S` self-reviewed on/off | palette: Mark / unmark self-reviewed |
| `T` team asked | palette: Mark team asked |
| `z` snooze / unsnooze / custom days | palette: Snooze…, Unsnooze |
| `n` new feature | palette: New feature |
| `p` add PRs to feature | palette: Add PRs |
| `f` move PR to feature | palette: Move to feature… |
| `x` untrack | palette: Untrack |
| `A` archive / unarchive | palette: Archive / Unarchive feature |
| `[` `]` stack position | palette: Move up / down in stack |
| `J` `K` feature order | `J` `K` on the Features tab; also in palette |
| `u` custom actions | palette: each named action is a command |
| custom `keybindings` from config | same, run directly |
| `D` daemon status | palette: Daemon status |
| `.` poll now | palette: Poll now |
| `L` action log | palette: Action log |
| `N` notification history, with search | palette: Notifications |
| `?` help | `?` |
| `q` with confirm, `ctrl+c` | same |
| mouse: click rows, wheel, clickable footer | same, plus clickable tabs |
| stale-daemon banner, load error, sticky error notice | same |
| live reload when state/tracking/config change | same |
| marquee for truncated text on the selected row | same |
| ready / blocked counts, poll age | header, right side |
| archived-feature handling | same |

This table is the acceptance checklist for cutover.

## Constraints

- All new code lives in `rust/` (one cargo workspace: `core`, `tui`, `daemon`, `cli`).
- No Go file is edited or deleted before cutover. The Go app stays usable throughout.
- Until cutover, `tracking.yaml`, `state.yaml` and `config.yaml` are the contract
  between Go and Rust: same paths, same schema, same file locking.
- The Go code and its tests are the behavior spec. The Rust core is correct when
  its output matches `pr-manager ... --json` on the same files.
- Only one daemon runs at a time. The Rust daemon replaces the Go one; they never
  poll side by side (double hooks, double notifications).
- New data for the inbox, added in the Rust daemon: per PR, the count of
  unresolved threads whose last comment is not by the PR author
  (`comments(last: 1) { author { login } }` on the existing thread query;
  measured at about +1 GitHub rate-limit point per PR per poll).

## Delivery: 6 stages, in order

Each stage is one or more stacked PRs and carries its own tests.

| # | Stage | You can check it by |
|---|---|---|
| 1 | Core read path (files, status, stacks) + `Needs me` and `Waiting`, read-only | `cargo run -p tui` shows your real inbox |
| 2 | `Features` tab, search, mouse, PR screen with Overview | browse all your PRs |
| 3 | GitHub client + writes: Diff, Comments + reply, palette, every action | every row of the checklist above works |
| 4 | Daemon: poll, events, hooks, schedules, reminders, notifications, who wrote last | stop the Go daemon, start the Rust one, hooks and notifications still fire |
| 5 | CLI: every command, same flags, same `--json` output | parity tests against the Go binary pass |
| 6 | Cutover: install and release the Rust binaries, delete the Go code | plain `pr-manager` is Rust. Only when you say so. |

## Known limits

- Until stage 4, Reply means "any unresolved thread or changes requested",
  because the Go daemon does not record who wrote last.
- The reminder clock starts only after a PR is marked self-reviewed or team-asked
  (existing behavior). A PR with neither never shows in Ping.
- Reply reads review threads. A top-level PR comment does not put a PR in Reply.

## Left to the builder

Crates (ratatui is the default for the TUI), file layout inside `rust/`, exact
colors, field names, fuzzy-match method, narrow-terminal truncation.
