package core

import (
	"fmt"
	"sort"
	"strings"

	"pr-manager/internal/config"
	"pr-manager/internal/store"
)

// Named custom actions (issue #26, SPEC section 8.8): hook-shaped
// items defined at global/feature/PR level, fired by hand from the
// TUI/CLI and executed by the daemon from an enqueue-time snapshot.
// This file owns: input validation, effective-set resolution
// (nearest-wins, row applicability), and the add/remove/list writers
// at all three levels (node-tree writes, like schedules).

// ActionInput is one add-action request: the hook kind matrix
// (--command XOR --notify-body/--notify-title, --timeout on command
// only) plus the action identity (name, on, confirm).
type ActionInput struct {
	Name    string
	On      string
	Confirm bool
	HookInput
}

// ActionMutationResult is the outcome of one add/remove-action.
type ActionMutationResult struct {
	Scope          string `json:"scope"` // global|feature|pr
	Feature        string `json:"feature,omitempty"`
	URL            string `json:"url,omitempty"`
	Name           string `json:"name"`
	On             string `json:"on"`
	Confirm        bool   `json:"confirm"`
	Kind           string `json:"kind,omitempty"` // "notify"; "" = command
	Command        string `json:"command,omitempty"`
	NotifyTitle    string `json:"notify_title,omitempty"`
	NotifyBody     string `json:"notify_body,omitempty"`
	TimeoutSeconds *int   `json:"timeout_seconds,omitempty"`
	Noop           bool   `json:"noop,omitempty"`
}

// ActionListEntry is one effective action in a list-actions view.
type ActionListEntry struct {
	Name           string `json:"name"`
	Level          string `json:"level"` // winning level: global|feature|pr
	On             string `json:"on"`
	Confirm        bool   `json:"confirm"`
	Kind           string `json:"kind,omitempty"`
	Command        string `json:"command,omitempty"`
	NotifyTitle    string `json:"notify_title,omitempty"`
	NotifyBody     string `json:"notify_body,omitempty"`
	TimeoutSeconds *int   `json:"timeout_seconds,omitempty"`
}

// ActionsView is the list-actions output: the effective merged set
// for one row (PR row: on=pr actions; feature row: on=feature),
// alphabetical by name, winning level marked per name.
type ActionsView struct {
	Scope   string            `json:"scope"` // feature|pr|global
	Feature string            `json:"feature,omitempty"`
	URL     string            `json:"url,omitempty"`
	Actions []ActionListEntry `json:"actions"`
}

// EffectiveAction is one row-applicable action after precedence.
type EffectiveAction struct {
	Name   string
	Level  string // global|feature|pr
	Config store.ActionConfig
}

// actionKindValid reports whether cfg carries exactly one kind.
func actionKindValid(cfg store.ActionConfig) bool {
	hasCommand := strings.TrimSpace(cfg.Command) != ""
	hasNotify := cfg.Notify != nil
	return hasCommand != hasNotify
}

// actionRunnable reports whether cfg may be offered for a row of
// type onRow at a definition level: legal name/on, on matches the
// row, and exactly one kind. Invalid definitions are never offered.
func actionRunnable(cfg store.ActionConfig, level, onRow string) bool {
	if !store.ValidActionName(cfg.Name) || !store.ValidActionOn(cfg.On) {
		return false
	}
	if cfg.On != onRow {
		return false
	}
	if level == "pr" && cfg.On != "pr" {
		return false // unreachable combo, never offered
	}
	return actionKindValid(cfg)
}

// EffectiveActions resolves the merged action set for one row.
// onRow ("pr" or "feature") filters by applicability; levels are
// given nearest-last by the caller semantics encoded here: for a PR
// row prLevel wins over featureLevel over global; for a feature row
// featureLevel over global (prLevel must be nil). Within one block
// the first occurrence of a duplicate name wins. Result is sorted
// alphabetically by name.
func EffectiveActions(global, feature, pr []store.ActionConfig, onRow string) []EffectiveAction {
	byName := map[string]EffectiveAction{}
	apply := func(list []store.ActionConfig, level string) {
		seen := map[string]bool{}
		for _, cfg := range list {
			if cfg.Name == "" || seen[cfg.Name] {
				continue
			}
			seen[cfg.Name] = true
			if cfg.On != onRow && store.ValidActionOn(cfg.On) {
				// Defined for the other row type: not applicable
				// here, and does not shadow this row's names. An
				// absent/bogus on: DOES shadow (nearest wins even
				// when broken — the lower level must not silently
				// take over on this row).
				continue
			}
			// Nearest definition for this row wins — even when it
			// is unrunnable (kind-invalid): the shadowed lower
			// level is neither listed nor run.
			delete(byName, cfg.Name)
			if !actionRunnable(cfg, level, onRow) {
				continue
			}
			byName[cfg.Name] = EffectiveAction{Name: cfg.Name, Level: level, Config: cfg}
		}
	}
	apply(global, "global")
	apply(feature, "feature")
	if pr != nil {
		apply(pr, "pr")
	}
	out := make([]EffectiveAction, 0, len(byName))
	for _, ea := range byName {
		out = append(out, ea)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// FindEffectiveAction returns the winning action for name on a row.
func FindEffectiveAction(effective []EffectiveAction, name string) (EffectiveAction, bool) {
	for _, ea := range effective {
		if ea.Name == name {
			return ea, true
		}
	}
	return EffectiveAction{}, false
}

func actionListEntries(effective []EffectiveAction) []ActionListEntry {
	out := []ActionListEntry{}
	for _, ea := range effective {
		e := ActionListEntry{
			Name: ea.Name, Level: ea.Level, On: ea.Config.On,
			Confirm: ea.Config.Confirm, TimeoutSeconds: ea.Config.TimeoutSeconds,
		}
		if ea.Config.Notify != nil {
			e.Kind = "notify"
			e.NotifyTitle = ea.Config.Notify.Title
			e.NotifyBody = ea.Config.Notify.Body
		} else {
			e.Command = ea.Config.Command
		}
		out = append(out, e)
	}
	return out
}

func actionMutationResult(scope, feature, url string, cfg store.ActionConfig) ActionMutationResult {
	r := ActionMutationResult{
		Scope: scope, Feature: feature, URL: url, Name: cfg.Name,
		On: cfg.On, Confirm: cfg.Confirm, TimeoutSeconds: cfg.TimeoutSeconds,
	}
	if cfg.Notify != nil {
		r.Kind = "notify"
		r.NotifyTitle = cfg.Notify.Title
		r.NotifyBody = cfg.Notify.Body
	} else {
		r.Command = cfg.Command
	}
	return r
}

// validateActionInput applies the add-action bars (SPEC 8.8): name
// charset, required legal on:, per-level reachability, then the
// hook kind matrix (same codes as add-hook). level is
// global|feature|pr.
func validateActionInput(level string, in ActionInput) (store.ActionConfig, error) {
	if !store.ValidActionName(in.Name) {
		return store.ActionConfig{}, usageError("invalid_action_name",
			fmt.Sprintf("invalid action name %q (want [A-Za-z0-9_-]+)", in.Name),
			"Pass --name with letters, digits, '_' or '-'")
	}
	if !store.ValidActionOn(in.On) {
		return store.ActionConfig{}, usageError("invalid_action_on",
			fmt.Sprintf("invalid on: %q (want pr or feature)", in.On),
			"Pass --on pr or --on feature")
	}
	if level == "pr" && in.On == "feature" {
		return store.ActionConfig{}, usageError("invalid_action_on",
			"on: feature at PR-entry level is unreachable (actions there only fire on that PR's row)",
			"Define on: feature actions at feature or global level")
	}
	commandPresent, bodyPresent, titlePresent := hookKindPresence(in.HookInput)
	notifyPresent := bodyPresent || titlePresent
	cfg := store.ActionConfig{Name: in.Name, On: in.On, Confirm: in.Confirm}
	switch {
	case commandPresent && notifyPresent:
		return cfg, usageError("conflicting_hook_kinds",
			"--command and --notify-body/--notify-title are mutually exclusive (pass exactly one action kind)",
			"Pass --command \"<shell>\" OR --notify-body \"<text>\" [--notify-title \"<title>\"]")
	case notifyPresent:
		if !bodyPresent {
			return cfg, usageError("invalid_notify_body",
				"--notify-title requires --notify-body (a notify action needs a body)",
				"Pass --notify-body \"<text>\"")
		}
		if strings.TrimSpace(in.NotifyBody) == "" {
			return cfg, usageError("invalid_notify_body",
				"notify body must not be empty",
				"Pass a non-empty --notify-body \"<text>\"")
		}
		if in.Timeout != nil {
			return cfg, usageError("invalid_timeout",
				"--timeout is not allowed on notify actions (notify has no timeout)",
				"Drop --timeout for a --notify-body action")
		}
		if titlePresent {
			if problems := config.ScanPlainText(in.NotifyTitle); len(problems) > 0 {
				return cfg, usageError("invalid_notify_title",
					fmt.Sprintf("invalid notify title %q: %s", in.NotifyTitle, joinProblems(problems)),
					"Use plain {{placeholder}} tokens; quotes are literal text in notify")
			}
		}
		if problems := config.ScanPlainText(in.NotifyBody); len(problems) > 0 {
			return cfg, usageError("invalid_notify_body",
				fmt.Sprintf("invalid notify body %q: %s", in.NotifyBody, joinProblems(problems)),
				"Use plain {{placeholder}} tokens; quotes are literal text in notify")
		}
		cfg.Notify = &store.NotifyConfig{Title: storedNotifyTitle(in.NotifyTitle), Body: in.NotifyBody}
	default:
		if strings.TrimSpace(in.Command) == "" {
			return cfg, usageError("invalid_hook_command",
				"action command must not be empty",
				"Pass --command \"<shell>\"")
		}
		if problems := config.ScanCommand(in.Command); len(problems) > 0 {
			return cfg, usageError("invalid_hook_command",
				fmt.Sprintf("invalid action command %q: %s", in.Command, joinProblems(problems)),
				"Use bare {{placeholder}} tokens (never quoted) and known $PR_MANAGER_* env vars")
		}
		if in.Timeout != nil && *in.Timeout <= 0 {
			return cfg, usageError("invalid_timeout",
				fmt.Sprintf("action timeout must be positive, got %d", *in.Timeout),
				"Pass --timeout <positive seconds> or omit --timeout")
		}
		cfg.Command = in.Command
		cfg.TimeoutSeconds = in.Timeout
	}
	return cfg, nil
}

// actionIdentityEqual reports whether two stored actions are the
// same identity (all fields, notify title normalised absent ≡
// "pr-manager" like hooks). Used for add-action's identical-noop.
func actionIdentityEqual(a, b store.ActionConfig) bool {
	if a.Name != b.Name || a.On != b.On || a.Confirm != b.Confirm {
		return false
	}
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

func actionExistsError(scope, name string, known []string) error {
	msg := fmt.Sprintf("action %q already exists at %s level with a different definition", name, scope)
	if len(known) > 0 {
		msg += fmt.Sprintf("; known actions: %s", strings.Join(known, ", "))
	}
	return usageError("action_exists", msg, "Remove it first ('remove-action --name "+name+"') or pick another name; add-action does not overwrite")
}

func actionNotFoundError(scope, name string, known []string) error {
	msg := fmt.Sprintf("action %q not found", name)
	if len(known) > 0 {
		msg += fmt.Sprintf("; known actions: %s", strings.Join(known, ", "))
	} else {
		msg += "; no actions configured"
	}
	return usageError("action_not_found", msg, "Run list-actions to see the effective actions")
}

// actionsViewForRow builds the additive show-JSON actions view, or
// nil when the effective set is empty (byte-identical absence).
func actionsViewForRow(scope, feature, url string, global, featureLevel, prLevel []store.ActionConfig, onRow string) *ActionsView {
	effective := EffectiveActions(global, featureLevel, prLevel, onRow)
	if len(effective) == 0 {
		return nil
	}
	return &ActionsView{Scope: scope, Feature: feature, URL: url, Actions: actionListEntries(effective)}
}

func featureActionsOf(tr store.Tracking, featureName string) []store.ActionConfig {
	f, _, found := findFeatureDecoded(tr, featureName)
	if !found {
		return nil
	}
	return f.Actions
}

func sortedActionNames(list []store.ActionConfig) []string {
	seen := map[string]bool{}
	var out []string
	for _, a := range list {
		if !seen[a.Name] {
			seen[a.Name] = true
			out = append(out, a.Name)
		}
	}
	sort.Strings(out)
	return out
}
