package store

import (
	"fmt"
	"sort"
	"time"

	"gopkg.in/yaml.v3"
)

// Typed read views of the YAML files. config.yaml and tracking.yaml are
// written under lock and atomically through node trees (see NodeFile); these
// structs are for decoding reads and for state.yaml/ui.yaml, which are
// machine-only and struct-marshaled freely (SPEC section 4).

// Config is the read view of config.yaml (SPEC section 4.1).
type Config struct {
	ConfigVersion       int `yaml:"config_version,omitempty"`
	PollIntervalSeconds int `yaml:"poll_interval_seconds,omitempty"`
	// NotificationsHistoryDays is the retention window (days) for the
	// notification history reader (issue #29). Pointer so explicit 0 is
	// distinguishable from absent; nil means the default (3).
	NotificationsHistoryDays *int                    `yaml:"notifications_history_days,omitempty"`
	Repos                    []RepoConfig            `yaml:"repos,omitempty"`
	Reminder                 ReminderConfig          `yaml:"reminder,omitempty"`
	Merge                    MergeConfig             `yaml:"merge,omitempty"`
	HookDefaults             HookDefaultsConfig      `yaml:"hook_defaults,omitempty"`
	Vars                     VarMap                  `yaml:"vars,omitempty"`
	Hooks                    map[string][]HookConfig `yaml:"hooks,omitempty"`
	// Actions is the global named custom-actions list (issue #26):
	// owner-defined commands fired by hand from the TUI/CLI and
	// executed by the daemon from an enqueue-time snapshot.
	Actions []ActionConfig `yaml:"actions,omitempty"`
	// Defaults is the issue #11 template block: PR-shape
	// hooks/schedules/vars/stamps snapshot-copied onto new PR
	// entries at CLI add time (never fired by the poll itself;
	// poll reads Hooks/Schedules only, never this field).
	Defaults    *DefaultsConfig   `yaml:"defaults,omitempty"`
	Keybindings map[string]string `yaml:"keybindings,omitempty"`
	Environment map[string]string `yaml:"environment,omitempty"`
}

// DefaultsConfig is the `defaults:` template block of config.yaml
// (issue #11, SPEC section 4.1/8.6): hooks/schedules/vars in PR
// shape (no mode), plus add-stamps. The block never fires by
// itself; the CLI copies it onto each newly added PR entry (pr
// scope) unless --skip-global-defaults is given.
type DefaultsConfig struct {
	Hooks     map[string][]HookConfig   `yaml:"hooks,omitempty"`
	Schedules map[string]ScheduleConfig `yaml:"schedules,omitempty"`
	Vars      VarMap                    `yaml:"vars,omitempty"`
	Stamps    *DefaultsStampsConfig     `yaml:"stamps,omitempty"`
}

// DefaultsStampsConfig is the `defaults.stamps:` subblock: stamps
// applied to each PR at copy time. SelfReviewed stamps
// self_reviewed_at now; Snooze is a relative duration (e.g. 24h)
// snoozed from copy time. Hand-edit only in v1 (no writer).
type DefaultsStampsConfig struct {
	SelfReviewed bool   `yaml:"self_reviewed,omitempty"`
	Snooze       string `yaml:"snooze,omitempty"`
}

// IsEmpty reports whether the template carries nothing to copy.
func (d *DefaultsConfig) IsEmpty() bool {
	if d == nil {
		return true
	}
	if len(d.Hooks) > 0 || len(d.Schedules) > 0 || len(d.Vars) > 0 {
		return false
	}
	if d.Stamps != nil && (d.Stamps.SelfReviewed || d.Stamps.Snooze != "") {
		return false
	}
	return true
}

type RepoConfig struct {
	Name      string `yaml:"name"`
	RequireCI *bool  `yaml:"require_ci,omitempty"`
}

// RequireCIValue resolves require_ci with its SPEC section 4.1 default:
// an absent key means true.
func (r RepoConfig) RequireCIValue() bool {
	if r.RequireCI == nil {
		return true
	}
	return *r.RequireCI
}

// ReminderConfig is the reminder block shape shared by config, feature and
// PR overrides (precedence PR > feature > config, SPEC section 4.1).
type ReminderConfig struct {
	TimeoutHours int `yaml:"timeout_hours,omitempty" json:"timeout_hours,omitempty"`
	RepeatHours  int `yaml:"repeat_hours,omitempty" json:"repeat_hours,omitempty"`
}

type MergeConfig struct {
	Method       string `yaml:"method,omitempty"`
	DeleteBranch bool   `yaml:"delete_branch,omitempty"`
}

type HookDefaultsConfig struct {
	TimeoutSeconds int `yaml:"timeout_seconds,omitempty"`
}

// DefaultHookTimeoutSeconds is the per-command timeout when neither
// a hook nor hook_defaults sets one (SPEC section 8.3).
const DefaultHookTimeoutSeconds = 30

// EffectiveTimeoutSeconds resolves one hook's timeout: the hook's
// own timeout_seconds, else hook_defaults.timeout_seconds, else
// DefaultHookTimeoutSeconds. It lives in store (a leaf package both
// poll and hooks import) so poll-time snapshot resolution and the
// runner share exactly one implementation.
func EffectiveTimeoutSeconds(hook HookConfig, cfg Config) int {
	if hook.TimeoutSeconds != nil && *hook.TimeoutSeconds > 0 {
		return *hook.TimeoutSeconds
	}
	if cfg.HookDefaults.TimeoutSeconds > 0 {
		return cfg.HookDefaults.TimeoutSeconds
	}
	return DefaultHookTimeoutSeconds
}

// NotifyConfig is the notify action payload (SPEC-ACTIONS section 2):
// a mapping with optional title and required body. No scalar shorthand.
type NotifyConfig struct {
	Title string `yaml:"title,omitempty"`
	Body  string `yaml:"body"`
}

// HookConfig is one action item (SPEC-ACTIONS section 2): exactly one
// kind — Command XOR Notify. Mode is the per-entry feature-hook mode
// (SPEC-HOOKS-V2 section 3): ""/"per_pr" runs per PR, "feature" runs
// once per feature. It is absent on global and PR-scope hooks and
// rejected inside schedule actions (schedule-level mode governs).
type HookConfig struct {
	Command        string        `yaml:"command,omitempty"`
	Notify         *NotifyConfig `yaml:"notify,omitempty"`
	TimeoutSeconds *int          `yaml:"timeout_seconds,omitempty"`
	Mode           string        `yaml:"mode,omitempty"`
}

// ActionConfig is one named custom action (issue #26): a hook-shaped
// item (command XOR notify, timeout on command only) plus a name, a
// row applicability (On: "pr" or "feature"), and an optional confirm
// gate. Actions are defined at global/feature/PR level with
// nearest-wins precedence on name; they never fire from the daemon's
// poll — only a person triggers them (TUI/CLI enqueue, daemon runs).
type ActionConfig struct {
	Name           string        `yaml:"name"`
	On             string        `yaml:"on"`
	Confirm        bool          `yaml:"confirm,omitempty"`
	Command        string        `yaml:"command,omitempty"`
	Notify         *NotifyConfig `yaml:"notify,omitempty"`
	TimeoutSeconds *int          `yaml:"timeout_seconds,omitempty"`
}

// ValidActionName mirrors the var-key charset (issue #26):
// [A-Za-z0-9_-]+.
func ValidActionName(name string) bool {
	if name == "" {
		return false
	}
	for _, c := range name {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// ValidActionOn reports whether on is a legal row applicability.
func ValidActionOn(on string) bool { return on == "pr" || on == "feature" }

// ScheduleConfig is one per-entry schedule (SPEC-HOOKS-V2 sections
// 2.2/6). Shape only in A1; cron parsing and evaluation land in
// stage (d), which owns validation of Cron/Timezone/Expiry. Expiry
// stays a string here so a bad value cannot fail struct decode
// wholesale at this stage.
type ScheduleConfig struct {
	Cron     string       `yaml:"cron"`
	Timezone string       `yaml:"timezone,omitempty"`
	Mode     string       `yaml:"mode,omitempty"`
	Expiry   string       `yaml:"expiry,omitempty"`
	Actions  []HookConfig `yaml:"actions"` // required, >= 1 valid action (SPEC-ACTIONS A5)
	// Command / TimeoutSeconds deleted (A5 breaking change).
}

// VarMap is a vars block decoded verbatim: every value keeps its
// yaml.Node (SPEC-HOOKS-V2 section 7 renders from nodes, so 007,
// 1.0, and dates survive; a plain map[string]*yaml.Node field
// fails decode on non-string scalars). Key order is file order on
// decode into the source nodes, but a Go map loses it; rendering
// sorts where the spec requires order.
type VarMap map[string]*yaml.Node

// UnmarshalYAML decodes a mapping node pair-by-pair into verbatim
// value nodes. Strict twin of decodeVarsTolerant
// (tracking_tolerant.go), which skips bad pairs instead of erroring;
// keep the two pair walks in sync. A null value decodes to a nil
// map; a duplicate
// literal key, a non-scalar key, and a merge key (<<) are errors —
// merges are not expanded, so a literal << is rejected rather than
// silently carried as a var named "<<".
func (m *VarMap) UnmarshalYAML(value *yaml.Node) error {
	if value == nil || (value.Kind == yaml.ScalarNode && value.Tag == "!!null") {
		*m = nil
		return nil
	}
	for value.Kind == yaml.AliasNode && value.Alias != nil {
		value = value.Alias
	}
	if value.Kind != yaml.MappingNode {
		return fmt.Errorf("vars: cannot unmarshal %s into VarMap", describeKind(value.Kind))
	}
	out := make(VarMap, len(value.Content)/2)
	for i := 0; i+1 < len(value.Content); i += 2 {
		keyNode := value.Content[i]
		for keyNode.Kind == yaml.AliasNode && keyNode.Alias != nil {
			keyNode = keyNode.Alias
		}
		if keyNode.Kind != yaml.ScalarNode {
			return fmt.Errorf("vars: non-scalar key at line %d", value.Content[i].Line)
		}
		key := keyNode.Value
		if key == "<<" {
			return fmt.Errorf("vars: merge key %q at line %d is not supported", key, value.Content[i].Line)
		}
		if _, dup := out[key]; dup {
			return fmt.Errorf("vars: duplicate key %q", key)
		}
		out[key] = value.Content[i+1]
	}
	*m = out
	return nil
}

// MarshalYAML encodes the map as a mapping node: values verbatim,
// top-level keys sorted on marshal (a Go map has no file order) and
// key-node comments not retained (keys are rebuilt fresh).
func (m VarMap) MarshalYAML() (any, error) {
	node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := m[k]
		if v == nil {
			v = NullNode()
		}
		node.Content = append(node.Content, StringNode(k), v)
	}
	return node, nil
}

// Tracking is the read view of tracking.yaml (SPEC section 4.2).
type Tracking struct {
	TrackingVersion int               `yaml:"tracking_version,omitempty"`
	Features        []TrackingFeature `yaml:"features,omitempty"`
}

// OnMerged values for TrackingFeature.OnMerged (issue #9): what the
// daemon does with a tracked PR after it merges.
const (
	OnMergedKeep   = "keep"
	OnMergedRemove = "remove"
)

// EffectiveOnMerged resolves the on_merged setting: "" means keep
// (the pre-#9 behaviour for every feature), and any invalid value
// also resolves to keep (config validate flags the bad value;
// removal must never fire on a value nobody confirmed).
func EffectiveOnMerged(v string) string {
	if v == OnMergedRemove {
		return OnMergedRemove
	}
	return OnMergedKeep
}

// ValidOnMerged reports whether v is a legal on_merged value (""
// is legal and means the keep default).
func ValidOnMerged(v string) bool {
	switch v {
	case "", OnMergedKeep, OnMergedRemove:
		return true
	}
	return false
}

type TrackingFeature struct {
	Name     string `yaml:"name"`
	Archived bool   `yaml:"archived,omitempty"`
	OnMerged string `yaml:"on_merged,omitempty"`
	// Icon / Color are the issue #17 decorations: one emoji grapheme
	// and one preset color name (see feature_decoration.go). Both
	// omit when unset, so a pre-#17 tracking.yaml decodes unchanged.
	Icon      string                    `yaml:"icon,omitempty"`
	Color     string                    `yaml:"color,omitempty"`
	Vars      VarMap                    `yaml:"vars,omitempty"`
	Hooks     map[string][]HookConfig   `yaml:"hooks,omitempty"`
	Schedules map[string]ScheduleConfig `yaml:"schedules,omitempty"`
	Actions   []ActionConfig            `yaml:"actions,omitempty"`
	Reminder  *ReminderConfig           `yaml:"reminder,omitempty"`
	PRs       []TrackedPR               `yaml:"prs,omitempty"`
}

type TrackedPR struct {
	URL            string                    `yaml:"url"`
	Stack          int                       `yaml:"stack,omitempty"`
	Vars           VarMap                    `yaml:"vars,omitempty"`
	Hooks          map[string][]HookConfig   `yaml:"hooks,omitempty"`
	Schedules      map[string]ScheduleConfig `yaml:"schedules,omitempty"`
	Actions        []ActionConfig            `yaml:"actions,omitempty"`
	SelfReviewedAt *time.Time                `yaml:"self_reviewed_at,omitempty"`
	TeamAskedAt    *time.Time                `yaml:"team_asked_at,omitempty"`
	SnoozedUntil   *time.Time                `yaml:"snoozed_until,omitempty"`
	Reminder       *ReminderConfig           `yaml:"reminder,omitempty"`
}

// State is state.yaml (SPEC section 4.3), written only by the daemon.
type State struct {
	StateVersion int                `yaml:"state_version"`
	GeneratedAt  *time.Time         `yaml:"generated_at,omitempty"`
	PollError    string             `yaml:"poll_error,omitempty"`
	PRs          map[string]StatePR `yaml:"prs,omitempty"`

	// Features is per-feature aggregate dedup state (SPEC-HOOKS-V2
	// section 8, C1): keyed by feature name, garbage-collected by
	// each poll to names present in tracking (archived features are
	// still in tracking, so their state is kept). Nil on a legacy
	// state.yaml without a features key (upgrade path). C1 only
	// carries/GCs it; C2 computes and seeds the bools.
	Features map[string]StateFeature `yaml:"features,omitempty"`

	// Poll backoff bookkeeping (Task 5, additive within schema v1):
	// PollErrorAt is when PollError was recorded; ConsecutivePollFailures
	// counts consecutive polls with at least one per-repo fetch failure
	// (reset to 0 on a fully successful poll); NextPollDelaySeconds is
	// the delay the daemon should wait before the next poll (0/absent =
	// use the configured poll interval), doubling per consecutive
	// failure up to 15 min (SPEC section 5).
	PollErrorAt             *time.Time `yaml:"poll_error_at,omitempty"`
	ConsecutivePollFailures int        `yaml:"consecutive_poll_failures,omitempty"`
	NextPollDelaySeconds    int        `yaml:"next_poll_delay_seconds,omitempty"`
}

// StateFeature is one feature's daemon dedup state (SPEC-HOOKS-V2
// section 8): Aggregates maps a feature-event name to its last stored
// bool. C2 fires on a false->true flip in a poll and seeds silently
// when no stored value exists yet (D15). Schedules (D2) holds
// per-schedule state for feature-scope schedules, keyed by schedule
// name; absent on legacy state.
type StateFeature struct {
	Aggregates map[string]bool          `yaml:"aggregates,omitempty"`
	Schedules  map[string]ScheduleState `yaml:"schedules,omitempty"`
}

// StatePR is one PR's daemon snapshot record. Snapshot is opaque here: the
// GitHub snapshot shape is owned by the github/engine packages (Tasks 3-5).
type StatePR struct {
	Snapshot any `yaml:"snapshot,omitempty"`
	// Baseline is true when this PR's first-ever snapshot was already
	// MERGED/CLOSED (SPEC section 5 baseline rule, Task 5): the owner
	// pasted a finished PR, so later tasks must never fire terminal
	// events (pr_merged/pr_closed) for it.
	Baseline bool `yaml:"baseline,omitempty"`
	// Archived is stamped by every poll with whether this PR's
	// feature was archived in that poll's tracking.yaml (C4, D19).
	// The poll reads the prior poll's stamp to detect an unarchive
	// transition (prior true, now false) and reseeds detection
	// state as a first observation on that poll. While archived
	// the snapshot/EventValues below are retained untouched and go
	// stale (pr show may display pre-archive status, D19).
	Archived        bool       `yaml:"archived,omitempty"`
	WaitingSince    *time.Time `yaml:"waiting_since,omitempty"`
	LastRemindedAt  *time.Time `yaml:"last_reminded_at,omitempty"`
	UnresolvedEpoch int        `yaml:"unresolved_epoch"`
	CRReviewers     []string   `yaml:"cr_reviewers,omitempty"`
	// Fired is the legacy v1 single-string dedup map (SPEC-HOOKS-V2
	// section 8). B2 switched detection to EventValues: nothing
	// writes Fired any more (the poll clears it on entries it
	// detects) and the v1 strings are ignored (absent EventValues
	// seed both values, D15). Kept for decode compat only.
	Fired map[string]string `yaml:"fired,omitempty"`

	// EventValues is the D17 two-value dedup (B1, additive schema
	// v1): per event {observed, fired} string values (see
	// event_values.go). `reminder_due` is excluded from D17 — it
	// keeps LastRemindedAt and must not be stored here.
	EventValues map[string]EventValue `yaml:"event_values,omitempty"`

	// Schedules is per-schedule state for PR-scope schedules
	// (SPEC-HOOKS-V2 section 8, D2): keyed by schedule name, absent
	// on legacy state. D3 owns baselining/firing/reset writes.
	Schedules map[string]ScheduleState `yaml:"schedules,omitempty"`

	// LastPollAt is the last poll that successfully fetched this PR
	// (SPEC-HOOKS-V2 section 8; used by reviewer_removed in B5).
	// Nil = never fetched successfully. Advanced only on fetch
	// success in PollOnce.
	LastPollAt *time.Time `yaml:"last_poll_at,omitempty"`

	// StackBlockedBy is the lowest-position blocking PR number as of
	// the last poll that ran event detection for this PR (0/absent =
	// not stack-blocked, or no detection has run yet). Task 8 added
	// it (additive, schema v1) so stack_unblocked can tell "was
	// blocked last poll" even when the blocker left tracking between
	// polls (untracked/moved), which the current tracking.yaml alone
	// can no longer show. Only open PRs carry a non-zero value.
	StackBlockedBy int `yaml:"stack_blocked_by,omitempty"`
}

// UI is ui.yaml (SPEC section 4.3): TUI view state only.
type UI struct {
	Collapsed []CollapsedEntry `yaml:"collapsed,omitempty"`

	// DoneAutoCollapsed records features whose Done auto-collapse
	// (SPEC section 9.1) has already been applied, so a feature the
	// owner re-expanded stays expanded across restarts: the absence
	// of a collapsed entry alone cannot distinguish "owner expanded
	// a Done feature" from "never auto-collapsed yet". The TUI
	// removes a feature from this list while it is not Done, so
	// becoming Done again later re-arms the auto-collapse once.
	// Additive within schema v1 (ui.yaml is TUI-owned).
	DoneAutoCollapsed []string `yaml:"done_auto_collapsed,omitempty"`
}

// CollapsedEntry is one collapsed tree row. Repo is nil (encoded as null)
// for a feature-level entry; structured entries, never "feature/repo"
// path strings, because feature names may contain "/".
type CollapsedEntry struct {
	Feature string  `yaml:"feature"`
	Repo    *string `yaml:"repo"`
}

// DecodeConfig decodes a loaded config document into its read view. It
// rejects config_version values newer than this build understands.
func DecodeConfig(f *NodeFile) (Config, error) {
	var cfg Config
	if err := f.doc.Decode(&cfg); err != nil {
		return Config{}, &ParseError{Path: f.Path, Err: err}
	}
	if err := checkVersion(f.Path, "config_version", cfg.ConfigVersion); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// DecodeTracking decodes a loaded tracking document into its read view. It
// rejects tracking_version values newer than this build understands.
func DecodeTracking(f *NodeFile) (Tracking, error) {
	var tr Tracking
	if err := f.doc.Decode(&tr); err != nil {
		return Tracking{}, &ParseError{Path: f.Path, Err: err}
	}
	if err := checkVersion(f.Path, "tracking_version", tr.TrackingVersion); err != nil {
		return Tracking{}, err
	}
	return tr, nil
}

func checkVersion(path, field string, v int) error {
	if v > 1 {
		return fmt.Errorf("%w: %s is %d in %s, but this build supports version 1", ErrUnsupportedVersion, field, v, path)
	}
	return nil
}
