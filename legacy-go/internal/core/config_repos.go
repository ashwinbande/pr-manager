package core

import (
	"errors"
	"fmt"
	"io/fs"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

// ensureReposInConfig appends any repo in repos that is absent from
// config.yaml's repos list (SPEC section 4.1: a PR whose repo is not
// predefined is still trackable; on add the tool appends the repo with
// require_ci defaulting to true, reported as a warning). The edit goes
// through the YAML node tree so owner comments survive. A missing
// config.yaml is created minimal (config_version + repos) so the
// agent sequence works in a bare config dir; see Task 6 notes.
//
// Callers must validate everything else first: this writes config
// before the tracking write, so a later tracking failure can leave a
// (harmless, predefined) repo behind. Tracking is never touched here.
func (s *Service) ensureReposInConfig(repos []string) (added []string, warnings []string, err error) {
	want := []string{}
	seenWant := map[string]bool{}
	for _, r := range repos {
		if r != "" && !seenWant[r] {
			seenWant[r] = true
			want = append(want, r)
		}
	}
	if len(want) == 0 {
		return nil, nil, nil
	}

	loaded, err := s.Store.LoadConfig()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			nf := store.NewNodeFile(s.Store.ConfigPath())
			root, rerr := nf.RootMapping()
			if rerr != nil {
				return nil, nil, rerr
			}
			store.MappingSet(root, "config_version", store.IntNode(1))
			seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			for _, r := range want {
				seq.Content = append(seq.Content, newRepoNode(r))
				added = append(added, r)
			}
			store.MappingSet(root, "repos", seq)
			if err := s.Store.SaveConfig(nf); err != nil {
				return nil, nil, err
			}
			return added, repoWarnings(added), nil
		}
		return nil, nil, err
	}

	// Pre-check against the decoded view so the common no-op case
	// writes nothing at all.
	cfg, err := store.DecodeConfig(loaded)
	if err != nil {
		return nil, nil, err
	}
	existing := map[string]bool{}
	for _, rc := range cfg.Repos {
		existing[rc.Name] = true
	}
	missing := []string{}
	for _, r := range want {
		if !existing[r] {
			missing = append(missing, r)
		}
	}
	if len(missing) == 0 {
		return nil, nil, nil
	}

	added = []string{}
	mutate := func(doc *yaml.Node) error {
		root, err := store.DocumentRootMapping(doc)
		if err != nil {
			return err
		}
		// Fresh decode inside the lock: a repo added by a racing
		// writer between pre-check and here counts as present.
		var fresh store.Config
		if err := doc.Decode(&fresh); err != nil {
			return usageError("config_invalid", fmt.Sprintf("config.yaml: %v", err), "Fix config.yaml; nothing was written")
		}
		present := map[string]bool{}
		for _, rc := range fresh.Repos {
			present[rc.Name] = true
		}
		reposNode := store.MappingGet(root, "repos")
		switch {
		case reposNode == nil || isNullNode(reposNode):
			reposNode = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			store.MappingSet(root, "repos", reposNode)
		case reposNode.Kind != yaml.SequenceNode:
			return usageError("config_invalid", "config.yaml: repos must be a list", "Fix config.yaml; nothing was written")
		}
		added = added[:0]
		unflow(reposNode)
		for _, r := range want {
			if !present[r] {
				reposNode.Content = append(reposNode.Content, newRepoNode(r))
				added = append(added, r)
			}
		}
		return nil
	}
	if err := s.Store.UpdateConfig(loaded, mutate); err != nil {
		return nil, nil, err
	}
	return added, repoWarnings(added), nil
}

func newRepoNode(repo string) *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
		store.StringNode("name"), store.StringNode(repo),
		store.StringNode("require_ci"), store.BoolNode(true),
	}}
}

func repoWarnings(added []string) []string {
	if len(added) == 0 {
		return nil
	}
	out := make([]string, 0, len(added))
	for _, r := range added {
		out = append(out, fmt.Sprintf("repo %s added to config.yaml (require_ci: true)", r))
	}
	return out
}
