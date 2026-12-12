package core

import (
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/config"
	"pr-manager/internal/engine"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
)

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

// HookInput is one add-hook request: the shell command template,
// an optional timeout (seconds, must be > 0 when given), and the
// feature-mode selection. ModeSet distinguishes "no --mode flag"
// from an explicit --mode per_pr (the distinction matters only for
// the feature-event rejection and for identity normalisation).
type HookInput struct {
	Command string
	// NotifyTitle/NotifyBody are the notify payload (XOR Command).
	NotifyTitle string
	NotifyBody  string
	// CommandSet/NotifyBodySet record flag presence (even with an
	// empty value) for the present-vs-empty flag matrix
	// (SPEC-ACTIONS section 6); NotifyTitleSet records
	// --notify-title presence (a TrimSpace-empty title is treated
	// as absent either way). A non-empty Command/NotifyBody/
	// NotifyTitle also counts as present, so direct callers need
	// not set the flags.
	CommandSet     bool
	NotifyTitleSet bool
	NotifyBodySet  bool
	Timeout        *int
	Mode           string
	ModeSet        bool
}

// HookMutationResult is the outcome of one add-hook / remove-hook.
// Command-kind results keep the pre-notify JSON exactly (kind and
// notify fields omitted); notify results carry kind +
// notify_title/notify_body and omit command (SPEC-ACTIONS
// section 6).
type HookMutationResult struct {
	Scope   string `json:"scope"` // feature|pr
	Feature string `json:"feature,omitempty"`
	URL     string `json:"url,omitempty"`
	Event   string `json:"event"`
	// Kind is "notify" for notify actions, "" (omitted) for command.
	Kind    string `json:"kind,omitempty"`
	Command string `json:"command,omitempty"`
	// NotifyTitle is the raw stored notify title ("" = absent,
	// runtime default "pr-manager"); omitted for command actions.
	NotifyTitle string `json:"notify_title,omitempty"`
	NotifyBody  string `json:"notify_body,omitempty"`
	// TimeoutSeconds is the stored per-command timeout (nil = unset).
	TimeoutSeconds *int `json:"timeout_seconds,omitempty"`
	// Mode is the stored mode ("feature"; "" = per_pr default / PR scope).
	Mode  string `json:"mode,omitempty"`
	Index int    `json:"index"`
	Noop  bool   `json:"noop,omitempty"`
}

// HookListEntry is one action in a list-hooks view. Same
// omitempty contract as HookMutationResult (SPEC-ACTIONS
// section 6): command entries omit kind/notify fields, notify
// entries omit command.
type HookListEntry struct {
	Kind           string `json:"kind,omitempty"` // "notify"; "" = command
	Command        string `json:"command,omitempty"`
	NotifyTitle    string `json:"notify_title,omitempty"`
	NotifyBody     string `json:"notify_body,omitempty"`
	TimeoutSeconds *int   `json:"timeout_seconds,omitempty"`
	// Mode is the effective mode at feature scope ("per_pr" when
	// the file stores no mode field, "feature" otherwise); it is
	// omitted at global/PR scope where mode does not exist.
	Mode string `json:"mode,omitempty"`
}

// HookEventView is one event's command list in a list-hooks view.
type HookEventView struct {
	Event    string          `json:"event"`
	Commands []HookListEntry `json:"commands"`
}

// HookScopeView is one scope's hooks in a list-hooks view.
type HookScopeView struct {
	Scope  string          `json:"scope"` // global|feature|pr
	Events []HookEventView `json:"events"`
}

// HooksView is the list-hooks output: effective hooks grouped by
// scope, in global, feature, pr order (feature scope absent for a
// feature list). Every relevant scope section is present even when
// it configures no hooks (events: []).
type HooksView struct {
	Scope   string          `json:"scope"` // feature|pr
	Feature string          `json:"feature,omitempty"`
	URL     string          `json:"url,omitempty"`
	Scopes  []HookScopeView `json:"scopes"`
}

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

// --- Node-tree hooks-block helpers -------------------------------------------

func hooksBlockOf(entry *yaml.Node, fileKind string) (*yaml.Node, error) {
	node := store.MappingGet(entry, "hooks")
	if node == nil || isNullNode(node) {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, usageError(fileKind+"_invalid",
			fmt.Sprintf("%s.yaml: hooks must be a mapping", fileKind),
			fmt.Sprintf("Fix the hooks block in %s.yaml; nothing was written", fileKind))
	}
	return node, nil
}

func ensureHooksBlock(entry *yaml.Node, fileKind string) (*yaml.Node, error) {
	block, err := hooksBlockOf(entry, fileKind)
	if err != nil {
		return nil, err
	}
	if block != nil {
		block.Style &^= yaml.FlowStyle
		return block, nil
	}
	block = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	store.MappingSet(entry, "hooks", block)
	return block, nil
}

// hookConfigFromNode reads one hook entry mapping node. Exactly
// one kind must be present (SPEC-ACTIONS sections 2/6): a command
// item reads its scalar command; a notify item reads the notify
// mapping's scalar title/body (title optional, body required). A
// malformed entry (non-mapping, both/neither kind, non-scalar
// payload, bad timeout/mode) is an exit-2 tracking error naming
// the file kind, and nothing is written by the caller.
func hookConfigFromNode(item *yaml.Node, fileKind string) (store.HookConfig, error) {
	bad := func(msg string) (store.HookConfig, error) {
		return store.HookConfig{}, usageError(fileKind+"_invalid",
			fmt.Sprintf("%s.yaml: %s", fileKind, msg),
			fmt.Sprintf("Fix the malformed hook entry in %s.yaml; nothing was written", fileKind))
	}
	if item == nil || item.Kind != yaml.MappingNode {
		return bad("hook entry must be a mapping with a command or notify")
	}
	cmdNode := store.MappingGet(item, "command")
	notifyNode := store.MappingGet(item, "notify")
	commandPresent := cmdNode != nil && !isNullNode(cmdNode)
	notifyPresent := notifyNode != nil && !isNullNode(notifyNode)
	switch {
	case commandPresent && notifyPresent:
		return bad("hook entry must have either command or notify, not both (found both command and notify)")
	case !commandPresent && !notifyPresent:
		return bad("hook entry must have command or notify")
	}
	hook := store.HookConfig{}
	if commandPresent {
		if cmdNode.Kind != yaml.ScalarNode {
			return bad("hook command must be a string")
		}
		hook.Command = cmdNode.Value
	} else {
		if notifyNode.Kind != yaml.MappingNode {
			return bad("notify must be a mapping with title and body")
		}
		nc := &store.NotifyConfig{}
		if titleNode := store.MappingGet(notifyNode, "title"); titleNode != nil && !isNullNode(titleNode) {
			if titleNode.Kind != yaml.ScalarNode {
				return bad("notify title must be a string")
			}
			nc.Title = titleNode.Value
		}
		bodyNode := store.MappingGet(notifyNode, "body")
		if bodyNode == nil || isNullNode(bodyNode) || bodyNode.Kind != yaml.ScalarNode {
			return bad("notify body must be a string (notify body is required)")
		}
		if strings.TrimSpace(bodyNode.Value) == "" {
			return bad("notify body must not be empty")
		}
		nc.Body = bodyNode.Value
		hook.Notify = nc
	}
	if tNode := store.MappingGet(item, "timeout_seconds"); tNode != nil && !isNullNode(tNode) {
		n, err := strconv.Atoi(tNode.Value)
		if err != nil {
			return bad(fmt.Sprintf("hook timeout_seconds %q is not an integer", tNode.Value))
		}
		hook.TimeoutSeconds = &n
	}
	if mNode := store.MappingGet(item, "mode"); mNode != nil {
		if mNode.Kind != yaml.ScalarNode {
			return bad("hook mode must be a string")
		}
		hook.Mode = mNode.Value
	}
	return hook, nil
}

// hookEntryNode builds the node for a stored hook: the kind key
// first (command scalar, or notify mapping with title written
// only when non-empty then body — SPEC-ACTIONS section 2), then
// timeout_seconds (when set), then mode (when stored).
func hookEntryNode(hook store.HookConfig) *yaml.Node {
	item := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	if hook.Notify != nil {
		notify := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if hook.Notify.Title != "" {
			notify.Content = append(notify.Content, store.StringNode("title"), store.StringNode(hook.Notify.Title))
		}
		notify.Content = append(notify.Content, store.StringNode("body"), store.StringNode(hook.Notify.Body))
		item.Content = append(item.Content, store.StringNode("notify"), notify)
	} else {
		item.Content = append(item.Content, store.StringNode("command"), store.StringNode(hook.Command))
	}
	if hook.TimeoutSeconds != nil {
		item.Content = append(item.Content, store.StringNode("timeout_seconds"), store.IntNode(int64(*hook.TimeoutSeconds)))
	}
	if hook.Mode != "" {
		item.Content = append(item.Content, store.StringNode("mode"), store.StringNode(hook.Mode))
	}
	return item
}

// hookIdentityEqual reports whether two stored hooks are the same
// identity (kind, payload, timeout_seconds, effective mode) at
// scope (SPEC-ACTIONS sections 2/6): notify payloads compare by
// body plus the effective title (absent ≡ explicit "pr-manager");
// timeout nil vs set are different identities.
func hookIdentityEqual(scope, event string, a, b store.HookConfig) bool {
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
	return effectiveHookMode(scope, event, a.Mode) == effectiveHookMode(scope, event, b.Mode)
}

// eventListHooks reads the decoded-validated hook configs of one
// event's sequence node (nil sequence reads as no hooks).
func eventListHooks(seq *yaml.Node, fileKind string) ([]store.HookConfig, error) {
	if seq == nil || isNullNode(seq) {
		return nil, nil
	}
	if seq.Kind != yaml.SequenceNode {
		return nil, usageError(fileKind+"_invalid",
			fmt.Sprintf("%s.yaml: hooks for an event must be a list of commands", fileKind),
			fmt.Sprintf("Fix the hooks block in %s.yaml; nothing was written", fileKind))
	}
	out := make([]store.HookConfig, 0, len(seq.Content))
	for _, item := range seq.Content {
		hook, err := hookConfigFromNode(item, fileKind)
		if err != nil {
			return nil, err
		}
		out = append(out, hook)
	}
	return out, nil
}

// addHookOnEntry appends hook to entry's hooks[event] list (creating
// the block/event list when absent). An identical identity triple
// already present is a noop: it reports the existing index and
// appends nothing. Returns the appended/existing index.
func addHookOnEntry(entry *yaml.Node, scope, event string, hook store.HookConfig) (int, bool, error) {
	block, err := ensureHooksBlock(entry, "tracking")
	if err != nil {
		return 0, false, err
	}
	seq := store.MappingGet(block, event)
	existing, err := eventListHooks(seq, "tracking")
	if err != nil {
		return 0, false, err
	}
	for i, have := range existing {
		if hookIdentityEqual(scope, event, have, hook) {
			return i, true, nil
		}
	}
	if seq == nil || isNullNode(seq) {
		seq = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		store.MappingSet(block, event, seq)
	}
	seq.Style &^= yaml.FlowStyle
	seq.Content = append(seq.Content, hookEntryNode(hook))
	return len(existing), false, nil
}

// removeHookOnEntry removes the hook at index (nil = the only entry;
// required when the event has more than one) from entry's
// hooks[event]. Removing the last command deletes the event key;
// removing the last event deletes the hooks block. Absent event /
// out-of-range index / missing index with >1 entries are exit 2.
func removeHookOnEntry(entry *yaml.Node, event string, index *int) (store.HookConfig, int, error) {
	notFound := func(msg string) (store.HookConfig, int, error) {
		return store.HookConfig{}, 0, usageError("hook_not_found", msg, "Run list-hooks on this entry to see its hooks and indexes")
	}
	block, err := hooksBlockOf(entry, "tracking")
	if err != nil {
		return store.HookConfig{}, 0, err
	}
	if block == nil {
		return notFound(fmt.Sprintf("no hooks configured for event %q", event))
	}
	seq := store.MappingGet(block, event)
	hooks, err := eventListHooks(seq, "tracking")
	if err != nil {
		return store.HookConfig{}, 0, err
	}
	if len(hooks) == 0 {
		return notFound(fmt.Sprintf("no hooks configured for event %q", event))
	}
	idx := 0
	if index != nil {
		idx = *index
	} else if len(hooks) > 1 {
		return store.HookConfig{}, 0, usageError("hook_index_required",
			fmt.Sprintf("event %q has %d hooks: --index N is required (0-based)", event, len(hooks)),
			"Pass --index <0-based position in the event's list>")
	}
	if idx < 0 || idx >= len(hooks) {
		return notFound(fmt.Sprintf("hook index %d out of range for event %q (%d hooks, 0-based)", idx, event, len(hooks)))
	}
	removed := hooks[idx]
	seq.Content = append(seq.Content[:idx], seq.Content[idx+1:]...)
	if len(seq.Content) == 0 {
		store.MappingDelete(block, event)
		if len(block.Content) == 0 {
			store.MappingDelete(entry, "hooks")
		}
	}
	return removed, idx, nil
}

// --- Decoded entry lookups -----------------------------------------------------

func trackedEntryHooks(tr store.Tracking, featureName, canonicalURL string) (featureHooks, prHooks map[string][]store.HookConfig, ok bool) {
	f, _, found := findFeatureDecoded(tr, featureName)
	if !found {
		return nil, nil, false
	}
	for _, pr := range f.PRs {
		if _, _, canon, err := ParsePRURL(pr.URL); err == nil && canon == canonicalURL {
			return f.Hooks, pr.Hooks, true
		}
		if pr.URL == canonicalURL {
			return f.Hooks, pr.Hooks, true
		}
	}
	return f.Hooks, nil, false
}

func (s *Service) loadGlobalConfig() (store.Config, error) {
	f, err := s.Store.LoadConfig()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return store.Config{}, nil
		}
		return store.Config{}, err
	}
	return store.DecodeConfig(f)
}

func orderedHookEvents(hooks map[string][]store.HookConfig) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, event := range append(append([]string{}, config.KnownEvents...), config.FeatureEvents...) {
		if _, ok := hooks[event]; ok {
			out = append(out, event)
			seen[event] = true
		}
	}
	rest := []string{}
	for event := range hooks {
		if !seen[event] {
			rest = append(rest, event)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

func hookScopeView(scope string, hooks map[string][]store.HookConfig) HookScopeView {
	view := HookScopeView{Scope: scope, Events: []HookEventView{}}
	for _, event := range orderedHookEvents(hooks) {
		ev := HookEventView{Event: event, Commands: []HookListEntry{}}
		for _, hook := range hooks[event] {
			entry := HookListEntry{TimeoutSeconds: hook.TimeoutSeconds}
			if hook.Notify != nil {
				entry.Kind = "notify"
				entry.NotifyTitle = hook.Notify.Title
				entry.NotifyBody = hook.Notify.Body
			} else {
				entry.Command = hook.Command
			}
			if scope == "feature" {
				entry.Mode = effectiveHookMode(scope, event, hook.Mode)
			}
			ev.Commands = append(ev.Commands, entry)
		}
		view.Events = append(view.Events, ev)
	}
	return view
}

// hasAnyHooks reports whether any scope map configures at least one
// hook command (ticket A10 review M3: gates the additive `hooks`
// field on pr/feature show, same rule as hasAnyVars for `vars`).
func hasAnyHooks(maps ...map[string][]store.HookConfig) bool {
	for _, m := range maps {
		for _, list := range m {
			if len(list) > 0 {
				return true
			}
		}
	}
	return false
}

func hooksView(scope, url, feature string, global, featureHooks, prHooks map[string][]store.HookConfig) HooksView {
	view := HooksView{
		Scope:   scope,
		Feature: feature,
		URL:     url,
		Scopes:  []HookScopeView{hookScopeView("global", global)},
	}
	if scope == "feature" || scope == "pr" {
		view.Scopes = append(view.Scopes, hookScopeView("feature", featureHooks))
	}
	if scope == "pr" {
		view.Scopes = append(view.Scopes, hookScopeView("pr", prHooks))
	}
	return view
}

// identityIndex returns the index of the hook with the same identity
// triple as want at scope, or -1.
func identityIndex(scope, event string, list []store.HookConfig, want store.HookConfig) int {
	for i, have := range list {
		if hookIdentityEqual(scope, event, have, want) {
			return i
		}
	}
	return -1
}

// --- PR hooks ------------------------------------------------------------------

func (s *Service) AddPRHook(ref PRRef, event string, in HookInput) (HookMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return HookMutationResult{}, err
	}
	_, _, verr := validateHookInput("pr", event, in)
	if verr != nil {
		return HookMutationResult{}, verr
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return HookMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HookMutationResult{}, err
	}
	_, prHooks, ok := trackedEntryHooks(tr, resolved.Feature, resolved.PR.URL)
	if !ok {
		return HookMutationResult{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	hook := hookConfigFromInput(in, "")
	result := HookMutationResult{Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL, Event: event, TimeoutSeconds: hook.TimeoutSeconds}
	setHookMutationPayload(&result, hook)
	if idx := identityIndex("pr", event, prHooks[event], hook); idx >= 0 {
		result.Index = idx
		result.Noop = true
		return result, nil
	}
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
		idx, _, aerr := addHookOnEntry(prNode, "pr", event, hook)
		if aerr != nil {
			return aerr
		}
		result.Index = idx
		return nil
	})
	if err != nil {
		return HookMutationResult{}, err
	}
	return result, nil
}

func (s *Service) RemovePRHook(ref PRRef, event string, index *int) (HookMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return HookMutationResult{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return HookMutationResult{}, err
	}
	result := HookMutationResult{Scope: "pr", Feature: resolved.Feature, URL: resolved.PR.URL, Event: event}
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
		removed, idx, rerr := removeHookOnEntry(prNode, event, index)
		if rerr != nil {
			return rerr
		}
		setHookMutationPayload(&result, removed)
		result.TimeoutSeconds = removed.TimeoutSeconds
		result.Mode = removed.Mode
		result.Index = idx
		return nil
	})
	if err != nil {
		return HookMutationResult{}, err
	}
	return result, nil
}

func (s *Service) ListPRHooks(ref PRRef) (HooksView, error) {
	if err := s.requireStore(); err != nil {
		return HooksView{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return HooksView{}, err
	}
	cfg, err := s.loadGlobalConfig()
	if err != nil {
		return HooksView{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HooksView{}, err
	}
	featureHooks, prHooks, ok := trackedEntryHooks(tr, resolved.Feature, resolved.PR.URL)
	if !ok {
		return HooksView{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	return hooksView("pr", resolved.PR.URL, resolved.Feature, cfg.Hooks, featureHooks, prHooks), nil
}

// --- Feature hooks ---------------------------------------------------------------

func (s *Service) AddFeatureHook(name, event string, in HookInput) (HookMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return HookMutationResult{}, err
	}
	_, storeMode, verr := validateHookInput("feature", event, in)
	if verr != nil {
		return HookMutationResult{}, verr
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return HookMutationResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HookMutationResult{}, err
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return HookMutationResult{}, featureNotFoundError(name, tr)
	}
	hook := hookConfigFromInput(in, storeMode)
	result := HookMutationResult{Scope: "feature", Feature: name, Event: event, TimeoutSeconds: hook.TimeoutSeconds, Mode: storeMode}
	setHookMutationPayload(&result, hook)
	if idx := identityIndex("feature", event, f.Hooks[event], hook); idx >= 0 {
		result.Index = idx
		result.Noop = true
		result.Mode = effectiveHookMode("feature", event, hook.Mode)
		if result.Mode == "per_pr" {
			// JSON reports the stored mode; per_pr stores none.
			result.Mode = ""
		}
		return result, nil
	}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, name)
		if node == nil {
			return featureNotFoundError(name, tr)
		}
		idx, _, aerr := addHookOnEntry(node, "feature", event, hook)
		if aerr != nil {
			return aerr
		}
		result.Index = idx
		return nil
	})
	if err != nil {
		return HookMutationResult{}, err
	}
	return result, nil
}

func (s *Service) RemoveFeatureHook(name, event string, index *int) (HookMutationResult, error) {
	if err := s.requireStore(); err != nil {
		return HookMutationResult{}, err
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return HookMutationResult{}, err
	}
	result := HookMutationResult{Scope: "feature", Feature: name, Event: event}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, name)
		if node == nil {
			// Re-decode for the known-features message.
			fresh, derr := decodeTrackingDoc(doc)
			if derr != nil {
				return derr
			}
			return featureNotFoundError(name, fresh)
		}
		removed, idx, rerr := removeHookOnEntry(node, event, index)
		if rerr != nil {
			return rerr
		}
		setHookMutationPayload(&result, removed)
		result.TimeoutSeconds = removed.TimeoutSeconds
		// Report the effective mode in stored form: an absent mode
		// on a feature-event hook reads "feature"; per_pr (the
		// stored default) reports "".
		if m := effectiveHookMode("feature", event, removed.Mode); m == "feature" {
			result.Mode = "feature"
		}
		result.Index = idx
		return nil
	})
	if err != nil {
		return HookMutationResult{}, err
	}
	return result, nil
}

func (s *Service) ListFeatureHooks(name string) (HooksView, error) {
	if err := s.requireStore(); err != nil {
		return HooksView{}, err
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return HooksView{}, err
	}
	cfg, err := s.loadGlobalConfig()
	if err != nil {
		return HooksView{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HooksView{}, err
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return HooksView{}, featureNotFoundError(name, tr)
	}
	return hooksView("feature", "", name, cfg.Hooks, f.Hooks, nil), nil
}

// --- hooks test run resolution ---------------------------------------------------

// HookTestRun is one resolved command for `hooks test`: the scope it
// came from, its template hook, the resolved timeout, the rendering
// context for that scope's run kind, and the resolved vars for that
// context (D4: PR-context runs carry G+F+P, feature-context runs
// G+F — mirrored from poll snapshot resolution).
type HookTestRun struct {
	Scope          string
	Feature        string
	Hook           store.HookConfig
	TimeoutSeconds int
	Context        engine.EventContext
	Vars           store.VarMap
}

// HookTestRuns is the scope-aware result behind `hooks test
// [--scope] [--feature]`: the resolved runs in global, feature, pr
// order, the primary context for the output header, degraded
// reporting, and the feature counts (from state snapshots; a
// never-polled PR counts in the total but in neither open nor
// merged, and marks the feature form degraded). The feature form
// also puts the counts and universe-A {{prs}} into the run
// context, so {{feature_pr_count}} etc. render in test runs.
// HookTestSkipped is one hook dropped during test resolution
// (LOW-2): the daemon poll snapshot skips the same hooks silently
// (daemon.log via SkippedUnits there); `hooks test` reports them
// so the owner sees why a configured command will not run.
type HookTestSkipped struct {
	Scope   string `json:"scope"`
	Event   string `json:"event"`
	Command string `json:"command,omitempty"`
	// Kind/NotifyTitle/NotifyBody carry the notify payload of a
	// skipped notify hook (SPEC-ACTIONS section 4) so it never
	// shows an empty command; omitted for command hooks.
	Kind        string `json:"kind,omitempty"`
	NotifyTitle string `json:"notify_title,omitempty"`
	NotifyBody  string `json:"notify_body,omitempty"`
	Reason      string `json:"reason"`
}

// hookTestTimeout resolves one test run's timeout with the notify
// pin (SPEC-ACTIONS section 4): notify items always stamp 0.
func hookTestTimeout(hook store.HookConfig, cfg store.Config) int {
	if hook.Notify != nil {
		return 0
	}
	return store.EffectiveTimeoutSeconds(hook, cfg)
}

// hookTestSkipped builds the skipped record for one dropped hook:
// notify hooks carry kind + raw templates, command hooks the command.
func hookTestSkipped(scope, event string, hook store.HookConfig, reason string) HookTestSkipped {
	sk := HookTestSkipped{Scope: scope, Event: event, Reason: reason}
	if hook.Notify != nil {
		sk.Kind = "notify"
		sk.NotifyTitle = hook.Notify.Title
		sk.NotifyBody = hook.Notify.Body
	} else {
		sk.Command = hook.Command
	}
	return sk
}

type HookTestRuns struct {
	Runs               []HookTestRun
	Skipped            []HookTestSkipped
	Context            engine.EventContext
	Degraded           bool
	EmptyFields        []string
	FeaturePRCount     int
	FeatureOpenCount   int
	FeatureMergedCount int
	// FeatureCountsDegraded reports whether any PR in the feature
	// has no snapshot, so the counts above are incomplete. The PR
	// form omits the counts from output then (LOW-1); the feature
	// form keeps them alongside Degraded.
	FeatureCountsDegraded bool
}

func mergedTestVars(scopes ...store.VarMap) store.VarMap {
	kept, _ := config.DropInvalidVars(config.MergeVars(scopes...))
	return kept
}

// featureCounts computes the shared engine.FeatureCounts for a
// tracking feature from stored snapshots (FIX-A): a PR with no
// usable snapshot contributes an empty-state entry (counts toward
// the total only) and marks the result degraded.
func (s *Service) featureCounts(f store.TrackingFeature) (engine.FeatureCounts, bool) {
	snaps := make([]engine.FeaturePRSnapshot, 0, len(f.PRs))
	degraded := false
	for _, pr := range f.PRs {
		snapState := engine.FeaturePRSnapshot{URL: pr.URL}
		snap, present, err := s.loadSnapshotForURL(pr.URL)
		if err != nil || !present {
			degraded = true
		} else {
			snapState.State = snap.State
			snapState.IsDraft = snap.IsDraft
		}
		snaps = append(snaps, snapState)
	}
	return engine.FeatureCountsFor(snaps), degraded
}

// featureCountsForName is featureCounts by tracking feature name
// (zero counts when the feature is not tracked).
func (s *Service) featureCountsForName(name string) engine.FeatureCounts {
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return engine.FeatureCounts{Prs: []string{}}
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return engine.FeatureCounts{Prs: []string{}}
	}
	counts, _ := s.featureCounts(f)
	return counts
}

// snapshotState is retained for tests/callers that hold a raw
// decoded snapshot value: it extracts the GitHub state via the
// poll snapshot decoder (the single decode path).
func snapshotState(snap any) string {
	pr, ok := poll.SnapshotPR(snap)
	if !ok {
		return ""
	}
	return pr.State
}

func validTestScope(scope string) bool {
	switch scope {
	case "", "all", "global", "feature", "pr":
		return true
	}
	return false
}

func invalidTestScopeError(scope string) error {
	return usageError("invalid_scope",
		fmt.Sprintf("invalid --scope %q (want global, feature, pr or all)", scope),
		"Pass --scope global|feature|pr|all")
}

// HookTestRunsForPR resolves the scoped runs `hooks test --pr`
// renders/executes for one PR event, mirroring poll snapshot
// resolution: global hooks carrying a mode and PR hooks carrying a
// mode are skipped (mode exists only on feature hooks), invalid
// feature modes are skipped, a mode: feature feature hook renders
// with the pure feature context and G+F vars, and every other run
// renders with the PR context and G+F+P vars (D4).
func (s *Service) HookTestRunsForPR(ref PRRef, eventName, scope string) (HookTestRuns, error) {
	if err := s.requireStore(); err != nil {
		return HookTestRuns{}, err
	}
	if !validTestScope(scope) {
		return HookTestRuns{}, invalidTestScopeError(scope)
	}
	built, err := s.HookContextForTest(ref, eventName)
	if err != nil {
		return HookTestRuns{}, err
	}
	cfg, err := s.loadGlobalConfig()
	if err != nil {
		return HookTestRuns{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HookTestRuns{}, err
	}
	featureName := built.Context.Feature
	f, _, fok := findFeatureDecoded(tr, featureName)
	_, prHooks, pok := trackedEntryHooks(tr, featureName, built.Context.PRURL)
	if !fok || !pok {
		return HookTestRuns{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	var prEntry store.TrackedPR
	for _, pr := range f.PRs {
		if pr.URL == built.Context.PRURL {
			prEntry = pr
		}
	}
	varsPR := mergedTestVars(cfg.Vars, f.Vars, prEntry.Vars)
	varsFeature := mergedTestVars(cfg.Vars, f.Vars)
	prCtx := built.Context
	counts, countsDegraded := s.featureCounts(f)
	// FIX-A parity with poll: built.Context is stamped by
	// HookContextForTest; stamp the mode:feature context too.
	featureCtx := counts.Stamp(engine.EventContext{Event: engine.EventName(eventName), Feature: featureName, ConfigDir: s.Store.Dir})

	out := HookTestRuns{Context: prCtx, Degraded: built.Degraded, EmptyFields: built.EmptyFields}
	out.FeaturePRCount, out.FeatureOpenCount, out.FeatureMergedCount, out.FeatureCountsDegraded = counts.PRCount, counts.OpenCount, counts.MergedCount, countsDegraded

	want := func(sc string) bool { return scope == "" || scope == "all" || scope == sc }
	if want("global") {
		for _, hook := range cfg.Hooks[eventName] {
			if hook.Mode != "" {
				out.Skipped = append(out.Skipped, hookTestSkipped("global", eventName, hook, fmt.Sprintf("global hook with mode %q: mode is only valid on feature hooks; hook skipped", hook.Mode)))
				continue
			}
			out.Runs = append(out.Runs, HookTestRun{Scope: "global", Feature: featureName, Hook: hook, TimeoutSeconds: hookTestTimeout(hook, cfg), Context: prCtx, Vars: varsPR})
		}
	}
	if want("feature") {
		for ordinal, hook := range f.Hooks[eventName] {
			if hook.Mode != "" && hook.Mode != "per_pr" && hook.Mode != "feature" {
				out.Skipped = append(out.Skipped, hookTestSkipped("feature", eventName, hook, fmt.Sprintf("invalid hook mode %q at ordinal %d: hook skipped", hook.Mode, ordinal)))
				continue
			}
			if effectiveHookMode("feature", eventName, hook.Mode) == "feature" {
				out.Runs = append(out.Runs, HookTestRun{Scope: "feature", Feature: featureName, Hook: hook, TimeoutSeconds: hookTestTimeout(hook, cfg), Context: featureCtx, Vars: varsFeature})
				continue
			}
			out.Runs = append(out.Runs, HookTestRun{Scope: "feature", Feature: featureName, Hook: hook, TimeoutSeconds: hookTestTimeout(hook, cfg), Context: prCtx, Vars: varsPR})
		}
	}
	if want("pr") {
		for ordinal, hook := range prHooks[eventName] {
			if hook.Mode != "" {
				out.Skipped = append(out.Skipped, hookTestSkipped("pr", eventName, hook, fmt.Sprintf("PR hook with mode %q at ordinal %d: mode is only valid on feature hooks; hook skipped", hook.Mode, ordinal)))
				continue
			}
			out.Runs = append(out.Runs, HookTestRun{Scope: "pr", Feature: featureName, Hook: hook, TimeoutSeconds: hookTestTimeout(hook, cfg), Context: prCtx, Vars: varsPR})
		}
	}
	if out.Runs == nil {
		out.Runs = []HookTestRun{}
	}
	return out, nil
}

// HookTestRunsForFeature resolves the scoped runs `hooks test
// --feature` renders/executes: global and feature scopes only,
// with the pure feature context (PR placeholders empty; event and
// feature set) and G+F vars. Counts come from state snapshots and
// Degraded reports any never-polled PR in the feature.
func (s *Service) HookTestRunsForFeature(name, eventName, scope string) (HookTestRuns, error) {
	if err := s.requireStore(); err != nil {
		return HookTestRuns{}, err
	}
	if !validTestScope(scope) {
		return HookTestRuns{}, invalidTestScopeError(scope)
	}
	if scope == "pr" {
		return HookTestRuns{}, usageError("invalid_scope",
			"--scope pr does not apply with --feature (a feature test has no PR scope)",
			"Pass --scope global, --scope feature or --scope all with --feature")
	}
	name, err := validateFeatureName(name)
	if err != nil {
		return HookTestRuns{}, err
	}
	cfg, err := s.loadGlobalConfig()
	if err != nil {
		return HookTestRuns{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return HookTestRuns{}, err
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		return HookTestRuns{}, featureNotFoundError(name, tr)
	}
	counts, countsDegraded := s.featureCounts(f)
	ctx := counts.Stamp(engine.EventContext{
		Event:     engine.EventName(eventName),
		Feature:   name,
		ConfigDir: s.Store.Dir,
	})
	vars := mergedTestVars(cfg.Vars, f.Vars)
	out := HookTestRuns{Context: ctx, EmptyFields: []string{}}
	out.FeaturePRCount, out.FeatureOpenCount, out.FeatureMergedCount, out.FeatureCountsDegraded = counts.PRCount, counts.OpenCount, counts.MergedCount, countsDegraded
	out.Degraded = out.FeatureCountsDegraded
	want := func(sc string) bool { return scope == "" || scope == "all" || scope == sc }
	if want("global") {
		for _, hook := range cfg.Hooks[eventName] {
			if hook.Mode != "" {
				out.Skipped = append(out.Skipped, hookTestSkipped("global", eventName, hook, fmt.Sprintf("global hook with mode %q: mode is only valid on feature hooks; hook skipped", hook.Mode)))
				continue
			}
			out.Runs = append(out.Runs, HookTestRun{Scope: "global", Feature: name, Hook: hook, TimeoutSeconds: hookTestTimeout(hook, cfg), Context: ctx, Vars: vars})
		}
	}
	if want("feature") {
		for ordinal, hook := range f.Hooks[eventName] {
			if hook.Mode != "" && hook.Mode != "per_pr" && hook.Mode != "feature" {
				out.Skipped = append(out.Skipped, hookTestSkipped("feature", eventName, hook, fmt.Sprintf("invalid hook mode %q at ordinal %d: hook skipped", hook.Mode, ordinal)))
				continue
			}
			if hook.Mode == "per_pr" && config.IsFeatureEvent(eventName) {
				// Parity with poll snapshot resolution
				// (resolveFeature): per_pr on a feature-event
				// hook never runs (SPEC section 3 cut);
				// hand-written entries skip+record here.
				out.Skipped = append(out.Skipped, hookTestSkipped("feature", eventName, hook, fmt.Sprintf("feature hook with mode %q at ordinal %d on a feature event: per_pr is not valid on feature-event hooks; hook skipped", hook.Mode, ordinal)))
				continue
			}
			// Absent mode on a feature-event hook resolves (and
			// renders) as effective mode feature — the same pure
			// feature context every run in this form carries.
			out.Runs = append(out.Runs, HookTestRun{Scope: "feature", Feature: name, Hook: hook, TimeoutSeconds: hookTestTimeout(hook, cfg), Context: ctx, Vars: vars})
		}
	}
	if out.Runs == nil {
		out.Runs = []HookTestRun{}
	}
	return out, nil
}
