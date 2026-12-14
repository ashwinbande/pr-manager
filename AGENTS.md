<!-- pr-manager:agent-setup:start -->

## PR Manager (pr-manager CLI)

Local CLI/TUI for tracking stacked PRs per feature+repo, via the owner's `gh` login and owner-configured hooks (no server, deliberately no MCP server — CLI+JSON is the interface).

- Run `pr-manager commands --json` to discover commands, flags, arguments, effects, and confirm-gating before using a command.
- Run `pr-manager skills read pr-manager` before first nontrivial use; `pr-manager skills list --json` lists the built-in guides.
- Always pass `--json` for machine reads, plus `--require-fresh` where supported; treat exit 5 as stale — check `pr-manager daemon status` / `pr-manager doctor` and never present stale state as current.
- NEVER run `pr-manager pr approve`, `pr comment`, `pr merge`, or `pr re-request`, or `hooks test --execute`, without the owner explicitly asking for that action on that PR in the current conversation. `--yes`/`--override-stack` only on explicit owner confirmation. Explore/read freely; ask before outside changes.
- NEVER run `add-hook`/`add-schedule`/`add-schedule-action`, `--hook`/`--schedule`/`--actions` JSON forms on add/create/upsert/add-schedule, or `set-var`/`unset-var` (`pr`/`feature`/`config` forms, `--var` on add/create) without the owner explicitly asking for that specific action in the current conversation: `add-hook`/`add-schedule`/`add-schedule-action`/`--hook`/`--schedule`/`--actions` (including `--notify-*` forms) plant daemon-executed actions — notify-only adds are NOT exempt from this owner-confirmation rule — and var commands change hook runtime inputs. The same rule covers every `config defaults ...` writer (`add-hook`/`add-hooks`/`add-schedule`/`add-schedules`/`add-schedule-action`/`set-var`/`set-vars`/`unset-var`), `pr apply-defaults` / `feature apply-defaults`, and plain CLI `pr add` / `feature create --add` while a non-empty `defaults:` template exists: without `--skip-global-defaults` they implicitly copy template hooks/schedules/vars/stamps onto new PR entries, planting daemon-executed actions. Use `--skip-global-defaults` for a plain add that must not copy.
- NEVER run `add-action` (`config`/`feature`/`pr` forms, including `--notify-*` forms) without the owner explicitly asking for that specific action in the current conversation: `add-action` plants a daemon-executed command — the same trust class as `add-hook` — and notify-only adds are NOT exempt.
- Errors carry a `hint` naming the next command to run; follow it instead of guessing.

<!-- pr-manager:agent-setup:end -->
