package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

// Task 11 core write tests (SPEC sections 11-12): a recording fake
// GitHubOps proves exact call arguments, body temp-file creation
// (0600, deleted after) and passthrough, re-request reviewer sets
// (user/team/mixed/fallback/empty), merge live-preflight blocks
// (merge never called), method/delete-branch resolution, and
// post-write SIGUSR1 to a real signal listener. The github layer's
// exact gh argv is asserted in internal/github/write_test.go against
// the fake-gh stub; CLI end-to-end argv assertions live in
// pr_write_cmd_test.go.

type fakeGitHubOps struct {
	fetched  []github.PR
	fetchErr error

	openErr    error
	diffErr    error
	diffPatch  string
	requestErr error
	approveErr error
	commentErr error
	mergeErr   error

	calls       []string
	fetchCalls  int
	openCalls   int
	diffCalls   int
	requestCall int

	reqUsers   []string
	reqTeams   []string
	reqRepo    string
	reqNumber  int
	mergeCalls int
	mergeRepo  string
	mergeNum   int
	mergeMeth  string
	mergeDel   bool

	// body-file observations captured DURING the approve/comment call
	approveCalls    int
	approveBodyFile string
	approveBodyMode os.FileMode
	approveBodyText string
	commentCalls    int
	commentBodyFile string
	commentBodyMode os.FileMode
	commentBodyText string

	fetchedComments      github.PullRequestComments
	fetchCommentsErr     error
	fetchCommentsCalls   int
	issueCommentErr      error
	issueCommentCalls    int
	issueCommentBodyText string
	replyErr             error
	replyCalls           int
	replyThreadID        string
	replyBody            string
}

func (f *fakeGitHubOps) FetchRepoPRs(_ context.Context, repo string, numbers []int) ([]github.PR, error) {
	f.calls = append(f.calls, fmt.Sprintf("fetch %s %v", repo, numbers))
	f.fetchCalls++
	if f.fetchErr != nil {
		return nil, f.fetchErr
	}
	var out []github.PR
	for _, n := range numbers {
		for _, pr := range f.fetched {
			if pr.Number == n {
				out = append(out, pr)
			}
		}
	}
	return out, nil
}

func (f *fakeGitHubOps) OpenPR(_ context.Context, repo string, number int) error {
	f.calls = append(f.calls, fmt.Sprintf("open %s#%d", repo, number))
	f.openCalls++
	return f.openErr
}

func (f *fakeGitHubOps) DiffPR(_ context.Context, repo string, number int) (string, error) {
	f.calls = append(f.calls, fmt.Sprintf("diff %s#%d", repo, number))
	f.diffCalls++
	if f.diffErr != nil {
		return "", f.diffErr
	}
	return f.diffPatch, nil
}

func (f *fakeGitHubOps) RequestReviewers(_ context.Context, repo string, number int, users, teams []string) error {
	f.calls = append(f.calls, fmt.Sprintf("request %s#%d users=%v teams=%v", repo, number, users, teams))
	f.requestCall++
	f.reqRepo, f.reqNumber = repo, number
	f.reqUsers = append([]string{}, users...)
	f.reqTeams = append([]string{}, teams...)
	return f.requestErr
}

func observeBodyFile(path string) (os.FileMode, string) {
	if path == "" {
		return 0, ""
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0, ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return info.Mode().Perm(), ""
	}
	return info.Mode().Perm(), string(data)
}

func (f *fakeGitHubOps) ApprovePR(_ context.Context, repo string, number int, bodyFile string) error {
	f.calls = append(f.calls, fmt.Sprintf("approve %s#%d file=%q", repo, number, bodyFile))
	f.approveCalls++
	f.approveBodyFile = bodyFile
	f.approveBodyMode, f.approveBodyText = observeBodyFile(bodyFile)
	return f.approveErr
}

func (f *fakeGitHubOps) CommentPR(_ context.Context, repo string, number int, bodyFile string) error {
	f.calls = append(f.calls, fmt.Sprintf("comment %s#%d file=%q", repo, number, bodyFile))
	f.commentCalls++
	f.commentBodyFile = bodyFile
	f.commentBodyMode, f.commentBodyText = observeBodyFile(bodyFile)
	return f.commentErr
}

func (f *fakeGitHubOps) FetchPullRequestComments(_ context.Context, repo string, number int) (github.PullRequestComments, error) {
	f.calls = append(f.calls, fmt.Sprintf("fetchcomments %s#%d", repo, number))
	f.fetchCommentsCalls++
	if f.fetchCommentsErr != nil {
		return github.PullRequestComments{}, f.fetchCommentsErr
	}
	return f.fetchedComments, nil
}

func (f *fakeGitHubOps) CreateIssueComment(_ context.Context, repo string, number int, bodyFile string) error {
	f.calls = append(f.calls, fmt.Sprintf("issuecomment %s#%d file=%q", repo, number, bodyFile))
	f.issueCommentCalls++
	_, f.issueCommentBodyText = observeBodyFile(bodyFile)
	return f.issueCommentErr
}

func (f *fakeGitHubOps) ReplyToThread(_ context.Context, threadID, body string) error {
	f.calls = append(f.calls, fmt.Sprintf("reply thread=%s body=%q", threadID, body))
	f.replyCalls++
	f.replyThreadID = threadID
	f.replyBody = body
	return f.replyErr
}

func (f *fakeGitHubOps) MergePR(_ context.Context, repo string, number int, method string, deleteBranch bool) error {
	f.calls = append(f.calls, fmt.Sprintf("merge %s#%d --%s del=%v", repo, number, method, deleteBranch))
	f.mergeCalls++
	f.mergeRepo, f.mergeNum, f.mergeMeth, f.mergeDel = repo, number, method, deleteBranch
	return f.mergeErr
}

const writeRepo = "delightiq/diq-backend"

var (
	writeRef7002 = PRRef{Raw: "delightiq/diq-backend#7002"}
	writeRef7003 = PRRef{Raw: "delightiq/diq-backend#7003"}
)

// newWriteService builds a service on a temp store with a fake
// GitHubOps and a two-PR stack (7002 at 1, 7003 at 2, same feature).
// configYAML nil means a minimal default (backend repo, require_ci
// default true, no merge block).
func newWriteService(t *testing.T, fake *fakeGitHubOps, configYAML string) (*Service, *store.Store) {
	t.Helper()
	svc, s, _ := newTestService(t, baseTime)
	svc.GitHub = fake
	if configYAML == "" {
		configYAML = "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\n"
	}
	writeFile(t, s.ConfigPath(), configYAML)
	writeFile(t, s.TrackingPath(), `tracking_version: 1
features:
  - name: F
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
      - url: https://github.com/delightiq/diq-backend/pull/7003
        stack: 2
`)
	return svc, s
}

func seedSnapshot(t *testing.T, s *store.Store, url string, pr github.PR) {
	t.Helper()
	st := &store.State{StateVersion: 1, PRs: map[string]store.StatePR{
		url: {Snapshot: pr},
	}}
	if err := s.SaveState(st); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}
}

func greenCheck() github.Check {
	return github.Check{Name: "ci", Kind: "CheckRun", Status: "COMPLETED", Conclusion: "SUCCESS"}
}

func failedCheck() github.Check {
	return github.Check{Name: "test", Kind: "CheckRun", Status: "COMPLETED", Conclusion: "FAILURE"}
}

func pendingCheck() github.Check {
	return github.Check{Name: "ci", Kind: "CheckRun", Status: "IN_PROGRESS", Conclusion: ""}
}

func livePR(number int, checks []github.Check) github.PR {
	return github.PR{
		Number:         number,
		Title:          fmt.Sprintf("PR %d", number),
		URL:            fmt.Sprintf("https://github.com/%s/pull/%d", writeRepo, number),
		State:          "OPEN",
		Mergeable:      "MERGEABLE",
		ReviewDecision: "APPROVED",
		Checks:         checks,
	}
}

func errCodeAndExit(t *testing.T, err error) (string, int) {
	t.Helper()
	if err == nil {
		t.Fatal("want error, got nil")
	}
	return errCode(t, err), errExit(t, err)
}

func TestOpenAndDiffCore(t *testing.T) {
	fake := &fakeGitHubOps{diffPatch: "the-patch\n"}
	svc, s := newWriteService(t, fake, "")

	opened, err := svc.OpenPR(context.Background(), writeRef7002)
	if err != nil {
		t.Fatalf("OpenPR: %v", err)
	}
	if opened.URL != backend7002 || fake.openCalls != 1 {
		t.Fatalf("open = %+v calls=%v", opened, fake.calls)
	}

	// Diff counts from snapshot (no live fetch).
	seedSnapshot(t, s, backend7002, github.PR{
		Number: 7002, State: "OPEN", Additions: 120, Deletions: 30, ChangedFiles: 4,
	})
	d, err := svc.DiffPR(context.Background(), writeRef7002)
	if err != nil {
		t.Fatalf("DiffPR: %v", err)
	}
	if d.Patch != "the-patch\n" || d.Additions != 120 || d.Deletions != 30 || d.Files != 4 {
		t.Fatalf("diff = %+v, want patch + snapshot counts", d)
	}
	if fake.fetchCalls != 0 {
		t.Errorf("fetchCalls = %d, want 0 (snapshot counts)", fake.fetchCalls)
	}

	// Never-polled PR: counts from a live client fetch.
	fake.fetched = []github.PR{{Number: 7003, Additions: 7, Deletions: 1, ChangedFiles: 2}}
	d, err = svc.DiffPR(context.Background(), writeRef7003)
	if err != nil {
		t.Fatalf("DiffPR live counts: %v", err)
	}
	if d.Additions != 7 || d.Deletions != 1 || d.Files != 2 || fake.fetchCalls != 1 {
		t.Fatalf("diff live = %+v fetchCalls=%d", d, fake.fetchCalls)
	}
}

func TestReRequestReviewerSets(t *testing.T) {
	cases := []struct {
		name         string
		snap         github.PR
		wantUsers    []string
		wantTeams    []string
		wantFallback bool
	}{
		{
			name: "user only",
			snap: github.PR{Number: 7002, State: "OPEN", ReviewRequests: []github.ReviewRequest{
				{Kind: "User", Login: "carol"},
			}},
			wantUsers: []string{"carol"},
			wantTeams: []string{},
		},
		{
			name: "team only",
			snap: github.PR{Number: 7002, State: "OPEN", ReviewRequests: []github.ReviewRequest{
				{Kind: "Team", Slug: "platform-team"},
			}},
			wantUsers: []string{},
			wantTeams: []string{"platform-team"},
		},
		{
			name: "mixed with dedupe",
			snap: github.PR{Number: 7002, State: "OPEN", ReviewRequests: []github.ReviewRequest{
				{Kind: "User", Login: "carol"},
				{Kind: "Team", Slug: "backend-reviewers"},
				{Kind: "User", Login: "Carol"}, // case-insensitive dupe
				{Kind: "Bot", Login: "dependabot"},
			}},
			wantUsers: []string{"carol", "dependabot"},
			wantTeams: []string{"backend-reviewers"},
		},
		{
			name: "fallback to latestReviews excluding author",
			snap: github.PR{Number: 7002, State: "OPEN", AuthorLogin: "owner1",
				LatestReviews: []github.Review{
					{AuthorLogin: "alice", State: "APPROVED"},
					{AuthorLogin: "bob", State: "CHANGES_REQUESTED"},
					{AuthorLogin: "owner1", State: "COMMENTED"},
					{AuthorLogin: "alice", State: "APPROVED"},
					{AuthorLogin: "", State: "CHANGES_REQUESTED"},
				}},
			wantUsers:    []string{"alice", "bob"},
			wantTeams:    []string{},
			wantFallback: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeGitHubOps{}
			svc, s := newWriteService(t, fake, "")
			seedSnapshot(t, s, backend7002, tc.snap)

			res, err := svc.ReRequestReview(context.Background(), writeRef7002)
			if err != nil {
				t.Fatalf("ReRequestReview: %v", err)
			}
			if fmt.Sprint(res.Users) != fmt.Sprint(tc.wantUsers) || fmt.Sprint(res.Teams) != fmt.Sprint(tc.wantTeams) {
				t.Fatalf("result users=%v teams=%v, want %v/%v", res.Users, res.Teams, tc.wantUsers, tc.wantTeams)
			}
			if res.Fallback != tc.wantFallback {
				t.Errorf("fallback = %v, want %v", res.Fallback, tc.wantFallback)
			}
			if fake.requestCall != 1 || fake.reqRepo != writeRepo || fake.reqNumber != 7002 {
				t.Fatalf("request call = repo %q num %d calls=%d (%v)", fake.reqRepo, fake.reqNumber, fake.requestCall, fake.calls)
			}
		})
	}
}

func TestReRequestEmptySetExit2NoWrite(t *testing.T) {
	cases := []struct {
		name string
		snap github.PR
	}{
		{"nothing at all", github.PR{Number: 7002, State: "OPEN"}},
		{"only the author reviewed", github.PR{Number: 7002, State: "OPEN", AuthorLogin: "owner1",
			LatestReviews: []github.Review{{AuthorLogin: "owner1", State: "COMMENTED"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeGitHubOps{}
			svc, s := newWriteService(t, fake, "")
			seedSnapshot(t, s, backend7002, tc.snap)

			_, err := svc.ReRequestReview(context.Background(), writeRef7002)
			code, exit := errCodeAndExit(t, err)
			if exit != 2 || code != CodeNoReviewers {
				t.Fatalf("err code=%q exit=%d, want no_reviewers/2 (%v)", code, exit, err)
			}
			if !strings.Contains(err.Error(), "no reviewers to re-request") {
				t.Errorf("err = %q, want 'no reviewers to re-request'", err)
			}
			if fake.requestCall != 0 {
				t.Errorf("request calls = %d, want 0", fake.requestCall)
			}
		})
	}
}

func TestApproveCommentBodyTempFiles(t *testing.T) {
	fake := &fakeGitHubOps{}
	svc, _ := newWriteService(t, fake, "")
	ctx := context.Background()
	body := "secret review body"

	// Approve with --body: temp file 0600 during the call, gone after.
	res, err := svc.ApprovePR(ctx, writeRef7002, BodyInput{Text: &body})
	if err != nil {
		t.Fatalf("ApprovePR: %v", err)
	}
	if res.Operation != "approve" {
		t.Errorf("operation = %q", res.Operation)
	}
	if fake.approveBodyMode != 0o600 {
		t.Errorf("temp body mode = %o, want 600", fake.approveBodyMode)
	}
	if fake.approveBodyText != body {
		t.Errorf("temp body content = %q, want the body text", fake.approveBodyText)
	}
	if _, err := os.Stat(fake.approveBodyFile); !os.IsNotExist(err) {
		t.Errorf("temp body file %q still exists after approve (stat err=%v)", fake.approveBodyFile, err)
	}
	for _, call := range fake.calls {
		if strings.Contains(call, body) {
			t.Errorf("body leaked into recorded gh arguments: %q", call)
		}
	}

	// Comment with --body: same temp discipline.
	if _, err := svc.CommentPR(ctx, writeRef7002, BodyInput{Text: &body}); err != nil {
		t.Fatalf("CommentPR: %v", err)
	}
	if fake.commentBodyMode != 0o600 || fake.commentBodyText != body {
		t.Errorf("comment temp = mode %o text %q, want 600 + body", fake.commentBodyMode, fake.commentBodyText)
	}
	if _, err := os.Stat(fake.commentBodyFile); !os.IsNotExist(err) {
		t.Errorf("comment temp file still exists after call")
	}

	// Approve with no body: empty body-file path.
	if _, err := svc.ApprovePR(ctx, writeRef7002, BodyInput{}); err != nil {
		t.Fatalf("ApprovePR no body: %v", err)
	}
	if fake.approveBodyFile != "" {
		t.Errorf("no-body approve file = %q, want empty", fake.approveBodyFile)
	}

	// --body-file passthrough: used directly, never deleted.
	userFile := filepath.Join(t.TempDir(), "mine.txt")
	if err := os.WriteFile(userFile, []byte("from disk"), 0o644); err != nil {
		t.Fatalf("write user body file: %v", err)
	}
	if _, err := svc.CommentPR(ctx, writeRef7002, BodyInput{File: userFile}); err != nil {
		t.Fatalf("CommentPR file: %v", err)
	}
	if fake.commentBodyFile != userFile || fake.commentBodyText != "from disk" {
		t.Errorf("comment file passthrough = %q %q, want %q from disk", fake.commentBodyFile, fake.commentBodyText, userFile)
	}
	if data, err := os.ReadFile(userFile); err != nil || string(data) != "from disk" {
		t.Errorf("user body file after comment = %q err=%v, want intact", data, err)
	}
}

func TestApproveCommentBodyValidation(t *testing.T) {
	fake := &fakeGitHubOps{}
	svc, _ := newWriteService(t, fake, "")
	ctx := context.Background()
	body := "x"
	file := filepath.Join(t.TempDir(), "f.txt")
	if err := os.WriteFile(file, []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Comment without any body: exit 2, no gh call.
	_, err := svc.CommentPR(ctx, writeRef7002, BodyInput{})
	if code, exit := errCodeAndExit(t, err); exit != 2 || code != CodeMissingBody {
		t.Fatalf("missing-body comment code=%q exit=%d, want missing_body/2", code, exit)
	}
	// Both --body and --body-file: exit 2, no gh call.
	_, err = svc.ApprovePR(ctx, writeRef7002, BodyInput{Text: &body, File: file})
	if code, exit := errCodeAndExit(t, err); exit != 2 || code != CodeInvalidBody {
		t.Fatalf("both-body approve code=%q exit=%d, want invalid_body/2", code, exit)
	}
	// Missing --body-file path: exit 2, no gh call.
	_, err = svc.CommentPR(ctx, writeRef7002, BodyInput{File: filepath.Join(t.TempDir(), "nope.txt")})
	if code, exit := errCodeAndExit(t, err); exit != 2 || code != CodeInvalidBody {
		t.Fatalf("missing-file comment code=%q exit=%d, want invalid_body/2", code, exit)
	}
	if fake.approveCalls != 0 || fake.commentCalls != 0 {
		t.Fatalf("gh calls approve=%d comment=%d, want 0 (%v)", fake.approveCalls, fake.commentCalls, fake.calls)
	}
}

func TestGhFailureExit3Sanitised(t *testing.T) {
	fake := &fakeGitHubOps{approveErr: errors.New("gh boom\nToken scopes: 'repo'\nreal reason")}
	svc, _ := newWriteService(t, fake, "")

	_, err := svc.ApprovePR(context.Background(), writeRef7002, BodyInput{})
	code, exit := errCodeAndExit(t, err)
	if exit != 3 || code != CodeGHFailure {
		t.Fatalf("code=%q exit=%d, want gh_failure/3 (%v)", code, exit, err)
	}
	if strings.Contains(err.Error(), "Token scopes") {
		t.Errorf("err leaked token scopes: %q", err)
	}
	if !strings.Contains(err.Error(), "real reason") {
		t.Errorf("err = %q, want gh detail surfaced", err)
	}
}

func TestMergeHardBlocksNeverCallMerge(t *testing.T) {
	cases := []struct {
		name     string
		live     github.PR
		wantCode string
	}{
		{"ci failed", livePR(7002, []github.Check{failedCheck()}), CodeCINotGreen},
		{"ci pending", livePR(7002, []github.Check{pendingCheck()}), CodeCINotGreen},
		{"zero checks require_ci default", livePR(7002, []github.Check{}), CodeCINotGreen},
		{"conflicting", func() github.PR {
			p := livePR(7002, []github.Check{greenCheck()})
			p.Mergeable = "CONFLICTING"
			return p
		}(), CodeConflicting},
		{"unresolved threads", func() github.PR {
			p := livePR(7002, []github.Check{greenCheck()})
			p.UnresolvedThreadCount = 2
			return p
		}(), CodeUnresolvedThreads},
		{"already merged green", func() github.PR {
			p := livePR(7002, []github.Check{greenCheck()})
			p.State = "MERGED"
			return p
		}(), CodeAlreadyMerged},
		{"already closed green", func() github.PR {
			p := livePR(7002, []github.Check{greenCheck()})
			p.State = "CLOSED"
			return p
		}(), CodeAlreadyClosed},
		{"already merged beats ci failure", func() github.PR {
			p := livePR(7002, []github.Check{failedCheck()})
			p.State = "MERGED"
			p.Mergeable = "CONFLICTING"
			p.UnresolvedThreadCount = 3
			return p
		}(), CodeAlreadyMerged},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeGitHubOps{fetched: []github.PR{tc.live}}
			svc, _ := newWriteService(t, fake, "")

			_, err := svc.MergePR(context.Background(), writeRef7002, MergeOptions{Confirmed: true})
			code, exit := errCodeAndExit(t, err)
			if exit != 4 || code != tc.wantCode {
				t.Fatalf("code=%q exit=%d, want %s/4 (%v)", code, exit, tc.wantCode, err)
			}
			if fake.mergeCalls != 0 {
				t.Fatalf("merge calls = %d, want 0 when blocked (calls=%v)", fake.mergeCalls, fake.calls)
			}
			if fake.fetchCalls != 1 {
				t.Errorf("fetch calls = %d, want 1 live preflight fetch", fake.fetchCalls)
			}
		})
	}
}

func TestMergeBlockPrecedenceVsConfirmation(t *testing.T) {
	// Documented ordering: hard blocks first, stack second,
	// confirmation last. A blocked + unconfirmed merge reports the
	// block code, not confirmation_required.
	fake := &fakeGitHubOps{fetched: []github.PR{livePR(7002, []github.Check{failedCheck()})}}
	svc, _ := newWriteService(t, fake, "")

	_, err := svc.MergePR(context.Background(), writeRef7002, MergeOptions{Confirmed: false})
	if code, exit := errCodeAndExit(t, err); exit != 4 || code != CodeCINotGreen {
		t.Fatalf("blocked+unconfirmed code=%q exit=%d, want ci_not_green/4", code, exit)
	}
	if fake.mergeCalls != 0 {
		t.Fatal("merge called on blocked merge")
	}

	// Already-merged also beats confirmation_required.
	merged := livePR(7002, []github.Check{greenCheck()})
	merged.State = "MERGED"
	fake2 := &fakeGitHubOps{fetched: []github.PR{merged}}
	svc2, _ := newWriteService(t, fake2, "")
	_, err = svc2.MergePR(context.Background(), writeRef7002, MergeOptions{Confirmed: false})
	if code, exit := errCodeAndExit(t, err); exit != 4 || code != CodeAlreadyMerged {
		t.Fatalf("merged+unconfirmed code=%q exit=%d, want already_merged/4 (%v)", code, exit, err)
	}
	if fake2.mergeCalls != 0 {
		t.Fatal("merge called on merged PR")
	}
	// Preflight view carries the live state for modal/CLI display.
	pf, perr := svc2.MergePreflight(context.Background(), writeRef7002)
	if perr != nil || pf.State != "MERGED" || !pf.HardBlocked() || pf.HardBlocks[0].Code != CodeAlreadyMerged {
		t.Fatalf("preflight State=%q blocks=%v err=%v, want MERGED/already_merged", pf.State, pf.HardBlocks, perr)
	}
	// A finished PR must not display un-evaluated checks as live.
	conflictingMerged := livePR(7002, []github.Check{greenCheck()})
	conflictingMerged.State = "MERGED"
	conflictingMerged.Mergeable = "CONFLICTING"
	fake3 := &fakeGitHubOps{fetched: []github.PR{conflictingMerged}}
	svc3, _ := newWriteService(t, fake3, "")
	pf3, perr := svc3.MergePreflight(context.Background(), writeRef7002)
	if perr != nil || pf3.Conflicting {
		t.Fatalf("merged+CONFLICTING preflight Conflicting=%v err=%v, want false", pf3.Conflicting, perr)
	}
}

func TestMergeRequireCIFalseZeroChecksProceeds(t *testing.T) {
	configNoCI := "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\n    require_ci: false\n"
	fake := &fakeGitHubOps{fetched: []github.PR{livePR(7002, []github.Check{})}}
	svc, _ := newWriteService(t, fake, configNoCI)

	res, err := svc.MergePR(context.Background(), writeRef7002, MergeOptions{Confirmed: true})
	if err != nil {
		t.Fatalf("MergePR zero-check require_ci=false: %v", err)
	}
	if fake.mergeCalls != 1 || res.CICategory != "none" || res.Method != "merge" {
		t.Fatalf("merge calls=%d res=%+v, want 1 call method merge ci none", fake.mergeCalls, res)
	}

	// ...but an existing failed check still blocks.
	fake2 := &fakeGitHubOps{fetched: []github.PR{livePR(7002, []github.Check{failedCheck()})}}
	svc2, _ := newWriteService(t, fake2, configNoCI)
	_, err = svc2.MergePR(context.Background(), writeRef7002, MergeOptions{Confirmed: true})
	if code, exit := errCodeAndExit(t, err); exit != 4 || code != CodeCINotGreen || fake2.mergeCalls != 0 {
		t.Fatalf("failed check require_ci=false code=%q exit=%d merges=%d, want ci_not_green/4/0", code, exit, fake2.mergeCalls)
	}
}

func TestMergeStackBlockedRequiresOverride(t *testing.T) {
	fake := &fakeGitHubOps{fetched: []github.PR{livePR(7003, []github.Check{greenCheck()})}}
	svc, s := newWriteService(t, fake, "")
	// Lower sibling 7002 is OPEN per state.yaml.
	seedSnapshot(t, s, backend7002, github.PR{Number: 7002, State: "OPEN"})

	_, err := svc.MergePR(context.Background(), writeRef7003, MergeOptions{Confirmed: true})
	if code, exit := errCodeAndExit(t, err); exit != 4 || code != CodeStackBlocked {
		t.Fatalf("stack-blocked code=%q exit=%d, want stack_blocked/4 (%v)", code, exit, err)
	}
	if !strings.Contains(err.Error(), "7002") {
		t.Errorf("err = %q, want blocking PR named", err)
	}
	if fake.mergeCalls != 0 {
		t.Fatal("merge called while stack-blocked without override")
	}

	res, err := svc.MergePR(context.Background(), writeRef7003, MergeOptions{Confirmed: true, OverrideStack: true})
	if err != nil {
		t.Fatalf("MergePR with override: %v", err)
	}
	if fake.mergeCalls != 1 || !res.StackBlocked || res.BlockedBy != 7002 {
		t.Fatalf("override merges=%d res=%+v, want 1 merged stack_blocked by 7002", fake.mergeCalls, res)
	}
}

func TestMergeClosedSiblingDoesNotBlock(t *testing.T) {
	fake := &fakeGitHubOps{fetched: []github.PR{livePR(7003, []github.Check{greenCheck()})}}
	svc, s := newWriteService(t, fake, "")
	seedSnapshot(t, s, backend7002, github.PR{Number: 7002, State: "CLOSED"})

	if _, err := svc.MergePR(context.Background(), writeRef7003, MergeOptions{Confirmed: true}); err != nil {
		t.Fatalf("MergePR with closed lower sibling: %v", err)
	}
	if fake.mergeCalls != 1 {
		t.Fatal("merge not called with closed sibling")
	}
}

func TestMergeConfirmationRequired(t *testing.T) {
	fake := &fakeGitHubOps{fetched: []github.PR{livePR(7002, []github.Check{greenCheck()})}}
	svc, _ := newWriteService(t, fake, "")

	_, err := svc.MergePR(context.Background(), writeRef7002, MergeOptions{Confirmed: false})
	if code, exit := errCodeAndExit(t, err); exit != 4 || code != ConfirmationRequiredCode {
		t.Fatalf("unconfirmed code=%q exit=%d, want confirmation_required/4", code, exit)
	}
	if fake.mergeCalls != 0 || fake.fetchCalls != 1 {
		t.Fatalf("merges=%d fetches=%d, want 0 merges after 1 preflight fetch", fake.mergeCalls, fake.fetchCalls)
	}
}

func TestMergeMethodAndDeleteBranchResolution(t *testing.T) {
	configSquash := "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\nmerge:\n  method: squash\n  delete_branch: true\n"
	cases := []struct {
		name       string
		config     string
		opts       MergeOptions
		wantMethod string
		wantDelete bool
	}{
		{"flag beats config", configSquash, MergeOptions{Method: "rebase", Confirmed: true}, "rebase", true},
		{"config method and delete_branch", configSquash, MergeOptions{Confirmed: true}, "squash", true},
		{"flag delete_branch with default config", "", MergeOptions{DeleteBranch: true, Confirmed: true}, "merge", true},
		{"default merge no delete", "", MergeOptions{Confirmed: true}, "merge", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeGitHubOps{fetched: []github.PR{livePR(7002, []github.Check{greenCheck()})}}
			svc, _ := newWriteService(t, fake, tc.config)

			res, err := svc.MergePR(context.Background(), writeRef7002, tc.opts)
			if err != nil {
				t.Fatalf("MergePR: %v", err)
			}
			if fake.mergeMeth != tc.wantMethod || fake.mergeDel != tc.wantDelete ||
				res.Method != tc.wantMethod || res.DeleteBranch != tc.wantDelete {
				t.Fatalf("method/delete = %q/%v res %+v, want %q/%v", fake.mergeMeth, fake.mergeDel, res, tc.wantMethod, tc.wantDelete)
			}
		})
	}
}

func TestMergeInvalidMethodExit2NoFetch(t *testing.T) {
	fake := &fakeGitHubOps{fetched: []github.PR{livePR(7002, []github.Check{greenCheck()})}}
	svc, _ := newWriteService(t, fake, "")

	_, err := svc.MergePR(context.Background(), writeRef7002, MergeOptions{Method: "bogus", Confirmed: true})
	if code, exit := errCodeAndExit(t, err); exit != 2 || code != CodeInvalidMergeMethod {
		t.Fatalf("code=%q exit=%d, want invalid_merge_method/2", code, exit)
	}
	if fake.fetchCalls != 0 || fake.mergeCalls != 0 {
		t.Fatalf("fetches=%d merges=%d, want 0/0", fake.fetchCalls, fake.mergeCalls)
	}
}

func TestMergeLiveFetchFailureExit3NoMerge(t *testing.T) {
	fake := &fakeGitHubOps{fetchErr: errors.New("gh api graphql: exit status 1: boom")}
	svc, _ := newWriteService(t, fake, "")

	_, err := svc.MergePR(context.Background(), writeRef7002, MergeOptions{Confirmed: true})
	if code, exit := errCodeAndExit(t, err); exit != 3 || code != CodeGHFailure {
		t.Fatalf("code=%q exit=%d, want gh_failure/3", code, exit)
	}
	if fake.mergeCalls != 0 {
		t.Fatal("merge called after failed preflight fetch")
	}
}

// --- SIGUSR1 ------------------------------------------------------------------

func listenSIGUSR1(t *testing.T) chan os.Signal {
	t.Helper()
	ch := make(chan os.Signal, 4)
	signal.Notify(ch, syscall.SIGUSR1)
	t.Cleanup(func() { signal.Stop(ch) })
	return ch
}

func expectSignal(t *testing.T, ch chan os.Signal, what string) {
	t.Helper()
	select {
	case sig := <-ch:
		if sig != syscall.SIGUSR1 {
			t.Fatalf("%s: got signal %v, want SIGUSR1", what, sig)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("%s: no SIGUSR1 received within 3s", what)
	}
}

func expectNoSignal(t *testing.T, ch chan os.Signal, what string) {
	t.Helper()
	select {
	case sig := <-ch:
		t.Fatalf("%s: unexpected signal %v", what, sig)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestSignalDaemonAfterSuccessfulApproveAndMerge(t *testing.T) {
	ch := listenSIGUSR1(t)
	fake := &fakeGitHubOps{fetched: []github.PR{livePR(7002, []github.Check{greenCheck()})}}
	svc, s := newWriteService(t, fake, "")
	// Pidfile points at this test process: the real signal lands here.
	if err := os.WriteFile(s.DaemonPIDPath(), []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o644); err != nil {
		t.Fatalf("write pidfile: %v", err)
	}
	ctx := context.Background()

	if _, err := svc.ApprovePR(ctx, writeRef7002, BodyInput{}); err != nil {
		t.Fatalf("ApprovePR: %v", err)
	}
	expectSignal(t, ch, "after approve")

	if _, err := svc.MergePR(ctx, writeRef7002, MergeOptions{Confirmed: true}); err != nil {
		t.Fatalf("MergePR: %v", err)
	}
	expectSignal(t, ch, "after merge")

	// Open is read-only: no signal.
	if _, err := svc.OpenPR(ctx, writeRef7002); err != nil {
		t.Fatalf("OpenPR: %v", err)
	}
	expectNoSignal(t, ch, "after open (no signal expected)")
}

func TestSignalDaemonMissingPidfileNoError(t *testing.T) {
	fake := &fakeGitHubOps{}
	svc, _ := newWriteService(t, fake, "")
	// No daemon.pid in the temp config dir: writes succeed silently.
	if _, err := svc.ApprovePR(context.Background(), writeRef7002, BodyInput{}); err != nil {
		t.Fatalf("ApprovePR without pidfile: %v", err)
	}
	if fake.approveCalls != 1 {
		t.Fatalf("approve calls = %d, want 1", fake.approveCalls)
	}
}

func TestNoSignalOnBlockedMergeOrFailedWrite(t *testing.T) {
	ch := listenSIGUSR1(t)
	fake := &fakeGitHubOps{
		fetched:    []github.PR{livePR(7002, []github.Check{failedCheck()})},
		approveErr: errors.New("gh approve boom"),
	}
	svc, s := newWriteService(t, fake, "")
	if err := os.WriteFile(s.DaemonPIDPath(), []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o644); err != nil {
		t.Fatalf("write pidfile: %v", err)
	}
	ctx := context.Background()

	if _, err := svc.MergePR(ctx, writeRef7002, MergeOptions{Confirmed: true}); err == nil {
		t.Fatal("blocked merge succeeded, want error")
	}
	expectNoSignal(t, ch, "after blocked merge")

	if _, err := svc.ApprovePR(ctx, writeRef7002, BodyInput{}); err == nil {
		t.Fatal("failed approve succeeded, want error")
	}
	expectNoSignal(t, ch, "after failed approve")
}
