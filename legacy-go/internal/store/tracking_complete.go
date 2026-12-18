package store

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// CompleteTracking makes a tracking.yaml document complete per the
// field registry: every feature/PR entry carries every spec key, active
// or commented out. It runs on every tracking save (UpdateTracking /
// SaveTracking), so hand-added entries and hand-deleted keys are
// completed the next time the tool writes the file:
//
//   - Active fields with a Default are (re)created.
//   - Commented fields with no value become commented template lines.
//   - Null-valued optional fields become commented template lines.
//   - Stacks are renumbered contiguous 1..N per feature+repo; a missing
//     stack sorts after valid stacks in its group.
//   - Pairs are reordered to spec order (unknown keys last, stable).
//
// Fields with no default and no caller value (feature name, PR url)
// cannot be invented: missing values are an error and nothing is
// written. Non-template user comments are preserved.
func CompleteTracking(doc *yaml.Node) error {
	root, err := DocumentRootMapping(doc)
	if err != nil {
		return fmt.Errorf("tracking.yaml: %w", err)
	}
	if err := completeMapping(root, TrackingRootFields, doc); err != nil {
		return err
	}
	features := MappingGet(root, "features")
	if features == nil {
		return nil
	}
	if features.Kind != yaml.SequenceNode {
		return fmt.Errorf("tracking.yaml: line %d: features must be a list", features.Line)
	}
	for i, item := range features.Content {
		if item.Kind != yaml.MappingNode {
			return fmt.Errorf("tracking.yaml: line %d: features[%d] must be a mapping", item.Line, i)
		}
		name := scalarString(MappingGet(item, "name"))
		if name == "" {
			return fmt.Errorf("tracking.yaml: line %d: features[%d] is missing name (nothing was written)", item.Line, i)
		}
		if prs := MappingGet(item, "prs"); prs != nil && isNullNodeVal(prs) {
			MappingSet(item, "prs", emptySeqLite())
		}
		if err := completeMapping(item, TrackingFeatureFields, features, root, doc); err != nil {
			return err
		}
		prs := MappingGet(item, "prs")
		if prs == nil {
			continue
		}
		if prs.Kind != yaml.SequenceNode {
			return fmt.Errorf("tracking.yaml: line %d: feature %q prs must be a list", prs.Line, name)
		}
		for j, pr := range prs.Content {
			if pr.Kind != yaml.MappingNode {
				return fmt.Errorf("tracking.yaml: line %d: feature %q prs[%d] must be a mapping", pr.Line, name, j)
			}
			if scalarString(MappingGet(pr, "url")) == "" {
				return fmt.Errorf("tracking.yaml: line %d: feature %q prs[%d] is missing url (nothing was written)", pr.Line, name, j)
			}
		}
		fixStacks(prs)
		for _, pr := range prs.Content {
			if err := completeMapping(pr, TrackingPRFields, prs, features, root, doc); err != nil {
				return err
			}
		}
	}
	return nil
}

func scalarString(n *yaml.Node) string {
	// Resolve aliases: an anchored scalar reused by alias
	// (`name: *nm`) reads as the anchor's value, not "".
	n = resolveNodeAlias(n)
	if n == nil || n.Kind != yaml.ScalarNode {
		return ""
	}
	return n.Value
}

func isNullNodeVal(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

// completeMapping fills defaults, drops null optionals, reorders pairs
// to spec order, strips prior template comment lines, and attaches
// commented lines for absent Commented fields. Present block fields
// recurse. Attachment: lines preceding a present key go to its
// HeadComment; trailing lines go to the last key's FootComment.
func completeMapping(mapping *yaml.Node, fields []TrackingField, extras ...*yaml.Node) error {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return nil
	}
	mapping.Style &^= yaml.FlowStyle

	// Duplicate keys would survive Node edits and fail decode on
	// reload; fail the save loudly instead.
	seen := map[string]bool{}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		k := mapping.Content[i].Value
		if seen[k] {
			return fmt.Errorf("tracking.yaml: line %d: duplicate key %q (nothing was written)", mapping.Content[i].Line, k)
		}
		seen[k] = true
	}

	// Defaults for absent active fields; null optional -> absent;
	// null active with default -> default.
	for _, f := range fields {
		v := MappingGet(mapping, f.Key)
		if v != nil && isNullNodeVal(v) {
			if f.Mode == FieldCommented {
				MappingDelete(mapping, f.Key)
				continue
			}
			if f.Default != nil {
				MappingSet(mapping, f.Key, f.Default())
				continue
			}
		}
		if v == nil && f.Mode == FieldActive && f.Default != nil {
			MappingSet(mapping, f.Key, f.Default())
		}
	}

	// Dynamic-map fields (vars/hooks/schedules) are opaque: never
	// recurse, reorder, strip comments, or delete pairs inside.
	// Only: an empty block deletes the key (template returns below,
	// same rule as empty reminder:), and duplicate literal keys at
	// the top level (var keys / schedule names / hook event keys)
	// fail the save with nothing written.
	for _, f := range fields {
		if !f.Dynamic {
			continue
		}
		v := MappingGet(mapping, f.Key)
		if v == nil || isNullNodeVal(v) {
			continue
		}
		// An alias value (vars: *shared) checks against its target
		// for kind/length/duplicates only; the alias node itself
		// stays untouched in the tree.
		target := v
		for target.Kind == yaml.AliasNode && target.Alias != nil {
			target = target.Alias
		}
		if f.Seq {
			// Sequence-valued dynamic block (actions:, issue #26):
			// empty deletes the key; item semantics (duplicate
			// names are values, not keys) are validation's, never
			// a failed save.
			if target.Kind != yaml.SequenceNode {
				return fmt.Errorf("tracking.yaml: line %d: %q must be a list (nothing was written)", v.Line, f.Key)
			}
			if len(target.Content) == 0 {
				MappingDelete(mapping, f.Key)
			}
			continue
		}
		if target.Kind != yaml.MappingNode {
			return fmt.Errorf("tracking.yaml: line %d: %q must be a mapping (nothing was written)", v.Line, f.Key)
		}
		if len(target.Content) == 0 {
			MappingDelete(mapping, f.Key)
			continue
		}
		seenDyn := map[string]bool{}
		for i := 0; i+1 < len(target.Content); i += 2 {
			k := target.Content[i].Value
			if seenDyn[k] {
				return fmt.Errorf("tracking.yaml: line %d: duplicate key %q in %q (nothing was written)", target.Content[i].Line, k, f.Key)
			}
			seenDyn[k] = true
		}
	}

	// Recurse into present nested blocks and sequences. A present
	// block mapping with no pairs (reminder: {}) is treated as absent:
	// comments cannot hang inside an empty flow mapping. Wrong-typed
	// block/sequence values fail the save.
	for _, f := range fields {
		if len(f.Children) == 0 {
			continue
		}
		v := MappingGet(mapping, f.Key)
		if v == nil || isNullNodeVal(v) {
			continue
		}
		if f.Seq {
			if v.Kind != yaml.SequenceNode {
				return fmt.Errorf("tracking.yaml: line %d: %q must be a list (nothing was written)", v.Line, f.Key)
			}
			v.Style &^= yaml.FlowStyle
			for _, item := range v.Content {
				if item.Kind == yaml.MappingNode {
					if err := completeMapping(item, f.Children); err != nil {
						return err
					}
				}
			}
			continue
		}
		if v.Kind != yaml.MappingNode {
			return fmt.Errorf("tracking.yaml: line %d: %q must be a mapping (nothing was written)", v.Line, f.Key)
		}
		if len(v.Content) == 0 {
			MappingDelete(mapping, f.Key)
			continue
		}
		if err := completeMapping(v, f.Children); err != nil {
			return err
		}
	}

	// Strip prior template comment lines across every comment holder
	// of this mapping (its own, key nodes', value nodes') — the parser
	// attaches stray comments to any of them. Rules per line "# k: …":
	//   - k is a direct field and absent: drop, remember first line.
	//   - k is a descendant of an absent block field: drop, remember.
	//   - line exactly matches a generated template line: drop (stale).
	//   - anything else (owner prose, other levels' keys): keep.
	presentKeys := map[string]bool{}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		presentKeys[mapping.Content[i].Value] = true
	}
	direct := map[string]bool{}
	absentBlockDescendants := map[string]bool{}
	for _, f := range fields {
		direct[f.Key] = true
		if len(f.Children) > 0 && !f.Seq && !presentKeys[f.Key] {
			flattenFieldKeys(f.Children, absentBlockDescendants)
		}
	}
	exact := map[string]bool{}
	for _, f := range fields {
		for _, l := range commentedLinesFor(f, map[string]string{}) {
			exact[l] = true
		}
	}
	drop := func(key, trimmed string) bool {
		switch {
		case direct[key] && !presentKeys[key]:
			return true
		case absentBlockDescendants[key]:
			return true
		case exact[trimmed]:
			return true
		}
		return false
	}
	user := map[string]string{}
	holders := []*yaml.Node{mapping}
	holders = append(holders, extras...)
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		holders = append(holders, mapping.Content[i], mapping.Content[i+1])
	}
	for _, h := range holders {
		for _, c := range []*string{&h.HeadComment, &h.FootComment} {
			*c = stripTemplateLines(*c, drop, user)
		}
	}

	// On reparse, this level's generated template lines trailing a
	// present dynamic block attach to nodes inside the (opaque)
	// subtree instead of to this mapping's holders, and would
	// duplicate on every save. Strip lines that exactly match a
	// generated template line for this level from dynamic values'
	// head/foot comments; owner comments (including lookalikes that
	// are not exact generated lines) stay untouched. Alias values
	// are not walked: their target may belong to another entry.
	dropExact := func(_, trimmed string) bool { return exact[trimmed] }
	for _, f := range fields {
		if !f.Dynamic {
			continue
		}
		v := MappingGet(mapping, f.Key)
		if v == nil || v.Kind == yaml.AliasNode {
			continue
		}
		stripExactTemplateLines(v, dropExact, map[*yaml.Node]bool{})
	}

	// Reorder pairs to spec order; unknown keys last, stable.
	index := map[string]int{}
	for i, f := range fields {
		index[f.Key] = i
	}
	type pair struct{ k, v *yaml.Node }
	var pairs []pair
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		pairs = append(pairs, pair{mapping.Content[i], mapping.Content[i+1]})
	}
	sort.SliceStable(pairs, func(a, b int) bool {
		ia, oka := index[pairs[a].k.Value]
		ib, okb := index[pairs[b].k.Value]
		if !oka {
			ia = len(fields)
		}
		if !okb {
			ib = len(fields)
		}
		return ia < ib
	})
	mapping.Content = mapping.Content[:0]
	for _, p := range pairs {
		mapping.Content = append(mapping.Content, p.k, p.v)
	}

	present := map[string]*yaml.Node{}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if _, ok := present[mapping.Content[i].Value]; !ok {
			present[mapping.Content[i].Value] = mapping.Content[i]
		}
	}

	var pending []string
	flushHead := func(keyNode *yaml.Node) {
		if len(pending) == 0 {
			return
		}
		var parts []string
		parts = append(parts, pending...)
		if keyNode.HeadComment != "" {
			parts = append(parts, keyNode.HeadComment)
		}
		keyNode.HeadComment = strings.Join(parts, "\n")
		pending = nil
	}
	for _, f := range fields {
		if kn, ok := present[f.Key]; ok {
			flushHead(kn)
			continue
		}
		// Absent Commented fields render commented. Absent Active
		// fields with no Default but an Example render a commented
		// placeholder instead of vanishing silently; caller-required
		// fields without Example (name, url) are validated by
		// CompleteTracking's level walks, stack by fixStacks.
		if f.Mode == FieldCommented || (f.Mode == FieldActive && f.Default == nil && f.Example != "") {
			pending = append(pending, commentedLinesFor(f, user)...)
		}
	}
	if len(pending) > 0 {
		if len(mapping.Content) >= 2 {
			lastKey := mapping.Content[len(mapping.Content)-2]
			parts := pending
			if lastKey.FootComment != "" {
				parts = append(parts, lastKey.FootComment)
			}
			lastKey.FootComment = strings.Join(parts, "\n")
		} else {
			parts := pending
			if mapping.HeadComment != "" {
				parts = append(parts, mapping.HeadComment)
			}
			mapping.HeadComment = strings.Join(parts, "\n")
		}
	}
	return nil
}
