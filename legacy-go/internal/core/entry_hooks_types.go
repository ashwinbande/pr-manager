package core

// NotifySpec is the nested notify object of a JSON hook/schedule
// action item, mirroring the stored YAML shape
// (notify: {title, body}). Pointer fields record JSON presence:
// a missing body reaches core as an empty body (invalid_notify_body),
// a missing title as the runtime default.
type NotifySpec struct {
	Title *string `json:"title,omitempty"`
	Body  *string `json:"body,omitempty"`
}

// HookSpec is one item of the --hook JSON array accepted by
// pr add / feature create (one-command flows, issue #4). Scope
// defaults per command when empty. Command XOR Notify, exactly one
// kind per item, mirroring the YAML action item shape.
type HookSpec struct {
	Event          string      `json:"event"`
	Scope          string      `json:"scope,omitempty"`
	Command        *string     `json:"command,omitempty"`
	Notify         *NotifySpec `json:"notify,omitempty"`
	TimeoutSeconds *int        `json:"timeout_seconds,omitempty"`
	Mode           *string     `json:"mode,omitempty"`
}

// Input converts the spec to a HookInput for validateHookInput,
// preserving JSON presence via the *Set fields.
func (s HookSpec) Input() HookInput {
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
	if s.Mode != nil {
		in.Mode = *s.Mode
		in.ModeSet = true
	}
	return in
}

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
