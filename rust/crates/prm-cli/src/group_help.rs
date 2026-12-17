//! Group-level usage text copied verbatim from the Go CLI (`prUsage`, `featureUsage`,
//! `cmdPRMark`). Printed for `help`, `-h` or `--help` as the first argument.

pub const PR_USAGE: &str = r#"Usage: pr-manager pr <list|show|add|untrack|move-feature|stack|mark|snooze|unsnooze|set-var|unset-var|list-vars|add-hook|remove-hook|list-hooks|add-schedule|add-schedule-action|remove-schedule-action|remove-schedule|list-schedules|add-action|remove-action|list-actions|run-action|apply-defaults|open|diff|re-request|approve|comment|comments|reply|merge> [options]

Commands:
  list [--feature <name>] [--repo <owner/repo>] [--status <s>] [--open-only] [--require-fresh]
                                       List tracked PRs as a Feature > Repo > PR tree
  show <PRREF> [--require-fresh]       Show one tracked PR in full detail
  add <url>... --feature <name> [--var k=v ...] [--as-list k=a,b ...] [--stack <n>] [--hook '[...]'] [--schedule '[...]'] [--self-reviewed] [--snooze <dur>|--snooze-until <ts>] [--skip-global-defaults]
                                       Add PR URL(s) to a feature (atomic; vars+marks land on every PR; JSON hooks/schedules land in the same transaction, strict duplicates; config.yaml defaults template copied at pr scope unless --skip-global-defaults; default stack determined from base branch, else 0)
  set-var <PRREF> <key> <value> [--as-list]  Set one PR var (same value = noop)
  unset-var <PRREF> <key>              Remove one PR var (missing = noop)
  list-vars <PRREF>                    List PR vars per scope (G / G+F / G+F+P)
  add-hook <PRREF> <event> (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"])
                                        Append a PR hook action (identical action = noop)
  remove-hook <PRREF> <event> [--index N]
                                        Remove one PR hook (index required when >1)
  list-hooks <PRREF>                   List effective hooks per scope (global/feature/pr)
  add-schedule <PRREF> <name> --cron "<expr>" [--tz <zone>] [--expiry <dur>] (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"])
                                         Add a named PR schedule with one initial action (existing name = exit 2)
  add-schedule-action <PRREF> <name> (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"])
                                         Append an action to a PR schedule (identical action = noop)
  remove-schedule-action <PRREF> <name> [--index N]
                                         Remove one PR schedule action (index required when >1; last action rejected)
  remove-schedule <PRREF> <name>       Remove one PR schedule (absent = exit 2)
  list-schedules <PRREF>               List PR schedules with next-due + last slot
  add-action <PRREF> --name <action> --on pr (--command "<shell>" | --notify-body "<text>") [--confirm] [--timeout <s>] [--repo <repo>]
                                     Add a named custom action to this PR
  remove-action <PRREF> --name <action>  Remove the first PR action with that name
  list-actions <PRREF>                   List effective custom actions for this PR row
  run-action <PRREF> <action> [--yes]    Queue a named custom action (daemon runs it; confirm:true needs --yes)
  apply-defaults <PRREF>             Backfill config.yaml defaults template onto this PR (fill-missing only)
  untrack <PRREF> [--yes]                Stop tracking a PR (confirm-gated)
  move-feature <PRREF> --feature <name>  Move a PR to another feature
  stack <PRREF> <position>               Set stack position within feature+repo (0 = independent/unstacked)
  mark self-reviewed <PRREF> [--unset]   Mark/unmark self-reviewed
  mark team-asked <PRREF>                Mark team asked now
  snooze <PRREF> (--for <dur>|--until <RFC3339>)  Snooze reminders
  unsnooze <PRREF>                       Clear a snooze
  open <PRREF>                         Open the PR in the browser
  diff <PRREF> [--json]                Print the PR diff (raw, or JSON counts+patch)
  re-request <PRREF>                   Re-request review from current/past reviewers
  approve <PRREF> [--body <text>|--body-file <path>]   Approve the PR
  comment <PRREF> (--body <text>|--body-file <path>)   Comment on the PR
  comments <PRREF> [--json]              List live PR conversation (oldest first)
  reply <PRREF> --thread <id> (--body <text>|--body-file <path>)  Reply in a review thread
  merge <PRREF> [--method merge|squash|rebase] [--delete-branch] [--yes] [--override-stack]
                                       Merge the PR after live preflight (confirm-gated)

PRREF: full URL, <owner/repo>#<number>, or <number> with --repo <owner/repo>.
Global flags: --config-dir <path>, --json, --yes, --override-stack (merge only)
"#;

pub const FEATURE_USAGE: &str = r#"Usage: pr-manager feature <create|list|show|archive|unarchive|set-on-merged|set-var|unset-var|list-vars|add-hook|remove-hook|list-hooks|add-schedule|add-schedule-action|remove-schedule-action|remove-schedule|list-schedules|add-action|remove-action|list-actions|run-action|apply-defaults> [options]

Commands:
  create <name> [--add <url> ...] [--var k=v ...] [--as-list k=a,b ...] [--stack <n>] [--hook '[...]'] [--schedule '[...]'] [--self-reviewed] [--snooze <dur>|--snooze-until <ts>] [--on-merged keep|remove] [--icon <emoji>] [--color <name>] [--skip-global-defaults]
                                      Create a feature, or upsert-merge into an existing one (archived = exit 2), optionally with PR URLs (atomic), vars, JSON hooks/schedules (scope defaults to feature), and marks
  list [--archived]                 List features (archived only with --archived)
  show <name>                       Show a feature and its PRs
  archive <name> [--yes]            Archive a feature (confirm-gated)
  unarchive <name>                  Unarchive a feature
  set-on-merged <name> keep|remove  Set merged-PR handling: keep (default) or remove after pr_merged hooks
  set-var <name> <key> <value> [--as-list]  Set one feature var (same value = noop)
  unset-var <name> <key>            Remove one feature var (missing = noop)
  list-vars <name>                  List feature vars per scope (G / G+F)
  add-hook <name> <event> (--command "<shell>" | --notify-body "<text>" [--notify-title "<title>"]) [--mode per_pr|feature] [--timeout <s>]
                                      Append a feature hook action (identical action = noop)
  remove-hook <name> <event> [--index N]
                                      Remove one feature hook (index required when >1)
  list-hooks <name>                 List effective hooks per scope (global/feature)
  add-schedule <name> <sname> --cron "<expr>" [--mode feature|per_pr] [--tz <zone>] [--expiry <dur>] (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"])
                                       Add a named feature schedule with one initial action (existing name = exit 2)
  add-schedule-action <name> <sname> (--command "<shell>" [--timeout <s>] | --notify-body "<text>" [--notify-title "<title>"])
                                       Append an action to a feature schedule (identical action = noop)
  remove-schedule-action <name> <sname> [--index N]
                                       Remove one feature schedule action (index required when >1; last action rejected)
  remove-schedule <name> <sname>    Remove one feature schedule (absent = exit 2)
  list-schedules <name>             List feature schedules with next-due + last slot
  add-action <name> --name <action> --on pr|feature (--command "<shell>" | --notify-body "<text>") [--confirm] [--timeout <s>]
                                    Add a named custom action to this feature
  remove-action <name> --name <action> Remove the first feature action with that name
  list-actions <name>                 List effective custom actions for this feature row
  run-action <name> <action> [--yes]  Queue a named custom action (daemon runs it; confirm:true needs --yes)
  apply-defaults <name>             Backfill config.yaml defaults template onto every PR of this feature (fill-missing only)

Global flags: --config-dir <path>, --json, --yes
"#;

pub const PR_MARK_USAGE: &str = "Usage: pr-manager pr mark <self-reviewed|team-asked> <PRREF> [options]\n\n  self-reviewed [--unset] [--repo <owner/repo>]\n  team-asked [--repo <owner/repo>]\n";
