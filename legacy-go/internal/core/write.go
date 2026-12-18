package core

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"pr-manager/internal/engine"
	"pr-manager/internal/github"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
)

// GitHub write operations (SPEC sections 3, 5, 10.2, 10.5, 10.6, 11,
// 12; Task 11): pr open/diff/re-request/approve/comment/merge as core
// functions the CLI (and, from Task 13, the TUI) call. Every write
// goes through GitHubOps (the real gh-backed github.Client by
// default); tests inject recording fakes or run the real client
// against the fake-gh stub and assert exact argv. This package never
// writes state.yaml — after a successful GitHub write it best-effort
// signals the daemon (SIGUSR1) so the daemon's own poll refreshes
// state (SPEC section 3).

// GitHubOps is the GitHub surface core writes need. *github.Client
// implements it; tests substitute recording fakes.
type GitHubOps interface {
	FetchRepoPRs(ctx context.Context, repo string, numbers []int) ([]github.PR, error)
	OpenPR(ctx context.Context, repo string, number int) error
	DiffPR(ctx context.Context, repo string, number int) (string, error)
	RequestReviewers(ctx context.Context, repo string, number int, users, teams []string) error
	ApprovePR(ctx context.Context, repo string, number int, bodyFile string) error
	CommentPR(ctx context.Context, repo string, number int, bodyFile string) error
	FetchPullRequestComments(ctx context.Context, repo string, number int) (github.PullRequestComments, error)
	CreateIssueComment(ctx context.Context, repo string, number int, bodyFile string) error
	ReplyToThread(ctx context.Context, threadID, body string) error
	MergePR(ctx context.Context, repo string, number int, method string, deleteBranch bool) error
}

// Machine codes for write failures (SPEC section 10.5/12).
const (
	CodeGHFailure          = "gh_failure"
	CodeNoReviewers        = "no_reviewers"
	CodeMissingBody        = "missing_body"
	CodeInvalidBody        = "invalid_body"
	CodeInvalidMergeMethod = "invalid_merge_method"
	CodeCINotGreen         = "ci_not_green"
	CodeConflicting        = "conflicting"
	CodeUnresolvedThreads  = "unresolved_threads"
	CodeAlreadyMerged      = "already_merged"
	CodeAlreadyClosed      = "already_closed"
	CodeStackBlocked       = "stack_blocked"
)

// ghFailure maps a gh/client error to exit 3 (SPEC section 10.5) with
// the sanitised detail surfaced (never token material — see
// github.SanitizeGHDetail).
func ghFailure(err error) *Error {
	return &Error{Code: CodeGHFailure, Message: github.SanitizeGHDetail(err.Error()), ExitCode: 3}
}

func (s *Service) githubOps() GitHubOps {
	if s != nil && s.GitHub != nil {
		return s.GitHub
	}
	return github.NewClient()
}

// SignalDaemon best-effort sends SIGUSR1 to the PID recorded in
// <config-dir>/daemon.pid so the daemon polls immediately after a
// successful GitHub write (SPEC sections 3, 6). Every failure —
// missing/unparseable pidfile, dead PID, permission — is silently
// ignored: the daemon may legitimately be absent.
func (s *Service) SignalDaemon() {
	if s == nil || s.Store == nil {
		return
	}
	data, err := os.ReadFile(s.Store.DaemonPIDPath())
	if err != nil {
		return
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return
	}
	pid, err := strconv.Atoi(fields[0])
	if err != nil || pid <= 0 {
		return
	}
	kill := s.Signal
	if kill == nil {
		kill = func(p int, sig syscall.Signal) error { return syscall.Kill(p, sig) }
	}
	_ = kill(pid, syscall.SIGUSR1)
}

// --- Result shapes ------------------------------------------------------------

// OpenResult is the outcome of pr open.
type OpenResult struct {
	PR  PR     `json:"pr"`
	URL string `json:"url"`
}

// DiffResult is the `pr diff --json` data object (SPEC section 10.2):
// exactly {patch, additions, deletions, files}. Patch is the raw
// `gh pr diff` output; the counts come from the PR snapshot (or a
// live client fetch when the PR was never polled).
type DiffResult struct {
	Patch     string `json:"patch"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Files     int    `json:"files"`
}

// ReRequestResult is the outcome of pr re-request. Users/Teams are
// the reviewer set that was POSTed (non-nil, possibly one empty);
// Fallback records that reviewRequests was empty and the set came
// from latestReviews logins (SPEC section 11).
type ReRequestResult struct {
	PR       PR       `json:"pr"`
	Users    []string `json:"users"`
	Teams    []string `json:"teams"`
	Fallback bool     `json:"fallback,omitempty"`
}

// ReviewResult is the outcome of pr approve / pr comment.
type ReviewResult struct {
	PR        PR     `json:"pr"`
	Operation string `json:"operation"` // "approve" | "comment"
}

// MergeOptions carries the CLI/TUI merge choices into core. Method ""
// means flag-absent (resolve config merge.method, then "merge");
// DeleteBranch is the --delete-branch flag (resolution is flag OR
// config merge.delete_branch — there is no --no-delete-branch in v1);
// Confirmed is --yes or the TUI modal's affirmative; OverrideStack is
// --override-stack (the TUI modal's second confirm).
type MergeOptions struct {
	Method        string
	DeleteBranch  bool
	Confirmed     bool
	OverrideStack bool
}

// MergeResult is the outcome of a successful pr merge, including the
// SPEC section 12 informational fields (review decision, CI summary,
// method, delete-branch).
type MergeResult struct {
	PR             PR     `json:"pr"`
	Method         string `json:"method"`
	DeleteBranch   bool   `json:"delete_branch"`
	StackBlocked   bool   `json:"stack_blocked"`
	BlockedBy      int    `json:"blocked_by,omitempty"`
	ReviewDecision string `json:"review_decision,omitempty"`
	CICategory     string `json:"ci_category"`
}

// BodyInput is an approve/comment body: exactly one of a text body
// (written to a 0600 temp file by core, deleted after the gh call) or
// an existing file path (passed to gh read-only, never deleted). Text
// is a pointer so an explicit empty --body is distinguishable from no
// --body at all.
type BodyInput struct {
	Text *string
	File string
}

// prepareBodyFile resolves a BodyInput to the --body-file path for gh.
// A text body is written to a fresh 0600 temp file whose cleanup
// removes it; a caller-supplied file is used directly with a no-op
// cleanup. The body text itself never enters argv (SPEC section 11).
func prepareBodyFile(body BodyInput, required bool) (path string, cleanup func(), err error) {
	noop := func() {}
	if body.Text != nil && body.File != "" {
		return "", noop, usageError(CodeInvalidBody, "pass only one of --body or --body-file", "")
	}
	if body.Text != nil {
		f, cerr := os.CreateTemp("", "pr-manager-body-*.txt")
		if cerr != nil {
			return "", noop, fmt.Errorf("create temp body file: %w", cerr)
		}
		path = f.Name()
		cleanup = func() { _ = os.Remove(path) }
		if _, werr := f.WriteString(*body.Text); werr != nil {
			_ = f.Close()
			cleanup()
			return "", noop, fmt.Errorf("write temp body file %s: %w", path, werr)
		}
		// CreateTemp already uses 0600; chmod explicitly so the mode
		// does not depend on any platform/umask variation.
		if cerr := f.Chmod(0o600); cerr != nil {
			_ = f.Close()
			cleanup()
			return "", noop, fmt.Errorf("chmod temp body file %s: %w", path, cerr)
		}
		if cerr := f.Close(); cerr != nil {
			cleanup()
			return "", noop, fmt.Errorf("close temp body file %s: %w", path, cerr)
		}
		return path, cleanup, nil
	}
	if body.File != "" {
		info, serr := os.Stat(body.File)
		if serr != nil {
			return "", noop, usageError(CodeInvalidBody, fmt.Sprintf("body file %q: %v", body.File, serr), "Pass an existing readable file with --body-file")
		}
		if !info.Mode().IsRegular() {
			return "", noop, usageError(CodeInvalidBody, fmt.Sprintf("body file %q is not a regular file", body.File), "Pass an existing readable file with --body-file")
		}
		return body.File, noop, nil
	}
	if required {
		return "", noop, usageError(CodeMissingBody, "pr comment requires a body: pass --body <text> or --body-file <path>", "Pass --body <text> or --body-file <path>")
	}
	return "", noop, nil
}

// loadSnapshotForURL returns the stored snapshot for a tracked URL
// (canonical fallback like the read join), or present=false when the
// PR was never polled / the snapshot is unusable.
func (s *Service) loadSnapshotForURL(url string) (github.PR, bool, error) {
	st, err := s.Store.LoadState()
	if err != nil {
		return github.PR{}, false, err
	}
	entry, ok := st.PRs[url]
	if !ok {
		if _, _, canonical, cerr := ParsePRURL(url); cerr == nil && canonical != url {
			entry, ok = st.PRs[canonical]
		}
	}
	if !ok {
		return github.PR{}, false, nil
	}
	pr, decodable := poll.SnapshotPR(entry.Snapshot)
	return pr, decodable, nil
}

// liveFetchOne fetches one PR live via the client (merge preflight,
// and reviewer/count fallbacks for never-polled PRs).
func (s *Service) liveFetchOne(ctx context.Context, repo string, number int) (github.PR, error) {
	prs, err := s.githubOps().FetchRepoPRs(ctx, repo, []int{number})
	if err != nil {
		return github.PR{}, ghFailure(err)
	}
	for _, pr := range prs {
		if pr.Number == number {
			return pr, nil
		}
	}
	return github.PR{}, &Error{
		Code:     CodeGHFailure,
		Message:  fmt.Sprintf("live fetch for %s#%d did not return the PR", repo, number),
		ExitCode: 3,
	}
}

// --- pr open ------------------------------------------------------------------

// OpenPR opens the PR in the browser: `gh pr view <n> --repo <r>
// --web` (SPEC section 11). Read-only from GitHub's perspective: no
// daemon signal is sent (SPEC section 3 signals writes only).
// OpenPRByURL opens a PR by raw URL without tracking resolution
// (issue #29): history entries may name PRs since untracked.
func (s *Service) OpenPRByURL(ctx context.Context, raw string) (OpenResult, error) {
	if err := s.requireStore(); err != nil {
		return OpenResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	repo, number, canonical, err := ParsePRURL(raw)
	if err != nil {
		return OpenResult{}, usageError("invalid_pr_url", err.Error(), "want https://github.com/<owner>/<repo>/pull/<number>")
	}
	if err := s.githubOps().OpenPR(ctx, repo, number); err != nil {
		return OpenResult{}, ghFailure(err)
	}
	return OpenResult{PR: PR{URL: canonical, Repo: repo, Number: number}, URL: canonical}, nil
}

func (s *Service) OpenPR(ctx context.Context, ref PRRef) (OpenResult, error) {
	if err := s.requireStore(); err != nil {
		return OpenResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return OpenResult{}, err
	}
	if err := s.githubOps().OpenPR(ctx, resolved.PR.Repo, resolved.PR.Number); err != nil {
		return OpenResult{}, ghFailure(err)
	}
	return OpenResult{PR: resolved.PR, URL: resolved.PR.URL}, nil
}

// --- pr diff ------------------------------------------------------------------

// DiffPR returns the raw `gh pr diff` patch plus diff counts (SPEC
// section 10.2). Counts come from the stored snapshot when present
// (the common, already-polled case — no extra gh call); for a
// never-polled PR they come from a live client fetch. The patch
// always comes from `gh pr diff`. No daemon signal (read-only).
func (s *Service) DiffPR(ctx context.Context, ref PRRef) (DiffResult, error) {
	if err := s.requireStore(); err != nil {
		return DiffResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return DiffResult{}, err
	}
	patch, err := s.githubOps().DiffPR(ctx, resolved.PR.Repo, resolved.PR.Number)
	if err != nil {
		return DiffResult{}, ghFailure(err)
	}
	snap, present, serr := s.loadSnapshotForURL(resolved.PR.URL)
	if serr != nil {
		return DiffResult{}, serr
	}
	if !present {
		live, lerr := s.liveFetchOne(ctx, resolved.PR.Repo, resolved.PR.Number)
		if lerr != nil {
			return DiffResult{}, lerr
		}
		snap = live
	}
	return DiffResult{
		Patch:     patch,
		Additions: snap.Additions,
		Deletions: snap.Deletions,
		Files:     snap.ChangedFiles,
	}, nil
}

// --- pr re-request ------------------------------------------------------------

// splitReviewRequests splits the snapshot's reviewRequests union into
// user logins and team slugs (SPEC sections 5, 11), deduplicated
// case-insensitively in first-seen order. Non-team kinds (User, Bot,
// Mannequin) carry a Login and go to users; Team/EnterpriseTeam carry
// a Slug and go to teams.
func splitReviewRequests(requests []github.ReviewRequest) (users, teams []string) {
	users, teams = []string{}, []string{}
	seenUser, seenTeam := map[string]bool{}, map[string]bool{}
	for _, req := range requests {
		if req.IsTeam() {
			slug := strings.TrimSpace(req.Slug)
			if slug == "" || seenTeam[strings.ToLower(slug)] {
				continue
			}
			seenTeam[strings.ToLower(slug)] = true
			teams = append(teams, slug)
			continue
		}
		login := strings.TrimSpace(req.Login)
		if login == "" || seenUser[strings.ToLower(login)] {
			continue
		}
		seenUser[strings.ToLower(login)] = true
		users = append(users, login)
	}
	return users, teams
}

// fallbackReviewerLogins returns past-reviewer logins from
// latestReviews (users only, deduplicated in first-seen order,
// excluding the PR author — SPEC section 11's "excluding the owner";
// the author is snap.AuthorLogin when the snapshot carries one,
// which the Task 11 GraphQL fetch now provides; snapshots recorded
// before that field existed simply exclude nobody).
func fallbackReviewerLogins(reviews []github.Review, authorLogin string) []string {
	out := []string{}
	seen := map[string]bool{}
	author := strings.ToLower(strings.TrimSpace(authorLogin))
	for _, rev := range reviews {
		login := strings.TrimSpace(rev.AuthorLogin)
		if login == "" {
			continue
		}
		key := strings.ToLower(login)
		if author != "" && key == author {
			continue
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, login)
	}
	return out
}

// ReRequestReview re-requests review from the PR's current reviewers
// (SPEC section 11): the stored snapshot's reviewRequests split by
// kind (users via reviewers[], teams via team_reviewers[], one POST
// per kind — see github.Client.RequestReviewers). When the snapshot
// has no requests, the set falls back to latestReviews logins
// (excluding the PR author). A never-polled PR's set comes from a
// live client fetch. An empty set is exit 2 (code no_reviewers)
// and no gh write happens. The explicit command
// IS the confirmation (SPEC sections 10.6, 12: no --yes, no prompt).
// On success the daemon is signalled (SPEC section 3).
func (s *Service) ReRequestReview(ctx context.Context, ref PRRef) (ReRequestResult, error) {
	if err := s.requireStore(); err != nil {
		return ReRequestResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ReRequestResult{}, err
	}
	snap, present, serr := s.loadSnapshotForURL(resolved.PR.URL)
	if serr != nil {
		return ReRequestResult{}, serr
	}
	if !present {
		live, lerr := s.liveFetchOne(ctx, resolved.PR.Repo, resolved.PR.Number)
		if lerr != nil {
			return ReRequestResult{}, lerr
		}
		snap = live
	}
	users, teams := splitReviewRequests(snap.ReviewRequests)
	fallback := false
	if len(users) == 0 && len(teams) == 0 {
		fallback = true
		users = fallbackReviewerLogins(snap.LatestReviews, snap.AuthorLogin)
	}
	if len(users) == 0 && len(teams) == 0 {
		return ReRequestResult{}, usageError(CodeNoReviewers,
			fmt.Sprintf("no reviewers to re-request on %s#%d (no current review requests and no past reviewers in the latest snapshot)", resolved.PR.Repo, resolved.PR.Number),
			"Request reviewers on GitHub first, or wait for the daemon to poll this PR")
	}
	if err := s.githubOps().RequestReviewers(ctx, resolved.PR.Repo, resolved.PR.Number, users, teams); err != nil {
		return ReRequestResult{}, ghFailure(err)
	}
	s.SignalDaemon()
	return ReRequestResult{PR: resolved.PR, Users: users, Teams: teams, Fallback: fallback}, nil
}

// --- pr approve / pr comment --------------------------------------------------

// ApprovePR approves via `gh pr review --approve` with the body (if
// any) by --body-file (SPEC section 11). Approve has no preflight
// blocks (SPEC section 12). On success the daemon is signalled.
func (s *Service) ApprovePR(ctx context.Context, ref PRRef, body BodyInput) (ReviewResult, error) {
	if err := s.requireStore(); err != nil {
		return ReviewResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ReviewResult{}, err
	}
	path, cleanup, err := prepareBodyFile(body, false)
	if err != nil {
		return ReviewResult{}, err
	}
	defer cleanup()
	if err := s.githubOps().ApprovePR(ctx, resolved.PR.Repo, resolved.PR.Number, path); err != nil {
		return ReviewResult{}, ghFailure(err)
	}
	s.SignalDaemon()
	return ReviewResult{PR: resolved.PR, Operation: "approve"}, nil
}

// CommentPR posts a PR-level review comment via `gh pr review
// --comment --body-file` (SPEC section 11). A body is required
// (--body or --body-file); missing body is exit 2 before any gh
// call. On success the daemon is signalled.
func (s *Service) CommentPR(ctx context.Context, ref PRRef, body BodyInput) (ReviewResult, error) {
	if err := s.requireStore(); err != nil {
		return ReviewResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return ReviewResult{}, err
	}
	path, cleanup, err := prepareBodyFile(body, true)
	if err != nil {
		return ReviewResult{}, err
	}
	defer cleanup()
	if err := s.githubOps().CommentPR(ctx, resolved.PR.Repo, resolved.PR.Number, path); err != nil {
		return ReviewResult{}, ghFailure(err)
	}
	s.SignalDaemon()
	return ReviewResult{PR: resolved.PR, Operation: "comment"}, nil
}

// --- pr merge -----------------------------------------------------------------

// resolveMergeMethod applies flag > config merge.method > merge. An
// invalid flag or config value is exit 2.
func resolveMergeMethod(flag string, cfg store.Config) (string, error) {
	if m := strings.ToLower(strings.TrimSpace(flag)); m != "" {
		if !github.ValidMergeMethod(m) {
			return "", usageError(CodeInvalidMergeMethod,
				fmt.Sprintf("invalid merge method %q: want merge, squash, or rebase", flag),
				"Pass --method merge|squash|rebase")
		}
		return m, nil
	}
	if m := strings.ToLower(strings.TrimSpace(cfg.Merge.Method)); m != "" {
		if !github.ValidMergeMethod(m) {
			return "", usageError(CodeInvalidMergeMethod,
				fmt.Sprintf("config merge.method %q is invalid: want merge, squash, or rebase", cfg.Merge.Method),
				"Fix merge.method in config.yaml")
		}
		return m, nil
	}
	return "merge", nil
}

func liveFailingCheckNames(checks []github.Check) []string {
	names := []string{}
	for _, check := range checks {
		if engine.CategorizeCheck(check) == engine.CheckFailed && strings.TrimSpace(check.Name) != "" {
			names = append(names, check.Name)
		}
	}
	sort.Strings(names)
	return names
}

// MergeHardBlock is one SPEC section 12 hard block holding at live
// preflight time. Code is the machine code (already_merged /
// already_closed / ci_not_green / conflicting /
// unresolved_threads); Message is human-readable and names the
// concrete cause.
type MergeHardBlock struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// MergePreflightView is the live merge preflight (SPEC section 12;
// Task 13): everything the TUI merge modal shows and everything
// MergePR enforces, from one shared live fetch. HardBlocks lists
// every hard block that holds, in SPEC section 12 order
// (already_merged/already_closed alone when the live PR is not
// OPEN, else ci_not_green, conflicting, unresolved_threads);
// StackBlocked is
// the warning that needs an explicit override. Method and
// DeleteBranch are the resolved values MergePR would use (flag >
// config merge.method > merge; flag OR config delete_branch — the
// exported MergePreflight takes no flag values, so resolution there
// is config-based, exactly what the TUI modal displays).
type MergePreflightView struct {
	PR                    PR               `json:"pr"`
	Feature               string           `json:"feature"`
	ReviewDecision        string           `json:"review_decision,omitempty"`
	State                 string           `json:"state,omitempty"`
	IsDraft               bool             `json:"is_draft"`
	Mergeable             string           `json:"mergeable,omitempty"`
	CICategory            string           `json:"ci_category"`
	CheckCount            int              `json:"check_count"`
	FailingChecks         []string         `json:"failing_checks"`
	UnresolvedCount       int              `json:"unresolved_count"`
	Conflicting           bool             `json:"conflicting"`
	HardBlocks            []MergeHardBlock `json:"hard_blocks"`
	StackBlocked          bool             `json:"stack_blocked"`
	BlockedBy             int              `json:"blocked_by,omitempty"`
	LowestPositionBlocker int              `json:"lowest_position_blocker,omitempty"`
	BlockingPRs           []int            `json:"blocking_prs,omitempty"`
	Method                string           `json:"method"`
	DeleteBranch          bool             `json:"delete_branch"`
}

// HardBlocked reports whether any SPEC section 12 hard block holds.
func (v MergePreflightView) HardBlocked() bool { return len(v.HardBlocks) > 0 }

// MergePreflight runs the live SPEC section 12 preflight for ref
// (one live fetch, reads only — never calls gh pr merge) and returns
// the full state the TUI merge modal displays. It is the same
// preflight MergePR enforces; the CLI-shaped errors (exit 2 invalid
// method from config, exit 3 live-fetch failure) propagate.
func (s *Service) MergePreflight(ctx context.Context, ref PRRef) (MergePreflightView, error) {
	return s.mergePreflight(ctx, ref, MergeOptions{})
}

// mergePreflight is the shared implementation behind MergePreflight
// and MergePR (Task 13 refactor: additive, no safeguard logic
// duplicated between the TUI modal and the CLI). opts.Method /
// opts.DeleteBranch are the caller's flag values; MergePreflight
// passes the zero MergeOptions so config resolution shows through.
func (s *Service) mergePreflight(ctx context.Context, ref PRRef, opts MergeOptions) (MergePreflightView, error) {
	if err := s.requireStore(); err != nil {
		return MergePreflightView{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	inputs, err := s.loadReadInputs()
	if err != nil {
		return MergePreflightView{}, err
	}
	resolved, err := ResolvePRRef(inputs.tracking, ref)
	if err != nil {
		return MergePreflightView{}, err
	}
	repo, number := resolved.PR.Repo, resolved.PR.Number

	method, err := resolveMergeMethod(opts.Method, inputs.cfg)
	if err != nil {
		return MergePreflightView{}, err
	}
	deleteBranch := opts.DeleteBranch || inputs.cfg.Merge.DeleteBranch
	requireCI := true
	if rc, known := requireCIMap(inputs.cfg)[repo]; known {
		requireCI = rc
	}

	// Live preflight re-fetch of this one PR (SPEC section 12).
	live, err := s.liveFetchOne(ctx, repo, number)
	if err != nil {
		return MergePreflightView{}, err
	}

	ciCategory := engine.CIRollup(live.Checks, requireCI)
	failing := liveFailingCheckNames(live.Checks)
	blocks := []MergeHardBlock{}
	// Non-OPEN live state is the sole hard block: the other checks
	// are meaningless on a finished PR (a just-merged PR normally
	// has green checks, no conflicts, 0 unresolved threads).
	// Empty State (older fakes/snapshots) is not treated as closed.
	if live.State == "MERGED" || live.State == "CLOSED" {
		code, label := CodeAlreadyClosed, "already closed (unmerged)"
		if live.State == "MERGED" {
			code, label = CodeAlreadyMerged, "already merged"
		}
		blocks = append(blocks, MergeHardBlock{code,
			fmt.Sprintf("%s: PR is %s", code, label)})
	} else if ciCategory == engine.CIFailed || ciCategory == engine.CIPending {
		msg := fmt.Sprintf("CI is %s", string(ciCategory))
		if len(failing) > 0 {
			msg += fmt.Sprintf(" (failing checks: %s)", strings.Join(failing, ", "))
		} else if len(live.Checks) == 0 {
			msg += " (zero checks on a require_ci repo)"
		}
		blocks = append(blocks, MergeHardBlock{CodeCINotGreen, "ci_not_green: " + msg})
	}
	if live.State != "MERGED" && live.State != "CLOSED" && live.Mergeable == "CONFLICTING" {
		blocks = append(blocks, MergeHardBlock{CodeConflicting, "conflicting: PR has merge conflicts"})
	}
	if live.State != "MERGED" && live.State != "CLOSED" && live.UnresolvedThreadCount > 0 {
		blocks = append(blocks, MergeHardBlock{CodeUnresolvedThreads,
			fmt.Sprintf("unresolved_threads: %d unresolved review thread(s)", live.UnresolvedThreadCount)})
	}

	// Stack warning: lower open siblings in the same feature+repo.
	// Positions come from tracking; sibling open/closed state comes
	// from state.yaml snapshots ("" = no snapshot = never blocks,
	// per engine.AnalyzeStack).
	stack := engine.StackResult{BlockingPRs: []int{}}
	if feature, _, ok := findFeatureDecoded(inputs.tracking, resolved.Feature); ok {
		siblings := []engine.Sibling{}
		for _, sib := range feature.PRs {
			sRepo, sNumber, _, serr := ParsePRURL(sib.URL)
			if serr != nil || sRepo != repo {
				continue
			}
			state := ""
			if info := inputs.snapshotFor(sib); info.present {
				state = info.pr.State
			}
			siblings = append(siblings, engine.Sibling{Number: sNumber, Position: sib.Stack, State: state})
		}
		stack = engine.AnalyzeStack(resolved.PR.Stack, siblings)
	}

	return MergePreflightView{
		PR:                    resolved.PR,
		Feature:               resolved.Feature,
		ReviewDecision:        live.ReviewDecision,
		State:                 live.State,
		IsDraft:               live.IsDraft,
		Mergeable:             live.Mergeable,
		CICategory:            string(ciCategory),
		CheckCount:            len(live.Checks),
		FailingChecks:         failing,
		UnresolvedCount:       live.UnresolvedThreadCount,
		Conflicting:           live.State != "MERGED" && live.State != "CLOSED" && live.Mergeable == "CONFLICTING",
		HardBlocks:            blocks,
		StackBlocked:          stack.Blocked,
		BlockedBy:             stack.BlockedBy,
		LowestPositionBlocker: stack.LowestPositionBlocker,
		BlockingPRs:           stack.BlockingPRs,
		Method:                method,
		DeleteBranch:          deleteBranch,
	}, nil
}

// MergePR merges with the SPEC section 12 safeguards, via the shared
// live preflight above:
//
//   - Hard blocks exit 4 and `gh pr merge` is never invoked:
//     already_merged / already_closed (live state not OPEN — the
//     sole block when it holds), ci_not_green (CI failed or
//     pending — with the require_ci=false zero-check exception: CI
//     "none" passes, but any existing failed/pending check still
//     blocks), conflicting, unresolved_threads. When several hard
//     blocks hold, the error code is the first in SPEC section 12
//     order (already_merged, already_closed, ci_not_green,
//     conflicting, unresolved_threads) and the message names every
//     block that holds.
//   - stack_blocked (a lower open sibling in the same feature+repo)
//     requires OverrideStack, else exit 4.
//   - confirmation_required when not confirmed.
//
// Ordering choice (documented at the Task 11 brief's request): hard
// blocks first, then stack_blocked, then confirmation_required —
// i.e. confirmation is reported only when the merge would otherwise
// proceed. Preflight performs reads only, so reporting the concrete
// block to an unconfirmed caller leaks nothing and avoids forcing
// the caller to fix confirmation before learning why the merge is
// refused. Method resolution: flag > config merge.method > merge;
// delete-branch: flag OR config merge.delete_branch. On success the
// daemon is signalled (SPEC section 3).
func (s *Service) MergePR(ctx context.Context, ref PRRef, opts MergeOptions) (MergeResult, error) {
	if err := s.requireStore(); err != nil {
		return MergeResult{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	pf, err := s.mergePreflight(ctx, ref, opts)
	if err != nil {
		return MergeResult{}, err
	}
	repo, number := pf.PR.Repo, pf.PR.Number

	if len(pf.HardBlocks) > 0 {
		msgs := make([]string, len(pf.HardBlocks))
		for i, b := range pf.HardBlocks {
			msgs[i] = b.Message
		}
		return MergeResult{}, &Error{
			Code:     pf.HardBlocks[0].Code,
			Message:  strings.Join(msgs, "; "),
			Hint:     "Fix the block(s) above and retry; gh pr merge was not called",
			ExitCode: 4,
		}
	}
	if pf.StackBlocked && !opts.OverrideStack {
		return MergeResult{}, &Error{
			Code: CodeStackBlocked,
			Message: fmt.Sprintf("stack_blocked: #%d is blocked by #%d (lowest-position blocker #%d) in feature %q / %s",
				number, pf.BlockedBy, pf.LowestPositionBlocker, pf.Feature, repo),
			Hint:     "Merge the lower PR first, or pass --override-stack to merge anyway; gh pr merge was not called",
			ExitCode: 4,
		}
	}
	if !opts.Confirmed {
		return MergeResult{}, confirmationError(
			fmt.Sprintf("merging %s#%d requires confirmation", repo, number),
			"Pass --yes to merge it (non-interactive runs never prompt); gh pr merge was not called")
	}

	if err := s.githubOps().MergePR(ctx, repo, number, pf.Method, pf.DeleteBranch); err != nil {
		return MergeResult{}, ghFailure(err)
	}
	s.SignalDaemon()
	return MergeResult{
		PR:             pf.PR,
		Method:         pf.Method,
		DeleteBranch:   pf.DeleteBranch,
		StackBlocked:   pf.StackBlocked,
		BlockedBy:      pf.BlockedBy,
		ReviewDecision: pf.ReviewDecision,
		CICategory:     pf.CICategory,
	}, nil
}
