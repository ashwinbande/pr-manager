# Implementation Plan: pr-manager (from SPEC v1.2)

## Overview

Build `pr-manager` — a single Go binary with TUI, CLI, and launchd daemon modes — exactly as specified in `../../SPEC.md` v1.2. Owner chose **plan-only, no spike**: GraphQL-schema and YAML-node risks (below) are retired inside the earliest tasks that touch them, with the fake-`gh` harness as the safety net, instead of a separate spike phase. Sequencing follows the spec's capability map, sliced into vertical, testable increments: after Phase 3 the tool is already usable from the CLI; the daemon (Phase 4) makes it autonomous; the TUI (Phase 6) is the last layer because it is pure view over an already-complete core (SPEC §3, §10.1).

Task list (normative, with acceptance + verification per task): `todo.md` in this directory.

## Architecture decisions (inherited from SPEC, not re-opened here)

- Single Go binary; three entry modes; core command layer shared by CLI/TUI/daemon (SPEC §3). Go retained for the §13 memory budgets.
- YAML-only persistence (`config.yaml`, `tracking.yaml`, `state.yaml`, `ui.yaml`, `actions.log`); no SQLite, no server (SPEC §4).
- All GitHub access via the owner's `gh` CLI; tests via a stub `gh` on PATH — no test ever touches real GitHub (SPEC §5, §16).
- Hooks are owner shell commands, bare-placeholder substitution + env vars, quote-state-validated (SPEC §8).
- Repo location/name and Go module path are **not** decided by this plan — Task 0 is an owner decision gate before any code lands.

## Dependency graph

```
Task 0 (owner decision: repo/module/name)
  └─ Task 1 skeleton + store          ──► Task 2 config/doctor subset
       └─ Task 3 fake-gh harness + GraphQL client ──► Task 4 engine derivation
            └─ Task 5 daemon state writer (baseline/GC/poll errors)
                 └─ Task 6 CLI tracking writes (features/PRs/flags/PRREF)
                      └─ Task 7 CLI reads + JSON/exit contract
                           └─ Task 8 engine events/dedup/reminders
                                └─ Task 9 hooks runner + log + test
                                     └─ Task 10 daemon loop + launchd + SIGUSR1
                                          └─ Task 11 GitHub writes + merge safeguards
                                               └─ Task 12 TUI tree + panes
                                                    └─ Task 13 TUI modals/composer/keybindings
                                                         └─ Task 14 hardening, budgets, dogfood, docs
```

Everything is sequential: each module's contract (types in `store`, snapshot shape from `github`, event context from `engine`) is consumed by the next. Parallelizable only at the margins (test-writing for finished modules, docs in Task 14) — not worth coordinating across agents for a v1 of this size; one worker, module by module, checkpoint reviews between phases.

## Risks and mitigations

| Risk | Impact | Mitigation (where retired) |
|---|---|---|
| GraphQL schema drift (union types, pagination, nulls) — spike was skipped | High | Task 3: query validated first against stub fixtures shaped per SPEC §5, then one manual read-only `gh api graphql` run against a real tracked PR before Task 4 builds derivation on it. Fixture tests keep it honest thereafter. |
| `yaml.Node` read-modify-write complexity (comment preservation, §4) | Med | Task 1 proves it on `tracking.yaml` flag toggles with a comment-survival test; struct-marshal fallback allowed only for `state.yaml`/`ui.yaml` (spec-sanctioned). |
| BubbleTea modal/composer subtlety (merge modal must never reach the write call when blocked) | Med | Task 13 `teatest` scripts assert the stub-`gh` call log is empty on blocked paths (SPEC §16). |
| launchd minimal PATH silently killing the daemon | Med | Task 10 captures PATH into plist; `doctor` checks plist PATH (§6). Acceptance #8 tests the launchd environment explicitly. |
| Reminder/CR derivation edge cases (vacuous truth, clock lifecycle) | Med | Task 4/8 table-driven tests enumerate the review findings' scenarios verbatim (SPEC §16). |
| Memory budgets missed | Low | Go + no embedded services by construction; measured in Task 14 (`/usr/bin/time -l`), not mid-build. |
| Scope creep into deferred items (checkout, auto-discovery, key rebinding) | Med | SPEC §18 is the fence; any such request during build is a spec change, not a task edit. |

## Open questions

- **Task 0 (blocking):** repo home — new repo under `delightiq` on GitHub, or a local-only repo on this Mac? Name (`pr-manager` placeholder, SPEC §18) and Go module path follow from it.
- Minimum macOS version to target (launchd `bootstrap` API availability) — assumed modern macOS (14+) until Task 0 decides otherwise.
- Binary distribution for v1: `go build` locally only, assumed. Packaging (Homebrew tap etc.) is post-v1.

## Checkpoints

Per `todo.md`: after Phase 1 (foundation usable: `config init/validate`, store tests green), after Phase 3 (CLI can track and report real PRs against stub data — first genuinely useful increment), after Phase 4 (daemon fires a hook end-to-end on stub data), after Phase 6 (TUI feature-complete vs fake-gh), and final acceptance vs SPEC §17 before dogfooding on real PRs.
