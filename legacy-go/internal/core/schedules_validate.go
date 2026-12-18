package core

import (
	"fmt"
	"pr-manager/internal/config"
	"pr-manager/internal/cronparse"
	"pr-manager/internal/store"
	"strings"
	"time"
)

func validateScheduleName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", usageError("invalid_schedule_name",
			"schedule name must not be empty",
			"Pass a non-empty schedule name")
	}
	if strings.ContainsAny(name, "\r\n\t") {
		return "", usageError("invalid_schedule_name",
			fmt.Sprintf("invalid schedule name %q: must not contain line breaks or tabs", name), "")
	}
	return name, nil
}

// effectiveScheduleMode normalises a stored feature-schedule mode:
// "" reads "feature" (the schedule default, D12).
func effectiveScheduleMode(mode string) string {
	if mode == "" {
		return "feature"
	}
	return mode
}

// scheduleActionFromInput validates one schedule action request
// (the initial action of add-schedule, or the action appended by
// add-schedule-action) against the SPEC-ACTIONS section 6 flag
// matrix — the same cells validateHookInput applies to add-hook:
// exactly one kind, command shell rules via ScanCommand, notify
// plain grammar via ScanPlainText, no timeout on notify. It
// returns the stored action (no mode: schedule actions never
// carry one; the schedule-level mode governs fan-out).
func scheduleActionFromInput(in ScheduleInput) (store.HookConfig, error) {
	hi := HookInput{
		Command: in.Command, NotifyTitle: in.NotifyTitle, NotifyBody: in.NotifyBody,
		CommandSet: in.CommandSet, NotifyBodySet: in.NotifyBodySet, NotifyTitleSet: in.NotifyTitleSet,
		Timeout: in.Timeout,
	}
	commandPresent, bodyPresent, titlePresent := hookKindPresence(hi)
	notifyPresent := bodyPresent || titlePresent
	switch {
	case commandPresent && notifyPresent:
		return store.HookConfig{}, usageError("conflicting_hook_kinds",
			"--command and --notify-body/--notify-title are mutually exclusive (pass exactly one action kind)",
			"Pass --command \"<shell>\" OR --notify-body \"<text>\" [--notify-title \"<title>\"]")
	case notifyPresent:
		if !bodyPresent {
			return store.HookConfig{}, usageError("invalid_notify_body",
				"--notify-title requires --notify-body (a notify action needs a body)",
				"Pass --notify-body \"<text>\"")
		}
		if strings.TrimSpace(in.NotifyBody) == "" {
			return store.HookConfig{}, usageError("invalid_notify_body",
				"notify body must not be empty",
				"Pass a non-empty --notify-body \"<text>\"")
		}
		if in.Timeout != nil {
			return store.HookConfig{}, usageError("invalid_timeout",
				"--timeout is not allowed on notify actions (notify has no timeout)",
				"Drop --timeout for a --notify-body action")
		}
		if titlePresent {
			if problems := config.ScanPlainText(in.NotifyTitle); len(problems) > 0 {
				return store.HookConfig{}, usageError("invalid_notify_title",
					fmt.Sprintf("invalid notify title %q: %s", in.NotifyTitle, joinProblems(problems)),
					"Use plain {{placeholder}} tokens; quotes are literal text in notify")
			}
		}
		if problems := config.ScanPlainText(in.NotifyBody); len(problems) > 0 {
			return store.HookConfig{}, usageError("invalid_notify_body",
				fmt.Sprintf("invalid notify body %q: %s", in.NotifyBody, joinProblems(problems)),
				"Use plain {{placeholder}} tokens; quotes are literal text in notify")
		}
	default: // command kind (or neither: the empty-command bar below)
		if strings.TrimSpace(in.Command) == "" {
			return store.HookConfig{}, usageError("invalid_schedule_command",
				"schedule command must not be empty",
				"Pass --command \"<shell>\" or --notify-body \"<text>\"")
		}
		if problems := config.ScanCommand(in.Command); len(problems) > 0 {
			return store.HookConfig{}, usageError("invalid_schedule_command",
				fmt.Sprintf("invalid schedule command %q: %s", in.Command, joinProblems(problems)),
				"Use bare {{placeholder}} tokens (never quoted) and known $PR_MANAGER_* env vars")
		}
		if in.Timeout != nil && *in.Timeout <= 0 {
			return store.HookConfig{}, usageError("invalid_timeout",
				fmt.Sprintf("schedule timeout must be positive, got %d", *in.Timeout),
				"Pass --timeout <positive seconds> or omit --timeout")
		}
	}
	return hookConfigFromInput(hi, ""), nil
}

// validateScheduleInput applies the add-schedule bars and returns the
// ScheduleConfig to store (one initial action built from the matrix
// flags; --timeout lands on that action, command kind only). scope
// is "pr" or "feature".
func validateScheduleInput(scope string, in ScheduleInput) (store.ScheduleConfig, error) {
	cfg := store.ScheduleConfig{
		Cron:     strings.TrimSpace(in.Cron),
		Timezone: strings.TrimSpace(in.Timezone),
	}
	if cfg.Cron == "" {
		return cfg, usageError("invalid_schedule_cron",
			"schedule cron must not be empty",
			"Pass --cron \"<5-field cron expr>\" (e.g. \"0 9 * * 1-5\")")
	}
	if _, err := cronparse.Parse(cfg.Cron, cfg.Timezone); err != nil {
		return cfg, usageError("invalid_schedule_cron",
			fmt.Sprintf("invalid schedule cron/timezone: %v", err),
			"Use a 5-field cron expression (no @every, no embedded CRON_TZ=) and a valid --tz zone")
	}
	// Action list: the --actions JSON form (in.Actions) wins when
	// given; otherwise the legacy single action from the flat fields.
	var actionInputs []HookInput
	if len(in.Actions) > 0 {
		actionInputs = in.Actions
	} else {
		actionInputs = []HookInput{{
			Command: in.Command, NotifyTitle: in.NotifyTitle, NotifyBody: in.NotifyBody,
			CommandSet: in.CommandSet, NotifyBodySet: in.NotifyBodySet, NotifyTitleSet: in.NotifyTitleSet,
			Timeout: in.Timeout,
		}}
	}
	var actions []store.HookConfig
	for _, ai := range actionInputs {
		si := ScheduleInput{
			Command: ai.Command, NotifyTitle: ai.NotifyTitle, NotifyBody: ai.NotifyBody,
			CommandSet: ai.CommandSet, NotifyBodySet: ai.NotifyBodySet, NotifyTitleSet: ai.NotifyTitleSet,
			Timeout: ai.Timeout,
		}
		action, aerr := scheduleActionFromInput(si)
		if aerr != nil {
			return cfg, aerr
		}
		for _, prev := range actions {
			if scheduleActionIdentityEqual(prev, action) {
				return cfg, usageError("duplicate_schedule_action",
					"duplicate action in schedule actions list (identical kind/payload/timeout)",
					"Pass each action once; identical actions are not stored twice")
			}
		}
		actions = append(actions, action)
	}
	if expiry := strings.TrimSpace(in.Expiry); expiry != "" {
		d, err := time.ParseDuration(expiry)
		if err != nil || d < 0 {
			return cfg, usageError("invalid_schedule_expiry",
				fmt.Sprintf("invalid schedule expiry %q (want a duration like 1h, or 0 for no expiry)", in.Expiry),
				"Pass --expiry <duration> (e.g. 1h, 30m) or omit it")
		}
		if d > 0 {
			cfg.Expiry = expiry
		}
		// d == 0 ("0"): unset — omit the field.
	}
	switch scope {
	case "pr":
		if in.ModeSet {
			return cfg, usageError("invalid_schedule_mode",
				"mode is only valid on feature schedules",
				"Drop --mode for a PR schedule")
		}
	case "feature":
		if in.ModeSet {
			switch in.Mode {
			case "feature":
				// Default: omitted from the file.
			case "per_pr":
				cfg.Mode = "per_pr"
			default:
				return cfg, usageError("invalid_schedule_mode",
					fmt.Sprintf("invalid schedule mode %q (want feature or per_pr)", in.Mode),
					"Pass --mode feature or --mode per_pr")
			}
		}
	}
	cfg.Actions = actions
	return cfg, nil
}

// setScheduleMutationAction fills the affected-action fields of a
// ScheduleMutationResult from one stored action (notify actions
// leave Command/TimeoutSeconds empty; a zero action — the
// zero-action remove-schedule case — leaves everything empty).
func setScheduleMutationAction(result *ScheduleMutationResult, act store.HookConfig) {
	result.Kind = ""
	result.Command = ""
	result.NotifyTitle = ""
	result.NotifyBody = ""
	result.TimeoutSeconds = nil
	if act.Notify != nil {
		result.Kind = "notify"
		result.NotifyTitle = act.Notify.Title
		result.NotifyBody = act.Notify.Body
		return
	}
	result.Command = act.Command
	result.TimeoutSeconds = act.TimeoutSeconds
}

// scheduleActionListEntry builds the list view of one stored
// action: timeout_seconds always present (0 for notify/unset).
func scheduleActionListEntry(act store.HookConfig) ScheduleActionEntry {
	entry := ScheduleActionEntry{}
	if act.Notify != nil {
		entry.Kind = "notify"
		entry.NotifyTitle = act.Notify.Title
		entry.NotifyBody = act.Notify.Body
		return entry
	}
	entry.Command = act.Command
	if act.TimeoutSeconds != nil {
		entry.TimeoutSeconds = *act.TimeoutSeconds
	}
	return entry
}

// scheduleActionIdentityEqual reports whether two schedule actions
// are the same identity (kind, payload, timeout_seconds) with the
// SPEC-ACTIONS section 2 effective-title normalization (absent
// title ≡ explicit "pr-manager"); timeout nil vs set differ.
// Schedule actions carry no mode, so none is compared.
func scheduleActionIdentityEqual(a, b store.HookConfig) bool {
	if (a.Notify == nil) != (b.Notify == nil) {
		return false
	}
	if a.Notify != nil {
		if a.Notify.Body != b.Notify.Body {
			return false
		}
		if effectiveNotifyTitle(a.Notify.Title) != effectiveNotifyTitle(b.Notify.Title) {
			return false
		}
	} else if a.Command != b.Command {
		return false
	}
	if (a.TimeoutSeconds == nil) != (b.TimeoutSeconds == nil) {
		return false
	}
	if a.TimeoutSeconds != nil && *a.TimeoutSeconds != *b.TimeoutSeconds {
		return false
	}
	return true
}
