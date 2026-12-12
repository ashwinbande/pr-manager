# SPEC-ACTIONS (REVISED DRAFT): action kinds for hooks and schedules — `command` + `notify`

> Status: IMPLEMENTED T1-T6 (2026-12-12). Commits: T1 `ad8f4f8`, T2 `0546e1c`, T3 `0c78e94`, T4 `8613602`, T5 `0bde1b3`; T6 docs/closeout in this same series (see `git log` for the T6 hash). Promoted into `SPEC.md` (actions amendment in its header; §1/§2/§3/§4.1/§4.2/§8.1-§8.7/§10.2/§10.4/§10.6/§14 amended); this file remains the design record until the series lands, `SPEC.md` is normative.
> **On-device owner check DONE (2026-12-12, macOS):** `hooks test review_approved --pr delightiq/diq-backend#7066 --execute` with a temporary PR-scoped notify hook (removed after): notification appeared, **banner** style (auto-dismissed; persistence is the owner's System Settings choice, per A10). Icon shown is the `osascript` (Script Editor) logo — macOS attributes `osascript`-sent notifications to the osascript app; there is no per-notification custom icon on this path. Result: `exit=0 duration=105ms timeout=0s`. Linux path verified by fake runner only unless a Linux host is available.
> Branch: `feat/hook-variables-schedules`.
> Base: SPEC.md v2.0 (§8.1 hooks, §8.4 schedule form, §8.6 snapshot/scopes, §8.7
> schedules, §10.2 CLI).
> Supersedes (promoted): SPEC-HOOKS-V2 D3 ("shell commands only") and the
> schedule half of D21 ("schedules carry their own command") - marked superseded in the `SPEC-HOOKS-V2.md` header.

## 0. Locked decisions

| # | Decision |
|---|---|
| A1 | **Action kinds are a registry: `command`, `notify`.** One kind per list item. Kind-specific fields nest under the kind key (`notify: {title, body}`); per-run fields stay siblings (`timeout_seconds:`). No generic `action:` wrapper level: the list item already is the action, and the kind key is the discriminator. A future kind still touches `HookConfig`, `ResolvedRun`, `LogEntry`, and CLI flags (§7 enumerates the sites) — what does not change is the list/item shape. |
| A2 | **`notify:` is a map only**: `{title?, body}`. `body:` required (non-empty after trim, §3). `title:` optional; absent/empty means `pr-manager`. No scalar shorthand. Title and body both plain-render placeholders (§3). |
| A3 | **No user `timeout_seconds:` on notify items, anywhere** (global hooks, entry hooks, schedule actions; CLI `--timeout` with notify = exit 2). `hook_defaults.timeout_seconds` never applies to notify. Snapshot runs for notify carry `TimeoutSeconds = 0` (§4). An internal 10s process-safety cap exists (§4) but is not a user timeout and never sets `timed_out`. |
| A4 | **Multiple actions everywhere they fit**: hooks (already a list) and schedules (new `actions:` list, §5). One action type, one validator, one snapshot translation, one runner dispatch — reused at every site. Keybindings stay single shell strings (out of scope; the runner defaults them to kind `command`, so they can join later at low cost). |
| A5 | **Breaking schedule shape change, accepted by owner**: top-level `command:` / `timeout_seconds:` on a schedule are **removed**. No legacy fold, no migration code (app pre-release, no external users). Per-site behaviour is pinned in §5 (validate flags old keys as unknown; poll tolerant decode drops an actions-less schedule + logs; both-present items run `actions:` only and the orphan `command:` is ignored by the poll tolerant manual walk). Repo fixtures and the starter template move to `actions:` in the same change. |
| A6 | **Platforms v1: macOS + Linux.** macOS: `osascript`. Linux: `notify-send` if present. Missing tool: error record, exit `-1`, siblings still run, daemon never crashes. Other GOOS values branch to the same unsupported error record in code (runtime switch, §4); today's binary is unix-only (`syscall.Setpgid`), so that branch is unreachable in practice until a non-unix build exists. |
| A7 | **CLI in v1, not follow-up**: `add-hook` and `add-schedule` take `--command` XOR `--notify-body` (+ optional `--notify-title`). New `pr|feature add-schedule-action` / `remove-schedule-action` manage extra schedule actions, mirroring `add-hook`/`remove-hook` identity and index rules (§6). |
| A8 | **Unset var rule unchanged (D13)**: a notify item referencing an unset var skips + logs `skipped_unset_var`, first missing var (title refs scanned before body refs, left-to-right inside each), no notifier call. Set-but-empty var renders empty; if the rendered **body** trims to empty, skip + log `skipped_empty`. Empty rendered **title** falls back to `pr-manager` for that run. |
| A9 | **Log/result contract is additive and pinned in §4**: new `kind`, `notify_title`, `notify_body`, `rendered_notify_title` fields, all `omitempty`. Command records stay byte-identical (`kind` omitted). Read normalization: empty `kind` reads as `command` (mirror `NormalizeScope`, `internal/hooks/log.go`). `schema_version` stays 1. |
| A10 | **Persistence not guaranteed by code**: macOS decides banner-vs-alert per app in System Settings; no app API forces a sticky notification. Documented limitation; on-device check is part of T6 verification. |
| A11 | **Plain grammar for notify (§3)** is a dedicated scanner/extractor. The shell scanners (`config.ReferencedVars`, `hooks.FirstMissingVar`) are quote/heredoc-state based and must not be reused for notify text — their semantics are the opposite of §3 on quotes and `$PR_MANAGER_VAR_*`. |
| A12 | **Safety text names notify adds explicitly**: skill/agent wording covers `--notify-*` forms of every plant command, not only shell-command forms (§6). |

## 1. Current support (corrected against code)

- Hook item = `{command, timeout_seconds, mode?}` only:
  `internal/store/types.go:83-87`. Allowed keys in
  `internal/store/schema.go:83-92` (entry) and `:205-213` (global).
- Schedule = `{cron, timezone, mode?, command, timeout_seconds?, expiry?}` —
  one shell string: `internal/store/types.go:94-101`.
- Poll snapshot `ResolvedRun` carries only a `Command` string + timeout:
  `internal/engine/events.go:281-289`; built at
  `internal/poll/snapshot.go:157-166` (hooks) and the schedule sites
  (literals at `snapshot.go:321,349,376`; timeout lines 325/353/380).
- Runner executes everything as `sh -c` (`internal/hooks/hooks.go:813`);
  `Render` (`:216`) shell-escapes values (`:272`) and applies
  `config.ScanCommand` shell rules (quoted placeholders rejected).
- Validators require `command` on every hook item
  (`internal/config/validate.go:418-442`, `validate_tracking.go:213-245`).
  **No schedule validation exists**: `validate_tracking.go:21-22` states
  cron/schedule validation is deliberately absent; bad crons decode and are
  skipped at poll (`internal/poll/schedule.go:459-482`).
- CLI: `add-hook` requires `--command` (`hooks_entry_cmd.go`,
  `internal/core/entry_hooks.go:56-61` `HookInput`); `add-schedule` requires
  `--command` (`schedules_entry_cmd.go`). `hooks test`/`list`/`log` live in
  `hooks_cmd.go` and assume `Command` strings throughout
  (`:240,490` pre-render, `:301,533` run building, `:60-124` list output).
- `LogEntry` (`internal/hooks/log.go:34-73`) has no `kind`/`notify_*`/error
  field; spawn errors today live only in `CommandResult.Error`
  (`internal/hooks/hooks.go:782-784`).
- SPEC-HOOKS-V2 D3 locked shell-only actions; §0 above supersedes it.

## 2. Schema

```yaml
hooks:
  review_approved:
    - notify:
        body: "#{{pr_number}} approved. {{vars.abc}}"   # title absent = "pr-manager"
    - command: "echo ok"
      timeout_seconds: 60            # command items only

# tracking.yaml (feature or PR entry):
schedules:
  daily_nudge:
    cron: "0 9 * * 1-5"
    timezone: "Asia/Kolkata"
    expiry: 1h                       # optional, unchanged
    actions:
      - notify:
          body: "Waiting: {{pr_url}}"
      - command: "echo due"
        timeout_seconds: 30
```

Per-scope allowed keys:

| Site | Item keys |
|---|---|
| Global hook item | `command` XOR `notify`, `timeout_seconds` (command only) |
| Feature hook item | global keys + `mode` (unchanged rules, D12) |
| PR hook item | global keys (no `mode`) |
| Schedule (entry level) | `cron`, `timezone`, `mode?` (feature only), `expiry`, `actions` — **no `command`, no `timeout_seconds`** |
| Schedule action item | `command` XOR `notify`, `timeout_seconds` (command only); **no `mode`** — schedule-level `mode:` governs fan-out for all its actions |

`notify:` value schema: mapping with keys `title`, `body` only. Unknown key
inside `notify:` hits the schema walk at that scope's bar (§3.5).

Structs:

```go
type NotifyConfig struct {
    Title string `yaml:"title,omitempty"`
    Body  string `yaml:"body"`
}

type HookConfig struct {           // one action item (hooks + schedule actions)
    Command        string        `yaml:"command,omitempty"`
    Notify         *NotifyConfig `yaml:"notify,omitempty"`
    TimeoutSeconds *int          `yaml:"timeout_seconds,omitempty"`
    Mode           string        `yaml:"mode,omitempty"` // hooks only; rejected in schedule actions
}

type ScheduleConfig struct {
    Cron     string       `yaml:"cron"`
    Timezone string       `yaml:"timezone,omitempty"`
    Mode     string       `yaml:"mode,omitempty"`
    Expiry   string       `yaml:"expiry,omitempty"`
    Actions  []HookConfig `yaml:"actions"`     // required, >= 1 valid action
    // Command / TimeoutSeconds deleted (A5).
}
```

Kind derivation: exactly one of `Command != ""` / `Notify != nil` (after
trim rules §3). Both or neither is invalid — caught at validation (§3) and
defensively at snapshot build (§4). `ResolvedRun` gains `Kind` (`""` reads
as `command`, for keybinding and legacy internal constructors),
`NotifyTitle`, `NotifyBody`.

**Stored title form:** writers omit `title:` when it is empty (the runtime
default applies). Identity comparisons normalize `""` and `"pr-manager"` to
the same effective title, so a hand-written explicit title and a CLI-added
absent title are the same action (noop), mirroring `effectiveHookMode`
normalization for hooks.

## 3. Validation + plain render

One shared action-item validator, called for global hooks, entry hooks, and
schedule actions. Per item:

1. Exactly one kind present. Neither → error "hook entry must have command or
   notify"; both → error naming both keys.
2. `command:` — unchanged: non-empty scalar, `ScanCommand` shell rules,
   unknown-var warnings at entry scopes (§8.6 bars unchanged).
3. `notify:` — mapping; `body:` required scalar with non-empty `TrimSpace`;
   `title:` optional scalar (`TrimSpace` empty = absent). **No
   `ScanCommand`**: quotes and `$` are literal text.
   **Plain grammar** (dedicated scanner, A11): scan left-to-right; `\` is a
   literal char (no escape semantics, a `{{` after `\` still opens a token);
   `{{` opens a token, the next `}}` closes it — no close = error. Inner
   text is `TrimSpace`d; empty inner = error. `vars.<key>`: `<key>` must pass
   `IsValidVarKey` (`internal/config/command.go:300`) — `{{vars.}}` and
   `{{vars.a.b}}` are errors. Any other inner must be a known fixed
   placeholder (the `PlaceholderValues` key set) — unknown = error. Literal
   text outside tokens (single `{`, stray `}}`, quotes, `$PR_MANAGER_*`)
   copies verbatim. Quoted placeholders are allowed (they are text).
   Runtime parity for a hand-edited unknown fixed placeholder that passed
   strict decode: `RenderPlain` returns the §3 render error, **no log
   record, nothing executes** (command path `hooks.go:270` parity).
4. `timeout_seconds:` on a notify item = error ("timeout_seconds is not
   allowed on notify actions"). On command items: positive int, unchanged.
5. **Var bars apply to notify refs unchanged** (SPEC §8.6 bar table):
   refs extracted with the plain extractor (`PlainReferencedVars`, title
   refs before body refs). Global hooks: a var defined nowhere is the
   existing load-bar error class (`validate.go:227`). Entry hooks: unknown
   var = warning, exact current wording pattern. Unknown keys inside
   `notify:` follow the normal schema-walk bar for the file (global:
   error; tracking: issue under warn-first/strict D24).
6. `mode:` in a schedule action = unknown-key error at that scope (schema
   walk), not re-reported by the action validator.
7. **New schedule-actions validation bar** (none exists today, §1): a new
   `validateTrackingScheduleActions` walk in `validate_tracking.go` reports
   into `TrackingIssues` (warn-first, error only under `--strict`, D24):
   missing/empty `actions:`, and every §3.1–3.5 rule per action item.
   Cron/tz validation stays absent exactly as today (poll-skip bar,
   `schedule.go:459-482`) — this ticket adds shape validation for actions
   only, not cron semantics. Poll-time bars below remain the runtime net.
   Var-bar effective set per schedule mode (mirrors hook bars,
   `validate_tracking.go:65-78`): PR schedule → G+F+P; feature
   `mode: feature` → G+F; feature `mode: per_pr` → G+F plus the union of
   the feature's PR var keys.

Plain render (`RenderPlain`, new, in `internal/hooks/vars.go` alongside the
refs extractor): substitutes `{{placeholder}}` and `{{vars.<key>}}` with
**raw unescaped** values using the §3.3 grammar. No shell escaping, no
heredoc rules. Unset referenced var → `UnsetVarError` (A8). Check order
(pinned, differs from a naive sequential render): **all-missing check
first across title+body** — first missing var in plain-extractor order
(title refs before body refs) wins and yields `skipped_unset_var`; only
then render errors (cycle/depth/size, the
`FirstReferencedVarRenderError` class, title before body): mirror the
command path exactly — `Error` on the result, no log record, nothing
executes, `hooks test` exit 2 (`hooks.go:768-772` parity). So a
set-but-cyclic title var + unset body var → `skipped_unset_var` record,
not a render error. Snapshot `DropInvalidVars` interplay unchanged:
a var dropped as invalid is simply absent from the run's var set, so a plain
ref to it is unset → `skipped_unset_var`.

## 4. Snapshot + runner + log contract

Poll translation, one path for hooks and schedules:

- **Kind guard first.** Both/neither kind is checked **before** any
  `mode:` guard (a kind-invalid item never reaches mode logic). Skip that
  run, one `SkippedUnit` via `addSkip` dedup:
  hooks — `Block: "hooks"`, `Item: <event>`, reason
  `hook action at ordinal %d has both/neither command and notify: skipped`
  (per-case wording — "both command and notify" vs "neither command nor
  notify" — follows existing reason style; the pinned parts are ordinal,
  which kind broke, and `: skipped`);
  unit identity per scope mirrors the mode-guard units at each site
  (`snapshot.go:172-221`, dedup is on `unit.String()`): global/feature
  hooks set `Feature` only, PR hooks set `Feature` + `PRURL`.
  Schedule actions — `Feature: <feature name>`, `Block: "schedules"`,
  `Item: <schedule name>`, no PRURL on the unit, so a kind-invalid
  schedule action logs **once per poll per (feature, schedule, ordinal)**
  even under `per_pr` fan-out.
- Hook sites: copy kind + payload (`Command`, or `Notify.Title/Body`, raw
  templates) into `ResolvedRun`.
- **Timeout pin:** notify runs get `ResolvedRun.TimeoutSeconds = 0`. Snapshot
  sites must not call `EffectiveTimeoutSeconds` for notify items (the
  existing schedule-site pattern at `snapshot.go:325,353,380` would stamp
  `hook_defaults` — that is exactly what A3 forbids). Runner dispatch by
  kind happens **before** timeout coercion in both `runResolved`
  (`hooks.go:676-679`) and legacy `runOne` (`:734`). Same pin at the
  `hooks test` resolution sites, which stamp `HookTestRun.TimeoutSeconds`
  via `EffectiveTimeoutSeconds`: all `HookTestRunsFor*` sites in
  `entry_hooks.go` (global/feature/PR, both forms) and `scheduleTestRun`
  (`schedules.go:746-752`) set `TimeoutSeconds = 0` for notify items.
  `hooks_cmd.go:290,524` JSON and `:382,605` execute-text `timeout=%ds`
  then read `0`. T2 asserts JSON + execute text for notify.
- Schedule sites (§5): expand each action into one run. Scope, feature,
  schedule name, context, and merged vars identical across a schedule's
  actions; `per_pr` fan-out (schedule `mode:`) expands contexts first, then
  actions within each context — order: PR contexts in tracking order, actions
  in list order inside each.
- **Degraded never-polled guard, three cases** (slot semantics differ):
  - *PR schedule:* guard before evaluation (`schedule.go:415-429`) — whole
    schedule skipped, **slot not spent**, reconsidered next poll.
  - *Feature schedule, `mode: feature`:* no PR-derived guard applies (pure
    feature context) — fires normally.
  - *Feature schedule, `mode: per_pr`:* shared slot already advanced
    (`schedule.go:290-295`); guard is **per PR after slot advance**
    (`:324-334`) — that PR's actions skipped + recorded, other PRs still run.

Runner dispatch in `runResolved` / `runOne` (one `runAction` entry):

- `command` kind: existing `runCmd` path, unchanged byte-for-byte behaviour.
- `notify` kind: all-missing check across title+body first (§3), then
  `RenderPlain` title + body →
  - unset var → `skipped_unset_var` record (A8), no call;
  - rendered body trims empty → `skipped_empty` record (A8), no call;
  - rendered title trims empty → effective title `pr-manager` (this run
    and the executed log record, below);
  - render error (cycle/depth/size) → §3 parity: `Error` only, no record;
  - execute notifier directly (no `sh -c`), stdin closed. The real-exec
    path (nil seam) mirrors `execute()` (`hooks.go:811-848`) exactly:
    `Start`, `Wait` in a goroutine, child in its own process group
    (`SysProcAttr{Setpgid: true}`), `select` on done vs `ctx.Done()` →
    `killProcessGroup(cmd)`, drain `<-done`. (`exec.CommandContext`
    alone kills only the direct child — not sufficient, not used.)
    **Internal safety cap: 10s** — a caller-created child context with
    a 10s deadline is passed to `ExecNotify`. The seam is synchronous,
    so the cap is enforced by the seam honouring ctx (the real exec
    does, above); test fakes must honour ctx too and return
    `context.DeadlineExceeded` — a fake that ignores ctx cannot be
    pre-empted by the caller and must not be written that way.
    `timed_out` is always `false` for notify.
    Failure-class → `Error` mapping (exit `-1` unless stated):
    seam returns `context.DeadlineExceeded` (`errors.Is`) → cap-kill,
    `Error: notify timed out after 10s`; seam returns
    `context.Canceled` (parent cancel, distinct from cap) →
    `Error: notify aborted: context canceled`; missing tool → the
    pinned `not found in PATH` strings below (darwin `osascript`
    missing: `notify: osascript not found in PATH`); other spawn/start
    failure → the wrapped start error, same shape as command spawn
    failure (`hooks.go:782-784`); non-zero notifier exit → exit code
    recorded, `Error` unset (process ran).
    Notify `stdout_tail` / `stderr_tail` are always `""` (the seam
    returns no output).
  - Executors behind one injected seam (below), runtime `GOOS` switch in a
    single `internal/hooks/notify.go` (no build-tagged files — one file,
    three branches):
    - darwin: `exec.LookPath("osascript")` first; absent → exit `-1`,
      `Error: notify: osascript not found in PATH`. argv exactly
      `["osascript", "-e", <const>]` where `<const>` is
      the constant string
      `display notification (system attribute "PR_MANAGER_NOTIFY_BODY") with title (system attribute "PR_MANAGER_NOTIFY_TITLE")`.
      User text travels **only** in child env vars
      `PR_MANAGER_NOTIFY_TITLE` / `PR_MANAGER_NOTIFY_BODY`, appended after
      the `envForScope` entries (distinct prefix from `PR_MANAGER_VAR_*`,
      so no user-var collision). No user text in argv or script, ever —
      T2 asserts this.
    - linux: `exec.LookPath("notify-send")` first; argv exactly
      `["notify-send", "-a", "pr-manager", title, body]`. Absent →
      exit `-1`, `Error: notify-send not found in PATH`. (A title/body
      starting with `-` may misparse in some notify-send versions —
      documented limitation, no `--` (libnotify versions differ on it).)
    - other GOOS: exit `-1`, `Error: notify unsupported on <GOOS>`.
  - Failures never block sibling actions (existing isolation rule).

**Injection seam (pinned):** `Runner.ExecNotify` — exported field
`func(ctx context.Context, argv []string, env []string) (int, error)`;
`nil` means the real `exec.CommandContext` path. Unit tests inject a fake
and assert argv/env exactly. CLI `--execute` tests never rely on injection
(`hooks_cmd.go` builds its own Runner, field left `nil`): they either stay
dry-run or install a fake notifier executable on `PATH` that records its
argv/env. No test in the repo ever sends a real notification (§9.4 stands).

**Log/result contract (A9, pinned):**

- `CommandResult` gains `Kind` (`kind,omitempty`), `NotifyTitle`,
  `NotifyBody` (raw templates, `notify_title`/`notify_body` omitempty),
  `RenderedNotifyTitle` (`rendered_notify_title,omitempty`).
  `Command` holds the raw template for command kind and `""` for notify.
  `Command` stays non-omitempty (`json:"command"`, `hooks.go:395`):
  notify results emit `"command":""` — intentional, pinned here (L3).
  `RenderedCommand` holds the rendered shell text for command kind and the
  rendered **body** for notify.
- `LogEntry` (`internal/hooks/log.go`) gains the same four fields
  (omitempty). Command records emit none of them — byte-identical to today.
  Read normalization: `kind == ""` reads as `command` at `hooks log` read
  time (mirror `NormalizeScope`). `schema_version` stays 1.
- Per outcome:
  - *executed:* `kind`, raw templates, `RenderedCommand` +
    `RenderedNotifyTitle` set to the **effective** title (`pr-manager`
    when the rendered title trimmed empty), exit/timeout/duration
    fields as today (`timed_out` always false for notify).
  - *skipped_unset_var:* `Outcome`/`Var` as today; raw template in `Command`
    (command kind) or `NotifyTitle`/`NotifyBody` (notify); rendered fields "".
  - *skipped_empty:* `Outcome: "skipped_empty"`, `Var: ""`; raw notify
    templates set; `RenderedNotifyTitle` set when the title rendered
    non-empty, else "".
  - *spawn failure / missing tool / cap-kill / unsupported OS:* log entry
    **is** appended (exit `-1`, rendered fields set, `timed_out: false`) —
    same shape as a command spawn failure today. The error **string** lives
    only in `CommandResult.Error`; `LogEntry` has no error field (unchanged).
  - *render error (cycle/depth/size):* no log record (existing rule).
- `hooks_cmd.go` surface (T2 owns this file):
  - `hooks list` JSON per entry: `{kind?, command?, notify_title?,
    notify_body?, timeout_seconds}` — `kind` omitted for command entries,
    `command` omitted for notify, `timeout_seconds: 0` for notify.
    `hooks list` text for notify entries: `notify: <title> — <body>`
    with raw templates (`pr-manager` when title absent) — never the
    empty `command` string (`hooks_cmd.go:119-125` today).
  - `HookTestSkipped` (`entry_hooks.go:767-772`) gains `Kind`,
    `NotifyTitle`, `NotifyBody` (omitempty) so a mode-invalid notify
    hook never shows an empty command; its text line at
    `hooks_cmd.go:363` prints `notify: <title> — <body>` (raw) for
    notify, the command as today otherwise.
  - `hooks test` pre-render dispatches by kind (`Render` for command;
    notify uses the **same shared pair helper as the runner**,
    `hooks.RenderPlainPair(title, body, ctx, vars)` — never two
    sequential per-string calls, which would fail the whole test on a
    title cycle before the §3 all-missing check runs). Pair semantics
    are §3's: all-missing first across title+body (title refs first),
    then render errors title-first; the §3 example (cyclic title var +
    unset body var → `skipped_unset_var`) holds on the pre-render path
    for dry-run **and** `--execute` alike. Whole-test failure
    (`hook_render_failed`, exit 2, `hooks_cmd.go:247,497` parity) fires
    only on a non-unset render error. Dry-run outcome detection mirrors
    the existing unset-only loop (`hooks_cmd.go:240-287`) extended to
    notify: unset → `Outcome: skipped_unset_var` + `Var`; rendered body
    trims empty → `Outcome: skipped_empty` (rendered fields "" except
    a non-empty rendered title stays in `RenderedNotifyTitle` per §4
    log rule). Built runs copy kind + payload. JSON `timeout_seconds: 0`
    for notify entries. Text output per action: command kind as today;
    notify kind prints `notify: <effective_rendered_title> — <rendered_body>`
    (effective title = `pr-manager` when rendered title trimmed empty).
    Skip display source pinned (`cmd.Command` is `""` for notify —
    never printed): dry-run and execute, both test forms —
    `skipped_unset_var` prints `notify: <raw_title_or_pr-manager> — <raw_body> (skipped_unset_var: <var>)`;
    `skipped_empty` prints `notify: <raw_title_or_pr-manager> — <raw_body> (skipped_empty)`.
    Command-kind skip lines unchanged.
  - `hooks test --execute` exit code: existing rule unchanged — exit 2 iff
    any result carries `Error` (notify spawn failures included).
  - `hooks log` text: notify records print
    `notify: <RenderedNotifyTitle> — <RenderedCommand>`; `--json` emits the
    new fields. Command records unchanged.

## 5. Schedules carry actions

Decode algorithm, per site (the two sites differ today and stay different):

- **Tracking, tolerant** (`decodeSchedulesTolerant`, restructured from the
  single struct decode at `tracking_tolerant.go:434-439` to a manual walk):
  `actions:` absent or empty → schedule unit **dropped** (GC path below)
  + one skip/log line naming the schedule — there is no nil-actions
  decode and no §4 guard for this case (the guard is per-item; zero
  items produce no run and no guard unit). This is the old-shape-only
  schedule outcome under A5. A targeted core reader exits 2 (§6).
  `actions:` not a sequence → skip whole schedule + one log line. Item not a
  mapping → skip that item + log. Item fields read manually (`command`
  scalar, `notify` mapping with scalar `title`/`body`, `timeout_seconds`
  int); duplicate keys inside an item or inside `notify:` are **first-wins**
  (existing `MappingGet` behaviour — completer only checks top-level
  dynamic keys). Bad item (incl. `notify:` scalar/list) → skip that item +
  log; valid siblings survive. Zero valid actions → schedule unit dropped
  (its skips already say why).
- **Global config, strict** (unchanged): `DecodeConfig` strict struct decode
  at poll load (`poll.go:191`) — a malformed `notify:` type fails the whole
  config load exactly like a malformed `command:` does today. Both/neither
  kind decodes fine and is caught by validate (§3) and the §4 snapshot guard.
  Duplicate keys on the strict path: yaml.v3 struct decode **ERRORS** on
  duplicate keys (`DecodeConfig` rejects the file; whole config load fails)
  - differs from tolerant first-wins above, pinned, accepted.
  **Correction (T1 finding, pinned by test):** an earlier draft of this
  paragraph said last-wins; empirically yaml.v3 `DecodeConfig` errors on
  duplicates. SPEC.md promotion states the error behaviour (§8.6).
- **Both-present legacy items** (`command:` + valid `actions:`): the
  tolerant manual walk ignores unknown keys, so poll runs the actions and
  silently ignores the orphan. `config validate` flags the unknown key.
  This is accepted pre-release behaviour (A5) — stated here so nobody
  "fixes" it differently in the two decoders.
- **All-invalid interactions (accepted, mirrors bad-cron today):** if every
  action is dropped by tolerant decode, the schedule unit disappears and
  `pruneScheduleStates` GCs its slot state — fixing the file later
  re-baselines the slot silently. If actions survive decode but every one
  fails the §4 kind guard, the event's run list is empty-but-non-nil: the
  runner synthesizes the "no hooks configured" record and the slot is
  spent. `config validate` catches both statically; poll behaviour is
  pinned here, not improvised.
- Evaluation (latest-slot, `expiry:`, superseded counts, suppression,
  archived rules) is per **schedule**, unchanged. A fired slot runs all its
  actions in list order. State (`last_fired_slot` etc.) unchanged — actions
  are config, not state.
- `hooks test schedule` (per form, pinned — the forms differ today):
  - *PR form:* degraded rendering keeps today's behaviour explicitly:
    dry-run renders each action with empty derived fields +
    `empty_fields` listed; `--execute` **does execute** the degraded
    actions (notify actions send real notifications) — same consent
    meaning as today's degraded command execution (SPEC §8.4). No new
    refusal.
  - *Feature form, `mode: feature`:* one pure-feature context; actions
    render/execute in list order inside it.
  - *Feature form, `mode: per_pr`:* today's behaviour stands —
    never-polled (and non-OPEN/draft) PRs are **excluded silently**
    (`schedules.go:904-917`), never rendered degraded. Notify actions
    inherit that exclusion. Order: PR contexts in tracking order, then
    actions in list order inside each context (poll order, §4).

## 6. CLI

Flag matrix for `add-hook` / `add-schedule` / `add-schedule-action`
(all cells exit 2 with usage hint unless marked ok):

| Flags | Result |
|---|---|
| `--command X` only | ok (today's behaviour) |
| `--command X` + any `--notify-*` | exit 2 (both kinds) |
| `--notify-body Y` (± `--notify-title T`) | ok, notify action |
| `--notify-title T` without `--notify-body` | exit 2 (missing body) |
| `--notify-body ""` or whitespace-only | exit 2 (empty body) |
| `--notify-title ""` | treated as absent title (ok with body) |
| neither `--command` nor `--notify-body` | exit 2 (today's missing-command error) |
| `--timeout` with notify kind | exit 2 (A3) |

Commands:

| Command | Behaviour |
|---|---|
| `pr|feature add-hook` | Flags per matrix. Identity = (kind, payload, timeout, mode) with effective-title normalization (§2). |
| `pr|feature add-schedule` | Creates schedule with **one** initial action from the matrix flags. Old schedule-level `--timeout` flag removed; `--timeout` now lands on the initial action (command kind only). |
| `pr|feature add-schedule-action` | **New.** `<sname>` + matrix flags. Identical action present = noop exit 0. Unknown schedule = exit 2. |
| `pr|feature remove-schedule-action` | **New.** Mirrors `remove-hook` exactly: positional `<sname>`, `--index` flag optional when the schedule has exactly 1 action (that one is meant), **required when > 1**, out-of-range = exit 2. Removing the last remaining action via this command = exit 2 (a schedule needs ≥ 1 action; remove the schedule instead). |
| `hooks test` | §4 surface (kind dispatch, JSON/text shapes, exit rule). |
| `pr|feature list-schedules`, `list-hooks` | §4/`hooks list` entry shapes below; `list-schedules` shows every action. |

**JSON shapes (pinned):**

- `HookMutationResult` (`core/entry_hooks.go`): gains `Kind`
  (`kind,omitempty`), `NotifyTitle`, `NotifyBody` (omitempty); `Command`
  becomes `omitempty` (non-empty for every command result, so command-kind
  JSON is unchanged).
- `HookListEntry`: same additions, same `omitempty` change.
- `ScheduleMutationResult` (`core/schedules.go`): `Command`/`TimeoutSeconds`
  top-level fields replaced by an affected-action view — `Kind`,
  `NotifyTitle`, `NotifyBody`, `TimeoutSeconds` (affected action's
  timeout, omitted for notify), `Command` (omitempty, affected action
  when command kind). Per command (pinned, mirrors
  `HookMutationResult`): `add-schedule` → the initial action;
  `add-schedule-action` → the added action; `remove-schedule-action` →
  the removed action; `remove-schedule` → the schedule's first action
  as it stood before removal. Never a silent first-remaining action.
  Zero-action (old-shape) schedule removed via `remove-schedule`:
  all affected-action fields empty (`Kind`/`Command`/`NotifyTitle`/
  `NotifyBody` `""`, `TimeoutSeconds` omitted).
- `ScheduleListEntry`: `Command`/`TimeoutSeconds` replaced by
  `Actions []ScheduleActionEntry` where the entry is
  `{kind?, command?, notify_title?, notify_body?, timeout_seconds}`
  (`timeout_seconds` is **not** omitempty here: always present, `0` for
  notify actions — list views show the stored state, unlike result
  objects which omit).
- Show views: `HooksView` embeds `HookListEntry`, so `pr show` /
  `feature show` gain the fields with no shape change of their own;
  `formatHooksViewLines` prints `notify: <title> — <body>` for notify
  entries (`title` shown raw, or `pr-manager` when absent).

**Node reader/writer contract (`core`):**

- `hookConfigFromNode` (`entry_hooks.go:237-265`) extended: exactly one kind;
  `notify` node must be a mapping with scalar `title`/`body`; both/neither
  or malformed → existing `bad()` usage error (`<file>_invalid`, exit 2), no
  write. `hookEntryNode` writes the kind key first; notify writes
  `title` (only when non-empty) then `body`.
- New `scheduleConfigFromNode` reader mirrors it per action (no `mode:`
  allowed inside actions). `scheduleEntryNode` writes `cron`, `timezone?`,
  `mode?`, `expiry?`, then `actions:` built from `hookEntryNode` shapes.
- `add-schedule-action` on a schedule whose existing node is old-shape
  (`command:` present, no `actions:`) or malformed → exit 2
  (`<file>_invalid`), never a partial write, never an orphaned `command:`.
  Recovery is remove + re-add the schedule (documented in the error hint).
- `remove-schedule` on an old-shape/malformed node **succeeds**
  (tolerant scalar-read `removeScheduleOnEntry`, `schedules.go:706-732`,
  unchanged) — recovery depends on it. `list-schedules` on an
  actions-less/old-shape schedule **omits the unit** (tolerant list
  decode, `schedules.go:44-50` — no `Actions: []`, no error field).

Catalog (`commands --json`), shell completion, and usage strings gain all
new flags/commands; dispatch wiring in `pr_cmd.go`, `feature_cmd.go`,
`main.go` is part of T5. Drift tests updated with the code, not after.
Safety rule (A12): skill/agent-snippet text must name `--notify-*` plant
forms explicitly — e.g. "`add-hook`/`add-schedule`/`add-schedule-action`
(including `--notify-*` forms) plant daemon-executed actions" — notify-only
adds are **not** exempt from the owner-confirmation rule. Golden test
(`agent_cmd_test.go`) updated in the same commit.

## 7. Files touched

- Store/schema: `internal/store/types.go`, `internal/store/schema.go`,
  `internal/store/tracking_tolerant.go` (+ tests/fixtures repo-wide).
- Validation: `internal/config/validate.go`, `validate_tracking.go`
  (shared action validator + new schedule-actions walk), plain-refs
  extractor shared with hooks (`internal/hooks/vars.go`;
  `IsValidVarKey` reuse from `internal/config/command.go:300`, read-only).
- Engine/poll: `internal/engine/events.go` (`ResolvedRun`),
  `internal/poll/snapshot.go` (hook + schedule translation, kind guard),
  schedule evaluation sites if they construct runs directly.
- Runner: `internal/hooks/hooks.go` (dispatch, `RenderPlain` wiring, log
  `kind`), `internal/hooks/log.go` (fields + read normalization),
  new `internal/hooks/notify.go` (GOOS-switch executors + injection seam).
- CLI surface: `hooks_cmd.go` (list/test/log, §4 shapes),
  `hooks_entry_cmd.go`, `schedules_entry_cmd.go`, `pr_cmd.go`,
  `feature_cmd.go`, `main.go` (dispatch + usage), catalog/completion files.
- Core: `internal/core/entry_hooks.go`, `internal/core/schedules.go`
  (node reader/writer + result shapes + `HookTestRun`/`scheduleTestRun`
  timeout pins, §4), `internal/core/read.go` (`Hooks` field — verified
  present, `read.go:293`).
- Show views: renderer is `hooks_entry_cmd.go:66,81`
  (`formatHooksViewLines`/`printHooksViewText`), called from
  `pr_read_cmd.go:338`, `tracking_cmd.go:209` — both callers need no
  shape change (T4 owns the renderer).
- TUI: `internal/tui/overlays.go:410-412` log pane prints
  `notify: <RenderedNotifyTitle> — <RenderedCommand>` for notify
  records (else body-only today hides kind/title) — cosmetic, same
  ticket as `hooks log` text (T2).
- Docs: `SPEC.md` amendment (T6 list), `README.md`,
  `skillsdata/pr-manager.md`, `skillsdata/stacked-pr-review.md`
  (identical safety text, both need `--notify-*` wording),
  `agent_cmd.go` snippet, starter template (`internal/config/config.go`
  `StockConfigText` schedules example → `actions:` form), test fixtures.

## 8. Tickets

Global rules per ticket: `gofmt -l` clean, `go vet ./...` clean,
`go test ./... -count=1` green, fake-`gh` only, no version bump,
one ticket = one commit-ready change, independent review before commit.

### T1. Store + schema + validation

- Spec: §2, §3, A2, A3, A5. `NotifyConfig`, `HookConfig.Notify`,
  `ScheduleConfig.Actions`; delete schedule `Command`/`TimeoutSeconds`.
- Schemas: `notify` elem `{title, body}` in entry + global hook schemas;
  `actions` elem in schedule schema; old schedule keys unknown.
- Tolerant decode restructured to the §5 manual walk (per-item skip,
  first-wins duplicates); strict global behaviour unchanged.
- Shared action validator + `validateTrackingScheduleActions` (§3.7) wired
  into global + entry + schedule validation at the §3.5 bars.
- Repo fixtures/tests migrated off schedule `command:` (A5).
- Tests: kind matrix (both/neither/command/notify) at all three sites;
  timeout-on-notify error; TrimSpace body/title rules; plain grammar
  (§3.3: quoted ok, unknown rejected, `$PR_MANAGER_*` literal, `\{{`
  literal-backslash, unterminated, `{{vars.}}`, `{{vars.a.b}}`,
  whitespace-inside-token); notify var bars (global error, entry warn);
  unknown key inside `notify:` at global (error) vs entry (warn/strict);
  duplicate keys inside item/`notify:` first-wins; old schedule shape
  rejected by validate, dropped by tolerant decode; both-present poll
  runs actions only; bad action item skips one action, siblings survive;
  neither-sequence nor scalar-`notify:` shapes.

### T2. Snapshot + runner notify + log contract

- Spec: §3 plain render, §4, A6, A8, A9, A11.
- `ResolvedRun.Kind/NotifyTitle/NotifyBody`; `TimeoutSeconds = 0` for
  notify at **every** snapshot site (hooks + schedules) and in legacy
  `runOne` (dispatch before timeout coercion) — legacy-path test included.
- Kind guard before mode guards, `SkippedUnit` shapes per §4.
- `RenderPlain` + `PlainReferencedVars` (§3.3); unset-var (`skipped_unset_var`),
  empty-body (`skipped_empty`), render-error parity (no record, exit 2).
- `internal/hooks/notify.go`: GOOS switch (darwin const-script + env,
  linux argv, other → error), 10s cap, `timed_out` always false;
  `Runner.ExecNotify` seam, nil = real exec.
- `LogEntry`/`CommandResult` fields + read normalization per §4 contract;
  old log lines unchanged on disk and on read.
- `hooks_cmd.go`: list/test/log shapes per §4 (kind dispatch in pre-render,
  JSON `timeout_seconds: 0`, text lines, exit rule, `hooks log` text form).
- Tests: plain render (no escaping, literal `$`/quotes/backslash);
  title-before-body first-missing order; all-missing-before-render-error
  precedence (cyclic title var + unset body var → `skipped_unset_var`),
  on the runner **and** the `hooks test` pre-render path (dry-run +
  `--execute`; dry-run `skipped_empty` outcome set, §4);
  cap mapping (`DeadlineExceeded` → `notify timed out after 10s`,
  `Canceled` → `notify aborted: context canceled`) via a ctx-honouring
  fake; darwin `LookPath("osascript")` missing-tool record;
  runtime unknown fixed placeholder → render error, no record;
  `HookTestRun.TimeoutSeconds == 0` for notify at every `HookTestRunsFor*`
  + `scheduleTestRun` site, asserted in dry-run JSON and execute text
  (`timeout=0s`); `HookTestSkipped` notify fields + text line; skip
  display lines for `skipped_unset_var`/`skipped_empty` (dry-run +
  execute, §4 forms); executed log `RenderedNotifyTitle` = effective
  title; unset/empty skips never call the
  fake notifier; title default + empty-title fallback; fake-notifier
  argv/env exactness on darwin and linux paths, **asserting user text
  appears in env only, never in argv/script**; missing-`notify-send` and
  cap-kill error records; command-path regression suite green; log
  round-trip (new fields, old lines read as `command`).

### T3. Schedules run actions

- Spec: §5, §4 degraded cases. Poll expands schedule actions (§4 order
  rules); evaluation, expiry, superseded, suppression unchanged per schedule.
- `hooks test schedule` expands actions per form (§5): PR-form degraded
  execute keeps today's behaviour (fake notifier, no real notification);
  feature `per_pr` test form excludes never-polled PRs, contexts ×
  actions in pinned order.
- Tests: notify+command actions fire both in order; `per_pr` fan-out =
  contexts × actions in pinned order; degraded cases ×3 (PR slot unspent
  and reconsidered next poll; feature-mode unaffected; `per_pr` slot spent,
  only the degraded PR skipped); all-actions-dropped → unit gone + state
  GC re-baseline (documented §5); all-guard-skipped → no-hooks record with
  slot spent; kind-invalid schedule action logs once per poll, not per PR.

### T4. CLI: hook notify flags + JSON shapes

- Spec: §6 matrix + JSON shapes, §2 stored-title/identity rules.
- `add-hook` flags per matrix (present-vs-empty per cell); identity includes
  kind/payload with effective-title normalization; `HookMutationResult` /
  `HookListEntry` fields; show-view text form (`formatHooksViewLines`).
- Tests: add/list/remove round-trip for notify at feature and PR scope,
  plus hand-edited **global** config read back through `hooks list`
  (there is no global add-hook CLI — do not look for one); noop identity
  (absent title ≡ explicit `pr-manager`); full §6 flag-matrix cells;
  feature-mode notify allowed, `per_pr` on feature-event notify rejected;
  show views render notify entries.

### T5. CLI: schedule actions

- Spec: §6 (add-schedule one-action, add/remove-schedule-action, node
  reader/writer contract, JSON shapes), dispatch wiring
  (`pr_cmd.go`, `feature_cmd.go`, `main.go`).
- `scheduleConfigFromNode` + rewritten `scheduleEntryNode`;
  `ScheduleMutationResult`/`ScheduleListEntry.Actions` shapes (§6).
- Tests: create → append → list → remove round-trips (pr + feature);
  `--index` mirroring `remove-hook` (optional iff 1 action, required if
  > 1, out-of-range exit 2); last-action removal rejected; identical-action
  noop; unknown schedule exit 2; malformed existing actions and old-shape
  node → exit 2, file byte-identical after; `remove-schedule` succeeds on
  old-shape node and `list-schedules` omits it (§6);
  `ScheduleMutationResult` reports the affected action per command
  (add → added, remove-action → removed, §6); §6 flag matrix on schedule
  commands; safety-text golden (`agent_cmd_test.go`) with `--notify-*`
  named (A12).

### T6. Docs + closeout

- Promote into `SPEC.md`, amending: §1 (built-in posting non-goal lines),
  §2 (Hook term), §3 (hook summaries), §4.1/§4.2 (hooks block + allowed-keys
  tables **and** the §4.2 example block rewritten to `actions:`),
  §8.1 (action kinds), §8.2 (plain render belongs here), §8.3 (`sh -c` /
  timeout scoping), §8.4 (schedule form), §8.5 (log shape), §8.6 (snapshot
  kinds + bars), §8.7 (schedule actions), §10.2 (commands), §10.4 (CLI-only
  list), §10.6 (noop identity), §14 (notify renders var values to the OS
  notification surface — vars-not-secrets warning extends to notify text;
  skill wording). Mark SPEC-HOOKS-V2 D3/D21 superseded in its header note.
- README, skills (`pr-manager`, `stacked-pr-review`), agent snippet,
  starter template schedules example.
- Full suite + `-race`. Catalog/completion audit for every new flag/command.
- On-device check (owner-run): `hooks test --execute` with a notify action
  on macOS; confirm banner/alert behaviour under the owner's System
  Settings, and record the result in this file. Linux path verified by
  fake runner only unless a Linux host is available.

## 9. Open points (implementation-level, pinned in ticket tests)

1. Exact error-code strings for new CLI errors (follow existing code style;
   behaviour — exit 2, hint text — is pinned above, names are ticket-level).
2. `notify-send` title/body starting with `-` may misparse (documented
   limitation, §4); revisit only if a real case appears.
3. Real notification on a developer machine during tests: never. Tests use
   the injected fake notifier or a fake PATH executable; only the T6
   owner-run check sends one.
