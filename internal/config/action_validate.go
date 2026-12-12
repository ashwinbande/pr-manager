package config

import (
	"strings"

	"gopkg.in/yaml.v3"
)

// Shared action-item validation (SPEC-ACTIONS section 3): one
// validator for global hooks, entry hooks, and schedule actions.
// exactly one kind (command XOR notify), command shell rules via
// ScanCommand, notify plain grammar via ScanPlainText (no
// ScanCommand), timeout_seconds on notify is an error, timeout on
// command must be positive. Mode is NOT checked here: entry-hook mode
// rules stay with validateEntryHookMode, and mode inside a schedule
// action is an unknown key reported by the schema walk (section 3.6),
// never re-reported here.
//
// Site bars are injected: errorf reports structural problems (global
// errors / tracking issues), checkTimeout runs the site's positive-int
// bar, and unknownVar reports one var reference absent from
// effectiveKeys (global defined-nowhere error class vs entry warning).
// A nil unknownVar (or nil effectiveKeys) skips var-bar checks.
type actionReporters struct {
	errorf        func(path string, node *yaml.Node, format string, args ...any)
	checkTimeout  func(path string, keyNode, value *yaml.Node)
	unknownVar    func(path string, node *yaml.Node, key string)
	effectiveKeys map[string]bool
}

// validateActionItem validates one action mapping at itemPath (e.g.
// "hooks.ci_failed[0]" or "...schedules.daily.actions[1]").
func validateActionItem(item *yaml.Node, itemPath string, rep actionReporters) {
	_, commandNode, hasCommand := mappingEntry(item, "command")
	_, notifyNode, hasNotify := mappingEntry(item, "notify")
	// Kind presence: a present, non-null command/notify key. (An
	// empty-string command still counts as the command kind and gets
	// the empty-command error below, preserving the pre-notify bar.)
	commandPresent := hasCommand && !isNullNode(commandNode)
	notifyPresent := hasNotify && !isNullNode(notifyNode)

	switch {
	case commandPresent && notifyPresent:
		rep.errorf(itemPath, item, "hook entry must have either command or notify, not both (found both command and notify)")
		return
	case !commandPresent && !notifyPresent:
		rep.errorf(itemPath, item, "hook entry must have command or notify")
		return
	case commandPresent:
		switch {
		case commandNode.Kind != yaml.ScalarNode:
			rep.errorf(itemPath+".command", commandNode, "hook command must be a string")
		default:
			command := commandNode.Value
			if strings.TrimSpace(command) == "" {
				rep.errorf(itemPath+".command", commandNode, "hook command must not be empty")
			}
			for _, problem := range ScanCommand(command) {
				rep.errorf(itemPath+".command", commandNode, "%s", problem.Message)
			}
			if rep.unknownVar != nil && rep.effectiveKeys != nil {
				for _, ref := range UnknownVarRefs(command, rep.effectiveKeys) {
					rep.unknownVar(itemPath+".command", commandNode, ref.Key)
				}
			}
		}
		if keyNode2, timeoutNode, ok := mappingEntry(item, "timeout_seconds"); ok && rep.checkTimeout != nil {
			rep.checkTimeout(itemPath+".timeout_seconds", keyNode2, timeoutNode)
		}
		return
	}

	// Notify kind.
	if keyNode2, timeoutNode, ok := mappingEntry(item, "timeout_seconds"); ok {
		rep.errorf(itemPath+".timeout_seconds", timeoutNode, "timeout_seconds is not allowed on notify actions")
		_ = keyNode2
	}
	if notifyNode.Kind != yaml.MappingNode {
		rep.errorf(itemPath+".notify", notifyNode, "notify must be a mapping with title and body")
		return
	}
	type notifyField struct {
		key  string
		node *yaml.Node
	}
	var fields []notifyField // title before body (first-missing order)
	_, titleNode, hasTitle := mappingEntry(notifyNode, "title")
	if hasTitle && !isNullNode(titleNode) {
		fields = append(fields, notifyField{"title", titleNode})
	}
	_, bodyNode, hasBody := mappingEntry(notifyNode, "body")

	// Title: optional scalar; TrimSpace-empty = absent (no grammar
	// scan, no var refs — an all-whitespace title carries no tokens).
	if hasTitle && !isNullNode(titleNode) {
		switch {
		case titleNode.Kind != yaml.ScalarNode:
			rep.errorf(itemPath+".notify.title", titleNode, "notify title must be a string")
		case strings.TrimSpace(titleNode.Value) != "":
			for _, problem := range ScanPlainText(titleNode.Value) {
				rep.errorf(itemPath+".notify.title", titleNode, "%s", problem.Message)
			}
		}
	}
	// Body: required scalar, non-empty after trim.
	switch {
	case !hasBody || isNullNode(bodyNode):
		rep.errorf(itemPath+".notify.body", notifyNode, "notify body is required (notify body must not be empty)")
	case bodyNode.Kind != yaml.ScalarNode:
		rep.errorf(itemPath+".notify.body", bodyNode, "notify body must be a string")
	default:
		if strings.TrimSpace(bodyNode.Value) == "" {
			rep.errorf(itemPath+".notify.body", bodyNode, "notify body must not be empty")
		} else {
			for _, problem := range ScanPlainText(bodyNode.Value) {
				rep.errorf(itemPath+".notify.body", bodyNode, "%s", problem.Message)
			}
		}
	}
	if hasBody && !isNullNode(bodyNode) && bodyNode.Kind == yaml.ScalarNode {
		fields = append(fields, notifyField{"body", bodyNode})
	}
	// Var bars over the pair: title refs before body refs, deduped
	// across the pair (section 3.5).
	if rep.unknownVar != nil && rep.effectiveKeys != nil {
		seen := map[string]bool{}
		for _, f := range fields {
			if strings.TrimSpace(f.node.Value) == "" {
				continue
			}
			for _, ref := range PlainReferencedVars(f.node.Value) {
				if seen[ref.Key] || rep.effectiveKeys[ref.Key] {
					continue
				}
				seen[ref.Key] = true
				rep.unknownVar(itemPath+".notify."+f.key, f.node, ref.Key)
			}
		}
	}
}
