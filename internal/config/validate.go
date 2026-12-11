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
type Result struct {
	Path        string
	UnknownKeys []store.UnknownKey
	Warnings    []Issue
	Errors      []Issue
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
	return result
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
		if !IsKnownEvent(event) {
			r.addError(eventPath, keyNode, "unknown hook event %q (known events: %s)", event, strings.Join(KnownEvents, ", "))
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
