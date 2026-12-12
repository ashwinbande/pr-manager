package config

import (
	"fmt"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

// Issue is one validation finding: a dotted config path, a source line
// (0 when unknown), and a precise message.
type Issue struct {
	Path    string `json:"path"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

// String renders the issue for text output, e.g.
// "hooks.ci_failed[0].command (line 12): ...".
func (i Issue) String() string {
	loc := i.Path
	if i.Line > 0 {
		loc = fmt.Sprintf("%s:%d", loc, i.Line)
	}
	if loc == "" {
		return i.Message
	}
	return fmt.Sprintf("%s: %s", loc, i.Message)
}

// Result is the outcome of Validate. UnknownKeys is always populated;
// under strict they are reported as Errors, otherwise as Warnings (SPEC
// sections 19 and 10.2).
//
// ValidateAll additionally populates the tracking fields: hard-class
// tracking findings (bad keys/events/matrix breaks in tracking.yaml)
// land in TrackingIssues and warn-only tracking findings (secret-
// looking keys, unknown var references per entry) in
// TrackingWarnings. The CLI reports TrackingIssues at exit 0 unless
// --strict, per the warn-first staging of SPEC-HOOKS-V2 D24.
type Result struct {
	Path                string
	UnknownKeys         []store.UnknownKey
	UnknownTrackingKeys []store.UnknownKey
	Warnings            []Issue
	Errors              []Issue
	TrackingIssues      []Issue
	TrackingWarnings    []Issue
}

// HasErrors reports whether validation found any error.
func (r Result) HasErrors() bool { return len(r.Errors) > 0 }

// Valid is HasErrors negated.
func (r Result) Valid() bool { return !r.HasErrors() }

// Validate checks a loaded config.yaml document: YAML shape and schema
// version (via store decoding), unknown keys (SPEC section 19), repos
// (github.com-only owner/repo names and require_ci shape, section 4.1),
// merge method, hook events/commands/timeouts with the section 8.2
// placeholder quote-state scan, and keybindings (section 9.4 format,
// reserved set, normalisation collisions).
//
// Validate only reads; it never modifies f or the file behind it.
// Normalisation of keybinding keys happens in memory here (and in
// NormalizedKeybindings for later load-time use), never by rewriting the
// owner's file.
func Validate(f *store.NodeFile, strict bool) Result {
	return validate(f, strict, nil)
}

// ValidateAll is Validate with tracking.yaml knowledge (SPEC-HOOKS-V2
// section 7, ticket A6): global commands referencing a var defined
// neither in global vars nor in any tracking entry are errors, and
// the tracking document is walked for its own findings (populating
// TrackingIssues/TrackingWarnings/UnknownTrackingKeys). A nil
// tracking file means "no tracking entries": the defined-nowhere
// check then runs against global vars alone and no tracking findings
// are produced. `config validate` uses ValidateAll; the daemon's
// startup check stays config-only (Validate) so a bad tracking entry
// can never refuse the daemon (D24).
func ValidateAll(f *store.NodeFile, tracking *store.NodeFile, strict bool) Result {
	var trackingKeys map[string]bool
	if tracking != nil {
		trackingKeys = allTrackingVarKeys(tracking.Doc())
	} else {
		trackingKeys = map[string]bool{}
	}
	result := validate(f, strict, trackingKeys)
	if tracking != nil {
		result.validateTrackingFile(f, tracking)
	}
	return result
}

// validate is Validate's body. trackingKeys nil selects config-only
// mode: a global command referencing a var outside global vars warns
// (it may be defined in tracking entries). Non-nil (possibly empty)
// selects tracking-aware mode: such a reference is an error only when
// the var is defined nowhere.
func validate(f *store.NodeFile, strict bool, trackingKeys map[string]bool) Result {
	result := Result{}
	if f == nil {
		result.Errors = append(result.Errors, Issue{Message: "cannot validate a nil config file"})
		return result
	}
	result.Path = f.Path

	root, err := f.RootMapping()
	if err != nil {
		result.Errors = append(result.Errors, Issue{Path: f.Path, Message: err.Error()})
		return result
	}

	// Typed decode: catches wrong scalar types and rejects newer
	// config_version values (SPEC section 19).
	if _, err := store.DecodeConfig(f); err != nil {
		result.Errors = append(result.Errors, Issue{Line: root.Line, Message: err.Error()})
	}

	// Unknown keys by Node walk (SPEC section 19).
	result.UnknownKeys = store.UnknownConfigKeys(f.Doc())
	for _, uk := range result.UnknownKeys {
		issue := Issue{
			Path:    uk.Path,
			Line:    uk.Line,
			Message: fmt.Sprintf("unknown key %q", uk.Key),
		}
		if strict {
			result.Errors = append(result.Errors, issue)
		} else {
			result.Warnings = append(result.Warnings, issue)
		}
	}

	result.validateRepos(root)
	result.validateMerge(root)
	result.validateTimeouts(root)
	result.validateHooks(root)
	result.validateKeybindings(root)
	result.validateGlobalVars(root)
	result.validateEnvironment(root)
	result.validateGlobalVarRefs(root, trackingKeys)
	return result
}

// validateGlobalVars applies the config bar to global vars
// (SPEC-HOOKS-V2 section 7): bad key / env collision / oversize in
// config.yaml global vars: are errors (daemon refuses start);
// secret-looking keys warn.
func (r *Result) validateGlobalVars(root *yaml.Node) {
	_, varsNode, found := mappingEntry(root, "vars")
	if !found || isNullNode(varsNode) {
		return
	}
	if varsNode.Kind != yaml.MappingNode {
		r.addError("vars", varsNode, "vars must be a mapping of var keys to values")
		return
	}
	var dupIssues []Issue
	entries := entriesFromVarsNode(varsNode, "vars", &dupIssues)
	for _, issue := range dupIssues {
		r.Errors = append(r.Errors, issue)
	}
	checkVarBasics(entries, &r.Errors, &r.Warnings)
	sizes := checkVarSizes(entries, &r.Errors)
	checkVarCollisionsAndTotal(entries, sizes, "vars", &r.Errors)
}

// validateEnvironment warns on environment: keys starting with
// PR_MANAGER_VAR_ (SPEC-HOOKS-V2 section 2.1: confusable with hook
// vars, no effect on hooks).
func (r *Result) validateEnvironment(root *yaml.Node) {
	_, envNode, found := mappingEntry(root, "environment")
	if !found || isNullNode(envNode) || envNode.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(envNode.Content); i += 2 {
		keyNode := envNode.Content[i]
		if strings.HasPrefix(keyNode.Value, "PR_MANAGER_VAR_") {
			r.Warnings = append(r.Warnings, Issue{
				Path:    "environment." + keyNode.Value,
				Line:    keyNode.Line,
				Message: fmt.Sprintf("environment key %q starts with PR_MANAGER_VAR_: it is confusable with hook vars and has no effect on hooks (see vars:, SPEC-HOOKS-V2 section 2.1)", keyNode.Value),
			})
		}
	}
}

// validateGlobalVarRefs checks global hook commands' var references
// against global var keys (plus tracking keys in tracking-aware
// mode). A var defined nowhere is an error in tracking-aware mode
// (config validate with tracking.yaml present); config-only mode
// warns, since tracking entries may define it (D4).
func (r *Result) validateGlobalVarRefs(root *yaml.Node, trackingKeys map[string]bool) {
	_, hooks, found := mappingEntry(root, "hooks")
	if !found || isNullNode(hooks) || hooks.Kind != yaml.MappingNode {
		return
	}
	effective := map[string]bool{}
	if _, varsNode, ok := mappingEntry(root, "vars"); ok && varsNode.Kind == yaml.MappingNode {
		for _, e := range entriesFromVarsNode(varsNode, "vars", nil) {
			effective[e.key] = true
		}
	}
	for k := range trackingKeys {
		effective[k] = true
	}
	for i := 0; i+1 < len(hooks.Content); i += 2 {
		event := hooks.Content[i].Value
		listNode := hooks.Content[i+1]
		if listNode.Kind != yaml.SequenceNode {
			continue
		}
		for idx, item := range listNode.Content {
			if item.Kind != yaml.MappingNode {
				continue
			}
			_, commandNode, hasCommand := mappingEntry(item, "command")
			if !hasCommand || commandNode.Kind != yaml.ScalarNode {
				continue
			}
			path := fmt.Sprintf("hooks.%s[%d].command", event, idx)
			for _, ref := range UnknownVarRefs(commandNode.Value, effective) {
				display := ref.Key
				if trackingKeys != nil {
					r.addError(path, commandNode, "global hook references var %q which is defined in neither global vars nor any tracking entry", display)
				} else {
					r.Warnings = append(r.Warnings, Issue{Path: path, Line: commandNode.Line, Message: fmt.Sprintf("global hook references var %q which is not in global vars (it may be defined in tracking entries)", display)})
				}
			}
		}
	}
}

// mappingEntry returns the key and value nodes for key in mapping.
func mappingEntry(mapping *yaml.Node, key string) (keyNode, valueNode *yaml.Node, found bool) {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil, nil, false
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i], mapping.Content[i+1], true
		}
	}
	return nil, nil, false
}

func isNullNode(node *yaml.Node) bool {
	return node != nil && node.Kind == yaml.ScalarNode && node.Tag == "!!null"
}

func (r *Result) addError(path string, node *yaml.Node, format string, args ...any) {
	issue := Issue{Path: path, Message: fmt.Sprintf(format, args...)}
	if node != nil {
		issue.Line = node.Line
	}
	r.Errors = append(r.Errors, issue)
}

func (r *Result) validateRepos(root *yaml.Node) {
	_, repos, found := mappingEntry(root, "repos")
	if !found || isNullNode(repos) {
		return
	}
	if repos.Kind != yaml.SequenceNode {
		r.addError("repos", repos, "repos must be a list of {name, require_ci} entries")
		return
	}
	for i, item := range repos.Content {
		path := fmt.Sprintf("repos[%d]", i)
		if item.Kind != yaml.MappingNode {
			r.addError(path, item, "repo entry must be a mapping with a name")
			continue
		}
		_, nameNode, hasName := mappingEntry(item, "name")
		switch {
		case !hasName:
			r.addError(path+".name", item, "repo entry is missing its required name")
		case nameNode.Kind != yaml.ScalarNode:
			r.addError(path+".name", nameNode, "repo name must be a string")
		default:
			if problem := repoNameProblem(nameNode.Value); problem != "" {
				r.addError(path+".name", nameNode, "%s", problem)
			}
		}
		if _, requireCINode, hasRequireCI := mappingEntry(item, "require_ci"); hasRequireCI {
			if requireCINode.Kind != yaml.ScalarNode || requireCINode.Tag != "!!bool" {
				r.addError(path+".require_ci", requireCINode, "require_ci must be true or false, got %q", requireCINode.Value)
			}
		}
	}
}

// repoNameProblem returns "" for a valid github.com <owner>/<repo> name,
// or a precise explanation otherwise (SPEC section 4.1: github.com only).
func repoNameProblem(name string) string {
	if strings.Contains(name, "://") {
		rest := name[strings.Index(name, "://")+3:]
		host := rest
		if slash := strings.Index(host, "/"); slash >= 0 {
			host = host[:slash]
		}
		if host != "github.com" {
			return fmt.Sprintf("invalid repo %q: host %q is not supported (v1 is github.com only); use the form <owner>/<repo>", name, host)
		}
		return fmt.Sprintf("invalid repo %q: use the form <owner>/<repo> without scheme or host", name)
	}
	if strings.HasPrefix(name, "github.com/") {
		return fmt.Sprintf("invalid repo %q: use the form <owner>/<repo> without the github.com host", name)
	}
	parts := strings.Split(name, "/")
	if len(parts) != 2 {
		return fmt.Sprintf("invalid repo %q: must be <owner>/<repo> (e.g. delightiq/diq-backend)", name)
	}
	for _, part := range parts {
		if !validRepoSegment(part) {
			return fmt.Sprintf("invalid repo %q: owner and repo names may only contain letters, digits, '.', '_' and '-'", name)
		}
	}
	return ""
}

func validRepoSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

func (r *Result) validateMerge(root *yaml.Node) {
	_, merge, found := mappingEntry(root, "merge")
	if !found || isNullNode(merge) {
		return
	}
	if merge.Kind != yaml.MappingNode {
		r.addError("merge", merge, "merge must be a mapping")
		return
	}
	_, method, hasMethod := mappingEntry(merge, "method")
	if !hasMethod {
		return
	}
	if method.Kind != yaml.ScalarNode {
		r.addError("merge.method", method, "merge method must be a string")
		return
	}
	switch method.Value {
	case "merge", "squash", "rebase":
	default:
		r.addError("merge.method", method, "invalid merge method %q: must be merge, squash or rebase", method.Value)
	}
}

// validateTimeouts checks hook_defaults.timeout_seconds.
func (r *Result) validateTimeouts(root *yaml.Node) {
	_, defaults, found := mappingEntry(root, "hook_defaults")
	if !found || isNullNode(defaults) {
		return
	}
	if defaults.Kind != yaml.MappingNode {
		r.addError("hook_defaults", defaults, "hook_defaults must be a mapping")
		return
	}
	if keyNode, timeout, ok := mappingEntry(defaults, "timeout_seconds"); ok {
		r.checkPositiveInt("hook_defaults.timeout_seconds", keyNode, timeout)
	}
}

func (r *Result) checkPositiveInt(path string, keyNode, value *yaml.Node) {
	if value.Kind != yaml.ScalarNode || value.Tag != "!!int" {
		r.addError(path, value, "must be a positive integer, got %q", value.Value)
		return
	}
	n, err := strconv.Atoi(value.Value)
	if err != nil || n <= 0 {
		lineNode := value
		if lineNode.Line == 0 {
			lineNode = keyNode
		}
		r.addError(path, lineNode, "must be a positive integer, got %q", value.Value)
	}
}

func (r *Result) validateHooks(root *yaml.Node) {
	_, hooks, found := mappingEntry(root, "hooks")
	if !found || isNullNode(hooks) {
		return
	}
	if hooks.Kind != yaml.MappingNode {
		r.addError("hooks", hooks, "hooks must be a mapping of event -> list of commands")
		return
	}
	for i := 0; i+1 < len(hooks.Content); i += 2 {
		keyNode, listNode := hooks.Content[i], hooks.Content[i+1]
		event := keyNode.Value
		eventPath := "hooks." + event
		if !IsKnownHookEvent(event) {
			known := append(append([]string{}, KnownEvents...), FeatureEvents...)
			r.addError(eventPath, keyNode, "unknown hook event %q (known events: %s)", event, strings.Join(known, ", "))
		}
		if isNullNode(listNode) {
			continue // event with no commands yet
		}
		if listNode.Kind != yaml.SequenceNode {
			r.addError(eventPath, listNode, "hooks for event %q must be a list of commands", event)
			continue
		}
		for idx, item := range listNode.Content {
			itemPath := fmt.Sprintf("%s[%d]", eventPath, idx)
			if item.Kind != yaml.MappingNode {
				r.addError(itemPath, item, "hook entry must be a mapping with a command")
				continue
			}
			_, commandNode, hasCommand := mappingEntry(item, "command")
			switch {
			case !hasCommand:
				r.addError(itemPath+".command", item, "hook entry is missing its required command")
			case commandNode.Kind != yaml.ScalarNode:
				r.addError(itemPath+".command", commandNode, "hook command must be a string")
			default:
				command := commandNode.Value
				if strings.TrimSpace(command) == "" {
					r.addError(itemPath+".command", commandNode, "hook command must not be empty")
				}
				for _, problem := range ScanCommand(command) {
					r.addError(itemPath+".command", commandNode, "%s", problem.Message)
				}
			}
			if keyNode2, timeoutNode, ok := mappingEntry(item, "timeout_seconds"); ok {
				r.checkPositiveInt(itemPath+".timeout_seconds", keyNode2, timeoutNode)
			}
		}
	}
}

func (r *Result) validateKeybindings(root *yaml.Node) {
	_, bindings, found := mappingEntry(root, "keybindings")
	if !found || isNullNode(bindings) {
		return
	}
	if bindings.Kind != yaml.MappingNode {
		r.addError("keybindings", bindings, "keybindings must be a mapping of key -> shell command")
		return
	}
	seen := map[string]string{} // normalised -> first original key
	for i := 0; i+1 < len(bindings.Content); i += 2 {
		keyNode, valueNode := bindings.Content[i], bindings.Content[i+1]
		original := keyNode.Value
		path := "keybindings." + original

		normalised, err := NormalizeKeybinding(original)
		if err != nil {
			r.addError(path, keyNode, "%s", err.Error())
			continue
		}
		if IsReservedKeybinding(normalised) {
			r.addError(path, keyNode, "keybinding %q (%s) is reserved: built-in keys cannot be rebound", original, normalised)
			continue
		}
		if prev, exists := seen[normalised]; exists {
			r.addError(path, keyNode, "keybinding %q collides with %q after normalisation (both normalise to %q)", original, prev, normalised)
			continue
		}
		seen[normalised] = original

		if valueNode.Kind != yaml.ScalarNode {
			r.addError(path, valueNode, "keybinding command must be a string")
			continue
		}
		if strings.TrimSpace(valueNode.Value) == "" {
			r.addError(path, valueNode, "keybinding command must not be empty")
			continue
		}
		for _, problem := range ScanCommand(valueNode.Value) {
			r.addError(path, valueNode, "%s", problem.Message)
		}
	}
}
