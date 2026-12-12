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
	n := store.MappingGet(pr, "stack")
	if n == nil {
		return 0
	}
	v, err := strconv.Atoi(n.Value)
	if err != nil {
		return 0
	}
	return v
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
	stack       int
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
		out = append(out, groupEntry{node: item, seqIndex: i, stack: prNodeStack(item), originalURL: prNodeURL(item)})
	}
	return out, nil
}

// sortedGroupEntries orders a group by current stack, breaking ties
// (hand-edited duplicates/gaps) by sequence order.
func sortedGroupEntries(entries []groupEntry) []groupEntry {
	out := make([]groupEntry, len(entries))
	copy(out, entries)
	sort.SliceStable(out, func(i, j int) bool { return out[i].stack < out[j].stack })
	return out
}

// renumberGroup assigns contiguous stacks 1..N to repo's entries in
// feature, ordered by their current stack (SPEC section 4.2). Sequence
// order in the file is left alone.
func renumberGroup(feature *yaml.Node, repo string) error {
	entries, err := groupEntries(feature, repo)
	if err != nil {
		return err
	}
	for i, e := range sortedGroupEntries(entries) {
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

// appendPRNode appends a fresh PR entry for canonicalURL to feature at
// max+1 for its repo, returning the new node.
func appendPRNode(feature *yaml.Node, canonicalURL string) (*yaml.Node, error) {
	repo, _, _, err := ParsePRURL(canonicalURL)
	if err != nil {
		return nil, err
	}
	max, err := maxStackForRepo(feature, repo)
	if err != nil {
		return nil, err
	}
	prs, err := featurePRSeq(feature, true)
	if err != nil {
		return nil, err
	}
	node := newPRNode(canonicalURL, max+1)
	unflow(prs)
	prs.Content = append(prs.Content, node)
	return node, nil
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
