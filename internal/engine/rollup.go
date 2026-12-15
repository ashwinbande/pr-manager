package engine

// Rollups (SPEC section 7.4): per-status counts for a repo group
// or a whole feature, plus the worst open status. Merged and
// closed are neutral-terminal: they are counted but never worst.

// Rollup is the aggregate over a set of PRs.
type Rollup struct {
	// Counts holds every SPEC section 7.1 status (zero when absent).
	Counts map[Status]int
	// Worst is the worst non-terminal status present, by section
	// 7.1 precedence (earliest row wins: draft before conflict
	// before ci_failed and so on down to self_review, with
	// pending_team_ask just above it). It is "" when there are
	// no open PRs.
	Worst  Status
	Total  int // all PRs in the set
	Open   int // non-terminal PRs (statuses rows 3-12)
	Merged int
	Closed int
}

// Count returns the number of PRs with status s.
func (r Rollup) Count(s Status) int { return r.Counts[s] }

// FeatureRollup is a Rollup plus the feature-level Done
// derivation: a feature with >=1 PR and zero open PRs is Done.
type FeatureRollup struct {
	Rollup
	Done bool
}

// computeRollup aggregates derived PRs into a Rollup.
func computeRollup(derived []Derived) Rollup {
	statuses := make([]Status, 0, len(derived))
	for _, d := range derived {
		statuses = append(statuses, d.Status)
	}
	return ComputeRollupFromStatuses(statuses)
}

// ComputeRepoRollup aggregates one repo group's PRs.
func ComputeRepoRollup(derived []Derived) Rollup {
	return computeRollup(derived)
}

// ComputeFeatureRollup aggregates one feature's PRs across repos.
func ComputeFeatureRollup(derived []Derived) FeatureRollup {
	roll := computeRollup(derived)
	return FeatureRollup{
		Rollup: roll,
		Done:   roll.Total >= 1 && roll.Open == 0,
	}
}

// ComputeRollupFromStatuses aggregates statuses directly.
func ComputeRollupFromStatuses(statuses []Status) Rollup {
	roll := Rollup{Counts: zeroCounts()}
	worstRank := 0
	for _, s := range statuses {
		roll.Total++
		if _, ok := roll.Counts[s]; ok {
			roll.Counts[s]++
		}
		switch s {
		case StatusMerged:
			roll.Merged++
		case StatusClosed:
			roll.Closed++
		}
		if s.IsOpen() {
			roll.Open++
			if rank := s.Rank(); worstRank == 0 || rank < worstRank {
				worstRank = rank
				roll.Worst = s
			}
		}
	}
	return roll
}

// ComputeFeatureRollupFromStatuses aggregates statuses into a
// FeatureRollup (Done derivation included).
func ComputeFeatureRollupFromStatuses(statuses []Status) FeatureRollup {
	roll := ComputeRollupFromStatuses(statuses)
	return FeatureRollup{
		Rollup: roll,
		Done:   roll.Total >= 1 && roll.Open == 0,
	}
}

func zeroCounts() map[Status]int {
	counts := make(map[Status]int, len(allStatuses))
	for _, s := range allStatuses {
		counts[s] = 0
	}
	return counts
}
