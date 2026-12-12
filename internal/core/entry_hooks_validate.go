package core

import (
	"fmt"
	"pr-manager/internal/config"
	"pr-manager/internal/store"
	"strings"
)

func knownHookEventsList() string {
	return strings.Join(append(append([]string{}, config.KnownEvents...), config.FeatureEvents...), ", ")
}

// effectiveHookMode normalises a stored/explicit mode for identity
// comparison and reporting. It is event-aware: an absent mode at
// feature scope reads "feature" for feature events (which always
// run once per feature) and "per_pr" otherwise.
func effectiveHookMode(scope, event, mode string) string {
	if scope != "feature" {
		return ""
	}
	if mode != "" {
		return mode
	}
	if config.IsFeatureEvent(event) {
		return "feature"
	}
	return "per_pr"
}

// effectiveNotifyTitle normalises a stored/explicit notify title
// for identity comparison (SPEC-ACTIONS section 2): a
// TrimSpace-empty title is absent and reads as the runtime
// default "pr-manager", so absent ≡ explicit "pr-manager".
func effectiveNotifyTitle(title string) string {
	if strings.TrimSpace(title) == "" {
		return "pr-manager"
	}
	return title
}

// storedNotifyTitle is the title form writers store: absent
// (TrimSpace-empty) titles store as "", non-empty titles raw.
func storedNotifyTitle(title string) string {
	if strings.TrimSpace(title) == "" {
		return ""
	}
	return title
}

// hookKindPresence derives the action kind of a HookInput for the
// add-hook flag matrix (SPEC-ACTIONS section 6): a kind counts as
// present from flag presence (even empty) or a non-empty value;
// a TrimSpace-empty notify title counts as absent. It reports
// whether the command flag was present, whether the notify-body
// flag was present, and whether a (non-empty) notify title was
// present.
func hookKindPresence(in HookInput) (commandPresent, bodyPresent, titlePresent bool) {
	commandPresent = in.CommandSet || in.Command != ""
	bodyPresent = in.NotifyBodySet || in.NotifyBody != ""
	titlePresent = strings.TrimSpace(in.NotifyTitle) != ""
	return commandPresent, bodyPresent, titlePresent
}

// hookConfigFromInput builds the stored hook for a validated
// HookInput (notify kind stores the notify payload with the
// stored-title form; timeout never lands on notify items).
func hookConfigFromInput(in HookInput, storeMode string) store.HookConfig {
	_, bodyPresent, titlePresent := hookKindPresence(in)
	if bodyPresent || titlePresent {
		return store.HookConfig{
			Notify: &store.NotifyConfig{Title: storedNotifyTitle(in.NotifyTitle), Body: in.NotifyBody},
			Mode:   storeMode,
		}
	}
	return store.HookConfig{Command: in.Command, TimeoutSeconds: in.Timeout, Mode: storeMode}
}

// setHookMutationPayload fills the kind/payload fields of a
// HookMutationResult from a stored hook (command results leave
// Kind/Notify* empty so their JSON is unchanged).
func setHookMutationPayload(result *HookMutationResult, hook store.HookConfig) {
	if hook.Notify != nil {
		result.Kind = "notify"
		result.NotifyTitle = hook.Notify.Title
		result.NotifyBody = hook.Notify.Body
		result.Command = ""
		return
	}
	result.Kind = ""
	result.Command = hook.Command
}

// joinProblems renders scanner problems as one message list.
func joinProblems(problems []config.CommandProblem) string {
	messages := make([]string, len(problems))
	for i, p := range problems {
		messages[i] = p.Message
	}
	return strings.Join(messages, "; ")
}

// validateHookInput applies the add-hook bars and returns the
// effective mode plus the mode string to store ("" = omit the
// mode: field). scope is "pr" or "feature". The action-kind flag
// matrix (SPEC-ACTIONS section 6) runs first, mirroring the
// shared action validator's rules (section 3): exactly one kind,
// command shell rules via ScanCommand, notify plain grammar via
// ScanPlainText, no timeout on notify.
func validateHookInput(scope, event string, in HookInput) (effectiveMode, storeMode string, err error) {
	commandPresent, bodyPresent, titlePresent := hookKindPresence(in)
	notifyPresent := bodyPresent || titlePresent
	switch {
	case commandPresent && notifyPresent:
		return "", "", usageError("conflicting_hook_kinds",
			"--command and --notify-body/--notify-title are mutually exclusive (pass exactly one action kind)",
			"Pass --command \"<shell>\" OR --notify-body \"<text>\" [--notify-title \"<title>\"]")
	case notifyPresent:
		if !bodyPresent {
			return "", "", usageError("invalid_notify_body",
				"--notify-title requires --notify-body (a notify action needs a body)",
				"Pass --notify-body \"<text>\"")
		}
		if strings.TrimSpace(in.NotifyBody) == "" {
			return "", "", usageError("invalid_notify_body",
				"notify body must not be empty",
				"Pass a non-empty --notify-body \"<text>\"")
		}
		if in.Timeout != nil {
			return "", "", usageError("invalid_timeout",
				"--timeout is not allowed on notify actions (notify has no timeout)",
				"Drop --timeout for a --notify-body hook")
		}
		if titlePresent {
			if problems := config.ScanPlainText(in.NotifyTitle); len(problems) > 0 {
				return "", "", usageError("invalid_notify_title",
					fmt.Sprintf("invalid notify title %q: %s", in.NotifyTitle, joinProblems(problems)),
					"Use plain {{placeholder}} tokens; quotes are literal text in notify")
			}
		}
		if problems := config.ScanPlainText(in.NotifyBody); len(problems) > 0 {
			return "", "", usageError("invalid_notify_body",
				fmt.Sprintf("invalid notify body %q: %s", in.NotifyBody, joinProblems(problems)),
				"Use plain {{placeholder}} tokens; quotes are literal text in notify")
		}
	default: // command kind (or neither: the empty-command bar below)
		if strings.TrimSpace(in.Command) == "" {
			return "", "", usageError("invalid_hook_command",
				"hook command must not be empty",
				"Pass --command \"<shell>\"")
		}
		if problems := config.ScanCommand(in.Command); len(problems) > 0 {
			return "", "", usageError("invalid_hook_command",
				fmt.Sprintf("invalid hook command %q: %s", in.Command, joinProblems(problems)),
				"Use bare {{placeholder}} tokens (never quoted) and known $PR_MANAGER_* env vars")
		}
		if in.Timeout != nil && *in.Timeout <= 0 {
			return "", "", usageError("invalid_timeout",
				fmt.Sprintf("hook timeout must be positive, got %d", *in.Timeout),
				"Pass --timeout <positive seconds> or omit --timeout")
		}
	}
	switch {
	case event == config.ScheduleDueEvent:
		return "", "", usageError("event_not_bindable",
			fmt.Sprintf("%s is not a hook-bindable event at any scope (schedules carry their own command)", config.ScheduleDueEvent),
			"Bind a PR or feature event instead")
	case !config.IsKnownHookEvent(event):
		return "", "", usageError("unknown_event",
			fmt.Sprintf("unknown hook event %q; known events: %s", event, knownHookEventsList()),
			"Pass a known PR or feature event name")
	case scope == "pr" && config.IsFeatureEvent(event):
		return "", "", usageError("event_not_bindable",
			fmt.Sprintf("feature event %q cannot be bound on a PR hook (feature events bind at global and feature scope only)", event),
			"Add the hook at feature scope: pr-manager feature add-hook <name> "+event+" --command \"<shell>\" --mode feature")
	}
	if scope == "pr" {
		if in.ModeSet {
			return "", "", usageError("invalid_hook_mode",
				"mode is only valid on feature hooks",
				"Drop --mode for a PR hook")
		}
		return "", "", nil
	}
	// Feature scope.
	effective := "per_pr"
	if in.ModeSet {
		switch in.Mode {
		case "per_pr", "feature":
			effective = in.Mode
		default:
			return "", "", usageError("invalid_hook_mode",
				fmt.Sprintf("invalid hook mode %q (want per_pr or feature)", in.Mode),
				"Pass --mode per_pr or --mode feature")
		}
	} else if config.IsFeatureEvent(event) {
		// Feature events always run once per feature; with no
		// --mode flag the stored mode is feature (see the
		// package comment), never the per_pr default.
		effective = "feature"
	}
	if config.IsFeatureEvent(event) && in.ModeSet && in.Mode == "per_pr" {
		return "", "", usageError("invalid_hook_mode",
			fmt.Sprintf("mode: per_pr on feature-event hook %q is not allowed (feature-event hooks always run once per feature)", event),
			"Pass --mode feature")
	}
	if effective == "feature" {
		storeMode = "feature"
	}
	return effective, storeMode, nil
}
