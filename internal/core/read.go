package core

import (
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"pr-manager/internal/engine"
	"pr-manager/internal/github"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
)

// Read views for `pr list` / `pr show` (SPEC sections 5, 7.1, 7.4,
// 9.1, 9.3, 10.2, 10.5; Task 7). These types are the schema_version 1
// JSON contract, locked by golden-file tests in the CLI package.
// Field names are snake_case and additive-only within version 1.
//
// Reads never touch GitHub: they join tracking.yaml entries with the
// daemon-written state.yaml snapshots and run the pure engine
// derivation (engine.Derive) over them. A tracked PR with no usable
// snapshot renders explicitly as status "unknown" with
// snapshot_present=false — never a fabricated derived status.

// StatusUnknown is the primary status for a tracked PR that has no
// snapshot yet (never polled). It is not a SPEC section 7.1 status;
// it exists only so reads can say "unknown" instead of guessing.
const StatusUnknown = "unknown"

// CINoneSnapshot is the ci_category reported when there is no snapshot.
const ciUnknown = "unknown"

// ValidDerivedStatuses lists every value accepted by `pr list
// --status`: the twelve SPEC section 7.1 statuses in precedence
// order, plus "unknown" (no snapshot yet).
func ValidDerivedStatuses() []string {
	out := make([]string, 0, 13)
	for _, s := range []engine.Status{
		engine.StatusMerged, engine.StatusClosed, engine.StatusDraft,
		engine.StatusConflict, engine.StatusCIFailed,
		engine.StatusChangesRequested, engine.StatusCIPending,
		engine.StatusReadyToMerge, engine.StatusApproved,
		engine.StatusAwaitingReview, engine.StatusPendingTeamAsk,
		engine.StatusSelfReview,
	} {
		out = append(out, string(s))
	}
	return append(out, StatusUnknown)
}

func isValidDerivedStatus(s string) bool {
	for _, v := range ValidDerivedStatuses() {
		if v == s {
			return true
		}
	}
	return false
}

// Freshness is the freshness block carried by every read output
// (SPEC sections 9.3, 10.5): the last successful poll time from
// state.yaml generated_at (null when no poll has ever succeeded),
// the last poll error ("" when healthy), whether the data is stale
// (older than 3x the poll interval, or poll_error set, or never
// polled), and the poll interval the stale rule used.
type Freshness struct {
	GeneratedAt         *time.Time `json:"generated_at"`
	PollError           string     `json:"poll_error"`
	Stale               bool       `json:"stale"`
	PollIntervalSeconds int        `json:"poll_interval_seconds"`
}

// computeFreshness applies the SPEC section 9.3 stale rule.
func computeFreshness(state *store.State, cfg store.Config, now time.Time) Freshness {
	interval := poll.ClampPollIntervalSeconds(cfg.PollIntervalSeconds)
	f := Freshness{PollIntervalSeconds: interval}
	if state != nil {
		f.PollError = state.PollError
		if state.GeneratedAt != nil {
			t := state.GeneratedAt.UTC().Truncate(time.Second)
			f.GeneratedAt = &t
		}
	}
	switch {
	case f.PollError != "":
		f.Stale = true
	case f.GeneratedAt == nil:
		f.Stale = true // never polled successfully
	default:
		f.Stale = now.Sub(*f.GeneratedAt) > 3*time.Duration(interval)*time.Second
	}
	return f
}

// Freshness computes the freshness block for this store's current
// state.yaml/config.yaml (used by feature list/show, Task 7).
func (s *Service) Freshness() (Freshness, error) {
	if err := s.requireStore(); err != nil {
		return Freshness{}, err
	}
	inputs, err := s.loadReadInputs()
	if err != nil {
		return Freshness{}, err
	}
	return computeFreshness(inputs.state, inputs.cfg, s.now()), nil
}

// --- ListPRs / ShowPR result shapes -----------------------------------------

// PRListFilter narrows `pr list`. Empty fields mean "no filter".
type PRListFilter struct {
	Feature  string
	Repo     string
	Status   string // derived status (validated; case-insensitive input)
	OpenOnly bool
}

// PRListEntry is one PR in the list tree (SPEC section 9.1 row data).
type PRListEntry struct {
	URL             string     `json:"url"`
	Number          int        `json:"number"`
	Title           string     `json:"title"`
	Repo            string     `json:"repo"`
	Feature         string     `json:"feature"`
	Status          string     `json:"status"`
	SnapshotPresent bool       `json:"snapshot_present"`
	CICategory      string     `json:"ci_category"`
	UnresolvedCount int        `json:"unresolved_count"`
	Stack           int        `json:"stack"`
	StackTotal      int        `json:"stack_total"`
	BlockedBy       int        `json:"blocked_by,omitempty"`
	StackBlocked    bool       `json:"stack_blocked"`
	BlockingPRs     []int      `json:"blocking_prs,omitempty"`
	Reviewers       []string   `json:"reviewers,omitempty"`
	SelfReviewedAt  *time.Time `json:"self_reviewed_at,omitempty"`
	TeamAskedAt     *time.Time `json:"team_asked_at,omitempty"`
	SnoozedUntil    *time.Time `json:"snoozed_until,omitempty"`
	Snoozed         bool       `json:"snoozed"`
	WaitingSince    *time.Time `json:"waiting_since,omitempty"`
	CreatedAt       *time.Time `json:"created_at,omitempty"`
}

// RepoListEntry is one repo group in the list tree (post-filter rollup).
type RepoListEntry struct {
	Repo         string         `json:"repo"`
	PRs          []PRListEntry  `json:"prs"`
	PRCount      int            `json:"pr_count"`
	OpenCount    int            `json:"open_count"`
	MergedCount  int            `json:"merged_count"`
	ClosedCount  int            `json:"closed_count"`
	UnknownCount int            `json:"unknown_count"`
	WorstStatus  string         `json:"worst_status,omitempty"`
	StatusCounts map[string]int `json:"status_counts"`
}

// FeatureListEntry is one feature in the list tree (post-filter rollup).
type FeatureListEntry struct {
	Name     string `json:"name"`
	Archived bool   `json:"archived"`
	// Icon/Color (issue #17): omitted when unset.
	Icon         string          `json:"icon,omitempty"`
	Color        string          `json:"color,omitempty"`
	Done         bool            `json:"done"`
	PRCount      int             `json:"pr_count"`
	OpenCount    int             `json:"open_count"`
	MergedCount  int             `json:"merged_count"`
	ClosedCount  int             `json:"closed_count"`
	UnknownCount int             `json:"unknown_count"`
	WorstStatus  string          `json:"worst_status,omitempty"`
	StatusCounts map[string]int  `json:"status_counts"`
	Repos        []RepoListEntry `json:"repos"`
}

// PRListView is the `pr list --json` data object.
type PRListView struct {
	Features  []FeatureListEntry `json:"features"`
	Freshness Freshness          `json:"freshness"`
}

// CheckView is one normalised CI check with its derived category.
type CheckView struct {
	Name        string     `json:"name"`
	Category    string     `json:"category"`
	Kind        string     `json:"kind,omitempty"`
	Status      string     `json:"status,omitempty"`
	Conclusion  string     `json:"conclusion,omitempty"`
	State       string     `json:"state,omitempty"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

// ReviewView is one latestReviews entry.
type ReviewView struct {
	AuthorLogin      string     `json:"author_login"`
	State            string     `json:"state"`
	SubmittedAt      *time.Time `json:"submitted_at,omitempty"`
	CommitOid        string     `json:"commit_oid,omitempty"`
	ChangesRequested bool       `json:"changes_requested"`
}

// ReviewRequestView preserves the requestedReviewer union distinctly:
// users carry Login, teams carry Slug (SPEC section 5).
type ReviewRequestView struct {
	Kind  string `json:"kind"`
	Login string `json:"login,omitempty"`
	Slug  string `json:"slug,omitempty"`
}

// SnapshotDetail is the latest-poll snapshot summary for `pr show`.
type SnapshotDetail struct {
	Number          int                 `json:"number"`
	Title           string              `json:"title"`
	URL             string              `json:"url"`
	State           string              `json:"state"`
	IsDraft         bool                `json:"is_draft"`
	Mergeable       string              `json:"mergeable"`
	ReviewDecision  string              `json:"review_decision"`
	HeadRefOid      string              `json:"head_ref_oid"`
	BaseRefOid      string              `json:"base_ref_oid"`
	BaseRefName     string              `json:"base_ref_name"`
	HeadRefName     string              `json:"head_ref_name"`
	CreatedAt       *time.Time          `json:"created_at,omitempty"`
	UpdatedAt       *time.Time          `json:"updated_at,omitempty"`
	Additions       int                 `json:"additions"`
	Deletions       int                 `json:"deletions"`
	ChangedFiles    int                 `json:"changed_files"`
	CICategory      string              `json:"ci_category"`
	FailingChecks   []string            `json:"failing_checks"`
	Checks          []CheckView         `json:"checks"`
	LatestReviews   []ReviewView        `json:"latest_reviews"`
	ReviewRequests  []ReviewRequestView `json:"review_requests"`
	UnresolvedCount int                 `json:"unresolved_count"`
}

// DerivationView carries the derived status plus the inputs the
// derivation consumed (SPEC section 5 derivation inputs).
type DerivationView struct {
	Status                    string   `json:"status"`
	CICategory                string   `json:"ci_category"`
	RequireCI                 bool     `json:"require_ci"`
	ReviewDecision            string   `json:"review_decision"`
	Approved                  bool     `json:"approved"`
	EffectiveChangesRequested bool     `json:"effective_changes_requested"`
	ChangesRequestedBypassed  bool     `json:"changes_requested_bypassed"`
	CRReviewers               []string `json:"cr_reviewers"`
	PersistedCRReviewers      []string `json:"persisted_cr_reviewers"`
	Ready                     bool     `json:"ready"`
	Conflicting               bool     `json:"conflicting"`
	ReviewRequestCount        int      `json:"review_request_count"`
	StackBlocked              bool     `json:"stack_blocked"`
	BlockedBy                 int      `json:"blocked_by,omitempty"`
	BlockingPRs               []int    `json:"blocking_prs"`
	FailingChecks             []string `json:"failing_checks"`
}

// StackNeighbor is the nearest lower/higher stack sibling.
type StackNeighbor struct {
	URL     string `json:"url"`
	Number  int    `json:"number"`
	Title   string `json:"title"`
	Repo    string `json:"repo"`
	Feature string `json:"feature"`
	Stack   int    `json:"stack"`
	Status  string `json:"status"`
}

// StackNeighborsView holds the lower/higher neighbours (null when none).
type StackNeighborsView struct {
	Lower  *StackNeighbor `json:"lower"`
	Higher *StackNeighbor `json:"higher"`
}

// PRShowView is the `pr show --json` data object.
type PRShowView struct {
	URL             string                `json:"url"`
	Number          int                   `json:"number"`
	Title           string                `json:"title"`
	Repo            string                `json:"repo"`
	Feature         string                `json:"feature"`
	Status          string                `json:"status"`
	SnapshotPresent bool                  `json:"snapshot_present"`
	Stack           int                   `json:"stack"`
	StackTotal      int                   `json:"stack_total"`
	SelfReviewedAt  *time.Time            `json:"self_reviewed_at,omitempty"`
	TeamAskedAt     *time.Time            `json:"team_asked_at,omitempty"`
	SnoozedUntil    *time.Time            `json:"snoozed_until,omitempty"`
	Snoozed         bool                  `json:"snoozed"`
	WaitingSince    *time.Time            `json:"waiting_since,omitempty"`
	Reminder        *store.ReminderConfig `json:"reminder,omitempty"`
	// Vars is the per-scope vars view (ticket A8, additive):
	// present only when global, feature, or PR vars exist, so
	// var-free output is byte-identical to the pre-A8 shape.
	Vars *VarsView `json:"vars,omitempty"`
	// Hooks is the per-scope hooks view (ticket A10 review M3,
	// additive): present only when global, feature, or PR hooks
	// exist (list-hooks shape), so hook-free output is byte-identical.
	Hooks *HooksView `json:"hooks,omitempty"`
	// Actions is the effective custom-actions view for this PR row
	// (issue #26, additive): present only when the effective set is
	// non-empty, so action-free output is byte-identical.
	Actions        *ActionsView       `json:"actions,omitempty"`
	Snapshot       *SnapshotDetail    `json:"snapshot"`
	Derivation     DerivationView     `json:"derivation"`
	StackNeighbors StackNeighborsView `json:"stack_neighbors"`
	Freshness      Freshness          `json:"freshness"`
}

// --- Loading and derivation ---------------------------------------------------

type readInputs struct {
	tracking store.Tracking
	state    *store.State
	cfg      store.Config
}

// loadReadInputs loads tracking + state + config for reads. A missing
// config.yaml reads as empty (defaults: poll interval 90s via the
// clamp, require_ci true for every repo); a missing state.yaml reads
// as never-polled (LoadState already returns an empty state). Malformed
// files are errors (exit 2 at the CLI) — reads never reset user files.
func (s *Service) loadReadInputs() (readInputs, error) {
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return readInputs{}, err
	}
	st, err := s.Store.LoadState()
	if err != nil {
		return readInputs{}, err
	}
	cfgFile, err := s.Store.LoadConfig()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return readInputs{tracking: tr, state: st, cfg: store.Config{}}, nil
		}
		return readInputs{}, err
	}
	cfg, err := store.DecodeConfig(cfgFile)
	if err != nil {
		return readInputs{}, err
	}
	return readInputs{tracking: tr, state: st, cfg: cfg}, nil
}

func requireCIMap(cfg store.Config) map[string]bool {
	out := map[string]bool{}
	for _, rc := range cfg.Repos {
		out[rc.Name] = rc.RequireCIValue()
	}
	return out
}

// repoOrder returns config repo order, then any other tracked repos
// in first-appearance order (SPEC section 2: group order follows
// config order).
func repoOrder(cfg store.Config, tr store.Tracking) []string {
	seen := map[string]bool{}
	out := []string{}
	appendRepo := func(r string) {
		if r != "" && !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	for _, rc := range cfg.Repos {
		appendRepo(rc.Name)
	}
	for _, f := range tr.Features {
		for _, pr := range f.PRs {
			if repo, _, _, err := ParsePRURL(pr.URL); err == nil {
				appendRepo(repo)
			}
		}
	}
	return out
}

type snapshotInfo struct {
	pr       github.PR
	present  bool
	entry    store.StatePR
	hasEntry bool
}

func (in readInputs) snapshotFor(tracked store.TrackedPR) snapshotInfo {
	entry, ok := in.state.PRs[tracked.URL]
	if !ok {
		if _, _, canonical, err := ParsePRURL(tracked.URL); err == nil && canonical != tracked.URL {
			entry, ok = in.state.PRs[canonical]
		}
	}
	if !ok {
		return snapshotInfo{}
	}
	pr, decodable := poll.SnapshotPR(entry.Snapshot)
	return snapshotInfo{pr: pr, present: decodable, entry: entry, hasEntry: true}
}

// derivedPR is one tracked PR joined with its snapshot and derivation.
type derivedPR struct {
	featureName string
	tracked     store.TrackedPR
	repo        string
	number      int
	snap        snapshotInfo
	derived     engine.Derived
	hasDerived  bool
	status      string
	stackTotal  int
	snoozed     bool // snoozed_until set and in the future at `now` (tracking-derived, snapshot-independent)
}

func (d derivedPR) title() string {
	if d.snap.present {
		return d.snap.pr.Title
	}
	return ""
}

func (d derivedPR) listEntry() PRListEntry {
	e := PRListEntry{
		URL:             d.tracked.URL,
		Number:          d.number,
		Title:           d.title(),
		Repo:            d.repo,
		Feature:         d.featureName,
		Status:          d.status,
		SnapshotPresent: d.snap.present,
		Stack:           d.tracked.Stack,
		StackTotal:      d.stackTotal,
		SelfReviewedAt:  d.tracked.SelfReviewedAt,
		TeamAskedAt:     d.tracked.TeamAskedAt,
		SnoozedUntil:    d.tracked.SnoozedUntil,
		WaitingSince:    d.snap.entry.WaitingSince,
	}
	if d.snap.present {
		if !d.snap.pr.CreatedAt.IsZero() {
			t := d.snap.pr.CreatedAt.UTC().Truncate(time.Second)
			e.CreatedAt = &t
		}
		e.CICategory = string(d.derived.CI)
		e.UnresolvedCount = d.snap.pr.UnresolvedThreadCount
		e.StackBlocked = d.derived.StackBlocked
		e.BlockedBy = d.derived.BlockedBy
		if len(d.derived.BlockingPRs) > 0 {
			e.BlockingPRs = append([]int{}, d.derived.BlockingPRs...)
		}
		// Reviewers: requested first (login, or team slug), then
		// latest-review authors, deduped preserving order.
		seen := map[string]bool{}
		addReviewer := func(s string) {
			if s != "" && !seen[s] {
				seen[s] = true
				e.Reviewers = append(e.Reviewers, s)
			}
		}
		for _, req := range d.snap.pr.ReviewRequests {
			if req.Login != "" {
				addReviewer(req.Login)
			} else {
				addReviewer(req.Slug)
			}
		}
		for _, r := range d.snap.pr.LatestReviews {
			addReviewer(r.AuthorLogin)
		}
	} else {
		e.CICategory = ciUnknown
	}
	e.Snoozed = d.snoozed
	return e
}

// buildDerivedPRs joins every tracked PR (archived features included;
// callers filter) with its snapshot and engine derivation, in
// tracking order.
func buildDerivedPRs(in readInputs, now time.Time) []derivedPR {
	requireCI := requireCIMap(in.cfg)
	// Group sizes (stack totals) per feature+repo.
	totals := map[string]int{}
	for _, f := range in.tracking.Features {
		for _, tracked := range f.PRs {
			repo, _, _, _ := ParsePRURL(tracked.URL)
			totals[f.Name+"\x00"+repo]++
		}
	}
	// Snapshot cache by tracked URL string.
	cache := map[string]snapshotInfo{}
	snapFor := func(tracked store.TrackedPR) snapshotInfo {
		if info, ok := cache[tracked.URL]; ok {
			return info
		}
		info := in.snapshotFor(tracked)
		cache[tracked.URL] = info
		return info
	}

	var out []derivedPR
	for _, f := range in.tracking.Features {
		for _, tracked := range f.PRs {
			repo, number, _, err := ParsePRURL(tracked.URL)
			if err != nil {
				repo, number = "", 0
			}
			info := snapFor(tracked)
			d := derivedPR{
				featureName: f.Name,
				tracked:     tracked,
				repo:        repo,
				number:      number,
				snap:        info,
				status:      StatusUnknown,
				stackTotal:  totals[f.Name+"\x00"+repo],
				snoozed:     tracked.SnoozedUntil != nil && now.Before(*tracked.SnoozedUntil),
			}
			if info.present {
				// Siblings: same feature+repo, this PR included
				// (engine filters to lower positions itself).
				siblings := []engine.Sibling{}
				for _, sib := range f.PRs {
					sRepo, sNumber, _, serr := ParsePRURL(sib.URL)
					if serr != nil || sRepo != repo {
						continue
					}
					state := ""
					if si := snapFor(sib); si.present {
						state = si.pr.State
					}
					siblings = append(siblings, engine.Sibling{
						Number:   sNumber,
						Position: sib.Stack,
						State:    state,
					})
				}
				rc, known := requireCI[repo]
				if !known {
					rc = true // SPEC section 4.1 default
				}
				d.derived = engine.Derive(engine.Input{
					PR:                   info.pr,
					Tracked:              tracked,
					RequireCI:            rc,
					PersistedCRReviewers: info.entry.CRReviewers,
					WaitingSince:         info.entry.WaitingSince,
					Siblings:             siblings,
				}, now)
				d.hasDerived = true
				d.status = string(d.derived.Status)
			}
			out = append(out, d)
		}
	}
	return out
}

func zeroStatusCounts() map[string]int {
	m := map[string]int{StatusUnknown: 0}
	for _, s := range ValidDerivedStatuses() {
		m[s] = 0
	}
	return m
}

type rollupCounts struct {
	total, open, merged, closed, unknown int
	worst                                string
	counts                               map[string]int
}

func rollupOf(statuses []string) rollupCounts {
	r := rollupCounts{counts: zeroStatusCounts()}
	var known []engine.Status
	for _, s := range statuses {
		r.total++
		r.counts[s]++
		switch {
		case s == StatusUnknown:
			r.unknown++
		case engine.Status(s).IsOpen():
			r.open++
			known = append(known, engine.Status(s))
		}
		switch engine.Status(s) {
		case engine.StatusMerged:
			r.merged++
		case engine.StatusClosed:
			r.closed++
		}
	}
	if roll := engine.ComputeRollupFromStatuses(known); roll.Worst != "" {
		r.worst = string(roll.Worst)
	}
	return r
}

// ListPRs builds the pr list tree (SPEC sections 7.4, 9.1, 10.2).
// Archived features are excluded (the TUI tree hides them too),
// except when --feature explicitly names one. Filters narrow the
// visible PRs; rollups (and Done) are computed over the visible set,
// while stack totals/blocking always use the full feature+repo group.
func (s *Service) ListPRs(filter PRListFilter) (PRListView, error) {
	if err := s.requireStore(); err != nil {
		return PRListView{}, err
	}
	status := strings.ToLower(strings.TrimSpace(filter.Status))
	if status != "" && !isValidDerivedStatus(status) {
		return PRListView{}, usageError("invalid_status",
			fmt.Sprintf("unknown derived status %q; valid statuses: %s", filter.Status, strings.Join(ValidDerivedStatuses(), ", ")),
			"Pass a SPEC section 7.1 status (or \"unknown\" for never-polled PRs) to --status")
	}
	repoFilter := strings.TrimSpace(filter.Repo)
	if repoFilter != "" && !ValidRepoName(repoFilter) {
		return PRListView{}, usageError("invalid_repo",
			fmt.Sprintf("invalid --repo %q: want <owner>/<repo>", filter.Repo), "")
	}
	featureFilter := strings.TrimSpace(filter.Feature)

	inputs, err := s.loadReadInputs()
	if err != nil {
		return PRListView{}, err
	}
	if featureFilter != "" {
		if _, _, ok := findFeatureDecoded(inputs.tracking, featureFilter); !ok {
			return PRListView{}, featureNotFoundError(featureFilter, inputs.tracking)
		}
	}
	now := s.now()
	all := buildDerivedPRs(inputs, now)
	order := repoOrder(inputs.cfg, inputs.tracking)

	view := PRListView{
		Features:  []FeatureListEntry{},
		Freshness: computeFreshness(inputs.state, inputs.cfg, now),
	}
	for _, f := range inputs.tracking.Features {
		if featureFilter != "" && f.Name != featureFilter {
			continue
		}
		if featureFilter == "" && f.Archived {
			continue
		}
		visible := []derivedPR{}
		for _, d := range all {
			if d.featureName != f.Name {
				continue
			}
			if repoFilter != "" && d.repo != repoFilter {
				continue
			}
			if status != "" && d.status != status {
				continue
			}
			if filter.OpenOnly && (d.status == string(engine.StatusMerged) || d.status == string(engine.StatusClosed)) {
				continue
			}
			visible = append(visible, d)
		}
		if len(visible) == 0 {
			if len(f.PRs) == 0 {
				fe := FeatureListEntry{
					Name: f.Name, Archived: f.Archived, Icon: strings.TrimSpace(f.Icon), Color: f.Color,
					StatusCounts: zeroStatusCounts(), Repos: []RepoListEntry{},
				}
				view.Features = append(view.Features, fe)
			}
			continue
		}
		// Repo groups in config order, PRs in stack order.
		byRepo := map[string][]derivedPR{}
		var featStatuses []string
		for _, d := range visible {
			byRepo[d.repo] = append(byRepo[d.repo], d)
			featStatuses = append(featStatuses, d.status)
		}
		fe := FeatureListEntry{
			Name: f.Name, Archived: f.Archived, Icon: strings.TrimSpace(f.Icon), Color: f.Color, Repos: []RepoListEntry{},
		}
		fr := rollupOf(featStatuses)
		fe.PRCount = fr.total
		fe.OpenCount = fr.open
		fe.MergedCount = fr.merged
		fe.ClosedCount = fr.closed
		fe.UnknownCount = fr.unknown
		fe.WorstStatus = fr.worst
		fe.StatusCounts = fr.counts
		fe.Done = fr.total >= 1 && fr.open == 0 && fr.unknown == 0
		for _, repo := range order {
			prs, ok := byRepo[repo]
			if !ok {
				continue
			}
			sort.SliceStable(prs, func(i, j int) bool { return prs[i].tracked.Stack < prs[j].tracked.Stack })
			var repoStatuses []string
			entries := make([]PRListEntry, 0, len(prs))
			for _, d := range prs {
				entries = append(entries, d.listEntry())
				repoStatuses = append(repoStatuses, d.status)
			}
			rr := rollupOf(repoStatuses)
			fe.Repos = append(fe.Repos, RepoListEntry{
				Repo:         repo,
				PRs:          entries,
				PRCount:      rr.total,
				OpenCount:    rr.open,
				MergedCount:  rr.merged,
				ClosedCount:  rr.closed,
				UnknownCount: rr.unknown,
				WorstStatus:  rr.worst,
				StatusCounts: rr.counts,
			})
			delete(byRepo, repo)
		}
		// Any repo missing from the order list (unparseable URL)
		// still belongs in the tree, appended deterministically.
		if len(byRepo) > 0 {
			repos := make([]string, 0, len(byRepo))
			for r := range byRepo {
				repos = append(repos, r)
			}
			sort.Strings(repos)
			for _, repo := range repos {
				prs := byRepo[repo]
				sort.SliceStable(prs, func(i, j int) bool { return prs[i].tracked.Stack < prs[j].tracked.Stack })
				var repoStatuses []string
				entries := make([]PRListEntry, 0, len(prs))
				for _, d := range prs {
					entries = append(entries, d.listEntry())
					repoStatuses = append(repoStatuses, d.status)
				}
				rr := rollupOf(repoStatuses)
				fe.Repos = append(fe.Repos, RepoListEntry{
					Repo: repo, PRs: entries, PRCount: rr.total, OpenCount: rr.open,
					MergedCount: rr.merged, ClosedCount: rr.closed, UnknownCount: rr.unknown,
					WorstStatus: rr.worst, StatusCounts: rr.counts,
				})
			}
		}
		view.Features = append(view.Features, fe)
	}
	return view, nil
}

// ShowPR resolves one PRREF and returns its full detail view
// (tracking entry + latest snapshot + derivation + stack neighbours).
func (s *Service) ShowPR(ref PRRef) (PRShowView, error) {
	if err := s.requireStore(); err != nil {
		return PRShowView{}, err
	}
	inputs, err := s.loadReadInputs()
	if err != nil {
		return PRShowView{}, err
	}
	resolved, err := ResolvePRRef(inputs.tracking, ref)
	if err != nil {
		return PRShowView{}, err
	}
	now := s.now()
	all := buildDerivedPRs(inputs, now)
	var target *derivedPR
	for i := range all {
		if all[i].featureName == resolved.Feature && all[i].tracked.URL == resolved.PR.URL {
			target = &all[i]
			break
		}
	}
	if target == nil {
		return PRShowView{}, usageError("pr_not_found",
			fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	requireCI := requireCIMap(inputs.cfg)
	rc, known := requireCI[target.repo]
	if !known {
		rc = true
	}

	view := PRShowView{
		URL:             target.tracked.URL,
		Number:          target.number,
		Title:           target.title(),
		Repo:            target.repo,
		Feature:         target.featureName,
		Status:          target.status,
		SnapshotPresent: target.snap.present,
		Stack:           target.tracked.Stack,
		StackTotal:      target.stackTotal,
		SelfReviewedAt:  target.tracked.SelfReviewedAt,
		TeamAskedAt:     target.tracked.TeamAskedAt,
		SnoozedUntil:    target.tracked.SnoozedUntil,
		WaitingSince:    target.snap.entry.WaitingSince,
		Reminder:        target.tracked.Reminder,
		Freshness:       computeFreshness(inputs.state, inputs.cfg, now),
	}
	view.Snoozed = target.snoozed

	// Additive vars view (A8): omitted entirely when no scope has
	// vars, keeping var-free goldens byte-identical.
	{
		var featureVars store.VarMap
		var featureHooks map[string][]store.HookConfig
		if f, _, ok := findFeatureDecoded(inputs.tracking, target.featureName); ok {
			featureVars = f.Vars
			featureHooks = f.Hooks
		}
		if hasAnyVars(inputs.cfg.Vars, featureVars, target.tracked.Vars) {
			vv := buildVarsView("pr", target.tracked.URL, target.featureName, inputs.cfg.Vars, featureVars, target.tracked.Vars)
			view.Vars = &vv
		}
		// Additive hooks view (A10 M3): list-hooks shape, omitted
		// entirely when no scope has hooks.
		if hasAnyHooks(inputs.cfg.Hooks, featureHooks, target.tracked.Hooks) {
			hv := hooksView("pr", target.tracked.URL, target.featureName, inputs.cfg.Hooks, featureHooks, target.tracked.Hooks)
			view.Hooks = &hv
		}
		// Additive custom-actions view (issue #26): the effective
		// set for this PR row, present only when non-empty.
		if av := actionsViewForRow("pr", target.featureName, target.tracked.URL, inputs.cfg.Actions, featureActionsOf(inputs.tracking, target.featureName), target.tracked.Actions, "pr"); av != nil {
			view.Actions = av
		}
	}

	// Derivation inputs + result.
	der := DerivationView{
		Status:               target.status,
		CICategory:           ciUnknown,
		RequireCI:            rc,
		CRReviewers:          []string{},
		PersistedCRReviewers: append([]string{}, target.snap.entry.CRReviewers...),
		BlockingPRs:          []int{},
		FailingChecks:        []string{},
	}
	if der.PersistedCRReviewers == nil {
		der.PersistedCRReviewers = []string{}
	}
	if target.snap.present {
		d := target.derived
		der.CICategory = string(d.CI)
		der.ReviewDecision = target.snap.pr.ReviewDecision
		der.Approved = d.Approved
		der.EffectiveChangesRequested = d.EffectiveChangesRequested
		der.ChangesRequestedBypassed = d.ChangesRequestedBypassed
		if len(d.CRReviewers) > 0 {
			der.CRReviewers = append([]string{}, d.CRReviewers...)
		}
		der.Ready = d.Ready
		der.Conflicting = d.Conflicting
		der.ReviewRequestCount = d.ReviewRequestCount
		der.StackBlocked = d.StackBlocked
		der.BlockedBy = d.BlockedBy
		if len(d.BlockingPRs) > 0 {
			der.BlockingPRs = append([]int{}, d.BlockingPRs...)
		}
		if len(d.FailingChecks) > 0 {
			der.FailingChecks = append([]string{}, d.FailingChecks...)
		}
		view.Snapshot = snapshotDetail(target.snap.pr, string(d.CI), d.FailingChecks)
	}
	view.Derivation = der

	// Stack neighbours: immediate predecessor/successor in stack
	// order within the same feature+repo. Independent PRs (stack 0)
	// have no stack neighbours and are never a neighbour.
	group := []derivedPR{}
	for _, d := range all {
		if d.featureName == target.featureName && d.repo == target.repo && d.tracked.Stack > 0 {
			group = append(group, d)
		}
	}
	sort.SliceStable(group, func(i, j int) bool { return group[i].tracked.Stack < group[j].tracked.Stack })
	for i, d := range group {
		if d.tracked.URL != target.tracked.URL {
			continue
		}
		if i > 0 {
			n := group[i-1]
			view.StackNeighbors.Lower = &StackNeighbor{
				URL: n.tracked.URL, Number: n.number, Title: n.title(),
				Repo: n.repo, Feature: n.featureName, Stack: n.tracked.Stack, Status: n.status,
			}
		}
		if i+1 < len(group) {
			n := group[i+1]
			view.StackNeighbors.Higher = &StackNeighbor{
				URL: n.tracked.URL, Number: n.number, Title: n.title(),
				Repo: n.repo, Feature: n.featureName, Stack: n.tracked.Stack, Status: n.status,
			}
		}
		break
	}
	return view, nil
}

func snapshotDetail(pr github.PR, ciCategory string, failing []string) *SnapshotDetail {
	sd := &SnapshotDetail{
		Number:          pr.Number,
		Title:           pr.Title,
		URL:             pr.URL,
		State:           pr.State,
		IsDraft:         pr.IsDraft,
		Mergeable:       pr.Mergeable,
		ReviewDecision:  pr.ReviewDecision,
		HeadRefOid:      pr.HeadRefOid,
		BaseRefOid:      pr.BaseRefOid,
		BaseRefName:     pr.BaseRefName,
		HeadRefName:     pr.HeadRefName,
		Additions:       pr.Additions,
		Deletions:       pr.Deletions,
		ChangedFiles:    pr.ChangedFiles,
		CICategory:      ciCategory,
		FailingChecks:   []string{},
		Checks:          []CheckView{},
		LatestReviews:   []ReviewView{},
		ReviewRequests:  []ReviewRequestView{},
		UnresolvedCount: pr.UnresolvedThreadCount,
	}
	if !pr.CreatedAt.IsZero() {
		t := pr.CreatedAt.UTC().Truncate(time.Second)
		sd.CreatedAt = &t
	}
	if !pr.UpdatedAt.IsZero() {
		t := pr.UpdatedAt.UTC().Truncate(time.Second)
		sd.UpdatedAt = &t
	}
	if len(failing) > 0 {
		sd.FailingChecks = append([]string{}, failing...)
	}
	for _, c := range pr.Checks {
		cv := CheckView{
			Name:       c.Name,
			Category:   string(engine.CategorizeCheck(c)),
			Kind:       c.Kind,
			Status:     c.Status,
			Conclusion: c.Conclusion,
			State:      c.State,
		}
		if !c.CompletedAt.IsZero() {
			t := c.CompletedAt.UTC().Truncate(time.Second)
			cv.CompletedAt = &t
		}
		sd.Checks = append(sd.Checks, cv)
	}
	for _, r := range pr.LatestReviews {
		rv := ReviewView{
			AuthorLogin:      r.AuthorLogin,
			State:            r.State,
			CommitOid:        r.CommitOid,
			ChangesRequested: r.State == "CHANGES_REQUESTED",
		}
		if !r.SubmittedAt.IsZero() {
			t := r.SubmittedAt.UTC().Truncate(time.Second)
			rv.SubmittedAt = &t
		}
		sd.LatestReviews = append(sd.LatestReviews, rv)
	}
	for _, req := range pr.ReviewRequests {
		sd.ReviewRequests = append(sd.ReviewRequests, ReviewRequestView{
			Kind: req.Kind, Login: req.Login, Slug: req.Slug,
		})
	}
	return sd
}
