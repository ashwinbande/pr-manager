package store

import (
	"fmt"
	"time"
)

// Typed read views of the YAML files. config.yaml and tracking.yaml are
// written under lock and atomically through node trees (see NodeFile); these
// structs are for decoding reads and for state.yaml/ui.yaml, which are
// machine-only and struct-marshaled freely (SPEC section 4).

// Config is the read view of config.yaml (SPEC section 4.1).
type Config struct {
	ConfigVersion       int                     `yaml:"config_version,omitempty"`
	PollIntervalSeconds int                     `yaml:"poll_interval_seconds,omitempty"`
	Repos               []RepoConfig            `yaml:"repos,omitempty"`
	Reminder            ReminderConfig          `yaml:"reminder,omitempty"`
	Merge               MergeConfig             `yaml:"merge,omitempty"`
	HookDefaults        HookDefaultsConfig      `yaml:"hook_defaults,omitempty"`
	Hooks               map[string][]HookConfig `yaml:"hooks,omitempty"`
	Keybindings         map[string]string       `yaml:"keybindings,omitempty"`
	Environment         map[string]string       `yaml:"environment,omitempty"`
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

// HookConfig is one configured hook command (SPEC section 8.1).
type HookConfig struct {
	Command        string `yaml:"command"`
	TimeoutSeconds *int   `yaml:"timeout_seconds,omitempty"`
}

// Tracking is the read view of tracking.yaml (SPEC section 4.2).
type Tracking struct {
	TrackingVersion int               `yaml:"tracking_version,omitempty"`
	Features        []TrackingFeature `yaml:"features,omitempty"`
}

type TrackingFeature struct {
	Name     string          `yaml:"name"`
	Archived bool            `yaml:"archived,omitempty"`
	Reminder *ReminderConfig `yaml:"reminder,omitempty"`
	PRs      []TrackedPR     `yaml:"prs,omitempty"`
}

type TrackedPR struct {
	URL            string          `yaml:"url"`
	Stack          int             `yaml:"stack,omitempty"`
	SelfReviewedAt *time.Time      `yaml:"self_reviewed_at,omitempty"`
	TeamAskedAt    *time.Time      `yaml:"team_asked_at,omitempty"`
	SnoozedUntil   *time.Time      `yaml:"snoozed_until,omitempty"`
	Reminder       *ReminderConfig `yaml:"reminder,omitempty"`
}

// State is state.yaml (SPEC section 4.3), written only by the daemon.
type State struct {
	StateVersion int                `yaml:"state_version"`
	GeneratedAt  *time.Time         `yaml:"generated_at,omitempty"`
	PollError    string             `yaml:"poll_error,omitempty"`
	PRs          map[string]StatePR `yaml:"prs,omitempty"`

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

// StatePR is one PR's daemon snapshot record. Snapshot is opaque here: the
// GitHub snapshot shape is owned by the github/engine packages (Tasks 3-5).
type StatePR struct {
	Snapshot any `yaml:"snapshot,omitempty"`
	// Baseline is true when this PR's first-ever snapshot was already
	// MERGED/CLOSED (SPEC section 5 baseline rule, Task 5): the owner
	// pasted a finished PR, so later tasks must never fire terminal
	// events (pr_merged/pr_closed) for it.
	Baseline        bool              `yaml:"baseline,omitempty"`
	WaitingSince    *time.Time        `yaml:"waiting_since,omitempty"`
	LastRemindedAt  *time.Time        `yaml:"last_reminded_at,omitempty"`
	UnresolvedEpoch int               `yaml:"unresolved_epoch"`
	CRReviewers     []string          `yaml:"cr_reviewers,omitempty"`
	Fired           map[string]string `yaml:"fired,omitempty"`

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
