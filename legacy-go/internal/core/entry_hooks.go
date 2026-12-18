package core

// Per-entry hooks management (SPEC-HOOKS-V2 §9 hooks block, ticket
// A9). Hooks live in `hooks:` maps at feature and PR level (global
// hooks stay in config.yaml, managed by hand/`hooks list`). Every
// write goes through the YAML node tree (updateTracking), so owner
// comments and order inside a hooks block survive; a hooks block
// created on an entry without one is reordered into registry
// position by the completer on save.
//
// Binding matrix (enforced here, exit 2): PR events bind at PR
// scope; feature events are REJECTED at PR scope; schedule_due is
// rejected everywhere; unknown events are rejected. At feature
// scope PR events and feature events bind; an explicit
// --mode per_pr on a feature-event hook is rejected (feature events
// always run once per feature, round-12 cut).
//
// Mode storage (decision, pinned by tests): the `mode:` field is
// stored only when it is not the per_pr default — a per_pr feature
// hook stores no mode field (whether per_pr was passed explicitly
// or defaulted), a mode: feature hook stores `mode: feature`, and
// a feature-event hook added with no --mode stores `mode: feature`
// (its effective mode). Identity comparisons use the EFFECTIVE
// mode (effectiveHookMode): absent mode reads per_pr on PR-event
// feature hooks and feature on feature-event feature hooks, so a
// hand-written absent-mode feature-event hook and a CLI-added one
// are the same triple (noop, no duplicate).
//
// Commands are validated with config.ScanCommand at add time
// (quoted/unknown placeholders, unknown env vars = exit 2). Unset
// vars are NOT checked at add time: vars may be added to the entry
// later, and at runtime an unset referenced var skips that one
// command (D13, runner-side).
