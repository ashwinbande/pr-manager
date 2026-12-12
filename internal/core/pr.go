package core

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

// PR operations (SPEC sections 4.2, 10.2, 10.3, 10.6; Task 6).

// PRRef addresses one tracked PR (SPEC section 10.3). Raw is the
// positional PRREF argument; Repo is the --repo flag value used with a
// bare <number> reference.
type PRRef struct {
	Raw  string
	Repo string
}

// ResolvedPR is a PRRef resolved against tracking (never live GitHub).
type ResolvedPR struct {
	Feature string
	PR      PR
}

func candidatePR(feature string, tracked store.TrackedPR) string {
	repo, number, _, err := ParsePRURL(tracked.URL)
	if err == nil && repo != "" {
		return fmt.Sprintf("%s#%d (feature %q)", repo, number, feature)
	}
	return fmt.Sprintf("%s (feature %q)", tracked.URL, feature)
}

func allCandidates(tr store.Tracking) []string {
	out := []string{}
	for _, f := range tr.Features {
		for _, pr := range f.PRs {
			out = append(out, candidatePR(f.Name, pr))
		}
	}
	return out
}

func repoCandidates(tr store.Tracking, repo string) []string {
	out := []string{}
	for _, f := range tr.Features {
		for _, pr := range f.PRs {
			if r, _, _, err := ParsePRURL(pr.URL); err == nil && r == repo {
				out = append(out, candidatePR(f.Name, pr))
			}
		}
	}
	return out
}

type prMatch struct {
	feature string
	tracked store.TrackedPR
}

func collectMatches(tr store.Tracking, match func(repo string, number int, canonical string) bool) []prMatch {
	var out []prMatch
	for _, f := range tr.Features {
		for _, pr := range f.PRs {
			repo, number, canonical, err := ParsePRURL(pr.URL)
			if err != nil {
				continue
			}
			if match(repo, number, canonical) {
				out = append(out, prMatch{feature: f.Name, tracked: pr})
			}
		}
	}
	return out
}

func matchesToError(raw string, matches []prMatch, knownRepo string, tr store.Tracking) (ResolvedPR, error) {
	switch len(matches) {
	case 1:
		m := matches[0]
		return ResolvedPR{Feature: m.feature, PR: prView(m.feature, m.tracked)}, nil
	case 0:
		candidates := allCandidates(tr)
		if knownRepo != "" {
			if rc := repoCandidates(tr, knownRepo); len(rc) > 0 {
				candidates = rc
			}
		}
		msg := fmt.Sprintf("no tracked PR matches %q", raw)
		if len(candidates) > 0 {
			msg += fmt.Sprintf("; candidates: %s", strings.Join(candidates, ", "))
		} else {
			msg += "; no PRs are tracked yet"
		}
		return ResolvedPR{}, usageError("pr_not_found", msg, "Track it first with 'pr-manager pr add <url> --feature <name>' or check 'pr-manager feature list'")
	default:
		parts := make([]string, 0, len(matches))
		for _, m := range matches {
			parts = append(parts, candidatePR(m.feature, m.tracked))
		}
		sort.Strings(parts)
		return ResolvedPR{}, usageError("ambiguous_prref",
			fmt.Sprintf("PRREF %q is ambiguous; candidates: %s", raw, strings.Join(parts, ", ")),
			"Disambiguate with a full URL or owner/repo#number")
	}
}

// ResolvePRRef resolves ref against a decoded tracking view (SPEC
// section 10.3, in order): full PR URL; <number> with --repo
// <owner/repo>; <owner/repo>#<number>. A bare number without --repo
// is rejected (with any matching candidates named), as is any other
// shape. Ambiguous or unknown references exit 2 with the candidate
// list in the message.
func ResolvePRRef(tr store.Tracking, ref PRRef) (ResolvedPR, error) {
	raw := strings.TrimSpace(ref.Raw)
	repoFlag := strings.TrimSpace(ref.Repo)
	if raw == "" {
		return ResolvedPR{}, usageError("invalid_prref", "empty PR reference", "Use a full URL, owner/repo#number, or a number with --repo owner/repo")
	}

	// Full URL.
	if strings.Contains(raw, "://") {
		repo, _, canonical, err := ParsePRURL(raw)
		if err != nil {
			return ResolvedPR{}, usageError("invalid_prref", err.Error(), "URLs must look like https://github.com/<owner>/<repo>/pull/<number>")
		}
		if repoFlag != "" && repoFlag != repo {
			return ResolvedPR{}, usageError("invalid_prref", fmt.Sprintf("PRREF %q is for repo %s but --repo %s was given", raw, repo, repoFlag), "")
		}
		matches := collectMatches(tr, func(_ string, _ int, canon string) bool { return canon == canonical })
		return matchesToError(raw, matches, repo, tr)
	}

	// owner/repo#number.
	if strings.Count(raw, "#") == 1 {
		idx := strings.Index(raw, "#")
		left, numStr := raw[:idx], raw[idx+1:]
		if !ValidRepoName(left) {
			return ResolvedPR{}, usageError("invalid_prref", fmt.Sprintf("invalid PR reference %q: want <owner>/<repo>#<number>", raw), "Example: delightiq/diq-backend#7002")
		}
		n, err := strconv.Atoi(numStr)
		if err != nil || n <= 0 {
			return ResolvedPR{}, usageError("invalid_prref", fmt.Sprintf("invalid PR reference %q: %q is not a positive PR number", raw, numStr), "")
		}
		if repoFlag != "" && repoFlag != left {
			return ResolvedPR{}, usageError("invalid_prref", fmt.Sprintf("PRREF %q is for repo %s but --repo %s was given", raw, left, repoFlag), "")
		}
		matches := collectMatches(tr, func(repo string, number int, _ string) bool {
			return repo == left && number == n
		})
		return matchesToError(raw, matches, left, tr)
	}
	if strings.Contains(raw, "#") {
		return ResolvedPR{}, usageError("invalid_prref", fmt.Sprintf("invalid PR reference %q", raw), "Use a full URL, owner/repo#number, or a number with --repo owner/repo")
	}

	// Bare number (requires --repo).
	if isAllDigits(raw) {
		n, _ := strconv.Atoi(raw)
		if n <= 0 {
			return ResolvedPR{}, usageError("invalid_prref", fmt.Sprintf("invalid PR reference %q: not a positive PR number", raw), "")
		}
		if repoFlag == "" {
			matches := collectMatches(tr, func(_ string, number int, _ string) bool { return number == n })
			msg := fmt.Sprintf("PRREF %q is a bare PR number and needs --repo <owner>/<repo>", raw)
			if len(matches) > 0 {
				parts := make([]string, 0, len(matches))
				for _, m := range matches {
					parts = append(parts, candidatePR(m.feature, m.tracked))
				}
				sort.Strings(parts)
				msg += fmt.Sprintf("; candidates: %s", strings.Join(parts, ", "))
			}
			return ResolvedPR{}, usageError("invalid_prref", msg, "Pass --repo <owner>/<repo> with the number, or use owner/repo#number / a full URL")
		}
		if !ValidRepoName(repoFlag) {
			return ResolvedPR{}, usageError("invalid_prref", fmt.Sprintf("invalid --repo %q: want <owner>/<repo>", repoFlag), "")
		}
		matches := collectMatches(tr, func(repo string, number int, _ string) bool {
			return repo == repoFlag && number == n
		})
		return matchesToError(raw, matches, repoFlag, tr)
	}

	return ResolvedPR{}, usageError("invalid_prref",
		fmt.Sprintf("invalid PR reference %q", raw),
		"Use a full URL, owner/repo#number, or a number with --repo <owner>/<repo>")
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// Resolve loads tracking and resolves ref (used by the CLI to peek
// before confirmation prompts, and by tests).
func (s *Service) Resolve(ref PRRef) (ResolvedPR, error) {
	if err := s.requireStore(); err != nil {
		return ResolvedPR{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return ResolvedPR{}, err
	}
	return ResolvePRRef(tr, ref)
}

// classifyAddURLs is the --var-aware add validation (ticket A8):
// every URL must parse and appear once. A URL tracked in a
// DIFFERENT feature is always exit 2. A URL already tracked in the
// target feature is an error too, unless allowSame is set (the
// vars path), where it classifies as existing (a noop-add that
// still receives the vars, set-var semantics per §9). Returns
// canonicals in input order, repos of NEW urls only (for config
// auto-append), and the isNew set.
func classifyAddURLs(tr store.Tracking, targetFeature string, rawURLs []string, allowSame bool) (canonicals []string, repos []string, isNew map[string]bool, err error) {
	if len(rawURLs) == 0 {
		return nil, nil, nil, usageError("usage_error", "no PR URLs given", "Pass at least one PR URL")
	}
	seen := map[string]bool{}
	isNew = map[string]bool{}
	for _, raw := range rawURLs {
		repo, _, canonical, perr := ParsePRURL(raw)
		if perr != nil {
			return nil, nil, nil, usageError("invalid_pr_url", perr.Error(), "URLs must look like https://github.com/<owner>/<repo>/pull/<number>")
		}
		if seen[canonical] {
			return nil, nil, nil, usageError("invalid_pr_url", fmt.Sprintf("PR URL %s given more than once", canonical), "Pass each URL once; the add is atomic so nothing was added")
		}
		seen[canonical] = true
		switch owner := findOwnerFeature(tr, canonical); {
		case owner == "":
			isNew[canonical] = true
			repos = append(repos, repo)
		case owner == targetFeature && allowSame:
			isNew[canonical] = false
		default:
			return nil, nil, nil, usageError("duplicate_pr_url",
				fmt.Sprintf("PR URL %s is already tracked in feature %q", canonical, owner),
				"A PR lives in exactly one feature; untrack it there or move it with 'pr-manager pr move-feature'")
		}
		canonicals = append(canonicals, canonical)
	}
	return canonicals, repos, isNew, nil
}

// AddPRs adds PR URLs to a feature atomically (SPEC sections 4.2,
// 10.2): every URL must parse as a github.com PR URL and must not be
// tracked anywhere (a duplicate is exit 2 naming the owning feature;
// per Task 6 this applies even when the owning feature is the target
// — see notes in feature.go/pr add docs). Unknown repos are
// auto-appended to config.yaml with warnings. The feature is required
// (non-interactive runs have no picker; the CLI enforces the same).
// Adding to an archived feature is rejected (unarchive first).
func (s *Service) AddPRs(featureName string, rawURLs []string) (AddPRResult, error) {
	return s.AddPRsWithVars(featureName, rawURLs, nil)
}

// AddPRsWithVars is AddPRs with per-PR vars (SPEC-HOOKS-V2 §9,
// ticket A8): every assignment lands on EVERY target PR and the add
// stays atomic (all validate or none is written; a different-feature
// duplicate is exit 2 with no vars anywhere). With vars present, a
// URL already tracked in the TARGET feature is a noop-add (exit 0)
// that still receives the vars with set-var semantics, reported in
// VarsApplied per URL; without vars the Task 6 duplicate rule is
// unchanged. Env collisions are checked per target PR against its
// merged G+F(+P) set before anything is written.
func (s *Service) AddPRsWithVars(featureName string, rawURLs []string, vars []VarAssignment) (AddPRResult, error) {
	if err := s.requireStore(); err != nil {
		return AddPRResult{}, err
	}
	featureName = strings.TrimSpace(featureName)
	if featureName == "" {
		return AddPRResult{}, usageError("usage_error", "pr add requires --feature <name>", "Pass --feature <name>; non-interactive runs have no feature picker")
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return AddPRResult{}, err
	}
	target, _, ok := findFeatureDecoded(tr, featureName)
	if !ok {
		return AddPRResult{}, featureNotFoundError(featureName, tr)
	}
	if target.Archived {
		return AddPRResult{}, usageError("feature_archived",
			fmt.Sprintf("feature %q is archived", featureName),
			fmt.Sprintf("Unarchive it with 'pr-manager feature unarchive \"%s\"' before adding PRs", featureName))
	}
	if err := ValidateVarAssignments(vars); err != nil {
		return AddPRResult{}, err
	}
	allowSame := len(vars) > 0
	canonicals, repos, isNew, err := classifyAddURLs(tr, featureName, rawURLs, allowSame)
	if err != nil {
		return AddPRResult{}, err
	}
	// Collision bars run before any write (config repo auto-append
	// included): a rejected add writes nothing anywhere.
	var global store.VarMap
	if len(vars) > 0 {
		if global, err = s.loadGlobalVars(); err != nil {
			return AddPRResult{}, err
		}
		for _, u := range canonicals {
			_, existingPRVars, _ := trackedPRVars(tr, featureName, u)
			if err := checkVarCollisions(vars, global, target.Vars, existingPRVars); err != nil {
				return AddPRResult{}, err
			}
		}
	}
	_, warnings, err := s.ensureReposInConfig(repos)
	if err != nil {
		return AddPRResult{}, err
	}

	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		fresh, err := decodeTrackingDoc(doc)
		if err != nil {
			return err
		}
		ft, _, ok := findFeatureDecoded(fresh, featureName)
		if !ok {
			return featureNotFoundError(featureName, fresh)
		}
		if ft.Archived {
			return usageError("feature_archived", fmt.Sprintf("feature %q is archived", featureName), fmt.Sprintf("Unarchive it with 'pr-manager feature unarchive \"%s\"'", featureName))
		}
		if _, _, freshIsNew, verr := classifyAddURLs(fresh, featureName, canonicals, allowSame); verr != nil {
			return verr
		} else {
			isNew = freshIsNew
		}
		// Re-check collisions on the fresh decode (hand edit race).
		for _, u := range canonicals {
			_, existingPRVars, _ := trackedPRVars(fresh, featureName, u)
			if err := checkVarCollisions(vars, global, ft.Vars, existingPRVars); err != nil {
				return err
			}
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		node := findFeatureNode(seq, featureName)
		if node == nil {
			return featureNotFoundError(featureName, fresh)
		}
		for _, u := range canonicals {
			var prNode *yaml.Node
			if isNew[u] {
				prNode, err = appendPRNode(node, u)
				if err != nil {
					return err
				}
			} else {
				_, existing, ferr := findPRNode(doc, u)
				if ferr != nil {
					return ferr
				}
				if existing == nil {
					return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %s (it may have been removed by a hand edit)", u), "")
				}
				prNode = existing
			}
			for _, a := range vars {
				if err := setVarOnEntry(prNode, a, "tracking"); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return AddPRResult{}, err
	}
	// state.yaml is daemon-only (SPEC 3-5): signal SIGUSR1 so the
	// daemon polls now instead of at the next interval (up to 5 min),
	// making the new PR's snapshot appear promptly (GitHub issue #4).
	// Tradeoff: async — takes seconds, and with no daemon running the
	// snapshot still waits for the next poll/start.
	s.SignalDaemon()
	var varsApplied map[string][]string
	if len(vars) > 0 {
		keys := make([]string, 0, len(vars))
		for _, a := range vars {
			keys = append(keys, a.Key)
		}
		varsApplied = make(map[string][]string, len(canonicals))
		for _, u := range canonicals {
			varsApplied[u] = keys
		}
	}
	return s.addPRResult(featureName, canonicals, isNew, varsApplied, warnings)
}

func (s *Service) addPRResult(featureName string, canonicals []string, isNew map[string]bool, varsApplied map[string][]string, warnings []string) (AddPRResult, error) {
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return AddPRResult{}, err
	}
	f, _, ok := findFeatureDecoded(tr, featureName)
	if !ok {
		return AddPRResult{}, featureNotFoundError(featureName, tr)
	}
	want := map[string]bool{}
	for _, u := range canonicals {
		want[u] = true
	}
	added := []PR{}
	for _, tracked := range f.PRs {
		if _, _, canon, err := ParsePRURL(tracked.URL); err == nil && want[canon] && isNew[canon] {
			added = append(added, prView(f.Name, tracked))
		}
	}
	result := AddPRResult{Feature: featureName, Added: added, Warnings: warnings, VarsApplied: varsApplied}
	// Noop means only "no PR added" (see AddPRResult): vars may
	// still have been stored on already-tracked PRs (VarsApplied).
	if len(varsApplied) > 0 && len(added) == 0 {
		result.Noop = true
	}
	return result, nil
}

// UntrackPR removes a PR from tracking (SPEC section 10.6
// confirm-gated; GitHub untouched) and renumbers its feature+repo
// stack contiguously. state.yaml is not touched here — the daemon's
// next poll garbage-collects the orphaned snapshot (SPEC section 5).
func (s *Service) UntrackPR(ref PRRef, confirmed bool) (PRResult, error) {
	if err := s.requireStore(); err != nil {
		return PRResult{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return PRResult{}, err
	}
	if !confirmed {
		return PRResult{}, confirmationError(
			fmt.Sprintf("untracking %s requires confirmation", resolved.PR.URL),
			"Pass --yes to untrack it (non-interactive runs never prompt). GitHub is not touched either way")
	}
	repo := resolved.PR.Repo
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		featureNode, prNode, err := findPRNode(doc, resolved.PR.URL)
		if err != nil {
			return err
		}
		if prNode == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q (it may have been removed by a hand edit)", ref.Raw), "")
		}
		if err := removePRNode(featureNode, prNode); err != nil {
			return err
		}
		return renumberGroup(featureNode, repo)
	})
	if err != nil {
		return PRResult{}, err
	}
	s.SignalDaemon() // prompt daemon GC of the orphaned snapshot
	return PRResult{PR: resolved.PR}, nil
}

// MovePR moves a PR entry to another feature (SPEC section 4.2): the
// whole entry moves — manual flags and per-PR reminder override are
// preserved because the node itself moves — landing at max+1 in the
// destination feature+repo; the source group renumbers. Its
// state.yaml snapshot carries over unchanged (keyed by URL; this
// package never writes state.yaml). Moving to the current feature is
// an idempotent no-op.
func (s *Service) MovePR(ref PRRef, destFeature string) (MovePRResult, error) {
	if err := s.requireStore(); err != nil {
		return MovePRResult{}, err
	}
	destFeature = strings.TrimSpace(destFeature)
	if destFeature == "" {
		return MovePRResult{}, usageError("usage_error", "pr move-feature requires --feature <name>", "Pass --feature <name> for the destination feature")
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return MovePRResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return MovePRResult{}, err
	}
	dest, _, ok := findFeatureDecoded(tr, destFeature)
	if !ok {
		return MovePRResult{}, featureNotFoundError(destFeature, tr)
	}
	if dest.Archived {
		return MovePRResult{}, usageError("feature_archived",
			fmt.Sprintf("destination feature %q is archived", destFeature),
			fmt.Sprintf("Unarchive it with 'pr-manager feature unarchive \"%s\"' first", destFeature))
	}
	if destFeature == resolved.Feature {
		return MovePRResult{PR: resolved.PR, FromFeature: resolved.Feature, ToFeature: destFeature, Noop: true}, nil
	}
	source := resolved.Feature
	repo := resolved.PR.Repo
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		seq, err := featuresSeq(doc)
		if err != nil {
			return err
		}
		sourceNode := findFeatureNode(seq, source)
		destNode := findFeatureNode(seq, destFeature)
		if sourceNode == nil || destNode == nil {
			return usageError("feature_not_found", "source or destination feature no longer exists (hand edit?)", "Nothing was written; re-check 'pr-manager feature list'")
		}
		_, prNode, err := findPRNode(doc, resolved.PR.URL)
		if err != nil {
			return err
		}
		if prNode == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
		}
		// Remove first, renumber source, then append the very same
		// node (flags/comments/reminder intact) to the destination.
		if err := removePRNode(sourceNode, prNode); err != nil {
			return err
		}
		if err := renumberGroup(sourceNode, repo); err != nil {
			return err
		}
		destPRs, err := featurePRSeq(destNode, true)
		if err != nil {
			return err
		}
		max, err := maxStackForRepo(destNode, repo)
		if err != nil {
			return err
		}
		setPRStack(prNode, max+1)
		unflow(destPRs)
		destPRs.Content = append(destPRs.Content, prNode)
		return nil
	})
	if err != nil {
		return MovePRResult{}, err
	}
	tr2, err := s.loadTrackingDecoded()
	if err != nil {
		return MovePRResult{}, err
	}
	dest2, _, _ := findFeatureDecoded(tr2, destFeature)
	for _, tracked := range dest2.PRs {
		if tracked.URL == resolved.PR.URL {
			return MovePRResult{PR: prView(destFeature, tracked), FromFeature: source, ToFeature: destFeature}, nil
		}
	}
	return MovePRResult{PR: resolved.PR, FromFeature: source, ToFeature: destFeature}, nil
}

// SetStack moves a PR to a 1-based position within its feature+repo
// (SPEC section 10.2), renumbering the group contiguously 1..N.
// Targeting the position the PR already effectively occupies (with
// contiguous stacks) is an idempotent no-op.
func (s *Service) SetStack(ref PRRef, position int) (StackResult, error) {
	if err := s.requireStore(); err != nil {
		return StackResult{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return StackResult{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return StackResult{}, err
	}
	feature, _, _ := findFeatureDecoded(tr, resolved.Feature)
	group := groupViews(feature, resolved.PR.Repo)
	if position < 1 || position > len(group) {
		return StackResult{}, usageError("invalid_stack_position",
			fmt.Sprintf("stack position %d out of range for %s in feature %q (positions 1..%d)", position, resolved.PR.Repo, resolved.Feature, len(group)),
			"Positions are 1-based within the feature+repo group")
	}
	desired := desiredStackOrder(group, resolved.PR.URL, position)
	if sameOrder(group, desired) && stacksContiguous(group) {
		return StackResult{PR: resolved.PR, Feature: resolved.Feature, Repo: resolved.PR.Repo, Stack: group, Noop: true}, nil
	}
	repo := resolved.PR.Repo
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		featureNode, prNode, err := findPRNode(doc, resolved.PR.URL)
		if err != nil {
			return err
		}
		if prNode == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
		}
		entries, err := groupEntries(featureNode, repo)
		if err != nil {
			return err
		}
		if position < 1 || position > len(entries) {
			return usageError("invalid_stack_position", fmt.Sprintf("stack position %d out of range 1..%d", position, len(entries)), "")
		}
		ordered := sortedGroupEntries(entries)
		// Extract target, reinsert at position.
		idx := -1
		for i, e := range ordered {
			if e.node == prNode {
				idx = i
				break
			}
		}
		if idx < 0 {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
		}
		target := ordered[idx]
		ordered = append(ordered[:idx], ordered[idx+1:]...)
		ordered = append(ordered, groupEntry{})
		copy(ordered[position:], ordered[position-1:len(ordered)-1])
		ordered[position-1] = target
		// Reorder the group's nodes among their existing sequence
		// slots so the file reads in stack order; other repos'
		// entries keep their slots.
		slots := make([]int, 0, len(entries))
		for _, e := range entries {
			slots = append(slots, e.seqIndex)
		}
		sort.Ints(slots)
		prsSeq, err := featurePRSeq(featureNode, false)
		if err != nil {
			return err
		}
		for i, e := range ordered {
			prsSeq.Content[slots[i]] = e.node
			setPRStack(e.node, i+1)
		}
		return nil
	})
	if err != nil {
		return StackResult{}, err
	}
	tr2, err := s.loadTrackingDecoded()
	if err != nil {
		return StackResult{}, err
	}
	f2, _, _ := findFeatureDecoded(tr2, resolved.Feature)
	grp := groupViews(f2, repo)
	var moved PR
	for _, v := range grp {
		if v.URL == resolved.PR.URL {
			moved = v
		}
	}
	return StackResult{PR: moved, Feature: resolved.Feature, Repo: repo, Stack: grp}, nil
}

func groupViews(f store.TrackingFeature, repo string) []PR {
	var group []PR
	for _, tracked := range f.PRs {
		v := prView(f.Name, tracked)
		if v.Repo == repo {
			group = append(group, v)
		}
	}
	sort.SliceStable(group, func(i, j int) bool { return group[i].Stack < group[j].Stack })
	if group == nil {
		group = []PR{}
	}
	return group
}

// desiredStackOrder returns group order with url moved to 1-based
// position, using urls as identity.
func desiredStackOrder(group []PR, url string, position int) []PR {
	out := []PR{}
	var target *PR
	for i := range group {
		if group[i].URL == url {
			cp := group[i]
			target = &cp
		} else {
			out = append(out, group[i])
		}
	}
	if target == nil {
		return group
	}
	out = append(out, PR{})
	copy(out[position:], out[position-1:len(out)-1])
	out[position-1] = *target
	return out
}

func sameOrder(a, b []PR) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].URL != b[i].URL {
			return false
		}
	}
	return true
}

func stacksContiguous(group []PR) bool {
	for i, v := range group {
		if v.Stack != i+1 {
			return false
		}
	}
	return true
}

// mutatePR applies edit to a resolved PR's node (re-finding it on the
// fresh document), then reloads and returns its updated view.
func (s *Service) mutatePR(ref PRRef, edit func(prNode *yaml.Node) error) (PRResult, error) {
	resolved, err := s.Resolve(ref)
	if err != nil {
		return PRResult{}, err
	}
	err = s.updateTracking(func(doc *yaml.Node) error {
		if err := ensureTrackingDoc(doc); err != nil {
			return err
		}
		_, prNode, err := findPRNode(doc, resolved.PR.URL)
		if err != nil {
			return err
		}
		if prNode == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q (it may have been removed by a hand edit)", ref.Raw), "")
		}
		return edit(prNode)
	})
	if err != nil {
		return PRResult{}, err
	}
	updated, err := s.Resolve(PRRef{Raw: resolved.PR.URL})
	if err != nil {
		return PRResult{}, err
	}
	return PRResult{PR: updated.PR}, nil
}

// MarkSelfReviewed sets or unsets self_reviewed_at (SPEC section 10.6
// idempotency): marking an already-marked PR (or unsetting an unmarked
// one) is a no-op preserving the original timestamp.
func (s *Service) MarkSelfReviewed(ref PRRef, unset bool) (PRResult, error) {
	resolved, err := s.Resolve(ref)
	if err != nil {
		return PRResult{}, err
	}
	if unset {
		if resolved.PR.SelfReviewedAt == nil {
			return PRResult{PR: resolved.PR, Noop: true}, nil
		}
		result, err := s.mutatePR(ref, func(prNode *yaml.Node) error {
			store.MappingDelete(prNode, "self_reviewed_at")
			return nil
		})
		return result, err
	}
	if resolved.PR.SelfReviewedAt != nil {
		return PRResult{PR: resolved.PR, Noop: true}, nil
	}
	now := s.now()
	result, err := s.mutatePR(ref, func(prNode *yaml.Node) error {
		store.MappingSet(prNode, "self_reviewed_at", store.TimestampNode(now))
		return nil
	})
	return result, err
}

// MarkTeamAsked sets team_asked_at to now (the reminder-clock reset
// itself is engine state, Task 8; storing the timestamp is this
// task's job, SPEC section 7.3). Idempotency choice per SPEC section
// 10.6: re-marking within the same minute is a no-op keeping the
// original timestamp; after that it updates to now.
func (s *Service) MarkTeamAsked(ref PRRef) (PRResult, error) {
	resolved, err := s.Resolve(ref)
	if err != nil {
		return PRResult{}, err
	}
	now := s.now()
	if resolved.PR.TeamAskedAt != nil {
		age := now.Sub(*resolved.PR.TeamAskedAt)
		if age < 0 {
			age = -age
		}
		if age < time.Minute {
			return PRResult{PR: resolved.PR, Noop: true}, nil
		}
	}
	result, err := s.mutatePR(ref, func(prNode *yaml.Node) error {
		store.MappingSet(prNode, "team_asked_at", store.TimestampNode(now))
		return nil
	})
	return result, err
}

// SnoozeFor snoozes a PR's reminders for d from now.
func (s *Service) SnoozeFor(ref PRRef, d time.Duration) (PRResult, error) {
	if d <= 0 {
		return PRResult{}, usageError("invalid_duration", fmt.Sprintf("invalid snooze duration %v: must be positive", d), "Use e.g. --for 24h")
	}
	return s.SnoozeUntil(ref, s.now().Add(d))
}

// SnoozeUntil snoozes reminders until an RFC3339 instant. Reapplying
// the same instant that is already stored is an idempotent no-op;
// any other instant (earlier or later) replaces it.
func (s *Service) SnoozeUntil(ref PRRef, until time.Time) (PRResult, error) {
	if until.IsZero() {
		return PRResult{}, usageError("invalid_snooze", "snooze --until must be a valid RFC3339 timestamp", "Example: --until 2026-12-13T09:00:00Z")
	}
	until = until.UTC().Truncate(time.Second)
	resolved, err := s.Resolve(ref)
	if err != nil {
		return PRResult{}, err
	}
	if resolved.PR.SnoozedUntil != nil && resolved.PR.SnoozedUntil.UTC().Truncate(time.Second).Equal(until) {
		return PRResult{PR: resolved.PR, Noop: true}, nil
	}
	if !until.After(s.now()) {
		return PRResult{}, usageError("invalid_snooze",
			fmt.Sprintf("snooze until %s is not in the future", until.Format(time.RFC3339)),
			"Pick a future time, or use --for <duration>")
	}
	result, err := s.mutatePR(ref, func(prNode *yaml.Node) error {
		store.MappingSet(prNode, "snoozed_until", store.TimestampNode(until))
		return nil
	})
	return result, err
}

// Unsnooze clears snoozed_until. Idempotency choice: unsnoozing a PR
// with no snoozed_until set is a no-op; clearing a set (even expired)
// value counts as a change.
func (s *Service) Unsnooze(ref PRRef) (PRResult, error) {
	resolved, err := s.Resolve(ref)
	if err != nil {
		return PRResult{}, err
	}
	if resolved.PR.SnoozedUntil == nil {
		return PRResult{PR: resolved.PR, Noop: true}, nil
	}
	result, err := s.mutatePR(ref, func(prNode *yaml.Node) error {
		store.MappingDelete(prNode, "snoozed_until")
		return nil
	})
	return result, err
}
