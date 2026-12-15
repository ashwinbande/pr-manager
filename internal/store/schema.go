package store

import (
	"fmt"

	"gopkg.in/yaml.v3"
)

// Unknown-key detection (SPEC section 19): walk the yaml.Node tree against
// the known schema keys for each file. Strict struct decoding alone can
// only make unknown keys fatal; this walk lets callers warn by default and
// fail only under --strict (Task 2 config validation).

// Schema describes the known keys of one mapping level.
type Schema struct {
	// Fields maps known keys to their value schemas. A key absent from
	// Fields (when AllowAnyKeys is false) is reported unknown.
	Fields map[string]*Schema

	// AllowAnyKeys accepts every key at this level (dynamic maps such as
	// hooks event names, keybindings, environment, state PR URLs).
	AllowAnyKeys bool

	// Elem is the schema of each sequence element, when this value is a
	// sequence. It is also used as the value schema under an AllowAnyKeys
	// mapping.
	Elem *Schema
}

func leafSchema() *Schema { return &Schema{} }

func fieldsSchema(fields map[string]*Schema) *Schema {
	return &Schema{Fields: fields}
}

// FieldMode controls how a TrackingField is written by entry
// constructors and by CompleteTracking: Active fields are always real
// YAML nodes; Commented fields are real nodes only when a value is set,
// and commented-out template lines otherwise.
type FieldMode int

const (
	FieldActive FieldMode = iota
	FieldCommented
)

// TrackingField is one ordered field spec in the tracking.yaml registry.
// Adding a key to tracking.yaml is adding one entry here (plus the
// decode struct field and logic): entry constructors, the unknown-key
// schema, the completer, and ordering all derive from this registry.
type TrackingField struct {
	Key string
	// Mode is FieldActive or FieldCommented.
	Mode FieldMode
	// Example is the placeholder value shown on the commented line.
	// Required for Commented fields.
	Example string
	// Comment is help text appended to the commented line.
	// Required for Commented fields.
	Comment string
	// Default builds the node for an Active field with no caller value.
	Default func() *yaml.Node
	// Children describes a nested mapping value, or, when Seq is set,
	// each element mapping of a sequence value.
	Children []TrackingField
	Seq      bool
	// Dynamic marks an opaque dynamic-map subtree (vars/hooks/
	// schedules, SPEC-HOOKS-V2 section 2.3): the completer never
	// recurses, reorders, or strips comments inside it. Dynamic
	// fields are Commented: absent renders one literal template
	// line, an empty block deletes the key, and duplicate literal
	// keys at the top level fail the save.
	Dynamic bool
	// ElemSchema is the known-key schema derived for a Dynamic field
	// (AllowAnyKeys with a per-scope element schema).
	ElemSchema *Schema
}

// dynamicVarsSchema is the per-scope element schema for vars:
// AllowAnyKeys, values opaque YAML of any shape.
var dynamicVarsSchema = &Schema{AllowAnyKeys: true}

// notifySchema is the notify: value schema (SPEC-ACTIONS section 2):
// a mapping with keys title/body only. Unknown keys inside notify hit
// the schema walk at the scope's bar.
func notifySchema() *Schema {
	return fieldsSchema(map[string]*Schema{
		"title": leafSchema(),
		"body":  leafSchema(),
	})
}

// hookItemFields is the known-key set of one action item (global hook,
// entry hook, or schedule action). withMode adds mode (feature hooks
// only); schedule actions carry no mode.
func hookItemFields(withMode bool) map[string]*Schema {
	fields := map[string]*Schema{
		"command":         leafSchema(),
		"notify":          notifySchema(),
		"timeout_seconds": leafSchema(),
	}
	if withMode {
		fields["mode"] = leafSchema()
	}
	return fields
}

func dynamicHooksSchema(withMode bool) *Schema {
	return &Schema{AllowAnyKeys: true, Elem: &Schema{Elem: fieldsSchema(hookItemFields(withMode))}}
}

// actionItemFields is the known-key set of one named custom action
// (issue #26): name/on/confirm plus the hook action payload (no mode).
func actionItemFields() map[string]*Schema {
	fields := hookItemFields(false)
	fields["name"] = leafSchema()
	fields["on"] = leafSchema()
	fields["confirm"] = leafSchema()
	return fields
}

// dynamicActionsSchema is the schema of one entry's actions: value
// (a sequence of named action items, issue #26).
func dynamicActionsSchema() *Schema {
	return &Schema{Elem: fieldsSchema(actionItemFields())}
}

func dynamicSchedulesSchema(withMode bool) *Schema {
	fields := map[string]*Schema{
		"cron":     leafSchema(),
		"timezone": leafSchema(),
		"expiry":   leafSchema(),
		// SPEC-ACTIONS A5: no schedule-level command/timeout_seconds.
		// actions elements are action items with no mode.
		"actions": {Elem: fieldsSchema(hookItemFields(false))},
	}
	if withMode {
		fields["mode"] = leafSchema()
	}
	return &Schema{AllowAnyKeys: true, Elem: fieldsSchema(fields)}
}

func emptySeqLite() *yaml.Node {
	return &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
}

// TrackingReminderFields is the shared reminder block spec (feature and
// PR level, precedence PR > feature > config).
var TrackingReminderFields = []TrackingField{
	{Key: "timeout_hours", Mode: FieldCommented, Example: "48", Comment: "hours waiting before reminder_due"},
	{Key: "repeat_hours", Mode: FieldCommented, Example: "24", Comment: "hours between reminder_due repeats"},
}

const (
	dynamicVarsComment      = "optional: custom variables passed to hook actions (PR > feature > global)"
	dynamicHooksComment     = "optional: per-entry actions (command or notify) per event (run after global+feature scopes)"
	dynamicSchedulesComment = "optional: cron schedules owned by this entry; actions are command or notify (see SPEC section 8.7)"
	dynamicActionsComment   = "optional: named custom actions fired by hand from the TUI/CLI (on: pr|feature; see SPEC section 8.8)"
)

// TrackingPRFields is the ordered spec for one features[].prs[] entry.
var TrackingPRFields = []TrackingField{
	{Key: "url", Mode: FieldActive},
	{Key: "stack", Mode: FieldActive, Example: "1"},
	{Key: "vars", Mode: FieldCommented, Dynamic: true, ElemSchema: dynamicVarsSchema, Comment: dynamicVarsComment},
	{Key: "hooks", Mode: FieldCommented, Dynamic: true, ElemSchema: dynamicHooksSchema(false), Comment: dynamicHooksComment},
	{Key: "schedules", Mode: FieldCommented, Dynamic: true, ElemSchema: dynamicSchedulesSchema(false), Comment: dynamicSchedulesComment},
	{Key: "actions", Mode: FieldCommented, Dynamic: true, Seq: true, ElemSchema: dynamicActionsSchema(), Comment: dynamicActionsComment},
	{Key: "self_reviewed_at", Mode: FieldCommented, Example: "2026-01-01T00:00:00Z", Comment: "optional: when you finished self-review"},
	{Key: "team_asked_at", Mode: FieldCommented, Example: "2026-01-01T00:00:00Z", Comment: "optional: when you asked/re-asked reviewers"},
	{Key: "snoozed_until", Mode: FieldCommented, Example: "2026-01-01T00:00:00Z", Comment: "optional: suppress reminder_due until this time"},
	{Key: "reminder", Mode: FieldCommented, Comment: "optional: reminder override for this PR", Children: TrackingReminderFields},
}

// TrackingFeatureFields is the ordered spec for one features[] entry.
var TrackingFeatureFields = []TrackingField{
	{Key: "name", Mode: FieldActive},
	{Key: "archived", Mode: FieldActive, Default: func() *yaml.Node { return BoolNode(false) }},
	{Key: "on_merged", Mode: FieldCommented, Example: "keep", Comment: "optional: keep (default) or remove; remove deletes the PR entry after its pr_merged hooks run"},
	{Key: "icon", Mode: FieldCommented, Example: "🚀", Comment: "optional: single emoji shown before the feature name in the TUI"},
	{Key: "color", Mode: FieldCommented, Example: "red", Comment: "optional: preset TUI row background (red, orange, yellow, green, cyan, blue, magenta, gray)"},
	{Key: "vars", Mode: FieldCommented, Dynamic: true, ElemSchema: dynamicVarsSchema, Comment: dynamicVarsComment},
	{Key: "hooks", Mode: FieldCommented, Dynamic: true, ElemSchema: dynamicHooksSchema(true), Comment: dynamicHooksComment},
	{Key: "schedules", Mode: FieldCommented, Dynamic: true, ElemSchema: dynamicSchedulesSchema(true), Comment: dynamicSchedulesComment},
	{Key: "actions", Mode: FieldCommented, Dynamic: true, Seq: true, ElemSchema: dynamicActionsSchema(), Comment: dynamicActionsComment},
	{Key: "reminder", Mode: FieldCommented, Comment: "optional: reminder override for this feature", Children: TrackingReminderFields},
	{Key: "prs", Mode: FieldActive, Seq: true, Children: TrackingPRFields, Default: emptySeqLite},
}

// TrackingRootFields is the ordered spec for the document root.
var TrackingRootFields = []TrackingField{
	{Key: "tracking_version", Mode: FieldActive, Default: func() *yaml.Node { return IntNode(1) }},
	{Key: "features", Mode: FieldActive, Seq: true, Children: TrackingFeatureFields, Default: emptySeqLite},
}

// schemaForTrackingFields derives the known-key Schema from a field spec.
func schemaForTrackingFields(fields []TrackingField) *Schema {
	m := make(map[string]*Schema, len(fields))
	for _, f := range fields {
		if f.Dynamic {
			if f.ElemSchema != nil {
				m[f.Key] = f.ElemSchema
			} else {
				m[f.Key] = &Schema{AllowAnyKeys: true}
			}
			continue
		}
		if len(f.Children) == 0 {
			m[f.Key] = leafSchema()
			continue
		}
		child := schemaForTrackingFields(f.Children)
		if f.Seq {
			child = &Schema{Elem: child}
		}
		m[f.Key] = child
	}
	return fieldsSchema(m)
}

var reminderSchema = schemaForTrackingFields(TrackingReminderFields)

// ConfigSchema is the known-key schema for config.yaml (SPEC section 4.1).
var ConfigSchema = fieldsSchema(map[string]*Schema{
	"config_version":             leafSchema(),
	"poll_interval_seconds":      leafSchema(),
	"notifications_history_days": leafSchema(),
	"repos": {
		Elem: fieldsSchema(map[string]*Schema{
			"name":       leafSchema(),
			"require_ci": leafSchema(),
		}),
	},
	"reminder": reminderSchema,
	"merge": fieldsSchema(map[string]*Schema{
		"method":        leafSchema(),
		"delete_branch": leafSchema(),
	}),
	"hook_defaults": fieldsSchema(map[string]*Schema{
		"timeout_seconds": leafSchema(),
	}),
	// Global vars (SPEC-HOOKS-V2 section 2.1): same opaque dynamic-map
	// schema as per-entry vars (AllowAnyKeys, values not walked).
	"vars": dynamicVarsSchema,
	// Event names are dynamic keys here; event-name validation is Task 2's
	// config validation, not unknown-key detection.
	"hooks": {
		AllowAnyKeys: true,
		Elem: &Schema{
			Elem: fieldsSchema(hookItemFields(false)),
		},
	},
	// Issue #11 defaults: template block reusing the PR-scope
	// dynamic schemas (no mode anywhere); stamps are fixed keys.
	"defaults": fieldsSchema(map[string]*Schema{
		"hooks":     dynamicHooksSchema(false),
		"schedules": dynamicSchedulesSchema(false),
		"vars":      dynamicVarsSchema,
		"stamps": fieldsSchema(map[string]*Schema{
			"self_reviewed": leafSchema(),
			"snooze":        leafSchema(),
		}),
	}),
	// Named custom actions (issue #26): a sequence of named items.
	"actions":     {Elem: fieldsSchema(actionItemFields())},
	"keybindings": {AllowAnyKeys: true},
	"environment": {AllowAnyKeys: true},
})

// TrackingSchema is the known-key schema for tracking.yaml (SPEC section
// 4.2), derived from the TrackingRootFields registry so the schema and
// the entry template (CompleteTracking, entry constructors) cannot drift.
var TrackingSchema = schemaForTrackingFields(TrackingRootFields)

// scheduleStateSchema is the per-entry schedule-state schema (D2):
// schedule names are dynamic keys; each entry's fields are known.
var scheduleStateSchema = &Schema{
	AllowAnyKeys: true,
	Elem: fieldsSchema(map[string]*Schema{
		"last_fired_slot": leafSchema(),
		"cron":            leafSchema(),
		"timezone":        leafSchema(),
	}),
}

// StateSchema is the known-key schema for state.yaml (SPEC section 4.3).
// PR URLs and event names are dynamic keys; snapshot contents are opaque
// until the snapshot shape lands (Tasks 3-5).
var StateSchema = fieldsSchema(map[string]*Schema{
	"state_version": leafSchema(),
	"generated_at":  leafSchema(),
	"poll_error":    leafSchema(),
	// Task 5 poll backoff bookkeeping (additive, schema v1).
	"poll_error_at":             leafSchema(),
	"consecutive_poll_failures": leafSchema(),
	"next_poll_delay_seconds":   leafSchema(),
	"prs": {
		AllowAnyKeys: true,
		Elem: fieldsSchema(map[string]*Schema{
			"snapshot": {AllowAnyKeys: true},
			// Task 5 baseline rule (additive, schema v1).
			"baseline": leafSchema(),
			// C4 per-poll archived stamp (additive, schema v1).
			"archived":         leafSchema(),
			"waiting_since":    leafSchema(),
			"last_reminded_at": leafSchema(),
			"unresolved_epoch": leafSchema(),
			"cr_reviewers":     leafSchema(),
			"fired":            {AllowAnyKeys: true},
			// Task 8 stack_unblocked persistence (additive, schema v1).
			"stack_blocked_by": leafSchema(),
			// B1 D17 two-value dedup + per-PR last fetch (additive, schema v1).
			"event_values": {
				AllowAnyKeys: true,
				Elem: fieldsSchema(map[string]*Schema{
					"observed": leafSchema(),
					"fired":    leafSchema(),
				}),
			},
			"last_poll_at": leafSchema(),
			// D2 per-schedule state (additive, schema v1).
			"schedules": scheduleStateSchema,
		}),
	},
	// C1 per-feature aggregate bools (additive, schema v1): feature
	// names and event names are dynamic keys; values are bool leaves.
	// D2 adds per-feature schedule state alongside them.
	"features": {
		AllowAnyKeys: true,
		Elem: fieldsSchema(map[string]*Schema{
			"aggregates": {
				AllowAnyKeys: true,
				Elem:         leafSchema(),
			},
			"schedules": scheduleStateSchema,
		}),
	},
})

// UISchema is the known-key schema for ui.yaml (SPEC section 4.3).
var UISchema = fieldsSchema(map[string]*Schema{
	"collapsed": {
		Elem: fieldsSchema(map[string]*Schema{
			"feature": leafSchema(),
			"repo":    leafSchema(),
		}),
	},
	// Task 12 Done auto-collapse bookkeeping (additive, schema v1).
	"done_auto_collapsed": leafSchema(),
})

// UnknownKey is one key not present in the schema, with its dotted path
// (sequence elements as [i]) and source line.
type UnknownKey struct {
	Path string // e.g. "features[0].prs[1].self_reviewd_at"
	Key  string
	Line int
}

func (u UnknownKey) String() string {
	if u.Line > 0 {
		return fmt.Sprintf("%s (line %d)", u.Path, u.Line)
	}
	return u.Path
}

// FindUnknownKeys walks doc against schema and returns every unknown key,
// in document order. It is the generic helper later validation (Task 2)
// builds on.
func FindUnknownKeys(doc *yaml.Node, schema *Schema) []UnknownKey {
	var out []UnknownKey
	walkSchema(doc, schema, "", &out)
	return out
}

// UnknownConfigKeys returns the unknown keys in a config.yaml document.
func UnknownConfigKeys(doc *yaml.Node) []UnknownKey {
	return FindUnknownKeys(doc, ConfigSchema)
}

// UnknownTrackingKeys returns the unknown keys in a tracking.yaml document.
func UnknownTrackingKeys(doc *yaml.Node) []UnknownKey {
	return FindUnknownKeys(doc, TrackingSchema)
}

func walkSchema(node *yaml.Node, schema *Schema, path string, out *[]UnknownKey) {
	if node == nil || schema == nil {
		return
	}
	switch node.Kind {
	case yaml.DocumentNode:
		for _, child := range node.Content {
			walkSchema(child, schema, path, out)
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			keyNode, valueNode := node.Content[i], node.Content[i+1]
			key := keyNode.Value
			childPath := key
			if path != "" {
				childPath = path + "." + key
			}
			if schema.AllowAnyKeys {
				if schema.Elem != nil {
					walkSchema(valueNode, schema.Elem, childPath, out)
				}
				continue
			}
			child, ok := schema.Fields[key]
			if !ok {
				*out = append(*out, UnknownKey{Path: childPath, Key: key, Line: keyNode.Line})
				continue
			}
			walkSchema(valueNode, child, childPath, out)
		}
	case yaml.SequenceNode:
		if schema.Elem != nil {
			for idx, item := range node.Content {
				walkSchema(item, schema.Elem, fmt.Sprintf("%s[%d]", path, idx), out)
			}
		}
	default:
		// Scalars and aliases carry no keys.
	}
}
