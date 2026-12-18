package poll

import (
	"pr-manager/internal/engine"
	"pr-manager/internal/github"
	"pr-manager/internal/store"
	"time"

	"gopkg.in/yaml.v3"
)

// pruneScheduleStates returns the subset of states keyed by names
// present in current (this poll's tracking schedules for the same
// entry), and whether anything was dropped. The result is a fresh
// map (nil when empty, so a fully pruned entry emits no schedules
// key): the prior state's map is never mutated. D2 only prunes;
// D3 owns baseline creation and cron/tz/unarchive resets.
func pruneScheduleStates(states map[string]store.ScheduleState, current map[string]store.ScheduleConfig) (map[string]store.ScheduleState, bool) {
	if len(states) == 0 {
		return states, false
	}
	pruned := make(map[string]store.ScheduleState, len(states))
	for name, state := range states {
		if _, ok := current[name]; ok {
			pruned[name] = state
		}
	}
	if len(pruned) == len(states) {
		return states, false
	}
	if len(pruned) == 0 {
		return nil, true
	}
	return pruned, true
}

// repoRequireCI resolves a repo's require_ci from config (absent
// repo or absent key defaults to true, SPEC 4.1).
func repoRequireCI(cfg store.Config, repo string) bool {
	for _, rc := range cfg.Repos {
		if rc.Name == repo {
			return rc.RequireCIValue()
		}
	}
	return true
}

// stackSiblings builds the engine.Sibling list for one feature+repo
// group from a state map (prior.PRs for the before picture, next.PRs
// for the after picture): positions come from the current tracking
// entries, states from the snapshots in `states` ("" when a sibling
// has no usable snapshot, which never blocks).
//
// syntheticBlocker, when non-zero and not already a member of the
// group, is added as a synthetic lowest-position OPEN sibling. The
// poll passes the prior entry's persisted StackBlockedBy here: if
// the blocker was untracked or moved to another feature since the
// last poll it no longer appears in tracking, but it *was* the
// blocker last poll, and stack_unblocked/ready must still see that.
func stackSiblings(feature store.TrackingFeature, repo string, states map[string]store.StatePR, syntheticBlocker int) []engine.Sibling {
	siblings := []engine.Sibling{}
	seen := map[int]bool{}
	for _, tracked := range feature.PRs {
		sRepo, number, err := ParsePRURL(tracked.URL)
		if err != nil || sRepo != repo {
			continue
		}
		state := ""
		if entry, ok := states[tracked.URL]; ok {
			if s, _, handled := snapshotLite(entry.Snapshot); handled {
				state = s
			} else if pr, decodable := SnapshotPR(entry.Snapshot); decodable {
				state = pr.State
			}
		}
		siblings = append(siblings, engine.Sibling{
			Number:   number,
			Position: tracked.Stack,
			State:    state,
		})
		seen[number] = true
	}
	if syntheticBlocker != 0 && !seen[syntheticBlocker] {
		// Position -1: below every real position (0 = independent
		// and never blocks; see engine.AnalyzeStack).
		siblings = append(siblings, engine.Sibling{
			Number:   syntheticBlocker,
			Position: -1,
			State:    "OPEN",
		})
	}
	return siblings
}

func (p *Poller) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func isTerminalState(state string) bool {
	return state == "MERGED" || state == "CLOSED"
}

// priorSnapshotState extracts the GitHub state from a stored snapshot.
// has is false when there is no usable snapshot (nil, undecodable, or
// no state recorded), which the fetch rule treats as "no snapshot yet".
func priorSnapshotState(snapshot any) (state string, has bool) {
	if state, _, handled := snapshotLite(snapshot); handled {
		return state, state != ""
	}
	pr, ok := SnapshotPR(snapshot)
	if !ok {
		return "", false
	}
	return pr.State, true
}

// snapshotLite extracts the scalar fields the poll hot paths need
// (state, isDraft) from a stored snapshot without SnapshotPR's YAML
// marshal/unmarshal round-trip. stackSiblings alone decoded every
// sibling snapshot for every fetched PR (O(PRs^2) round-trips,
// ~120 MB of transient allocation per poll at 54 PRs). handled is
// false for snapshot forms not recognised here (nil, unexpected map
// or scalar shapes); callers then fall back to SnapshotPR, keeping
// its semantics for odd inputs. For recognised forms the result
// matches SnapshotPR: state is "" exactly when SnapshotPR would
// report undecodable.
func snapshotLite(snapshot any) (state string, isDraft bool, handled bool) {
	switch snap := snapshot.(type) {
	case github.PR:
		return snap.State, snap.IsDraft, true
	case *github.PR:
		if snap == nil {
			return "", false, true
		}
		return snap.State, snap.IsDraft, true
	case map[string]any:
		if v, present := snap["state"]; present {
			s, isStr := v.(string)
			if !isStr {
				return "", false, false
			}
			state = s
		}
		if v, present := snap["isDraft"]; present {
			b, isBool := v.(bool)
			if !isBool {
				return "", false, false
			}
			isDraft = b
		}
		return state, isDraft, true
	}
	return "", false, false
}

// SnapshotPR decodes a stored state.yaml snapshot (a github.PR value
// in memory, or the map yaml decoding produced from disk) back into a
// github.PR. ok is false when snapshot carries no usable PR (nil, or
// a PR with no state). Exported for the daemon/event layers (Tasks 8
// and 10) that compare previous vs. freshly fetched snapshots.
func SnapshotPR(snapshot any) (github.PR, bool) {
	if snapshot == nil {
		return github.PR{}, false
	}
	switch snap := snapshot.(type) {
	case github.PR:
		return snap, snap.State != ""
	case *github.PR:
		if snap == nil {
			return github.PR{}, false
		}
		return *snap, snap.State != ""
	}
	data, err := yaml.Marshal(snapshot)
	if err != nil {
		return github.PR{}, false
	}
	var pr github.PR
	if err := yaml.Unmarshal(data, &pr); err != nil {
		return github.PR{}, false
	}
	return pr, pr.State != ""
}
