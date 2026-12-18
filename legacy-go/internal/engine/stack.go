package engine

import "sort"

// Sibling is one stack sibling's identity for blocking purposes:
// its PR number, its position within the feature+repo, and its
// GitHub state ("OPEN" | "CLOSED" | "MERGED"). A draft sibling
// has state OPEN and so blocks, exactly as SPEC section 2 says.
type Sibling struct {
	Number   int
	Position int
	State    string
}

// StackResult is the stack-blocked derivation for one position.
type StackResult struct {
	Blocked bool
	// BlockedBy is the lowest (numerically smallest) blocking PR
	// number, or 0 when not blocked (SPEC section 7.1 badge).
	BlockedBy int
	// LowestPositionBlocker is the PR number of the blocking
	// sibling closest to the base (smallest position, ties broken
	// by smallest number), or 0 when not blocked.
	LowestPositionBlocker int
	// BlockingPRs lists every blocking PR number, sorted ascending.
	BlockingPRs []int
}

// AnalyzeStack reports whether the PR at `position` is
// stack-blocked: any sibling with a lower position whose state is
// OPEN blocks (SPEC section 2). Merged and closed-unmerged
// siblings never block, and neither do states other than OPEN
// (e.g. an unknown state for a sibling with no snapshot yet).
//
// Position 0 means independent: a PR at position 0 is never blocked,
// and a sibling at position 0 never blocks. (The poll's synthetic
// untracked-blocker sibling uses position -1, below every real
// position, so it still blocks positive positions.)
func AnalyzeStack(position int, siblings []Sibling) StackResult {
	res := StackResult{BlockingPRs: []int{}}
	if position <= 0 {
		return res
	}
	bestPos := 0
	seenPos := false
	for _, sib := range siblings {
		if sib.Position == 0 || sib.Position >= position || sib.State != "OPEN" {
			continue
		}
		res.BlockingPRs = append(res.BlockingPRs, sib.Number)
		if !seenPos || sib.Position < bestPos ||
			(sib.Position == bestPos && sib.Number < res.LowestPositionBlocker) {
			bestPos = sib.Position
			seenPos = true
			res.LowestPositionBlocker = sib.Number
		}
	}
	if len(res.BlockingPRs) == 0 {
		return res
	}
	sort.Ints(res.BlockingPRs)
	res.Blocked = true
	res.BlockedBy = res.BlockingPRs[0]
	return res
}
