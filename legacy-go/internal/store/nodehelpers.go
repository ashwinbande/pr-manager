package store

import (
	"fmt"
	"strconv"
	"time"

	"gopkg.in/yaml.v3"
)

// DocumentRootMapping unwraps a document node and returns its root mapping.
func DocumentRootMapping(doc *yaml.Node) (*yaml.Node, error) {
	root := doc
	if root != nil && root.Kind == yaml.DocumentNode {
		if len(root.Content) == 0 {
			return nil, fmt.Errorf("empty document: no root node")
		}
		root = root.Content[0]
	}
	if root == nil {
		return nil, fmt.Errorf("empty document: no root node")
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("line %d: expected a mapping at the document root, got %s", root.Line, describeKind(root.Kind))
	}
	return root, nil
}

func describeKind(k yaml.Kind) string {
	switch k {
	case yaml.DocumentNode:
		return "document"
	case yaml.SequenceNode:
		return "sequence"
	case yaml.MappingNode:
		return "mapping"
	case yaml.ScalarNode:
		return "scalar"
	case yaml.AliasNode:
		return "alias"
	default:
		return fmt.Sprintf("kind %d", int(k))
	}
}

// MappingGet returns the value node for key in a mapping node, or nil.
func MappingGet(mapping *yaml.Node, key string) *yaml.Node {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}
	return nil
}

// MappingSet sets key to value in a mapping node. Replacing an existing
// value preserves its head/line/foot comments, so a hand-commented value
// being toggled keeps its annotation.
func MappingSet(mapping *yaml.Node, key string, value *yaml.Node) {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			old := mapping.Content[i+1]
			preserveComments(old, value)
			mapping.Content[i+1] = value
			return
		}
	}
	keyNode := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	mapping.Content = append(mapping.Content, keyNode, value)
}

// MappingDelete removes key from a mapping node. It reports whether the key
// was present.
func MappingDelete(mapping *yaml.Node, key string) bool {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			mapping.Content = append(mapping.Content[:i], mapping.Content[i+2:]...)
			return true
		}
	}
	return false
}

func preserveComments(old, replacement *yaml.Node) {
	if replacement.HeadComment == "" {
		replacement.HeadComment = old.HeadComment
	}
	if replacement.LineComment == "" {
		replacement.LineComment = old.LineComment
	}
	if replacement.FootComment == "" {
		replacement.FootComment = old.FootComment
	}
}

// Scalar node constructors for mutations. They produce plain (unquoted
// where YAML allows) scalars matching hand-written files.

func StringNode(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
}

func BoolNode(v bool) *yaml.Node {
	value := "false"
	if v {
		value = "true"
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: value}
}

func IntNode(v int64) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(v, 10)}
}

func TimestampNode(t time.Time) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!timestamp", Value: t.UTC().Format(time.RFC3339)}
}

func NullNode() *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
}
