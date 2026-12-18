package core

import (
	"time"
)

// ScheduleActionSpec is one item of a schedule's actions list in
// JSON input (--schedule on add/create, --actions on add-schedule),
// mirroring the YAML action item shape (command XOR nested notify).
type ScheduleActionSpec struct {
	Command        *string     `json:"command,omitempty"`
	Notify         *NotifySpec `json:"notify,omitempty"`
	TimeoutSeconds *int        `json:"timeout_seconds,omitempty"`
}

// Input converts the spec to a HookInput for scheduleActionFromInput,
// preserving JSON presence via the *Set fields.
func (s ScheduleActionSpec) Input() HookInput {
	in := HookInput{Timeout: s.TimeoutSeconds}
	if s.Command != nil {
		in.Command = *s.Command
		in.CommandSet = true
	}
	if s.Notify != nil {
		in.NotifyBodySet = true
		if s.Notify.Body != nil {
			in.NotifyBody = *s.Notify.Body
		}
		if s.Notify.Title != nil {
			in.NotifyTitle = *s.Notify.Title
			in.NotifyTitleSet = true
		}
	}
	return in
}

// ScheduleSpec is one item of the --schedule JSON array accepted by
// pr add / feature create (issue #4). Scope defaults per command
// when empty, like HookSpec.
type ScheduleSpec struct {
	Name     string               `json:"name"`
	Cron     string               `json:"cron"`
	Timezone string               `json:"timezone,omitempty"`
	Expiry   string               `json:"expiry,omitempty"`
	Mode     *string              `json:"mode,omitempty"`
	Scope    string               `json:"scope,omitempty"`
	Actions  []ScheduleActionSpec `json:"actions"`
}

// ScheduleInput is one add-schedule request: the schedule fields
// (cron/timezone/expiry/mode, add-schedule only) plus the initial
// action payload (add-schedule) or the action to append
// (add-schedule-action), following the SPEC-ACTIONS section 6 flag
// matrix exactly like HookInput: --command XOR --notify-body
// (+ optional --notify-title), --timeout on command actions only.
// The *Set fields record flag presence (even empty) so the
// present-vs-empty matrix cells decided in core match add-hook.
type ScheduleInput struct {
	Cron     string
	Timezone string
	Expiry   string // raw as given; "" or "0" = unset
	Timeout  *int
	Command  string
	// NotifyTitle/NotifyBody are the notify payload (XOR Command).
	NotifyTitle string
	NotifyBody  string
	// CommandSet/NotifyBodySet/NotifyTitleSet record flag presence.
	CommandSet     bool
	NotifyBodySet  bool
	NotifyTitleSet bool
	Mode           string
	ModeSet        bool
	// Actions, when non-empty, carries the full action list
	// (add-schedule --actions JSON, issue #4); the single-action
	// fields above are then ignored by validateScheduleInput.
	// Empty means the legacy one-action form.
	Actions []HookInput
}

// ScheduleMutationResult is the outcome of one
// add/remove-schedule(-action). The kind/payload/timeout fields are
// the affected-action view (SPEC-ACTIONS section 6): add-schedule
// reports its initial action, add-schedule-action the added (or
// identical, noop) action, remove-schedule-action the removed
// action, and remove-schedule the schedule's first action as it
// stood before removal. A zero-action (old-shape) schedule removed
// via remove-schedule leaves every affected-action field empty
// (TimeoutSeconds omitted). Command-kind results keep the
// pre-notify JSON (kind/notify fields omitted).
type ScheduleMutationResult struct {
	Scope    string `json:"scope"` // feature|pr
	Feature  string `json:"feature,omitempty"`
	URL      string `json:"url,omitempty"`
	Name     string `json:"name"`
	Cron     string `json:"cron"`
	Timezone string `json:"timezone,omitempty"`
	Expiry   string `json:"expiry,omitempty"`
	// Kind is "notify" for notify actions, "" (omitted) for command.
	Kind string `json:"kind,omitempty"`
	// Command is the affected command action's shell string
	// (omitted for notify and for zero-action removals).
	Command        string `json:"command,omitempty"`
	NotifyTitle    string `json:"notify_title,omitempty"`
	NotifyBody     string `json:"notify_body,omitempty"`
	TimeoutSeconds *int   `json:"timeout_seconds,omitempty"`
	// Mode is the stored mode ("per_pr"; "" = feature default
	// omitted / PR scope).
	Mode string `json:"mode,omitempty"`
	// Noop is set when add-schedule-action found the identical
	// action already present and wrote nothing.
	Noop bool `json:"noop,omitempty"`
}

// ScheduleActionEntry is one action in a list-schedules view
// (SPEC-ACTIONS section 6): kind/command/notify fields follow the
// omitempty contract (command entries omit kind/notify, notify
// entries omit command) while timeout_seconds is ALWAYS present
// (0 for notify actions and unset command timeouts) — list views
// show the stored state, unlike result objects which omit.
type ScheduleActionEntry struct {
	Kind           string `json:"kind,omitempty"` // "notify"; "" = command
	Command        string `json:"command,omitempty"`
	NotifyTitle    string `json:"notify_title,omitempty"`
	NotifyBody     string `json:"notify_body,omitempty"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

// ScheduleListEntry is one schedule in a list-schedules view.
type ScheduleListEntry struct {
	Name     string `json:"name"`
	Cron     string `json:"cron"`
	Timezone string `json:"timezone,omitempty"`
	Expiry   string `json:"expiry,omitempty"`
	// Actions is every action of the schedule, in list order.
	// Actions-less (old-shape) units never reach a listing (the
	// tolerant decode drops them; see scheduleListEntries).
	Actions []ScheduleActionEntry `json:"actions"`
	// Mode is the effective mode at feature scope ("feature" when
	// the file stores no mode field); omitted at PR scope.
	Mode string `json:"mode,omitempty"`
	// LastFiredSlot is the state watermark (null = never fired /
	// baselined only / no state entry).
	LastFiredSlot *time.Time `json:"last_fired_slot"`
	// NextDue is the next slot after max(now, lastFiredSlot);
	// null when Error is set.
	NextDue *time.Time `json:"next_due"`
	// Error is the per-entry cron/timezone parse failure for a
	// hand-edited stored schedule; non-fatal to the listing.
	Error string `json:"error,omitempty"`
}

// SchedulesView is the list-schedules output for one entry.
type SchedulesView struct {
	Scope     string              `json:"scope"` // feature|pr
	Feature   string              `json:"feature,omitempty"`
	URL       string              `json:"url,omitempty"`
	Schedules []ScheduleListEntry `json:"schedules"`
}
