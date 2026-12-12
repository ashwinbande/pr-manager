package store

import (
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// trackingRepoGroup derives the grouping repo (owner/repo) from a PR
// URL for stack renumbering, using the same strict canonical parse as
// core (https://github.com/<owner>/<repo>/pull/<number>). URLs that do
// not parse group by their raw string, so completer renumbering never
// merges a group core would treat as invalid.
func trackingRepoGroup(url string) string {
	rest, ok := strings.CutPrefix(url, "https://github.com/")
	if !ok {
		return "\x00raw:" + url
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 4 || parts[0] == "" || parts[1] == "" || parts[2] != "pull" {
		return "\x00raw:" + url
	}
	for _, r := range parts[3] {
		if r < '0' || r > '9' {
			return "\x00raw:" + url
		}
	}
	if parts[3] == "" {
		return "\x00raw:" + url
	}
	return parts[0] + "/" + parts[1]
}

// fixStacks renumbers one feature's prs sequence contiguous 1..N per
// repo group. Entries with a valid positive stack keep stack order;
// entries with a missing/invalid stack sort after them in sequence
// order. An explicit stack: 0 means independent: it is excluded from
// renumbering (kept at 0, normalized) and never takes a position.
// Missing/invalid still renumbers to 1..N, so pre-existing tracked
// PRs do not silently become independent on upgrade.
func fixStacks(prs *yaml.Node) {
	type entry struct {
		node        *yaml.Node
		stack       int // positive stack; 0 when independent or missing/invalid
		independent bool
		seq         int
	}
	groups := map[string][]entry{}
	var order []string
	for i, pr := range prs.Content {
		repo := trackingRepoGroup(scalarString(MappingGet(pr, "url")))
		if _, ok := groups[repo]; !ok {
			order = append(order, repo)
		}
		e := entry{node: pr, seq: i}
		if sn := MappingGet(pr, "stack"); sn != nil {
			if v, err := strconv.Atoi(sn.Value); err == nil {
				switch {
				case v == 0:
					e.independent = true
				case v > 0:
					e.stack = v
				}
			}
		}
		groups[repo] = append(groups[repo], e)
	}
	for _, repo := range order {
		var numbered []entry
		for _, e := range groups[repo] {
			if e.independent {
				MappingSet(e.node, "stack", IntNode(0))
				continue
			}
			numbered = append(numbered, e)
		}
		sort.SliceStable(numbered, func(a, b int) bool {
			ea, eb := numbered[a], numbered[b]
			if ea.stack == 0 && eb.stack == 0 {
				return ea.seq < eb.seq
			}
			if ea.stack == 0 {
				return false // missing sorts last
			}
			if eb.stack == 0 {
				return true
			}
			return ea.stack < eb.stack
		})
		for i, e := range numbered {
			MappingSet(e.node, "stack", IntNode(int64(i+1)))
		}
	}
}
