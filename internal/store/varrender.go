package store

import (
	"encoding/json"
	"errors"
	"strings"

	"gopkg.in/yaml.v3"
)

// Verbatim var-value rendering (SPEC-HOOKS-V2 section 7), moved here
// from internal/hooks in A6 so config validation and poll snapshot
// resolution share exactly one renderer (and its size caps) with the
// hook runner. Hardened against hostile var nodes: YAML anchors can
// form cycles and anchor doubling expands exponentially, so the
// renderer threads a visited set on the current recursion PATH, a
// depth cap, and a hard output-size cap enforced while streaming.

const (
	// MaxVarRenderBytes caps one rendered var value (SPEC-HOOKS-V2
	// section 2.2: rendered var value ≤ 128 KiB).
	MaxVarRenderBytes = 128 << 10
	// maxVarRenderDepth caps var-node recursion depth.
	maxVarRenderDepth = 100
)

// Var-render refusal reasons (wrapped by Render; errors.Is-testable).
var (
	ErrVarRenderCycle    = errors.New("var value contains a cycle")
	ErrVarRenderTooDeep  = errors.New("var value exceeds max depth 100")
	ErrVarRenderTooLarge = errors.New("var value exceeds max rendered size 128 KiB")
)

// RenderVarValue renders one var value node verbatim (SPEC-HOOKS-V2
// section 7): scalar → its node string ("007", "1.0" and dates stay
// as written); sequence → comma-joined rendered elements (a null
// element renders empty, giving consecutive commas; a nested mapping
// element renders as compact JSON); mapping → compact JSON with keys
// in file order; null → empty. A nil node renders empty.
//
// It fails (error, no partial value) on a cyclic node graph, nesting
// deeper than 100, or output over 128 KiB — see the package comment.
func RenderVarValue(node *yaml.Node) (string, error) {
	r := &varRenderer{path: map[*yaml.Node]bool{}}
	var b strings.Builder
	if err := r.renderValue(&b, node, 0); err != nil {
		return "", err
	}
	return b.String(), nil
}

type varRenderer struct {
	path    map[*yaml.Node]bool // node pointers on the current recursion path
	written int                 // total bytes written across builders (cap accounting)
}

func (r *varRenderer) write(b *strings.Builder, s string) error {
	if len(s) == 0 {
		return nil
	}
	if r.written+len(s) > MaxVarRenderBytes {
		return ErrVarRenderTooLarge
	}
	r.written += len(s)
	b.WriteString(s)
	return nil
}

// enter unwraps document/alias layers (with cycle checks on the
// alias chain itself) and pushes the resulting node on the path set.
// The returned leave func pops it; sibling subtrees may then revisit
// the same anchored node.
func (r *varRenderer) enter(node *yaml.Node, depth int) (*yaml.Node, func(), error) {
	if depth > maxVarRenderDepth {
		return nil, nil, ErrVarRenderTooDeep
	}
	unwrapped, err := unwrapVarNodeChecked(node)
	if err != nil {
		return nil, nil, err
	}
	if unwrapped == nil {
		return nil, func() {}, nil
	}
	if r.path[unwrapped] {
		return nil, nil, ErrVarRenderCycle
	}
	r.path[unwrapped] = true
	return unwrapped, func() { delete(r.path, unwrapped) }, nil
}

func (r *varRenderer) renderValue(b *strings.Builder, node *yaml.Node, depth int) error {
	entered, leave, err := r.enter(node, depth)
	if err != nil {
		return err
	}
	defer leave()
	if entered == nil {
		return nil
	}
	return r.renderValueEntered(b, entered, depth)
}

func (r *varRenderer) renderValueEntered(b *strings.Builder, node *yaml.Node, depth int) error {
	switch node.Kind {
	case yaml.MappingNode:
		return r.renderJSONEntered(b, node, depth)
	case yaml.SequenceNode:
		for i, elem := range node.Content {
			if i > 0 {
				if err := r.write(b, ","); err != nil {
					return err
				}
			}
			if err := r.renderValue(b, elem, depth+1); err != nil {
				return err
			}
		}
		return nil
	default:
		if node.Tag == "!!null" {
			return nil
		}
		return r.write(b, node.Value)
	}
}

func (r *varRenderer) renderJSON(b *strings.Builder, node *yaml.Node, depth int) error {
	entered, leave, err := r.enter(node, depth)
	if err != nil {
		return err
	}
	defer leave()
	if entered == nil {
		return r.write(b, "null")
	}
	return r.renderJSONEntered(b, entered, depth)
}

// renderJSONEntered renders a node as compact JSON. Mapping keys keep
// file order (node.Content order), never Go-map order. Scalar values
// encode as JSON strings of their verbatim node text, so the output
// is always valid JSON regardless of the scalar's own YAML tag.
func (r *varRenderer) renderJSONEntered(b *strings.Builder, node *yaml.Node, depth int) error {
	switch node.Kind {
	case yaml.MappingNode:
		if err := r.write(b, "{"); err != nil {
			return err
		}
		for i := 0; i+1 < len(node.Content); i += 2 {
			if i > 0 {
				if err := r.write(b, ","); err != nil {
					return err
				}
			}
			keyText, err := r.jsonKeyText(node.Content[i], depth+1)
			if err != nil {
				return err
			}
			keyJSON, _ := json.Marshal(keyText)
			if err := r.write(b, string(keyJSON)); err != nil {
				return err
			}
			if err := r.write(b, ":"); err != nil {
				return err
			}
			if err := r.renderJSON(b, node.Content[i+1], depth+1); err != nil {
				return err
			}
		}
		return r.write(b, "}")
	case yaml.SequenceNode:
		if err := r.write(b, "["); err != nil {
			return err
		}
		for i, elem := range node.Content {
			if i > 0 {
				if err := r.write(b, ","); err != nil {
					return err
				}
			}
			if err := r.renderJSON(b, elem, depth+1); err != nil {
				return err
			}
		}
		return r.write(b, "]")
	default:
		if node.Tag == "!!null" {
			return r.write(b, "null")
		}
		if len(node.Value) > MaxVarRenderBytes {
			return ErrVarRenderTooLarge
		}
		encoded, _ := json.Marshal(node.Value)
		return r.write(b, string(encoded))
	}
}

// jsonKeyText returns the text of a mapping key node: scalar keys use
// their verbatim value; any other key renders as a var value through
// the same capped renderer (sharing the path set, so a key that
// aliases an ancestor container is a cycle, not a hang).
func (r *varRenderer) jsonKeyText(keyNode *yaml.Node, depth int) (string, error) {
	unwrapped, err := unwrapVarNodeChecked(keyNode)
	if err != nil {
		return "", err
	}
	if unwrapped == nil {
		return "", nil
	}
	if unwrapped.Kind == yaml.ScalarNode || unwrapped.Kind == 0 {
		return unwrapped.Value, nil
	}
	var kb strings.Builder
	if err := r.renderValue(&kb, keyNode, depth); err != nil {
		return "", err
	}
	return kb.String(), nil
}

// unwrapVarNodeChecked follows document/alias layers to the real
// node. An alias chain that revisits a node (only constructible by
// hand, not from YAML text) is a cycle; a chain longer than the
// depth cap is too deep. A nil alias target stops unwrapping at the
// alias node itself (renders as its empty value, as before).
func unwrapVarNodeChecked(node *yaml.Node) (*yaml.Node, error) {
	seen := map[*yaml.Node]bool{}
	for steps := 0; node != nil; steps++ {
		if steps > maxVarRenderDepth {
			return nil, ErrVarRenderTooDeep
		}
		if seen[node] {
			return nil, ErrVarRenderCycle
		}
		seen[node] = true
		switch node.Kind {
		case yaml.DocumentNode:
			if len(node.Content) == 0 {
				return nil, nil
			}
			node = node.Content[0]
		case yaml.AliasNode:
			if node.Alias == nil {
				return node, nil
			}
			node = node.Alias
		default:
			return node, nil
		}
	}
	return nil, nil
}
