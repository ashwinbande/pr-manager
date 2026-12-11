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

var reminderSchema = fieldsSchema(map[string]*Schema{
	"timeout_hours": leafSchema(),
	"repeat_hours":  leafSchema(),
})

// ConfigSchema is the known-key schema for config.yaml (SPEC section 4.1).
var ConfigSchema = fieldsSchema(map[string]*Schema{
	"config_version":        leafSchema(),
	"poll_interval_seconds": leafSchema(),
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
	// Event names are dynamic keys here; event-name validation is Task 2's
	// config validation, not unknown-key detection.
	"hooks": {
		AllowAnyKeys: true,
		Elem: &Schema{
			Elem: fieldsSchema(map[string]*Schema{
				"command":         leafSchema(),
				"timeout_seconds": leafSchema(),
			}),
		},
	},
	"keybindings": {AllowAnyKeys: true},
	"environment": {AllowAnyKeys: true},
})

// TrackingSchema is the known-key schema for tracking.yaml (SPEC section 4.2).
var TrackingSchema = fieldsSchema(map[string]*Schema{
	"tracking_version": leafSchema(),
	"features": {
		Elem: fieldsSchema(map[string]*Schema{
			"name":     leafSchema(),
			"archived": leafSchema(),
			"reminder": reminderSchema,
			"prs": {
				Elem: fieldsSchema(map[string]*Schema{
					"url":              leafSchema(),
					"stack":            leafSchema(),
					"self_reviewed_at": leafSchema(),
					"team_asked_at":    leafSchema(),
					"snoozed_until":    leafSchema(),
					"reminder":         reminderSchema,
				}),
			},
		}),
	},
})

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
			"baseline":         leafSchema(),
			"waiting_since":    leafSchema(),
			"last_reminded_at": leafSchema(),
			"unresolved_epoch": leafSchema(),
			"cr_reviewers":     leafSchema(),
			"fired":            {AllowAnyKeys: true},
			// Task 8 stack_unblocked persistence (additive, schema v1).
			"stack_blocked_by": leafSchema(),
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
