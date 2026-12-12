package core

import (
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/config"
	"pr-manager/internal/cronparse"
	"pr-manager/internal/engine"
	"pr-manager/internal/store"
)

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
	action, aerr := scheduleActionFromInput(in)
	if aerr != nil {
		return cfg, aerr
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
	cfg.Actions = []store.HookConfig{action}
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

// --- Node-tree schedules-block helpers ---------------------------------------

func schedulesBlockOf(entry *yaml.Node) (*yaml.Node, error) {
	node := store.MappingGet(entry, "schedules")
	if node == nil || isNullNode(node) {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, usageError("tracking_invalid",
			"tracking.yaml: schedules must be a mapping",
			"Fix the schedules block in tracking.yaml; nothing was written")
	}
	return node, nil
}

func ensureSchedulesBlock(entry *yaml.Node) (*yaml.Node, error) {
	block, err := schedulesBlockOf(entry)
	if err != nil {
		return nil, err
	}
	if block != nil {
		block.Style &^= yaml.FlowStyle
		return block, nil
	}
	block = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	store.MappingSet(entry, "schedules", block)
	return block, nil
}

// scheduleEntryNode builds the node for a stored schedule: cron,
// timezone?, mode?, expiry?, then actions: — each action built by
// hookEntryNode (kind key first; notify title only when non-empty),
// with any mode stripped (schedule actions never carry mode:).
func scheduleEntryNode(cfg store.ScheduleConfig) *yaml.Node {
	item := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	add := func(key, value string) {
		item.Content = append(item.Content, store.StringNode(key), store.StringNode(value))
	}
	add("cron", cfg.Cron)
	if cfg.Timezone != "" {
		add("timezone", cfg.Timezone)
	}
	if cfg.Mode != "" {
		add("mode", cfg.Mode)
	}
	if cfg.Expiry != "" {
		add("expiry", cfg.Expiry)
	}
	actions := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, act := range cfg.Actions {
		act.Mode = ""
		actions.Content = append(actions.Content, hookEntryNode(act))
	}
	item.Content = append(item.Content, store.StringNode("actions"), actions)
	return item
}

// scheduleActionFromNode reads one schedule action node via
// hookConfigFromNode (exactly one kind; notify mapping with scalar
// title/body), then applies the schedule-action bars: no mode:
// inside actions (the schedule-level mode governs), and no
// timeout_seconds on a notify action. Malformed nodes are the
// existing bad() shape: tracking_invalid, exit 2, nothing written.
func scheduleActionFromNode(item *yaml.Node, ordinal int) (store.HookConfig, error) {
	bad := func(msg string) (store.HookConfig, error) {
		return store.HookConfig{}, usageError("tracking_invalid",
			fmt.Sprintf("tracking.yaml: schedule action %d: %s", ordinal, msg),
			"Fix the malformed schedule entry in tracking.yaml (remove and re-add the schedule); nothing was written")
	}
	act, err := hookConfigFromNode(item, "tracking")
	if err != nil {
		var ce *Error
		if errors.As(err, &ce) {
			return bad(strings.TrimPrefix(ce.Message, "tracking.yaml: "))
		}
		return bad(err.Error())
	}
	if act.Mode != "" {
		return bad("mode is not allowed inside schedule actions (the schedule-level mode governs all its actions)")
	}
	if act.Notify != nil && act.TimeoutSeconds != nil {
		return bad("timeout_seconds is not allowed on notify actions")
	}
	act.Mode = ""
	return act, nil
}

// scheduleConfigFromNode reads one stored schedule node (the
// node-reader contract of SPEC-ACTIONS section 6): scalar
// cron/timezone/mode/expiry, plus the actions: list read per
// action by scheduleActionFromNode. An old-shape node (top-level
// command:/timeout_seconds:, no actions:) or any malformed action
// is tracking_invalid (exit 2) — callers write nothing, so no
// partial write and no orphaned command: can result. Recovery is
// remove + re-add (remove-schedule stays tolerant, see
// removeScheduleOnEntry).
func scheduleConfigFromNode(item *yaml.Node) (store.ScheduleConfig, error) {
	bad := func(msg string) (store.ScheduleConfig, error) {
		return store.ScheduleConfig{}, usageError("tracking_invalid",
			fmt.Sprintf("tracking.yaml: %s", msg),
			"Fix the malformed schedule entry in tracking.yaml (remove and re-add the schedule); nothing was written")
	}
	if item == nil || item.Kind != yaml.MappingNode {
		return bad("schedule entry must be a mapping with cron and actions")
	}
	for _, oldKey := range []string{"command", "timeout_seconds"} {
		if n := store.MappingGet(item, oldKey); n != nil && !isNullNode(n) {
			return bad(fmt.Sprintf("schedule entry carries top-level %s:, which is no longer valid (schedules carry an actions: list); remove and re-add the schedule", oldKey))
		}
	}
	cfg := store.ScheduleConfig{
		Cron:     scalarValue(item, "cron"),
		Timezone: scalarValue(item, "timezone"),
		Mode:     scalarValue(item, "mode"),
		Expiry:   scalarValue(item, "expiry"),
	}
	actionsNode := store.MappingGet(item, "actions")
	if actionsNode == nil || isNullNode(actionsNode) {
		return bad("schedule entry must have an actions: list (old-shape schedules carry command: instead); remove and re-add the schedule")
	}
	if actionsNode.Kind != yaml.SequenceNode {
		return bad("schedule actions must be a list")
	}
	if len(actionsNode.Content) == 0 {
		return bad("schedule actions must not be empty (a schedule needs at least one action); remove and re-add the schedule")
	}
	for i, actionNode := range actionsNode.Content {
		act, err := scheduleActionFromNode(actionNode, i)
		if err != nil {
			return store.ScheduleConfig{}, err
		}
		cfg.Actions = append(cfg.Actions, act)
	}
	return cfg, nil
}

// errScheduleActionNoop aborts an updateTracking mutation without
// writing: add-schedule-action found the identical action already
// present (validated against the node tree first, so a malformed
// node still errors instead of nooping).
var errScheduleActionNoop = errors.New("schedule action already present")

// addScheduleActionOnEntry appends action to entry's
// schedules[name] actions: list. An identical action already
// present reports noop=true and appends nothing (the caller turns
// that into errScheduleActionNoop so the file is not rewritten).
// Unknown schedule, old-shape, or malformed nodes are exit 2 with
// nothing written. Returns the schedule as read before the append.
func addScheduleActionOnEntry(entry *yaml.Node, scope, name string, action store.HookConfig) (store.ScheduleConfig, bool, error) {
	block, err := schedulesBlockOf(entry)
	if err != nil {
		return store.ScheduleConfig{}, false, err
	}
	node := (*yaml.Node)(nil)
	if block != nil {
		node = store.MappingGet(block, name)
	}
	if node == nil {
		return store.ScheduleConfig{}, false, scheduleNotFoundError(scope, name, block)
	}
	cfg, err := scheduleConfigFromNode(node)
	if err != nil {
		return store.ScheduleConfig{}, false, err
	}
	for _, have := range cfg.Actions {
		if scheduleActionIdentityEqual(have, action) {
			return cfg, true, nil
		}
	}
	seq := store.MappingGet(node, "actions")
	seq.Style &^= yaml.FlowStyle
	action.Mode = ""
	seq.Content = append(seq.Content, hookEntryNode(action))
	return cfg, false, nil
}

// removeScheduleActionOnEntry removes one action from entry's
// schedules[name], mirroring removeHookOnEntry: --index is optional
// iff the schedule has exactly 1 action, required when > 1, and
// out-of-range is exit 2. Removing the schedule's last remaining
// action is exit 2 (remove the schedule instead). Malformed /
// old-shape nodes are exit 2 with nothing written.
func removeScheduleActionOnEntry(entry *yaml.Node, scope, name string, index *int) (store.ScheduleConfig, store.HookConfig, error) {
	notRange := func(idx int, n int) (store.ScheduleConfig, store.HookConfig, error) {
		return store.ScheduleConfig{}, store.HookConfig{}, usageError("schedule_action_not_found",
			fmt.Sprintf("schedule action index %d out of range for schedule %q (%d actions, 0-based)", idx, name, n),
			"Run list-schedules on this entry to see its schedules and actions")
	}
	block, err := schedulesBlockOf(entry)
	if err != nil {
		return store.ScheduleConfig{}, store.HookConfig{}, err
	}
	node := (*yaml.Node)(nil)
	if block != nil {
		node = store.MappingGet(block, name)
	}
	if node == nil {
		return store.ScheduleConfig{}, store.HookConfig{}, scheduleNotFoundError(scope, name, block)
	}
	cfg, err := scheduleConfigFromNode(node)
	if err != nil {
		return store.ScheduleConfig{}, store.HookConfig{}, err
	}
	idx := 0
	if index != nil {
		idx = *index
	} else if len(cfg.Actions) > 1 {
		return store.ScheduleConfig{}, store.HookConfig{}, usageError("schedule_action_index_required",
			fmt.Sprintf("schedule %q has %d actions: --index N is required (0-based)", name, len(cfg.Actions)),
			"Pass --index <0-based position in the schedule's actions>")
	}
	if idx < 0 || idx >= len(cfg.Actions) {
		return notRange(idx, len(cfg.Actions))
	}
	if len(cfg.Actions) == 1 {
		return store.ScheduleConfig{}, store.HookConfig{}, usageError("last_schedule_action",
			fmt.Sprintf("schedule %q has only one action: removing the last action via remove-schedule-action is not allowed", name),
			"Remove the schedule instead ('remove-schedule'), or add another action first")
	}
	removed := cfg.Actions[idx]
	seq := store.MappingGet(node, "actions")
	seq.Content = append(seq.Content[:idx], seq.Content[idx+1:]...)
	return cfg, removed, nil
}

func scheduleNamesOfBlock(block *yaml.Node) []string {
	if block == nil {
		return nil
	}
	names := []string{}
	for i := 0; i+1 < len(block.Content); i += 2 {
		names = append(names, block.Content[i].Value)
	}
	sort.Strings(names)
	return names
}

func scheduleNotFoundError(scope, name string, block *yaml.Node) error {
	names := scheduleNamesOfBlock(block)
	msg := fmt.Sprintf("schedule %q not found", name)
	if len(names) > 0 {
		msg += fmt.Sprintf("; known schedules: %s", strings.Join(names, ", "))
	} else {
		msg += "; no schedules configured"
	}
	hint := "Run list-schedules on this entry to see its schedules"
	if scope == "pr" {
		hint = "Run 'pr-manager pr list-schedules <PRREF>' to see its schedules"
	} else {
		hint = "Run 'pr-manager feature list-schedules <name>' to see its schedules"
	}
	return usageError("schedule_not_found", msg, hint)
}

func scheduleExistsError(scope, name string, block *yaml.Node) error {
	names := scheduleNamesOfBlock(block)
	msg := fmt.Sprintf("schedule %q already exists", name)
	if len(names) > 0 {
		msg += fmt.Sprintf("; known schedules: %s", strings.Join(names, ", "))
	}
	return usageError("schedule_exists", msg, "Remove it first ('remove-schedule') or pick another name; add-schedule does not overwrite")
}

// --- Decoded entry lookups ---------------------------------------------------

// prURLMatches reports whether a stored tracked URL and a resolved
// PR URL name the same PR, comparing canonically (ParsePRURL) with
// an exact-string fallback for unparseable stored URLs (LOW-3: a
// hand-edited non-canonical stored URL must not lose its PR vars).
func prURLMatches(storedURL, url string) bool {
	if storedURL == url {
		return true
	}
	_, _, canonStored, err1 := ParsePRURL(storedURL)
	_, _, canonURL, err2 := ParsePRURL(url)
	return err1 == nil && err2 == nil && canonStored == canonURL
}

func trackedEntrySchedules(tr store.Tracking, featureName, canonicalURL string) (featureSchedules, prSchedules map[string]store.ScheduleConfig, ok bool) {
	f, _, found := findFeatureDecoded(tr, featureName)
	if !found {
		return nil, nil, false
	}
	for _, pr := range f.PRs {
		if prURLMatches(pr.URL, canonicalURL) {
			return f.Schedules, pr.Schedules, true
		}
	}
	return f.Schedules, nil, false
}

// loadTrackingTolerantForSchedules is the list-schedules decode
// (MED-1): tolerant per-unit decode with skips deliberately ignored
// — a bad-shaped schedule unit is omitted (see package comment),
// siblings decode. Missing file reads empty, like the strict loader;
// structural errors are returned. Scoped to the two list paths;
// all other core readers keep strict loadTrackingDecoded.
func (s *Service) loadTrackingTolerantForSchedules() (store.Tracking, error) {
	f, err := s.Store.LoadTracking()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return store.Tracking{TrackingVersion: 1, Features: []store.TrackingFeature{}}, nil
		}
		return store.Tracking{}, err
	}
	tr, _, err := store.DecodeTrackingTolerant(f)
	return tr, err
}

func sortedScheduleNames(schedules map[string]store.ScheduleConfig) []string {
	names := make([]string, 0, len(schedules))
	for name := range schedules {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// scheduleListEntries builds the sorted list view for one entry's
// schedules, joining state slots and computing next-due per entry.
// slots maps schedule name to its state (nil-safe; missing = never
// baselined, shown as null last slot).
func (s *Service) scheduleListEntries(scope string, schedules map[string]store.ScheduleConfig, slots map[string]store.ScheduleState) []ScheduleListEntry {
	now := s.now()
	out := make([]ScheduleListEntry, 0, len(schedules))
	for _, name := range sortedScheduleNames(schedules) {
		cfg := schedules[name]
		if len(cfg.Actions) == 0 {
			// Actions-less (old-shape) units are omitted (SPEC-
			// ACTIONS section 6); the tolerant list decode already
			// drops them, this keeps the listing omission pinned
			// at the view builder too.
			continue
		}
		entry := ScheduleListEntry{
			Name:     name,
			Cron:     cfg.Cron,
			Timezone: cfg.Timezone,
			Expiry:   cfg.Expiry,
			Actions:  make([]ScheduleActionEntry, 0, len(cfg.Actions)),
		}
		for _, act := range cfg.Actions {
			entry.Actions = append(entry.Actions, scheduleActionListEntry(act))
		}
		if scope == "feature" {
			entry.Mode = effectiveScheduleMode(cfg.Mode)
		}
		var lastSlot *time.Time
		if st, present := slots[name]; present && st.LastFiredSlot != nil {
			slot := st.LastFiredSlot.UTC().Truncate(time.Second)
			lastSlot = &slot
		}
		entry.LastFiredSlot = lastSlot
		if next, err := cronparse.NextDue(cfg.Cron, cfg.Timezone, lastSlot, now); err != nil {
			entry.Error = err.Error()
		} else {
			next = next.UTC().Truncate(time.Second)
			entry.NextDue = &next
		}
		out = append(out, entry)
	}
	return out
}

func (s *Service) loadState() (*store.State, error) {
	return s.Store.LoadState()
}

func prScheduleSlots(st *store.State, url string) map[string]store.ScheduleState {
	if st == nil {
		return nil
	}
	entry, ok := st.PRs[url]
	if !ok {
		if _, _, canonical, cerr := ParsePRURL(url); cerr == nil && canonical != url {
			entry, ok = st.PRs[canonical]
		}
	}
	if !ok {
		return nil
	}
	return entry.Schedules
}

func featureScheduleSlots(st *store.State, name string) map[string]store.ScheduleState {
	if st == nil {
		return nil
	}
	fs, ok := st.Features[name]
	if !ok {
		return nil
	}
	return fs.Schedules
}

func scheduleMutationResult(scope, feature, url, name string, cfg store.ScheduleConfig, affected store.HookConfig) ScheduleMutationResult {
	result := ScheduleMutationResult{
		Scope: scope, Feature: feature, URL: url, Name: name,
		Cron: cfg.Cron, Timezone: cfg.Timezone, Expiry: cfg.Expiry, Mode: cfg.Mode,
	}
	setScheduleMutationAction(&result, affected)
	return result
}

// --- PR schedules --------------------------------------------------------------

func (s *Service) AddPRSchedule(ref PRRef, name string, in ScheduleInput) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	cfg, verr := validateScheduleInput("pr", in)
	if verr != nil {
		return ScheduleMutationResult{}, verr
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	_, prSchedules, ok := trackedEntrySchedules(tr, resolved.Feature, resolved.PR.URL)
	if !ok {
		return ScheduleMutationResult{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	if _, exists := prSchedules[name]; exists {
		// Name-only error context: build a fake block listing for the message.
		block := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, n := range sortedScheduleNames(prSchedules) {
			block.Content = append(block.Content, store.StringNode(n), store.StringNode(""))
		}
		return ScheduleMutationResult{}, scheduleExistsError("pr", name, block)
	}
	result := scheduleMutationResult("pr", resolved.Feature, resolved.PR.URL, name, cfg, cfg.Actions[0])
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		_, prNode, err := findPRNode(doc, resolved.PR.URL)
		if err != nil {
			return err
		}
		if prNode == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q (it may have been removed by a hand edit)", ref.Raw), "")
		}
		block, err := ensureSchedulesBlock(prNode)
		if err != nil {
			return err
		}
		if store.MappingGet(block, name) != nil {
			return scheduleExistsError("pr", name, block)
		}
		store.MappingSet(block, name, scheduleEntryNode(cfg))
		return nil
	})
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

func (s *Service) RemovePRSchedule(ref PRRef, name string) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	result := ScheduleMutationResult{Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL, Name: name}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		_, prNode, err := findPRNode(doc, resolved.PR.URL)
		if err != nil {
			return err
		}
		if prNode == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q (it may have been removed by a hand edit)", ref.Raw), "")
		}
		removed, rerr := removeScheduleOnEntry(prNode, "pr", name)
		if rerr != nil {
			return rerr
		}
		result.Cron = removed.Cron
		result.Timezone = removed.Timezone
		result.Expiry = removed.Expiry
		if len(removed.Actions) > 0 {
			setScheduleMutationAction(&result, removed.Actions[0])
		}
		result.Mode = removed.Mode
		return nil
	})
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

// AddPRScheduleAction appends one action to a PR schedule
// (SPEC-ACTIONS section 6): matrix flags validated first, unknown
// schedule and old-shape/malformed nodes exit 2 with nothing
// written, and an identical action already present is a noop
// (exit 0, file untouched). The result reports the added action.
func (s *Service) AddPRScheduleAction(ref PRRef, name string, in ScheduleInput) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	action, verr := scheduleActionFromInput(in)
	if verr != nil {
		return ScheduleMutationResult{}, verr
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	result := ScheduleMutationResult{Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL, Name: name}
	setScheduleMutationAction(&result, action)
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		_, prNode, err := findPRNode(doc, resolved.PR.URL)
		if err != nil {
			return err
		}
		if prNode == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q (it may have been removed by a hand edit)", ref.Raw), "")
		}
		cfg, noop, aerr := addScheduleActionOnEntry(prNode, "pr", name, action)
		if aerr != nil {
			return aerr
		}
		result.Cron = cfg.Cron
		result.Timezone = cfg.Timezone
		result.Expiry = cfg.Expiry
		result.Mode = cfg.Mode
		if noop {
			result.Noop = true
			return errScheduleActionNoop
		}
		return nil
	})
	if errors.Is(err, errScheduleActionNoop) {
		return result, nil
	}
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

// RemovePRScheduleAction removes one action from a PR schedule
// (mirrors remove-hook's --index rules; the last remaining action
// cannot be removed this way). The result reports the removed
// action.
func (s *Service) RemovePRScheduleAction(ref PRRef, name string, index *int) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	result := ScheduleMutationResult{Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL, Name: name}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		_, prNode, err := findPRNode(doc, resolved.PR.URL)
		if err != nil {
			return err
		}
		if prNode == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q (it may have been removed by a hand edit)", ref.Raw), "")
		}
		cfg, removed, rerr := removeScheduleActionOnEntry(prNode, "pr", name, index)
		if rerr != nil {
			return rerr
		}
		result.Cron = cfg.Cron
		result.Timezone = cfg.Timezone
		result.Expiry = cfg.Expiry
		result.Mode = cfg.Mode
		setScheduleMutationAction(&result, removed)
		return nil
	})
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

func (s *Service) ListPRSchedules(ref PRRef) (SchedulesView, error) {
	if err := s.requireStore(); err != nil {
		return SchedulesView{}, err
	}
	// Tolerant load + resolve against it (MED-1): strict Resolve
	// would fail the whole listing on one bad-shaped schedule unit.
	tr, err := s.loadTrackingTolerantForSchedules()
	if err != nil {
		return SchedulesView{}, err
	}
	resolved, err := ResolvePRRef(tr, ref)
	if err != nil {
		return SchedulesView{}, err
	}
	_, prSchedules, ok := trackedEntrySchedules(tr, resolved.Feature, resolved.PR.URL)
	if !ok {
		return SchedulesView{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	st, err := s.loadState()
	if err != nil {
		return SchedulesView{}, err
	}
	return SchedulesView{
		Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL,
		Schedules: s.scheduleListEntries("pr", prSchedules, prScheduleSlots(st, resolved.PR.URL)),
	}, nil
}

// --- Feature schedules -----------------------------------------------------------

func (s *Service) AddFeatureSchedule(featureName, name string, in ScheduleInput) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	cfg, verr := validateScheduleInput("feature", in)
	if verr != nil {
		return ScheduleMutationResult{}, verr
	}
	featureName, err = validateFeatureName(featureName)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	f, _, ok := findFeatureDecoded(tr, featureName)
	if !ok {
		return ScheduleMutationResult{}, featureNotFoundError(featureName, tr)
	}
	if _, exists := f.Schedules[name]; exists {
		block := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, n := range sortedScheduleNames(f.Schedules) {
			block.Content = append(block.Content, store.StringNode(n), store.StringNode(""))
		}
		return ScheduleMutationResult{}, scheduleExistsError("feature", name, block)
	}
	result := scheduleMutationResult("feature", featureName, "", name, cfg, cfg.Actions[0])
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, featureName)
		if node == nil {
			fresh, derr := decodeTrackingDoc(doc)
			if derr != nil {
				return derr
			}
			return featureNotFoundError(featureName, fresh)
		}
		block, err := ensureSchedulesBlock(node)
		if err != nil {
			return err
		}
		if store.MappingGet(block, name) != nil {
			return scheduleExistsError("feature", name, block)
		}
		store.MappingSet(block, name, scheduleEntryNode(cfg))
		return nil
	})
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

func (s *Service) RemoveFeatureSchedule(featureName, name string) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	featureName, err = validateFeatureName(featureName)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	result := ScheduleMutationResult{Scope: "feature", Feature: featureName, Name: name}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, featureName)
		if node == nil {
			fresh, derr := decodeTrackingDoc(doc)
			if derr != nil {
				return derr
			}
			return featureNotFoundError(featureName, fresh)
		}
		removed, rerr := removeScheduleOnEntry(node, "feature", name)
		if rerr != nil {
			return rerr
		}
		result.Cron = removed.Cron
		result.Timezone = removed.Timezone
		result.Expiry = removed.Expiry
		if len(removed.Actions) > 0 {
			setScheduleMutationAction(&result, removed.Actions[0])
		}
		result.Mode = removed.Mode
		return nil
	})
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

// AddFeatureScheduleAction appends one action to a feature
// schedule (see AddPRScheduleAction for the contract).
func (s *Service) AddFeatureScheduleAction(featureName, name string, in ScheduleInput) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	action, verr := scheduleActionFromInput(in)
	if verr != nil {
		return ScheduleMutationResult{}, verr
	}
	featureName, err = validateFeatureName(featureName)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	result := ScheduleMutationResult{Scope: "feature", Feature: featureName, Name: name}
	setScheduleMutationAction(&result, action)
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, featureName)
		if node == nil {
			fresh, derr := decodeTrackingDoc(doc)
			if derr != nil {
				return derr
			}
			return featureNotFoundError(featureName, fresh)
		}
		cfg, noop, aerr := addScheduleActionOnEntry(node, "feature", name, action)
		if aerr != nil {
			return aerr
		}
		result.Cron = cfg.Cron
		result.Timezone = cfg.Timezone
		result.Expiry = cfg.Expiry
		result.Mode = cfg.Mode
		if noop {
			result.Noop = true
			return errScheduleActionNoop
		}
		return nil
	})
	if errors.Is(err, errScheduleActionNoop) {
		return result, nil
	}
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

// RemoveFeatureScheduleAction removes one action from a feature
// schedule (see RemovePRScheduleAction for the contract).
func (s *Service) RemoveFeatureScheduleAction(featureName, name string, index *int) (ScheduleMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return ScheduleMutationResult{}, err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	featureName, err = validateFeatureName(featureName)
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	result := ScheduleMutationResult{Scope: "feature", Feature: featureName, Name: name}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, featureName)
		if node == nil {
			fresh, derr := decodeTrackingDoc(doc)
			if derr != nil {
				return derr
			}
			return featureNotFoundError(featureName, fresh)
		}
		cfg, removed, rerr := removeScheduleActionOnEntry(node, "feature", name, index)
		if rerr != nil {
			return rerr
		}
		result.Cron = cfg.Cron
		result.Timezone = cfg.Timezone
		result.Expiry = cfg.Expiry
		result.Mode = cfg.Mode
		setScheduleMutationAction(&result, removed)
		return nil
	})
	if err != nil {
		return ScheduleMutationResult{}, err
	}
	return result, nil
}

func (s *Service) ListFeatureSchedules(featureName string) (SchedulesView, error) {
	if err := s.requireStore(); err != nil {
		return SchedulesView{}, err
	}
	featureName, err := validateFeatureName(featureName)
	if err != nil {
		return SchedulesView{}, err
	}
	// Tolerant load (MED-1): see ListPRSchedules.
	tr, err := s.loadTrackingTolerantForSchedules()
	if err != nil {
		return SchedulesView{}, err
	}
	f, _, ok := findFeatureDecoded(tr, featureName)
	if !ok {
		return SchedulesView{}, featureNotFoundError(featureName, tr)
	}
	st, err := s.loadState()
	if err != nil {
		return SchedulesView{}, err
	}
	return SchedulesView{
		Scope: "feature", Feature: featureName,
		Schedules: s.scheduleListEntries("feature", f.Schedules, featureScheduleSlots(st, featureName)),
	}, nil
}

// removeScheduleOnEntry deletes one schedule from entry's schedules
// block. Removing the last schedule deletes the block. Absent name
// (or no block) is exit 2 listing the available names.
func removeScheduleOnEntry(entry *yaml.Node, scope, name string) (store.ScheduleConfig, error) {
	block, err := schedulesBlockOf(entry)
	if err != nil {
		return store.ScheduleConfig{}, err
	}
	if block == nil || store.MappingGet(block, name) == nil {
		return store.ScheduleConfig{}, scheduleNotFoundError(scope, name, block)
	}
	removed := store.ScheduleConfig{}
	if node := store.MappingGet(block, name); node != nil && node.Kind == yaml.MappingNode {
		removed.Cron = scalarValue(node, "cron")
		removed.Timezone = scalarValue(node, "timezone")
		removed.Mode = scalarValue(node, "mode")
		removed.Expiry = scalarValue(node, "expiry")
		// Tolerant scalar read of every action (SPEC-ACTIONS
		// section 6: remove-schedule succeeds on old-shape and
		// malformed nodes — recovery depends on it). The result
		// reports the first action as affected; an old-shape node
		// (no actions:) yields zero actions.
		if actionsNode := store.MappingGet(node, "actions"); actionsNode != nil && actionsNode.Kind == yaml.SequenceNode {
			for _, item := range actionsNode.Content {
				if item == nil || item.Kind != yaml.MappingNode {
					continue
				}
				act := store.HookConfig{Command: scalarValue(item, "command")}
				if act.Command == "" {
					if notifyNode := store.MappingGet(item, "notify"); notifyNode != nil && notifyNode.Kind == yaml.MappingNode {
						act.Notify = &store.NotifyConfig{Title: scalarValue(notifyNode, "title"), Body: scalarValue(notifyNode, "body")}
					}
				}
				if tNode := store.MappingGet(item, "timeout_seconds"); tNode != nil {
					if n, cerr := parseScheduleTimeout(tNode.Value); cerr == nil {
						act.TimeoutSeconds = &n
					}
				}
				removed.Actions = append(removed.Actions, act)
			}
		}
	}
	store.MappingDelete(block, name)
	if len(block.Content) == 0 {
		store.MappingDelete(entry, "schedules")
	}
	return removed, nil
}

func parseScheduleTimeout(raw string) (int, error) {
	var n int
	_, err := fmt.Sscanf(raw, "%d", &n)
	if err != nil {
		return 0, err
	}
	return n, nil
}

// --- hooks test schedule resolution ---------------------------------------------

// scheduleTestRuns builds one HookTestRun per schedule action
// (SPEC-ACTIONS section 5): actions expand in list order inside
// the one context the caller built; notify timeouts pin to 0 via
// hookTestTimeout.
func scheduleTestRuns(scope, feature, name string, cfg store.ScheduleConfig, global store.Config, ctx engine.EventContext, vars store.VarMap) []HookTestRun {
	runs := make([]HookTestRun, 0, len(cfg.Actions))
	for _, hook := range cfg.Actions {
		runs = append(runs, HookTestRun{
			Scope: scope, Feature: feature, Hook: hook,
			TimeoutSeconds: hookTestTimeout(hook, global),
			Context:        ctx, Vars: vars,
		})
	}
	return runs
}

func scheduleNotFoundFor(prURL, feature, name string, schedules map[string]store.ScheduleConfig) error {
	names := sortedScheduleNames(schedules)
	msg := fmt.Sprintf("schedule %q not found", name)
	if prURL != "" {
		msg += fmt.Sprintf(" on %s", prURL)
	} else if feature != "" {
		msg += fmt.Sprintf(" on feature %q", feature)
	}
	if len(names) > 0 {
		msg += fmt.Sprintf("; known schedules: %s", strings.Join(names, ", "))
	} else {
		msg += "; no schedules configured"
	}
	return usageError("schedule_not_found", msg, "Run list-schedules on this entry to see its schedule names")
}

// HookTestScheduleForPR resolves the one run `hooks test schedule
// <name> --pr` renders/executes: the PR schedule's own command in
// PR context (core HookContextForTest base, event schedule_due,
// Schedule=name, vars G+F+P via mergedTestVars). Degraded /
// EmptyFields come from that base context unchanged — schedule_name
// is always set here, so it never appears in EmptyFields (D5).
func (s *Service) HookTestScheduleForPR(ref PRRef, name string) (HookTestRuns, string, error) {
	if err := s.requireStore(); err != nil {
		return HookTestRuns{}, "", err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return HookTestRuns{}, "", err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return HookTestRuns{}, "", err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HookTestRuns{}, "", err
	}
	_, prSchedules, ok := trackedEntrySchedules(tr, resolved.Feature, resolved.PR.URL)
	if !ok {
		return HookTestRuns{}, "", usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	cfg, present := prSchedules[name]
	if !present {
		return HookTestRuns{}, "", scheduleNotFoundFor(resolved.PR.URL, resolved.Feature, name, prSchedules)
	}
	if cfg.Mode != "" {
		return HookTestRuns{}, "", usageError("invalid_schedule_mode",
			fmt.Sprintf("PR schedule %q carries mode %q: mode is only valid on feature schedules; schedule skipped", name, cfg.Mode),
			"Remove the mode field from the PR schedule in tracking.yaml")
	}
	built, err := s.HookContextForTest(ref, string(engine.EventScheduleDue))
	if err != nil {
		return HookTestRuns{}, "", err
	}
	cfgGlobal, err := s.loadGlobalConfig()
	if err != nil {
		return HookTestRuns{}, "", err
	}
	f, _, fok := findFeatureDecoded(tr, resolved.Feature)
	var prEntry store.TrackedPR
	if fok {
		// Canonical match (LOW-3), same helper trackedEntrySchedules
		// uses: an exact-URL match would miss a hand-edited
		// non-canonical stored URL and silently lose its PR vars.
		for _, pr := range f.PRs {
			if prURLMatches(pr.URL, resolved.PR.URL) {
				prEntry = pr
				break
			}
		}
	}
	ctx := built.Context
	ctx.Event = engine.EventScheduleDue
	ctx.Schedule = name
	out := HookTestRuns{
		Context: ctx, Degraded: built.Degraded, EmptyFields: built.EmptyFields,
		Runs:               scheduleTestRuns("pr", resolved.Feature, name, cfg, cfgGlobal, ctx, mergedTestVars(cfgGlobal.Vars, f.Vars, prEntry.Vars)),
		FeaturePRCount:     ctx.FeaturePRCount,
		FeatureOpenCount:   ctx.FeatureOpenCount,
		FeatureMergedCount: ctx.FeatureMergedCount,
	}
	// FeatureCountsDegraded mirrors the PR-form hooks-test rule:
	// counts were stamped from snapshots (possibly incomplete).
	_, countsDegraded := s.featureCounts(f)
	out.FeatureCountsDegraded = countsDegraded
	return out, name, nil
}

// HookTestScheduleForFeature resolves `hooks test schedule <name>
// --feature`: mode feature (default) = one feature-context run
// (counts+prs stamped, Schedule=name, G+F vars, scope feature);
// mode per_pr = one run per universe-A PR (state snapshot OPEN
// non-draft; never-polled PRs excluded) in that PR's test context
// with G+F+P vars, scope feature (owning entry, as in poll D4).
// The returned HookTestRuns.Context is the feature context in both
// modes (header identity); per-PR contexts live on the runs.
func (s *Service) HookTestScheduleForFeature(featureName, name string) (HookTestRuns, string, error) {
	if err := s.requireStore(); err != nil {
		return HookTestRuns{}, "", err
	}
	name, err := validateScheduleName(name)
	if err != nil {
		return HookTestRuns{}, "", err
	}
	featureName, err = validateFeatureName(featureName)
	if err != nil {
		return HookTestRuns{}, "", err
	}
	cfgGlobal, err := s.loadGlobalConfig()
	if err != nil {
		return HookTestRuns{}, "", err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HookTestRuns{}, "", err
	}
	f, _, ok := findFeatureDecoded(tr, featureName)
	if !ok {
		return HookTestRuns{}, "", featureNotFoundError(featureName, tr)
	}
	cfg, present := f.Schedules[name]
	if !present {
		return HookTestRuns{}, "", scheduleNotFoundFor("", featureName, name, f.Schedules)
	}
	mode := effectiveScheduleMode(cfg.Mode)
	if cfg.Mode != "" && cfg.Mode != "feature" && cfg.Mode != "per_pr" {
		return HookTestRuns{}, "", usageError("invalid_schedule_mode",
			fmt.Sprintf("feature schedule %q carries invalid mode %q (want feature or per_pr); schedule skipped", name, cfg.Mode),
			"Fix the mode field in tracking.yaml")
	}
	counts, countsDegraded := s.featureCounts(f)
	featureCtx := counts.Stamp(engine.EventContext{
		Event:     engine.EventScheduleDue,
		Feature:   featureName,
		Schedule:  name,
		ConfigDir: s.Store.Dir,
	})
	out := HookTestRuns{
		Context: featureCtx, EmptyFields: []string{}, Degraded: countsDegraded,
		FeaturePRCount: counts.PRCount, FeatureOpenCount: counts.OpenCount, FeatureMergedCount: counts.MergedCount,
		FeatureCountsDegraded: countsDegraded,
		Runs:                  []HookTestRun{},
	}
	if mode == "feature" {
		out.Runs = append(out.Runs, scheduleTestRuns("feature", featureName, name, cfg, cfgGlobal, featureCtx, mergedTestVars(cfgGlobal.Vars, f.Vars))...)
		return out, name, nil
	}
	// per_pr fan-out over universe A from stored snapshots.
	for _, pr := range f.PRs {
		snap, snapPresent, serr := s.loadSnapshotForURL(pr.URL)
		if serr != nil || !snapPresent || snap.State != "OPEN" || snap.IsDraft {
			continue
		}
		built, berr := s.HookContextForTest(PRRef{Raw: pr.URL}, string(engine.EventScheduleDue))
		if berr != nil {
			continue
		}
		ctx := built.Context
		ctx.Event = engine.EventScheduleDue
		ctx.Schedule = name
		out.Runs = append(out.Runs, scheduleTestRuns("feature", featureName, name, cfg, cfgGlobal, ctx, mergedTestVars(cfgGlobal.Vars, f.Vars, pr.Vars))...)
	}
	return out, name, nil
}
