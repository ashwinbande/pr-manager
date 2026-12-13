package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"pr-manager/internal/core"
	"pr-manager/internal/github"
	"pr-manager/internal/hooks"
	"pr-manager/internal/store"
)

// Task 13 teatest suite (SPEC sections 9.2, 9.4, 9.5, 12): composer
// submit/cancel, merge modal safeguards (blocked / stack-override /
// clean), tree-vs-diff `r`, S/T/z flows, stack renumber, confirms,
// picker, URL prompts, daemon menu, log pane, custom keybindings,
// and the PR-key-on-feature-row guard. All GitHub effects go through
// fakeGitHub (a recording core.GitHubOps stub) — stub call logs are
// asserted, never real GitHub.

type fakeGitHub struct {
	mu         sync.Mutex
	fetched    []github.PR
	fetchErr   error
	approveErr error

	calls           []string
	fetchCalls      int
	openCalls       int
	diffCalls       int
	reqCalls        int
	reqUsers        []string
	reqTeams        []string
	approveCalls    int
	approveBodyFile string
	approveBody     string
	commentCalls    int
	commentBody     string
	mergeCalls      int
	mergeMethod     string

	commentsData       github.PullRequestComments
	fetchCommentsCalls int
	issueCommentCalls  int
	issueCommentBody   string
	replyCalls         int
	replyThreadID      string
	replyBody          string
	replyErr           error
	commentsErr        error
}

func (f *fakeGitHub) logCall(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func (f *fakeGitHub) totalCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeGitHub) FetchRepoPRs(_ context.Context, repo string, numbers []int) ([]github.PR, error) {
	f.logCall(fmt.Sprintf("fetch %s %v", repo, numbers))
	f.mu.Lock()
	f.fetchCalls++
	err := f.fetchErr
	fetched := append([]github.PR{}, f.fetched...)
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	var out []github.PR
	for _, n := range numbers {
		for _, pr := range fetched {
			if pr.Number == n {
				out = append(out, pr)
			}
		}
	}
	return out, nil
}

func (f *fakeGitHub) OpenPR(_ context.Context, repo string, number int) error {
	f.logCall(fmt.Sprintf("open %s#%d", repo, number))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.openCalls++
	return nil
}

func (f *fakeGitHub) DiffPR(_ context.Context, repo string, number int) (string, error) {
	f.logCall("diff")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.diffCalls++
	return "diff --git a/x b/x\n+stub line\n", nil
}

func (f *fakeGitHub) RequestReviewers(_ context.Context, repo string, number int, users, teams []string) error {
	f.logCall(fmt.Sprintf("request %s#%d users=%v teams=%v", repo, number, users, teams))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqCalls++
	f.reqUsers = append([]string{}, users...)
	f.reqTeams = append([]string{}, teams...)
	return nil
}

func readBodyFile(path string) string {
	if path == "" {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "<unreadable>"
	}
	return string(data)
}

func (f *fakeGitHub) ApprovePR(_ context.Context, repo string, number int, bodyFile string) error {
	f.logCall(fmt.Sprintf("approve %s#%d file=%q", repo, number, bodyFile))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.approveCalls++
	f.approveBodyFile = bodyFile
	f.approveBody = readBodyFile(bodyFile)
	return f.approveErr
}

func (f *fakeGitHub) CommentPR(_ context.Context, repo string, number int, bodyFile string) error {
	f.logCall(fmt.Sprintf("comment %s#%d file=%q", repo, number, bodyFile))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commentCalls++
	f.commentBody = readBodyFile(bodyFile)
	return nil
}

func (f *fakeGitHub) FetchPullRequestComments(_ context.Context, repo string, number int) (github.PullRequestComments, error) {
	f.logCall(fmt.Sprintf("fetchcomments %s#%d", repo, number))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetchCommentsCalls++
	if f.commentsErr != nil {
		return github.PullRequestComments{}, f.commentsErr
	}
	return f.commentsData, nil
}

func (f *fakeGitHub) CreateIssueComment(_ context.Context, repo string, number int, bodyFile string) error {
	f.logCall(fmt.Sprintf("issuecomment %s#%d file=%q", repo, number, bodyFile))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.issueCommentCalls++
	f.issueCommentBody = readBodyFile(bodyFile)
	return nil
}

func (f *fakeGitHub) ReplyToThread(_ context.Context, threadID, body string) error {
	f.logCall(fmt.Sprintf("reply thread=%s", threadID))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replyCalls++
	f.replyThreadID = threadID
	f.replyBody = body
	return f.replyErr
}

func (f *fakeGitHub) MergePR(_ context.Context, repo string, number int, method string, deleteBranch bool) error {
	f.logCall(fmt.Sprintf("merge %s#%d --%s del=%v", repo, number, method, deleteBranch))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.mergeCalls++
	f.mergeMethod = method
	return nil
}

func (f *fakeGitHub) counts() (fetch, open, diff, req, approve, comment, merge int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetchCalls, f.openCalls, f.diffCalls, f.reqCalls, f.approveCalls, f.commentCalls, f.mergeCalls
}

// newActionFixture is newFixture with the recording fakeGitHub and an
// optional config override.
func newActionFixture(t *testing.T, fake *fakeGitHub, configYAML string) (*core.Service, *store.Store) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.New(dir)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	if err := st.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	if configYAML == "" {
		configYAML = fixtureConfig
	}
	writeFixtureFile(t, st.ConfigPath(), configYAML)
	writeFixtureFile(t, st.TrackingPath(), fixtureTracking)
	generatedAt := baseTime.Add(-time.Minute)
	state := &store.State{StateVersion: 1, GeneratedAt: &generatedAt, PRs: map[string]store.StatePR{}}
	for url, pr := range fixtureSnapshots() {
		state.PRs[url] = store.StatePR{Snapshot: pr}
	}
	if e, ok := state.PRs["https://github.com/delightiq/diq-backend/pull/7002"]; ok {
		waiting := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
		e.WaitingSince = &waiting
		e.CRReviewers = []string{"alice"}
		state.PRs[e.Snapshot.(github.PR).URL] = e
	}
	if err := st.SaveState(state); err != nil {
		t.Fatalf("save state: %v", err)
	}
	svc := core.NewService(st)
	svc.Now = func() time.Time { return baseTime }
	svc.GitHub = fake
	return svc, st
}

func sendCtrlS(tm interface{ Send(tea.Msg) }) {
	tm.Send(tea.KeyMsg{Type: tea.KeyCtrlS})
}

func waitForCond(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func liveGreenPR(number int, title string) github.PR {
	return github.PR{
		Number: number, Title: title,
		URL:   fmt.Sprintf("https://github.com/delightiq/diq-backend/pull/%d", number),
		State: "OPEN", Mergeable: "MERGEABLE", ReviewDecision: "APPROVED",
		Checks: []github.Check{{Name: "build", Kind: "CheckRun", Status: "COMPLETED", Conclusion: "SUCCESS"}},
	}
}

func selectRows(tm interface{ Send(tea.Msg) }, n int) {
	for i := 0; i < n; i++ {
		tm.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	}
}

const url7002 = "https://github.com/delightiq/diq-backend/pull/7002"
const url7003 = "https://github.com/delightiq/diq-backend/pull/7003"

func TestComposerApproveWithBodyAndEmptyBody(t *testing.T) {
	t.Run("approve with body", func(t *testing.T) {
		fake := &fakeGitHub{}
		svc, st := newActionFixture(t, fake, "")
		tm := startProgram(t, newTestModel(svc, st), 110, 30)
		waitForText(t, tm, "#7002")
		selectRows(tm, 2) // feature, repo, 7002
		waitForText(t, tm, "› #7002")
		sendKey(tm, "a")
		waitForText(t, tm, "approve delightiq/diq-backend#7002")
		sendKey(tm, "looks good, ship it")
		sendCtrlS(tm)
		waitForText(t, tm, "approved delightiq/diq-backend#7002")
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if fake.approveCalls != 1 || fake.approveBody != "looks good, ship it" {
			t.Fatalf("approve calls=%d body=%q, want 1/the typed body (calls=%v)", fake.approveCalls, fake.approveBody, fake.calls)
		}
	})

	t.Run("approve empty body is no-body approve", func(t *testing.T) {
		fake := &fakeGitHub{}
		svc, st := newActionFixture(t, fake, "")
		tm := startProgram(t, newTestModel(svc, st), 110, 30)
		waitForText(t, tm, "#7002")
		selectRows(tm, 2)
		waitForText(t, tm, "› #7002")
		sendKey(tm, "a")
		waitForText(t, tm, "approve delightiq/diq-backend#7002")
		sendCtrlS(tm)
		waitForText(t, tm, "approved delightiq/diq-backend#7002")
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if fake.approveCalls != 1 || fake.approveBodyFile != "" {
			t.Fatalf("approve calls=%d bodyFile=%q, want 1/empty (no --body-file)", fake.approveCalls, fake.approveBodyFile)
		}
	})
}

func commentsTestData() github.PullRequestComments {
	at := func(h int) time.Time { return time.Date(2026, 12, 11, h, 0, 0, 0, time.UTC) }
	out := github.PullRequestComments{
		Comments: []github.ConversationComment{
			{ID: "c1", Author: "alice", Body: "OLDESTFIRST message body", CreatedAt: at(8)},
		},
		Reviews: []github.ReviewBody{
			{ID: "r1", Author: "bob", Body: "review note body", State: "COMMENTED", SubmittedAt: func() *time.Time { t := at(12); return &t }()},
		},
		Threads: []github.ReviewThread{
			{ID: "thread-1", IsResolved: false, Path: "main.go", Line: 42, Comments: []github.ThreadMessage{
				{ID: "tc1", Author: "carol", Body: "thread root body", CreatedAt: at(9)},
				{ID: "tc2", Author: "alice", Body: "thread reply body", CreatedAt: at(10)},
			}},
		},
	}
	for i := 0; i < 25; i++ {
		out.Comments = append(out.Comments, github.ConversationComment{
			ID: fmt.Sprintf("f%d", i), Author: "dan", Body: fmt.Sprintf("filler %d", i), CreatedAt: at(13).Add(time.Duration(i) * time.Minute),
		})
	}
	out.Comments = append(out.Comments, github.ConversationComment{ID: "last", Author: "erin", Body: "LASTMESSAGE body", CreatedAt: at(14)})
	out.Reviews[0].SubmittedAt = func() *time.Time { t := at(13).Add(30 * time.Minute); return &t }()
	return out
}

func TestCommentsDrawerOpenSendAndDiscard(t *testing.T) {
	fake := &fakeGitHub{commentsData: commentsTestData()}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 30)
	waitForText(t, tm, "#7002")
	selectRows(tm, 2)
	waitForText(t, tm, "› #7002")

	// c opens the drawer in scroll mode, pinned to the latest message
	// (selected, accent bar), box showing its placeholder.
	sendKey(tm, "c")
	waitForText(t, tm, "LASTMESSAGE", "[scroll]", "Type a comment", "┃")

	// c focuses the box; type, Esc to scroll mode, Esc again closes:
	// draft discarded, zero writes.
	sendKey(tm, "c")
	waitForText(t, tm, "[typing]")
	sendKey(tm, "draft that must be discarded")
	sendKey(tm, "esc")
	waitForText(t, tm, "j/k select")
	sendKey(tm, "esc")
	waitForText(t, tm, "› #7002")
	time.Sleep(150 * time.Millisecond)
	fake.mu.Lock()
	if fake.issueCommentCalls != 0 || fake.replyCalls != 0 || fake.commentCalls != 0 {
		t.Fatalf("discard produced writes issue=%d reply=%d reviewComment=%d", fake.issueCommentCalls, fake.replyCalls, fake.commentCalls)
	}
	fake.mu.Unlock()

	// Reopen (scroll mode), c focuses the box, Ctrl+S sends top-level.
	sendKey(tm, "c")
	waitForText(t, tm, "LASTMESSAGE")
	sendKey(tm, "c")
	waitForText(t, tm, "[typing]")
	sendKey(tm, "please address the migration note")
	sendCtrlS(tm)
	waitForText(t, tm, "sent")
	fake.mu.Lock()
	if fake.issueCommentCalls != 1 || fake.issueCommentBody != "please address the migration note" {
		t.Fatalf("issue calls=%d body=%q", fake.issueCommentCalls, fake.issueCommentBody)
	}
	fake.mu.Unlock()
	_ = finalModel(t, tm)
}

func TestCommentsDrawerReplyInThread(t *testing.T) {
	fake := &fakeGitHub{commentsData: commentsTestData()}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 30)
	waitForText(t, tm, "#7002")
	selectRows(tm, 2)
	waitForText(t, tm, "› #7002")
	sendKey(tm, "c")
	// Drawer opens in scroll mode pinned to latest; the early thread
	// is off-screen until we jump to the top.
	waitForText(t, tm, "LASTMESSAGE", "[scroll]")
	sendKey(tm, "g")
	waitForText(t, tm, "thread root body", "thread reply body")
	// Select the thread (2nd item chronologically), reply.
	sendKey(tm, "j")
	sendKey(tm, "enter")
	waitForText(t, tm, "reply to @carol")
	sendKey(tm, "fixed in abc123")
	sendCtrlS(tm)
	waitForText(t, tm, "sent")
	fake.mu.Lock()
	if fake.replyCalls != 1 || fake.replyThreadID != "thread-1" || fake.replyBody != "fixed in abc123" {
		t.Fatalf("reply calls=%d thread=%q body=%q", fake.replyCalls, fake.replyThreadID, fake.replyBody)
	}
	if fake.issueCommentCalls != 0 {
		t.Fatalf("reply also posted top-level: %d", fake.issueCommentCalls)
	}
	fake.mu.Unlock()
	_ = finalModel(t, tm)
}

func TestComposerGHErrorTransientLine(t *testing.T) {
	fake := &fakeGitHub{approveErr: errors.New("gh review boom: real reason")}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 30)
	waitForText(t, tm, "#7002")
	selectRows(tm, 2)
	waitForText(t, tm, "› #7002")
	sendKey(tm, "a")
	waitForText(t, tm, "approve delightiq/diq-backend#7002")
	sendKey(tm, "ship it")
	sendCtrlS(tm)
	waitForText(t, tm, "approve failed:", "gh review boom")
	_ = finalModel(t, tm)
}

func TestMergeBlockedModalNeverCallsMerge(t *testing.T) {
	blocked := liveGreenPR(7002, "email/meeting APIs v2")
	blocked.Mergeable = "CONFLICTING"
	blocked.UnresolvedThreadCount = 2
	blocked.Checks = []github.Check{{Name: "test", Kind: "CheckRun", Status: "COMPLETED", Conclusion: "FAILURE"}}
	fake := &fakeGitHub{fetched: []github.PR{blocked}}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "#7002")
	selectRows(tm, 2)
	waitForText(t, tm, "› #7002")
	sendKey(tm, "m")
	waitForText(t, tm, "BLOCKED ci_not_green", "BLOCKED conflicting", "BLOCKED unresolved_threads", "merge refused")

	// Confirm attempts are refused in the modal: zero merge calls.
	sendKey(tm, "y")
	waitForText(t, tm, "merge blocked:")
	sendKey(tm, "enter")
	time.Sleep(200 * time.Millisecond)
	fetch, _, _, _, _, _, merge := fake.counts()
	if merge != 0 {
		t.Fatalf("blocked modal reached stub merge %d times, want 0 (calls=%v)", merge, fake.calls)
	}
	if fetch < 1 {
		t.Fatalf("live preflight fetches = %d, want >=1", fetch)
	}
	sendKey(tm, "esc")
	waitForText(t, tm, "merge cancelled")
	m := finalModel(t, tm)
	if m.overlay != overlayNone {
		t.Fatalf("esc did not close merge modal, overlay=%v", m.overlay)
	}
	if _, _, _, _, _, _, merge := fake.counts(); merge != 0 {
		t.Fatalf("merge calls after esc = %d, want 0", merge)
	}
}

func TestMergeAlreadyMergedModalNeverCallsMerge(t *testing.T) {
	merged := liveGreenPR(7002, "email/meeting APIs v2")
	merged.State = "MERGED"
	fake := &fakeGitHub{fetched: []github.PR{merged}}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "#7002")
	selectRows(tm, 2)
	waitForText(t, tm, "› #7002")
	sendKey(tm, "m")
	waitForText(t, tm, "BLOCKED already_merged")

	// The refusal is synchronous in the modal: the blocked notice
	// above proves the refusal branch ran, so the merge count can
	// be read immediately (no sleep-and-hope).
	sendKey(tm, "y")
	waitForText(t, tm, "merge blocked: already_merged")
	_, _, _, _, _, _, merge := fake.counts()
	if merge != 0 {
		t.Fatalf("merged modal reached stub merge %d times, want 0 (calls=%v)", merge, fake.calls)
	}

	// Sticky: drive >10 ticks deterministically (no wall-clock
	// sleep) and require the notice to survive.
	m := finalModel(t, tm)
	m = tickNotice(t, m, 25)
	if !m.noticeError || !strings.Contains(m.notice, "merge blocked: already_merged") {
		t.Fatalf("notice after 25 ticks = %q err=%v, want sticky already_merged block", m.notice, m.noticeError)
	}
}

func TestMergeStackBlockedSecondConfirm(t *testing.T) {
	fake := &fakeGitHub{fetched: []github.PR{liveGreenPR(7003, "models + migrations")}}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "#7003")
	selectRows(tm, 3) // 7003 at stack 2, blocked by open 7002
	waitForText(t, tm, "› #7003")
	sendKey(tm, "m")
	waitForText(t, tm, "stack_blocked: blocked by #7002")
	sendKey(tm, "y")
	waitForText(t, tm, "merge anyway?")
	if _, _, _, _, _, _, merge := fake.counts(); merge != 0 {
		t.Fatalf("first confirm merged %d times, want 0 before second confirm", merge)
	}
	sendKey(tm, "y")
	waitForText(t, tm, "merged delightiq/diq-backend#7003 (merge)")
	if _, _, _, _, _, _, merge := fake.counts(); merge != 1 {
		t.Fatalf("merge calls = %d, want exactly 1 with override", merge)
	}
	_ = finalModel(t, tm)
}

func TestMergeCleanSingleConfirm(t *testing.T) {
	fake := &fakeGitHub{fetched: []github.PR{liveGreenPR(7002, "email/meeting APIs v2")}}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "#7002")
	selectRows(tm, 2)
	waitForText(t, tm, "› #7002")
	sendKey(tm, "m")
	waitForText(t, tm, "ci: green", "press y to merge")
	sendKey(tm, "y")
	waitForText(t, tm, "merged delightiq/diq-backend#7002 (merge)")
	if _, _, _, _, _, _, merge := fake.counts(); merge != 1 {
		t.Fatalf("merge calls = %d, want 1", merge)
	}
	_ = finalModel(t, tm)
}

func TestRTreeFocusedReRequestsDiffFocusedRefreshes(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 30)
	waitForText(t, tm, "#7002")
	selectRows(tm, 2)
	waitForText(t, tm, "› #7002")

	// Tree focus: r opens a confirm dialog first (no GitHub call
	// yet); y confirms and re-requests (users + teams from the
	// snapshot).
	sendKey(tm, "r")
	waitForText(t, tm, "re-request review on delightiq/diq-backend#7002?")
	fake.mu.Lock()
	if fake.reqCalls != 0 {
		t.Fatalf("r dialog open already re-requested: req=%d, want 0", fake.reqCalls)
	}
	fake.mu.Unlock()
	sendKey(tm, "y")
	waitForText(t, tm, "re-requested review on delightiq/diq-backend#7002")
	fake.mu.Lock()
	if fake.reqCalls != 1 || fake.diffCalls != 0 {
		t.Fatalf("tree r: req=%d diff=%d, want 1/0 (%v)", fake.reqCalls, fake.diffCalls, fake.calls)
	}
	if fmt.Sprint(fake.reqUsers) != "[carol]" || fmt.Sprint(fake.reqTeams) != "[backend-reviewers]" {
		t.Fatalf("re-request users=%v teams=%v, want [carol]/[backend-reviewers]", fake.reqUsers, fake.reqTeams)
	}
	fake.mu.Unlock()

	// Diff focus: r refreshes the diff, no second re-request.
	sendKey(tm, "d")
	waitForText(t, tm, "stub line")
	sendKey(tm, "r")
	waitForCond(t, "diff refresh calls=2", func() bool {
		_, _, diff, req, _, _, _ := fake.counts()
		return diff == 2 && req == 1
	})
	sendKey(tm, "esc")
	_ = finalModel(t, tm)
}

func TestSelfReviewedToggleAndShiftUnset(t *testing.T) {
	// Direct key-resolution table (BubbleTea shift note in actions.go).
	cases := []struct {
		key     string
		set     bool
		unset   bool
		handled bool
	}{
		{"S", false, false, true}, // toggle: set
		{"S", true, true, true},   // toggle: unset
		{"shift+s", true, true, true},
		{"shift+s", false, true, true},
		{"s", false, false, false}, // lowercase s is NOT the built-in
		{"x", true, false, false},
	}
	for _, tc := range cases {
		unset, handled := selfReviewedUnsetForKey(tc.key, tc.set)
		if unset != tc.unset || handled != tc.handled {
			t.Errorf("selfReviewedUnsetForKey(%q,%v) = (%v,%v), want (%v,%v)", tc.key, tc.set, unset, handled, tc.unset, tc.handled)
		}
	}

	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 30)
	waitForText(t, tm, "#7003")
	selectRows(tm, 3)
	waitForText(t, tm, "› #7003")

	sendKey(tm, "S")
	waitForText(t, tm, "self-reviewed delightiq/diq-backend#7003")
	view, err := svc.ShowPR(core.PRRef{Raw: url7003})
	if err != nil || view.SelfReviewedAt == nil {
		t.Fatalf("after S: view=%+v err=%v, want self_reviewed_at set", view, err)
	}
	// Second S toggles back off (the reachable unset path).
	sendKey(tm, "S")
	waitForText(t, tm, "self-reviewed unset delightiq/diq-backend#7003")
	view, err = svc.ShowPR(core.PRRef{Raw: url7003})
	if err != nil || view.SelfReviewedAt != nil {
		t.Fatalf("after second S: view=%+v err=%v, want self_reviewed_at unset", view, err)
	}
	_ = finalModel(t, tm)
}

func TestTeamAskedNow(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 30)
	waitForText(t, tm, "#7003")
	selectRows(tm, 3)
	waitForText(t, tm, "› #7003")
	sendKey(tm, "T")
	waitForText(t, tm, "team-asked delightiq/diq-backend#7003 now")
	view, err := svc.ShowPR(core.PRRef{Raw: url7003})
	if err != nil || view.TeamAskedAt == nil || !view.TeamAskedAt.Equal(baseTime) {
		t.Fatalf("team-asked = %+v err=%v, want %v", view.TeamAskedAt, err, baseTime)
	}
	_ = finalModel(t, tm)
}

func TestSnoozeMenuDurationsCustomAndUnsnooze(t *testing.T) {
	t.Run("menu 1d", func(t *testing.T) {
		fake := &fakeGitHub{}
		svc, st := newActionFixture(t, fake, "")
		tm := startProgram(t, newTestModel(svc, st), 110, 30)
		waitForText(t, tm, "#7003")
		selectRows(tm, 3)
		waitForText(t, tm, "› #7003")
		sendKey(tm, "z")
		waitForText(t, tm, "custom days…")
		sendKey(tm, "j") // 1h -> 1d
		sendKey(tm, "enter")
		waitForText(t, tm, "snoozed delightiq/diq-backend#7003 until 2026-12-12T10:00:00Z")
		view, _ := svc.ShowPR(core.PRRef{Raw: url7003})
		if view.SnoozedUntil == nil {
			t.Fatalf("snoozed_until unset after menu snooze")
		}
		_ = finalModel(t, tm)
	})

	t.Run("custom days", func(t *testing.T) {
		fake := &fakeGitHub{}
		svc, st := newActionFixture(t, fake, "")
		tm := startProgram(t, newTestModel(svc, st), 110, 30)
		waitForText(t, tm, "#7003")
		selectRows(tm, 3)
		waitForText(t, tm, "› #7003")
		sendKey(tm, "z")
		waitForText(t, tm, "custom days…")
		selectRows(tm, 3) // to custom days…
		sendKey(tm, "enter")
		waitForText(t, tm, "custom days", "days (positive number):")
		sendKey(tm, "3")
		sendKey(tm, "enter")
		waitForText(t, tm, "snoozed delightiq/diq-backend#7003 until 2026-12-14T10:00:00Z")
		_ = finalModel(t, tm)
	})

	t.Run("unsnooze when snoozed", func(t *testing.T) {
		fake := &fakeGitHub{}
		svc, st := newActionFixture(t, fake, "")
		tm := startProgram(t, newTestModel(svc, st), 110, 30)
		waitForText(t, tm, "#7002")
		selectRows(tm, 2) // 7002 is snoozed in the fixture
		waitForText(t, tm, "› #7002")
		sendKey(tm, "z")
		waitForText(t, tm, "Unsnooze", "currently snoozed")
		selectRows(tm, 4) // 1h,1d,1w,custom -> Unsnooze
		sendKey(tm, "enter")
		waitForText(t, tm, "unsnoozed delightiq/diq-backend#7002")
		view, _ := svc.ShowPR(core.PRRef{Raw: url7002})
		if view.SnoozedUntil != nil {
			t.Fatalf("snoozed_until = %v after unsnooze, want nil", view.SnoozedUntil)
		}
		_ = finalModel(t, tm)
	})
}

func TestStackMoveRenumberVisible(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 30)
	waitForText(t, tm, "#7003")
	selectRows(tm, 3)
	waitForText(t, tm, "› #7003")
	sendKey(tm, "[")
	waitForText(t, tm, "stack delightiq/diq-backend#7003 now 1/3")
	// Let the post-action reload land, then boundary-press at the top.
	time.Sleep(300 * time.Millisecond)
	sendKey(tm, "[")
	waitForText(t, tm, "already at top of stack")
	m := finalModel(t, tm)
	nums := rowPRNumbers(m)
	if len(nums) < 2 || nums[0] != 7003 || nums[1] != 7002 {
		t.Fatalf("row order after stack move = %v, want [7003 7002 …]", nums)
	}
}

func TestUntrackConfirmEscThenConfirm(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 30)
	waitForText(t, tm, "#7003")
	selectRows(tm, 3)
	waitForText(t, tm, "› #7003")
	sendKey(tm, "x")
	waitForText(t, tm, "untrack delightiq/diq-backend#7003?")
	sendKey(tm, "esc")
	waitForText(t, tm, "untrack cancelled")
	if _, err := svc.ShowPR(core.PRRef{Raw: url7003}); err != nil {
		t.Fatalf("esc still untracked: %v", err)
	}
	sendKey(tm, "x")
	waitForText(t, tm, "untrack delightiq/diq-backend#7003?")
	sendKey(tm, "y")
	waitForText(t, tm, "untracked delightiq/diq-backend#7003")
	if _, err := svc.ShowPR(core.PRRef{Raw: url7003}); err == nil {
		t.Fatalf("7003 still tracked after confirm")
	}
	_ = finalModel(t, tm)
}

func TestArchiveFeatureConfirmEscThenConfirm(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 30)
	waitForText(t, tm, "Entity resolution")
	// Cursor starts on the Entity resolution feature row.
	sendKey(tm, "A")
	waitForText(t, tm, `archive feature "Entity resolution"?`)
	sendKey(tm, "esc")
	waitForText(t, tm, "archive cancelled")
	view, err := svc.ListPRs(core.PRListFilter{})
	if err != nil {
		t.Fatalf("ListPRs: %v", err)
	}
	found := false
	for _, f := range view.Features {
		if f.Name == "Entity resolution" {
			found = true
		}
	}
	if !found {
		t.Fatalf("esc still archived Entity resolution")
	}
	sendKey(tm, "A")
	waitForText(t, tm, `archive feature "Entity resolution"?`)
	sendKey(tm, "y")
	waitForText(t, tm, `archived feature "Entity resolution"`)
	view, _ = svc.ListPRs(core.PRListFilter{})
	for _, f := range view.Features {
		if f.Name == "Entity resolution" {
			t.Fatalf("Entity resolution still in default tree after archive")
		}
	}
	_ = finalModel(t, tm)
}

func TestMoveFeaturePicker(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 30)
	waitForText(t, tm, "#7002")
	selectRows(tm, 2)
	waitForText(t, tm, "› #7002")
	sendKey(tm, "f")
	waitForText(t, tm, "move delightiq/diq-backend#7002 to feature", "Canon timezone", "Entity resolution (current)")
	sendKey(tm, "j") // Entity resolution -> Canon timezone
	sendKey(tm, "enter")
	waitForText(t, tm, `moved delightiq/diq-backend#7002 to feature "Canon timezone"`)
	view, err := svc.ShowPR(core.PRRef{Raw: url7002})
	if err != nil || view.Feature != "Canon timezone" {
		t.Fatalf("ShowPR feature=%q err=%v, want Canon timezone", view.Feature, err)
	}
	_ = finalModel(t, tm)
}

func TestNewFeatureAndAddPRPrompts(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "Entity resolution")

	// n: name prompt, then multi-line URL paste (blank line ends).
	sendKey(tm, "n")
	waitForText(t, tm, "new feature — name the feature")
	sendKey(tm, "Brand new")
	sendKey(tm, "enter")
	waitForText(t, tm, "paste PR URLs")
	sendKey(tm, "https://github.com/delightiq/diq-backend/pull/9001")
	sendKey(tm, "enter") // newline (line not blank yet)
	sendKey(tm, "enter") // blank line ends
	waitForText(t, tm, `created feature "Brand new" with 1 PR(s)`)
	tracking, err := os.ReadFile(st.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking: %v", err)
	}
	if !strings.Contains(string(tracking), "Brand new") || !strings.Contains(string(tracking), "pull/9001") {
		t.Fatalf("tracking.yaml missing new feature/PR:\n%s", tracking)
	}

	// p: back on a feature row (cursor restored by identity to the
	// first feature), add a URL to it.
	sendKey(tm, "p")
	waitForText(t, tm, `add PRs to feature "Entity resolution"`)
	sendKey(tm, "https://github.com/delightiq/diq-backend/pull/9002")
	sendKey(tm, "enter")
	sendKey(tm, "enter")
	waitForText(t, tm, `added 1 PR(s) to feature "Entity resolution"`)
	view, err := svc.ShowPR(core.PRRef{Raw: "https://github.com/delightiq/diq-backend/pull/9002"})
	if err != nil || view.Feature != "Entity resolution" {
		t.Fatalf("added PR view=%+v err=%v", view, err)
	}
	tracking, _ = os.ReadFile(st.TrackingPath())
	if !strings.Contains(string(tracking), "pull/9002") {
		t.Fatalf("tracking.yaml missing added PR 9002:\n%s", tracking)
	}
	_ = finalModel(t, tm)
}

func TestDaemonMenuShowsStatusAndHints(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "Entity resolution")
	sendKey(tm, "D")
	waitForText(t, tm, "daemon — status", "running: no", "last poll: 2026-12-11T09:59:00Z",
		"hint: pr-manager daemon install", "hint: pr-manager daemon restart", "never installs")
	sendKey(tm, "esc")
	m := finalModel(t, tm)
	if m.overlay != overlayNone {
		t.Fatalf("esc did not close daemon menu")
	}
}

// Issue #6: `.` in the tree (and `p` inside the D menu) queues a
// daemon poll through core; with no live pidfile the notice says so
// and nothing is signalled.
func TestDaemonPollKeys(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	var gotPID int
	var gotSig syscall.Signal
	svc.Signal = func(pid int, sig syscall.Signal) error {
		gotPID, gotSig = pid, sig
		return nil
	}
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "Entity resolution")

	// No pidfile: not-running notice, no signal.
	sendKey(tm, ".")
	waitForText(t, tm, "daemon not running")
	if gotPID != 0 {
		t.Fatalf("poll with no pidfile signalled pid %d, want nothing", gotPID)
	}

	// Live pidfile (this process): `.` signals SIGUSR1, notice names pid.
	if err := os.WriteFile(st.DaemonPIDPath(), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		t.Fatalf("seed pidfile: %v", err)
	}
	sendKey(tm, ".")
	waitForText(t, tm, fmt.Sprintf("daemon poll queued (pid %d)", os.Getpid()))
	if gotPID != os.Getpid() || gotSig != syscall.SIGUSR1 {
		t.Fatalf("signal = pid %d sig %v, want pid %d SIGUSR1", gotPID, gotSig, os.Getpid())
	}

	// Inside the D menu, `p` does the same.
	gotPID = 0
	sendKey(tm, "D")
	waitForText(t, tm, "daemon — status")
	sendKey(tm, "p")
	waitForText(t, tm, fmt.Sprintf("daemon poll queued (pid %d)", os.Getpid()))
	if gotPID != os.Getpid() || gotSig != syscall.SIGUSR1 {
		t.Fatalf("D-menu p signal = pid %d sig %v, want pid %d SIGUSR1", gotPID, gotSig, os.Getpid())
	}
	sendKey(tm, "esc")

	// Review m3: `.` must be inert while the diff pane is focused
	// (pane-local keys only there; poll fires from tree/detail).
	sendKey(tm, "j")
	sendKey(tm, "j")
	waitForText(t, tm, "› #7002")
	sendKey(tm, "d")
	waitForText(t, tm, "stub line")
	gotPID = 0
	sendKey(tm, ".")
	sendKey(tm, "esc")
	sendKey(tm, "ctrl+c")
	m := finalModel(t, tm)
	if gotPID != 0 {
		t.Fatalf("`.` in diff focus signalled pid %d, want inert", gotPID)
	}
	if strings.Contains(m.notice, "daemon poll queued") {
		t.Fatalf("`.` in diff focus set notice %q, want no poll notice", m.notice)
	}
}

func TestLogPaneShowsSelectedPRTail(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	writer := &hooks.LogWriter{Path: st.ActionsLogPath(), Store: st}
	entries := []hooks.LogEntry{
		{Ts: baseTime, Event: "keybinding", PRURL: url7002, RenderedCommand: "echo hello-7002", ExitCode: 0, Via: "keybinding"},
		{Ts: baseTime.Add(time.Minute), Event: "ci_failed", PRURL: url7003, RenderedCommand: "echo other-pr-should-hide", ExitCode: 1, Via: "daemon"},
		{Ts: baseTime.Add(2 * time.Minute), Event: "review_approved", PRURL: url7002, RenderedCommand: "echo second-7002-line", ExitCode: 0, Via: "daemon"},
	}
	for _, e := range entries {
		if err := writer.Append(e); err != nil {
			t.Fatalf("seed actions.log: %v", err)
		}
	}
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "#7002")
	selectRows(tm, 2)
	waitForText(t, tm, "› #7002")
	sendKey(tm, "L")
	waitForText(t, tm, "actions.log", "echo hello-7002", "echo second-7002-line", "via=keybinding")
	// The other PR's entry must not appear while the L pane is up
	// (the log is filtered to the selected PR). Give the pane a
	// beat, then esc and assert via the final model state.
	time.Sleep(200 * time.Millisecond)
	sendKey(tm, "esc")
	m := finalModel(t, tm)
	if m.overlay != overlayNone {
		t.Fatalf("esc did not close log pane")
	}
	for _, e := range m.logEntries {
		if e.PRURL != url7002 {
			t.Fatalf("log pane entry for %q leaked in: %+v", e.PRURL, e)
		}
	}
	if len(m.logEntries) != 2 {
		t.Fatalf("log entries = %d, want 2 for 7002", len(m.logEntries))
	}
}

const keybindingConfig = `config_version: 1
poll_interval_seconds: 90
repos:
  - name: delightiq/diq-backend
  - name: delightiq/diq-frontend
    require_ci: false
keybindings:
  G: 'printf %s "$PR_MANAGER_PR_NUMBER" > kb.txt; printf %s "$PR_MANAGER_TITLE" >> kb.txt; printf %s {{pr_url}} >> kb.txt'
`

func TestCustomKeybindingExecutesWithPRAndFeatureContext(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, keybindingConfig)
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "#7002")
	selectRows(tm, 2)
	waitForText(t, tm, "› #7002")

	kbPath := st.Dir + "/kb.txt"
	sendKey(tm, "G")
	waitForText(t, tm, "keybinding G ok")
	waitForCond(t, "kb.txt with PR context", func() bool {
		data, err := os.ReadFile(kbPath)
		return err == nil && strings.Contains(string(data), "7002") &&
			strings.Contains(string(data), "email/meeting APIs v2") && strings.Contains(string(data), url7002)
	})
	logData, err := os.ReadFile(st.ActionsLogPath())
	if err != nil || !strings.Contains(string(logData), `"via":"keybinding"`) {
		t.Fatalf("actions.log missing via=keybinding (err=%v):\n%s", err, logData)
	}

	// On the feature row the same key runs with an empty-PR context
	// (number 0, no title/url) — file becomes just "0".
	sendKey(tm, "k") // repo row
	sendKey(tm, "k") // feature row
	waitForText(t, tm, "› ▾ Entity resolution")
	sendKey(tm, "G")
	waitForCond(t, "kb.txt empty-PR context", func() bool {
		data, err := os.ReadFile(kbPath)
		return err == nil && string(data) == "0"
	})
	_ = finalModel(t, tm)
}

// A7/D26: on a PR row a keybinding sees the feature's vars (and
// PR_MANAGER_SCOPE=keybinding); a keybinding referencing an unset
// var executes nothing and shows exactly the transient
// `unset var: <key>` status line (its only TUI trace — the skip
// itself is in actions.log).
func TestKeybindingRowVarsAndUnsetVarNotice(t *testing.T) {
	const cfg = `config_version: 1
poll_interval_seconds: 90
repos:
  - name: delightiq/diq-backend
keybindings:
  G: 'printf %s {{vars.repo_path}} > kb-unset.txt'
  H: 'printf %s {{vars.feat_var}} > kb-feat.txt; printf %s "$PR_MANAGER_SCOPE" >> kb-feat.txt'
`
	const tracking = `tracking_version: 1
features:
  - name: Entity resolution
    archived: false
    vars:
      feat_var: FVAL
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
`
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, cfg)
	writeFixtureFile(t, st.TrackingPath(), tracking)
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "#7002")
	selectRows(tm, 2)
	waitForText(t, tm, "› #7002")

	// H on the PR row: feature var renders, scope env is keybinding.
	sendKey(tm, "H")
	waitForText(t, tm, "keybinding H ok")
	featPath := st.Dir + "/kb-feat.txt"
	waitForCond(t, "kb-feat.txt with feature var + scope", func() bool {
		data, err := os.ReadFile(featPath)
		return err == nil && string(data) == "FVALkeybinding"
	})

	// G references a var set nowhere on this row: no execution, and
	// the status bar shows only `unset var: repo_path`.
	sendKey(tm, "G")
	waitForText(t, tm, "unset var: repo_path")
	if _, err := os.Stat(st.Dir + "/kb-unset.txt"); !os.IsNotExist(err) {
		t.Fatalf("kb-unset.txt exists (err=%v): unset-var keybinding executed", err)
	}
	logData, err := os.ReadFile(st.ActionsLogPath())
	if err != nil {
		t.Fatalf("actions.log: %v", err)
	}
	for _, want := range []string{`"outcome":"skipped_unset_var"`, `"var":"repo_path"`, `"scope":"keybinding"`, `"via":"keybinding"`} {
		if !strings.Contains(string(logData), want) {
			t.Fatalf("actions.log missing %s:\n%s", want, logData)
		}
	}
	_ = finalModel(t, tm)
}

func TestInvalidKeybindingsAtStartupAndConfigFixReload(t *testing.T) {
	// A reserved-key collision hand-edited into config: the TUI must
	// show the problem and keep running (no crash, custom keys off),
	// then pick the binding up when the config is fixed.
	badConfig := strings.Replace(keybindingConfig, "  G:", "  q:", 1)
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, badConfig)
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	// One combined wait: the notice now renders below the body, so
	// a sequential second wait would start past the tree rows.
	waitForText(t, tm, "config keybindings invalid:", "reserved", "#7002") // tree still works

	// Fix the config under the running TUI.
	writeFixtureFile(t, st.ConfigPath(), keybindingConfig)
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(st.ConfigPath(), future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	// Give the tick watcher (50ms in tests) a beat to reload the
	// fixed keybindings, then G (on the feature row: empty-PR
	// context) must execute.
	time.Sleep(400 * time.Millisecond)
	sendKey(tm, "G")
	waitForText(t, tm, "keybinding G ok")
	_ = finalModel(t, tm)
}

func TestPRKeysOnFeatureRowDoNothing(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	before, err := os.ReadFile(st.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking: %v", err)
	}
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "Entity resolution")
	// Cursor is on the feature row: every PR-scoped key must show the
	// guard notice and make no core/gh call.
	for _, key := range []string{"o", "v", "d", "r", "a", "c", "m", "S", "T", "z", "x", "f", "[", "]", "L"} {
		sendKey(tm, key)
	}
	waitForText(t, tm, "select a PR first")
	time.Sleep(300 * time.Millisecond)
	if n := fake.totalCalls(); n != 0 {
		t.Fatalf("PR keys on feature row made %d stub calls, want 0 (calls=%v)", n, fake.calls)
	}
	after, _ := os.ReadFile(st.TrackingPath())
	if string(before) != string(after) {
		t.Fatalf("tracking.yaml changed from feature-row PR keys")
	}
	m := finalModel(t, tm)
	if m.overlay != overlayNone || m.diffOpen || m.detailOpen {
		t.Fatalf("feature-row PR keys opened something: overlay=%v diff=%v detail=%v", m.overlay, m.diffOpen, m.detailOpen)
	}
}

func TestComposerTextPreservedAcrossTrackingReload(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "#7002")
	selectRows(tm, 2)
	waitForText(t, tm, "› #7002")
	sendKey(tm, "a")
	waitForText(t, tm, "approve delightiq/diq-backend#7002")
	sendKey(tm, "keep this text")

	// Hand-edit tracking.yaml under the open composer.
	edited := fixtureTracking + `  - name: HandEdited
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/9999
        stack: 1
`
	writeFixtureFile(t, st.TrackingPath(), edited)
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(st.TrackingPath(), future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	waitForText(t, tm, "tracking.yaml reloaded")

	// The typed body survived the reload and submits intact.
	sendCtrlS(tm)
	waitForText(t, tm, "approved delightiq/diq-backend#7002")
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.approveBody != "keep this text" {
		t.Fatalf("approve body after reload = %q, want preserved text", fake.approveBody)
	}
}

func TestHelpOverlay(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 40)
	waitForText(t, tm, "Entity resolution")
	sendKey(tm, "?")
	waitForText(t, tm, "keymap (SPEC 9.2)", "refreshes the diff", "Shift+S", "daemon menu", "move feature down/up")
	// The L line sits below the fold now (issue #17 added one help
	// line); scroll like a user to reach it.
	sendKey(tm, "j")
	sendKey(tm, "j")
	sendKey(tm, "j")
	waitForText(t, tm, "action-log pane")
	sendKey(tm, "esc")
	m := finalModel(t, tm)
	if m.overlay != overlayNone {
		t.Fatalf("esc did not close help")
	}
}

func TestOpenInBrowserViaCore(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "")
	tm := startProgram(t, newTestModel(svc, st), 110, 30)
	waitForText(t, tm, "#7002")
	selectRows(tm, 2)
	waitForText(t, tm, "› #7002")
	sendKey(tm, "o")
	waitForText(t, tm, "opened delightiq/diq-backend#7002 in browser")
	_, open, _, _, _, _, _ := fake.counts()
	if open != 1 {
		t.Fatalf("open calls = %d, want 1", open)
	}
	_ = finalModel(t, tm)
}
