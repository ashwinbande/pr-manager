package store

import (
	"errors"

	"gopkg.in/yaml.v3"
)

// errRemoveNoop aborts the mutation without writing anything: the
// entry no longer matches the removal precondition (absent URL,
// moved to another feature, on_merged no longer remove, or the
// feature was archived since the poll). Nothing is saved, so an
// absent candidate never rewrites/completes the whole file.
var errRemoveNoop = errors.New("merged-remove: entry no longer matches precondition")

// RemoveTrackedPR deletes the tracked PR entry with exactly url
// from the named feature in tracking.yaml (lock + atomic write via
// MutateTracking) and renumbers its feature's stacks. Inside the
// mutation it re-checks the poll-time precondition against the
// freshest content — same feature name, effective on_merged still
// remove, feature not archived — so an owner edit made while hooks
// ran (set-on-merged keep, archive, move-feature, untrack+retrack
// elsewhere) wins over the daemon's stale candidate. It reports
// whether an entry was removed; a precondition miss is a no-op
// success with nothing written. Unlike core.UntrackPR it does no
// URL canonicalisation or confirmation: callers pass a URL and
// feature already read from tracking.yaml.
func (s *Store) RemoveTrackedPR(url, featureName string) (bool, error) {
	removed := false
	err := s.MutateTracking(func(doc *yaml.Node) error {
		root, err := DocumentRootMapping(doc)
		if err != nil {
			return err
		}
		features := MappingGet(root, "features")
		if features == nil || features.Kind != yaml.SequenceNode {
			return errRemoveNoop
		}
		for _, feature := range features.Content {
			if feature.Kind != yaml.MappingNode {
				continue
			}
			if scalarString(MappingGet(feature, "name")) != featureName {
				continue
			}
			// Feature identity matches: precondition must still hold.
			if archNode := MappingGet(feature, "archived"); archNode != nil && archNode.Tag == "!!bool" &&
				(archNode.Value == "true" || archNode.Value == "yes" || archNode.Value == "True" || archNode.Value == "TRUE") {
				return errRemoveNoop
			}
			if EffectiveOnMerged(scalarString(MappingGet(feature, "on_merged"))) != OnMergedRemove {
				return errRemoveNoop
			}
			prs := MappingGet(feature, "prs")
			if prs == nil || prs.Kind != yaml.SequenceNode {
				return errRemoveNoop
			}
			for i, pr := range prs.Content {
				if pr.Kind != yaml.MappingNode {
					continue
				}
				if scalarString(MappingGet(pr, "url")) != url {
					continue
				}
				prs.Content = append(prs.Content[:i], prs.Content[i+1:]...)
				fixStacks(prs)
				removed = true
				return nil
			}
			return errRemoveNoop
		}
		return errRemoveNoop
	})
	if errors.Is(err, errRemoveNoop) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return removed, nil
}
