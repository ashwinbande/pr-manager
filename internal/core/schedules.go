package core

// Per-entry schedules management + schedule test resolution
// (SPEC-HOOKS-V2 §9 schedules block, §6, ticket D5). Schedules live
// in `schedules:` maps at feature and PR level (no global schedules
// v1). Every write goes through the YAML node tree (updateTracking),
// so owner comments and order inside a schedules block survive; a
// block created on an entry is reordered into registry position by
// the completer on save.
//
// Decisions (pinned by tests):
//   - Existing schedule name on add = exit 2 (no silent overwrite),
//     unlike add-hook identity noop.
//   - Expiry: "" or "0" = unset, and the field is OMITTED when
//     unset/0 (never stored as "0"); any other value must parse via
//     time.ParseDuration and be > 0, and is stored as given trimmed.
//   - Feature mode storage: default mode feature is OMITTED (the
//     schedule default); mode: per_pr is stored. Listings always
//     report the effective mode at feature scope.
//   - PR schedules carry no mode: the CLI parser has no --mode flag
//     there (unknown flag = exit 2), and core rejects ModeSet too.
//   - Next-due (cronparse.NextDue): Next(max(now, lastFiredSlot)) —
//     a future last slot (clock skew) pushes from that slot. now is
//     svc.Now (UTC, truncated to seconds by now()).
//   - A hand-edited bad cron/timezone in a stored schedule does not
//     fail list-schedules: the entry carries an `error` string and
//     a null next_due (SPEC §9).
//   - List paths decode tolerantly (MED-1, the two list-schedules
//     paths only — every other core reader keeps strict decode): a
//     bad-shaped schedule unit (e.g. timeout_seconds: "abc") is
//     OMITTED from the listing while siblings list normally, exactly
//     as poll's tolerant decode drops it. Structural errors still
//     fail. The omitted unit is not shown with an error field
//     because no partial config survives tolerant decode.
