package core

import (
	"fmt"
	"sort"
	"strconv"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

// YAML node helpers for tracking.yaml mutations. Everything here edits
// the loaded node tree in place (via store.MappingSet and friends) so
// owner comments on untouched entries survive byte-for-byte outside
// the edited node (SPEC section 4).

func emptySeqNode() *yaml.Node {
	return &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
}

// unflow clears FlowStyle so a sequence that was encoded empty
// (`prs: []`, which reloads as flow style) encodes block-style once
// entries are appended, matching hand-written files.
func unflow(n *yaml.Node) {
	if n != nil {
		n.Style &^= yaml.FlowStyle
	}
}

func isNullNode(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

// ensureTrackingDocLockedShape makes doc a writable tracking document:
// tracking_version present and features a sequence. It runs inside
// every mutation, on the freshest content.
func ensureTrackingDoc(doc *yaml.Node) error {
	root, err := store.DocumentRootMapping(doc)
	if err != nil {
		return usageError("tracking_invalid", err.Error(), "Fix tracking.yaml; nothing was written")
	}
	if store.MappingGet(root, "tracking_version") == nil {
		store.MappingSet(root, "tracking_version", store.IntNode(1))
	}
	features := store.MappingGet(root, "features")
	switch {
	case features == nil:
		store.MappingSet(root, "features", emptySeqNode())
	case isNullNode(features):
		store.MappingSet(root, "features", emptySeqNode())
	case features.Kind != yaml.SequenceNode:
		return usageError("tracking_invalid", "tracking.yaml: features must be a list", "Fix tracking.yaml; nothing was written")
	}
	return nil
}

func featuresSeq(doc *yaml.Node) (*yaml.Node, error) {
	root, err := store.DocumentRootMapping(doc)
	if err != nil {
		return nil, err
	}
	seq := store.MappingGet(root, "features")
	if seq == nil || seq.Kind != yaml.SequenceNode {
		return nil, usageError("tracking_invalid", "tracking.yaml: features is not a list", "Fix tracking.yaml; nothing was written")
	}
	return seq, nil
}

// findFeatureNode returns the feature mapping node named name.
func findFeatureNode(seq *yaml.Node, name string) *yaml.Node {
	for _, item := range seq.Content {
		if item.Kind != yaml.MappingNode {
			continue
		}
		if n := store.MappingGet(item, "name"); n != nil && n.Value == name {
			return item
		}
	}
	return nil
}

func scalarValue(mapping *yaml.Node, key string) string {
	if n := store.MappingGet(mapping, key); n != nil {
		return n.Value
	}
	return ""
}

// featurePRSeq returns feature's prs sequence. With create=true a
// missing/null prs becomes an empty sequence (written via MappingSet,
// preserving key comments).
func featurePRSeq(feature *yaml.Node, create bool) (*yaml.Node, error) {
	seq := store.MappingGet(feature, "prs")
	switch {
	case seq != nil && seq.Kind == yaml.SequenceNode:
		return seq, nil
	case (seq == nil || isNullNode(seq)) && create:
		seq = emptySeqNode()
		store.MappingSet(feature, "prs", seq)
		return seq, nil
	case seq == nil || isNullNode(seq):
		return emptySeqNode(), nil // detached empty; callers only read
	default:
		return nil, usageError("tracking_invalid", "tracking.yaml: a feature's prs must be a list", "Fix tracking.yaml; nothing was written")
	}
}

func prNodeURL(pr *yaml.Node) string { return scalarValue(pr, "url") }

func prNodeStack(pr *yaml.Node) int {
	stack, _, _ := prNodeStackInfo(pr)
	return stack
}

// prNodeStackInfo decodes a PR node's stack key, distinguishing an
// explicit stack: 0 (independent) from a missing/invalid stack.
// valid reports a parseable non-negative value; independent is true
// only for an explicit parseable 0.
func prNodeStackInfo(pr *yaml.Node) (stack int, independent bool, valid bool) {
	n := store.MappingGet(pr, "stack")
	if n == nil {
		return 0, false, false
	}
	v, err := strconv.Atoi(n.Value)
	if err != nil || v < 0 {
		return 0, false, false
	}
	if v == 0 {
		return 0, true, true
	}
	return v, false, true
}

func setPRStack(pr *yaml.Node, stack int) {
	store.MappingSet(pr, "stack", store.IntNode(int64(stack)))
}

// findPRNode locates a PR entry mapping by (canonical) URL, returning
// its feature mapping and the entry itself.
func findPRNode(doc *yaml.Node, canonicalURL string) (feature *yaml.Node, pr *yaml.Node, err error) {
	seq, err := featuresSeq(doc)
	if err != nil {
		return nil, nil, err
	}
	for _, f := range seq.Content {
		if f.Kind != yaml.MappingNode {
			continue
		}
		prs := store.MappingGet(f, "prs")
		if prs == nil || prs.Kind != yaml.SequenceNode {
			continue
		}
		for _, item := range prs.Content {
			if _, _, canon, perr := ParsePRURL(prNodeURL(item)); perr == nil && canon == canonicalURL {
				return f, item, nil
			}
			if prNodeURL(item) == canonicalURL {
				return f, item, nil
			}
		}
	}
	return nil, nil, nil
}

type groupEntry struct {
	node        *yaml.Node
	seqIndex    int // index within the feature's prs sequence
	stack       int // positive stack, or 0 when independent/missing/invalid
	independent bool
	stackValid  bool // parseable non-negative stack key present
	originalURL string
}

// groupEntries returns the feature's PR entries belonging to repo
// (URL-derived), in sequence order.
func groupEntries(feature *yaml.Node, repo string) ([]groupEntry, error) {
	prs, err := featurePRSeq(feature, false)
	if err != nil {
		return nil, err
	}
	var out []groupEntry
	for i, item := range prs.Content {
		if item.Kind != yaml.MappingNode {
			continue
		}
		r, _, _, perr := ParsePRURL(prNodeURL(item))
		if perr != nil || r != repo {
			continue
		}
		stack, independent, valid := prNodeStackInfo(item)
		out = append(out, groupEntry{node: item, seqIndex: i, stack: stack, independent: independent, stackValid: valid, originalURL: prNodeURL(item)})
	}
	return out, nil
}

// numberedGroupEntries returns the group's non-independent entries
// ordered for numbering: valid positive stacks ascending, then
// missing/invalid stacks in sequence order (matching the store
// completer's fixStacks).
func numberedGroupEntries(entries []groupEntry) []groupEntry {
	var out []groupEntry
	for _, e := range entries {
		if !e.independent {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		aMissing := !a.stackValid || a.stack == 0
		bMissing := !b.stackValid || b.stack == 0
		switch {
		case aMissing && bMissing:
			return a.seqIndex < b.seqIndex
		case aMissing:
			return false
		case bMissing:
			return true
		default:
			return a.stack < b.stack
		}
	})
	return out
}

// renumberGroup assigns contiguous stacks 1..N to repo's numbered
// (non-independent) entries in feature, ordered by their current
// stack (SPEC section 4.2). Independent entries (explicit stack: 0)
// are excluded and left at 0. Sequence order in the file is left
// alone.
func renumberGroup(feature *yaml.Node, repo string) error {
	entries, err := groupEntries(feature, repo)
	if err != nil {
		return err
	}
	for i, e := range numberedGroupEntries(entries) {
		setPRStack(e.node, i+1)
	}
	return nil
}

// maxStackForRepo is the largest stack among repo's entries (0 when
// the group is empty).
func maxStackForRepo(feature *yaml.Node, repo string) (int, error) {
	entries, err := groupEntries(feature, repo)
	if err != nil {
		return 0, err
	}
	max := 0
	for _, e := range entries {
		if e.stack > max {
			max = e.stack
		}
	}
	return max, nil
}

// trackingMapping builds a mapping from a registry spec: Active fields
// in spec order, caller value else spec Default. Commented fields are
// added by store.CompleteTracking on save, never here, so the key list
// lives in exactly one place (internal/store/schema.go).
func trackingMapping(fields []store.TrackingField, values map[string]*yaml.Node) *yaml.Node {
	node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	for _, f := range fields {
		if f.Mode != store.FieldActive {
			continue
		}
		v := values[f.Key]
		if v == nil && f.Default != nil {
			v = f.Default()
		}
		if v == nil {
			continue
		}
		node.Content = append(node.Content, store.StringNode(f.Key), v)
	}
	return node
}

func newPRNode(canonicalURL string, stack int) *yaml.Node {
	return trackingMapping(store.TrackingPRFields, map[string]*yaml.Node{
		"url":   store.StringNode(canonicalURL),
		"stack": store.IntNode(int64(stack)),
	})
}

// appendPRNodeAt appends a fresh PR entry at an explicit stack
// (0 = independent, or max+1 for the next numbered position).
func appendPRNodeAt(feature *yaml.Node, canonicalURL string, stack int) (*yaml.Node, error) {
	prs, err := featurePRSeq(feature, true)
	if err != nil {
		return nil, err
	}
	node := newPRNode(canonicalURL, stack)
	unflow(prs)
	prs.Content = append(prs.Content, node)
	return node, nil
}

// appendPRNodeInOrder appends a fresh PR entry and renumbers it plus
// base (the group's numbered entries, optionally with one extra
// entry already appended by the caller semantics — e.g. a promoted
// independent sibling) contiguously 1..N, with the new entry
// inserted at insertIdx (0-based) in that order. Nodes are reordered
// among the entries' existing sequence slots (the new entry takes
// the append slot at the end); entries not in base keep their slots
// and stacks (independent entries stay 0).
func appendPRNodeInOrder(feature *yaml.Node, canonicalURL string, base []groupEntry, insertIdx int) (*yaml.Node, error) {
	prs, err := featurePRSeq(feature, true)
	if err != nil {
		return nil, err
	}
	node := newPRNode(canonicalURL, 0)
	unflow(prs)
	prs.Content = append(prs.Content, node)
	newEntry := groupEntry{node: node, seqIndex: len(prs.Content) - 1, originalURL: canonicalURL}
	ordered := make([]groupEntry, 0, len(base)+1)
	ordered = append(ordered, base[:insertIdx]...)
	ordered = append(ordered, newEntry)
	ordered = append(ordered, base[insertIdx:]...)
	slots := make([]int, 0, len(ordered))
	for _, e := range ordered {
		slots = append(slots, e.seqIndex)
	}
	sort.Ints(slots)
	for i, e := range ordered {
		prs.Content[slots[i]] = e.node
		setPRStack(e.node, i+1)
	}
	return node, nil
}

// insertPRNodeAtPosition appends a fresh PR entry at a 1-based
// position among repo's numbered entries in feature, renumbering
// the numbered group contiguously (independent entries untouched).
func insertPRNodeAtPosition(feature *yaml.Node, canonicalURL string, repo string, position int) (*yaml.Node, error) {
	entries, err := groupEntries(feature, repo)
	if err != nil {
		return nil, err
	}
	numbered := numberedGroupEntries(entries)
	if position < 1 || position > len(numbered)+1 {
		return nil, usageError("invalid_stack_position",
			fmt.Sprintf("stack position %d out of range 1..%d for %s", position, len(numbered)+1, repo),
			"Positions are 1-based among the numbered PRs in the feature+repo group")
	}
	return appendPRNodeInOrder(feature, canonicalURL, numbered, position-1)
}

// removePRNode splices node out of feature's prs sequence.
func removePRNode(feature *yaml.Node, node *yaml.Node) error {
	prs, err := featurePRSeq(feature, false)
	if err != nil {
		return err
	}
	for i, item := range prs.Content {
		if item == node {
			prs.Content = append(prs.Content[:i], prs.Content[i+1:]...)
			return nil
		}
	}
	return fmt.Errorf("tracking.yaml: PR entry not found in its feature (nothing was written)")
}

func newFeatureNode(name string) *yaml.Node {
	return trackingMapping(store.TrackingFeatureFields, map[string]*yaml.Node{
		"name": store.StringNode(name),
	})
}
