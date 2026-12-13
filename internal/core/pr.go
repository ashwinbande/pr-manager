package core

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/github"
	"pr-manager/internal/poll"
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
// AddPRsOptions carries AddPRsWithOptions inputs. Stack is the
// explicit --stack value: nil = determine from the base branch
// (default; see insertDeterminedPRNode), 0 = force independent
// (stack 0: never blocks, never blocked), >=1 = insert at that
// 1-based position among the numbered PRs (single-URL adds only).
type AddPRsOptions struct {
	Vars  []VarAssignment
	Stack *int
	// One-command extras (issue #4): JSON hooks/schedules and
	// manual marks applied in the same transaction. Presence of
	// any extra makes same-feature duplicate URLs strict errors.
	Hooks        []HookSpec
	Schedules    []ScheduleSpec
	SelfReviewed bool
	SnoozeFor    *time.Duration
	SnoozeUntil  *time.Time
	// StrictAdd marks the --hook/--schedule flags as present even
	// when their JSON array is empty (review M3): presence alone
	// selects the strict duplicate law, matching non-empty arrays.
	StrictAdd bool
	// WithDefaults opts into the issue #11 defaults-template
	// copy (pr scope, fill-missing, explicit-wins). Only the CLI
	// layer sets it (pr add without --skip-global-defaults); the
	// zero value (TUI/core-direct adds) copies nothing, keeping
	// the copy out of the shared core add path (SPEC 10.4
	// CLI-only exception).
	WithDefaults bool
}

func (s *Service) AddPRsWithOptions(featureName string, rawURLs []string, opts AddPRsOptions) (AddPRResult, error) {
	return s.addPRs(featureName, rawURLs, opts)
}

func (s *Service) AddPRsWithVars(featureName string, rawURLs []string, vars []VarAssignment) (AddPRResult, error) {
	return s.addPRs(featureName, rawURLs, AddPRsOptions{Vars: vars})
}

func (s *Service) addPRs(featureName string, rawURLs []string, opts AddPRsOptions) (AddPRResult, error) {
	vars := opts.Vars
	stack := opts.Stack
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
	// One-command extras (issue #4): validate every JSON spec and
	// the snooze bar before anything is written. Any extra makes
	// the add strict: a same-feature already-tracked URL is a
	// duplicate error, not the legacy vars noop-apply path.
	preparedHooks, err := prepareHookSpecs(opts.Hooks, "pr")
	if err != nil {
		return AddPRResult{}, err
	}
	preparedSchedules, err := prepareScheduleSpecs(opts.Schedules, "pr")
	if err != nil {
		return AddPRResult{}, err
	}
	strictAdd := opts.StrictAdd || len(preparedHooks) > 0 || len(preparedSchedules) > 0 || opts.SelfReviewed || opts.SnoozeFor != nil || opts.SnoozeUntil != nil
	nowMark := s.now()
	snoozeUntil, err := resolveSnoozeUntil(opts.SnoozeFor, opts.SnoozeUntil, nowMark)
	if err != nil {
		return AddPRResult{}, err
	}
	// Issue #11 defaults copy (CLI opt-in only): load and strictly
	// validate the template BEFORE anything is written (repo
	// auto-append included). Defaults get vars-like noop-add
	// treatment below, never strict-add treatment.
	var tmpl *defaultsTemplate
	if opts.WithDefaults {
		tmpl, err = s.loadDefaultsTemplate()
		if err != nil {
			return AddPRResult{}, err
		}
	}
	defaultsActive := tmpl.active()
	allowSame := (len(vars) > 0 || defaultsActive) && !strictAdd
	canonicals, repos, isNew, err := classifyAddURLs(tr, featureName, rawURLs, allowSame)
	if err != nil {
		return AddPRResult{}, err
	}
	if err := validateExplicitStack(stack, canonicals, isNew, target); err != nil {
		return AddPRResult{}, err
	}
	// Default stack determination needs each new PR's base/head
	// branches: live-fetch them (best-effort) before the write. The
	// fetch runs only when a GitHub client is wired (production CLI;
	// tests inject fakes or leave it nil and every add is
	// independent). Sibling heads come from state.yaml snapshots.
	var fetched map[string]github.PR
	var heads map[string]string
	if stack == nil {
		var newOnes []string
		for _, u := range canonicals {
			if isNew[u] {
				newOnes = append(newOnes, u)
			}
		}
		fetched = s.fetchStackPRs(newOnes)
		heads = s.siblingHeads(target.PRs)
		for u, fp := range fetched {
			if fp.HeadRefName != "" {
				heads[u] = fp.HeadRefName
			}
		}
	}
	// Collision bars run before any write (config repo auto-append
	// included): a rejected add writes nothing anywhere.
	var global store.VarMap
	if len(vars) > 0 || defaultsActive {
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
	// Strict duplicates on the feature entry (pre-transaction
	// check; the closure re-checks against the fresh decode).
	// PR-scope targets are all new URLs under strictAdd (classify
	// rejects already-tracked URLs), so they need no pre-check.
	if err := checkPreparedHookDuplicates("feature", target.Hooks, preparedHooks); err != nil {
		return AddPRResult{}, err
	}
	if err := checkPreparedScheduleDuplicates("feature", target.Schedules, preparedSchedules); err != nil {
		return AddPRResult{}, err
	}
	_, warnings, err := s.ensureReposInConfig(repos)
	if err != nil {
		return AddPRResult{}, err
	}

	explicitVarKeys := map[string]bool{}
	for _, a := range vars {
		explicitVarKeys[a.Key] = true
	}
	var defaultsReport map[string]*DefaultsApplied
	err = s.updateTracking(func(doc *yaml.Node) error {
		defaultsReport = nil
		if defaultsActive {
			defaultsReport = map[string]*DefaultsApplied{}
		}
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
				switch {
				case stack != nil && *stack == 0:
					prNode, err = appendPRNodeAt(node, u, 0)
				case stack != nil:
					repo, _, _, rerr := ParsePRURL(u)
					if rerr != nil {
						return rerr
					}
					prNode, err = insertPRNodeAtPosition(node, u, repo, *stack)
				default:
					prNode, err = insertDeterminedPRNode(node, u, fetched, heads)
				}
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
			// One-command extras on this PR (issue #4), same
			// transaction: PR-scope hooks/schedules + marks.
			if err := applyPreparedHooks(prNode, "pr", preparedHooks); err != nil {
				return err
			}
			if err := applyPreparedSchedules(prNode, "pr", preparedSchedules); err != nil {
				return err
			}
			applyPRMarks(prNode, opts.SelfReviewed, snoozeUntil, nowMark)
			// Issue #11 defaults copy (fill-missing, explicit
			// wins) in the same transaction; noop-add PRs get
			// the same fill-missing treatment as vars.
			if defaultsActive {
				applied, derr := applyDefaultsToPRNode(prNode, tmpl, preparedHooks, preparedSchedules, explicitVarKeys, []store.VarMap{global, ft.Vars}, opts.SelfReviewed, opts.SnoozeFor != nil || opts.SnoozeUntil != nil, nowMark)
				if derr != nil {
					return derr
				}
				defaultsReport[u] = applied
			}
		}
		// Feature-scope extras land once on the feature entry.
		if err := applyPreparedHooks(node, "feature", preparedHooks); err != nil {
			return err
		}
		if err := applyPreparedSchedules(node, "feature", preparedSchedules); err != nil {
			return err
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
	result, err := s.addPRResult(featureName, canonicals, isNew, varsApplied, warnings)
	if err != nil {
		return AddPRResult{}, err
	}
	if defaultsReport != nil {
		result.DefaultsApplied = defaultsReport
		// Noop-add mirror of the vars rule: nothing added but a
		// copy was attempted on already-tracked PRs.
		if len(result.Added) == 0 {
			result.Noop = true
		}
	}
	if len(preparedHooks) > 0 || len(preparedSchedules) > 0 {
		tr2, lerr := s.loadTrackingDecoded()
		if lerr != nil {
			return AddPRResult{}, lerr
		}
		result.HooksApplied = hookAppliedList(tr2, featureName, canonicals, preparedHooks)
		result.SchedulesApplied = scheduleAppliedList(tr2, featureName, canonicals, preparedSchedules)
	}
	return result, nil
}

// validateExplicitStack checks an explicit --stack value against a
// single new PR add: negative is invalid, a positive position
// requires exactly one (new) URL, and the position must fit the
// target feature+repo numbered group (1..numbered+1).
func validateExplicitStack(stack *int, canonicals []string, isNew map[string]bool, target store.TrackingFeature) error {
	if stack == nil {
		return nil
	}
	if *stack < 0 {
		return usageError("invalid_stack_position", fmt.Sprintf("stack position %d is invalid", *stack), "Use --stack 0 for independent, or a positive 1-based position")
	}
	if *stack == 0 {
		return nil
	}
	if len(canonicals) != 1 {
		return usageError("invalid_stack_position",
			"--stack <n> with n >= 1 requires exactly one PR URL",
			"Pass a single URL with --stack, use --stack 0 for independent, or omit --stack to determine stacks from base branches")
	}
	u := canonicals[0]
	if isNew != nil && !isNew[u] {
		return usageError("invalid_stack_position",
			fmt.Sprintf("%s is already tracked in feature %q", u, target.Name),
			"Use 'pr-manager pr stack <PRREF> <position>' to move an already-tracked PR")
	}
	repo, _, _, err := ParsePRURL(u)
	if err != nil {
		return err
	}
	numbered := 0
	for _, tracked := range target.PRs {
		if r, _, _, perr := ParsePRURL(tracked.URL); perr == nil && r == repo && tracked.Stack > 0 {
			numbered++
		}
	}
	if *stack > numbered+1 {
		return usageError("invalid_stack_position",
			fmt.Sprintf("stack position %d out of range 1..%d for %s in feature %q", *stack, numbered+1, repo, target.Name),
			"Positions are 1-based among the numbered PRs; --stack 0 adds independent PRs")
	}
	return nil
}

// fetchStackPRs live-fetches base/head branch data for the given
// canonical PR URLs through the wired GitHub client. Best-effort by
// design: any error (no client wired, gh failure, PR not found)
// simply omits that PR, and determination falls back to independent.
func (s *Service) fetchStackPRs(canonicals []string) map[string]github.PR {
	out := map[string]github.PR{}
	if s == nil || s.GitHub == nil {
		return out
	}
	for _, u := range canonicals {
		repo, number, _, err := ParsePRURL(u)
		if err != nil {
			continue
		}
		prs, ferr := s.GitHub.FetchRepoPRs(context.Background(), repo, []int{number})
		if ferr != nil {
			continue
		}
		for _, pr := range prs {
			if pr.Number == number {
				out[u] = pr
				break
			}
		}
	}
	return out
}

// siblingHeads maps canonical PR URL -> headRefName for tracked PRs
// from their state.yaml snapshots ("" entries omitted). Snapshot
// decode failure or a missing snapshot means no known head.
func (s *Service) siblingHeads(tracked []store.TrackedPR) map[string]string {
	heads := map[string]string{}
	st, err := s.Store.LoadState()
	if err != nil || st == nil {
		return heads
	}
	for _, tp := range tracked {
		entry, ok := st.PRs[tp.URL]
		if !ok {
			if _, _, canon, perr := ParsePRURL(tp.URL); perr == nil {
				entry, ok = st.PRs[canon]
			}
		}
		if !ok {
			continue
		}
		if pr, decodable := poll.SnapshotPR(entry.Snapshot); decodable && pr.HeadRefName != "" {
			heads[canonicalOf(tp.URL)] = pr.HeadRefName
		}
	}
	return heads
}

func canonicalOf(raw string) string {
	if _, _, canon, err := ParsePRURL(raw); err == nil {
		return canon
	}
	return raw
}

// insertDeterminedPRNode adds a PR at the stack position determined
// by its base branch: if the fetched PR's baseRefName equals the
// headRefName of a tracked sibling in the same feature+repo, the PR
// is stacked directly above that sibling (renumbering positives
// contiguously, 0s otherwise untouched). An independent sibling
// matched this way is promoted into the numbering directly below
// the new PR (a base-branch chain is objective stack evidence).
// No fetched data, no base, or no matching sibling head (including
// the repo base branch, e.g. master/main) means independent (0).
func insertDeterminedPRNode(feature *yaml.Node, canonicalURL string, fetched map[string]github.PR, heads map[string]string) (*yaml.Node, error) {
	fp, ok := fetched[canonicalURL]
	if !ok || fp.BaseRefName == "" {
		return appendPRNodeAt(feature, canonicalURL, 0)
	}
	repo, _, _, err := ParsePRURL(canonicalURL)
	if err != nil {
		return nil, err
	}
	entries, err := groupEntries(feature, repo)
	if err != nil {
		return nil, err
	}
	var sib *groupEntry
	for i := range entries {
		if heads[canonicalOf(entries[i].originalURL)] == fp.BaseRefName {
			sib = &entries[i]
			break
		}
	}
	if sib == nil {
		return appendPRNodeAt(feature, canonicalURL, 0)
	}
	numbered := numberedGroupEntries(entries)
	if !sib.independent {
		for i, e := range numbered {
			if e.node == sib.node {
				return appendPRNodeInOrder(feature, canonicalURL, numbered, i+1)
			}
		}
	}
	base := append(append([]groupEntry{}, numbered...), *sib)
	return appendPRNodeInOrder(feature, canonicalURL, base, len(base))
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
		// An independent PR (explicit stack: 0) stays independent in
		// the destination; a numbered PR lands at max+1 among the
		// destination's numbered entries.
		_, independent, _ := prNodeStackInfo(prNode)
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
		if independent {
			setPRStack(prNode, 0)
		} else {
			max, err := maxStackForRepo(destNode, repo)
			if err != nil {
				return err
			}
			setPRStack(prNode, max+1)
		}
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
// (SPEC section 10.2), renumbering the numbered group contiguously
// 1..N. Position 0 unstacks the PR: it becomes independent (explicit
// stack: 0, never blocks and never blocked) and leaves the numbering;
// a positive position on an independent PR re-enters it into the
// numbering. Targeting the position the PR already effectively
// occupies (with contiguous numbered stacks) is an idempotent no-op.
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
	var numbered []PR
	for _, v := range group {
		if v.Stack > 0 {
			numbered = append(numbered, v)
		}
	}
	maxPos := len(numbered)
	if resolved.PR.Stack == 0 {
		maxPos++
	}
	if position < 0 || position > maxPos {
		return StackResult{}, usageError("invalid_stack_position",
			fmt.Sprintf("stack position %d out of range for %s in feature %q (positions 0..%d; 0 = independent)", position, resolved.PR.Repo, resolved.Feature, maxPos),
			"Positions are 1-based within the numbered feature+repo group; 0 unstacks the PR")
	}
	if position == 0 {
		if resolved.PR.Stack == 0 {
			return StackResult{PR: resolved.PR, Feature: resolved.Feature, Repo: resolved.PR.Repo, Stack: group, Noop: true}, nil
		}
	} else if resolved.PR.Stack > 0 {
		desired := desiredStackOrder(numbered, resolved.PR.URL, position)
		if sameOrder(numbered, desired) && stacksContiguous(numbered) {
			return StackResult{PR: resolved.PR, Feature: resolved.Feature, Repo: resolved.PR.Repo, Stack: group, Noop: true}, nil
		}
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
		var targetEntry *groupEntry
		for i := range entries {
			if entries[i].node == prNode {
				targetEntry = &entries[i]
				break
			}
		}
		if targetEntry == nil {
			return usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
		}
		ordered := numberedGroupEntries(entries)
		if position == 0 {
			// Unstack: target leaves the numbering at explicit 0;
			// the remaining numbered entries renumber 1..N.
			setPRStack(prNode, 0)
			n := 0
			for _, e := range ordered {
				if e.node == prNode {
					continue
				}
				n++
				setPRStack(e.node, n)
			}
			return nil
		}
		if position > len(ordered) && !targetEntry.independent {
			return usageError("invalid_stack_position", fmt.Sprintf("stack position %d out of range 1..%d", position, len(ordered)), "")
		}
		if position > len(ordered)+1 {
			return usageError("invalid_stack_position", fmt.Sprintf("stack position %d out of range 1..%d", position, len(ordered)+1), "")
		}
		// Extract target (when numbered), reinsert at position.
		rest := make([]groupEntry, 0, len(ordered))
		for _, e := range ordered {
			if e.node != prNode {
				rest = append(rest, e)
			}
		}
		rest = append(rest, groupEntry{})
		copy(rest[position:], rest[position-1:len(rest)-1])
		rest[position-1] = *targetEntry
		ordered = rest
		// Reorder the numbered entries' nodes among their existing
		// sequence slots so the file reads in stack order; other
		// repos' and independent entries keep their slots. A target
		// re-entering from independent brings its own slot along.
		slotEntries := numberedGroupEntries(entries)
		if targetEntry.independent {
			slotEntries = append(slotEntries, *targetEntry)
		}
		slots := make([]int, 0, len(slotEntries))
		for _, e := range slotEntries {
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
