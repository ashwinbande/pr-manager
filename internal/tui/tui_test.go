package tui

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/exp/teatest"

	"pr-manager/internal/core"
	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

// Task 12 teatest suite: tree render, navigation, collapse
// persistence across restart, Done auto-collapse-once, detail
// pane derivation, diff pane against a stub GitHubOps (call
// counts prove pane-local r), stale banner, hand-edit reload
// notice, and tiny-terminal resize safety.

var baseTime = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

type fakeDiff struct {
	mu    sync.Mutex
	calls int
}

func (f *fakeDiff) FetchRepoPRs(_ context.Context, _ string, numbers []int) ([]github.PR, error) {
	return nil, fmt.Errorf("not used by TUI diff of a snapshotted PR")
}
func (f *fakeDiff) OpenPR(_ context.Context, _ string, _ int) error { return nil }
func (f *fakeDiff) DiffPR(_ context.Context, _ string, _ int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/x.go b/x.go\n+++ b/x.go\n@@ -1,2 +1,2 @@\n-stub old line\n+stub added line v%d\n stub context line\n", f.calls)
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&b, "+stub filler line %d\n", i)
	}
	return b.String(), nil
}
func (f *fakeDiff) RequestReviewers(_ context.Context, _ string, _ int, _, _ []string) error {
	return nil
}
func (f *fakeDiff) ApprovePR(_ context.Context, _ string, _ int, _ string) error { return nil }
func (f *fakeDiff) CommentPR(_ context.Context, _ string, _ int, _ string) error { return nil }
func (f *fakeDiff) FetchPullRequestComments(_ context.Context, _ string, _ int) (github.PullRequestComments, error) {
	return github.PullRequestComments{Comments: []github.ConversationComment{}, Reviews: []github.ReviewBody{}, Threads: []github.ReviewThread{}}, nil
}
func (f *fakeDiff) CreateIssueComment(_ context.Context, _ string, _ int, _ string) error { return nil }
func (f *fakeDiff) ReplyToThread(_ context.Context, _, _ string) error                    { return nil }
func (f *fakeDiff) MergePR(_ context.Context, _ string, _ int, _ string, _ bool) error {
	return nil
}
func (f *fakeDiff) diffCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

const fixtureConfig = `config_version: 1
poll_interval_seconds: 90
repos:
  - name: delightiq/diq-backend
  - name: delightiq/diq-frontend
    require_ci: false
`

const fixtureTracking = `tracking_version: 1
features:
  - name: Entity resolution
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
        self_reviewed_at: 2026-12-11T09:00:00Z
        team_asked_at: 2026-12-11T10:00:00Z
        snoozed_until: 2026-12-13T09:00:00Z
      - url: https://github.com/delightiq/diq-backend/pull/7003
        stack: 2
      - url: https://github.com/delightiq/diq-backend/pull/7004
        stack: 3
      - url: https://github.com/delightiq/diq-frontend/pull/8001
        stack: 1
  - name: Canon timezone
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7100
        stack: 1
      - url: https://github.com/delightiq/diq-backend/pull/7101
        stack: 2
  - name: Never polled
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7200
        stack: 1
  - name: Old stuff
    archived: true
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7300
        stack: 1
`

func writeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func greenCheck(name string) github.Check {
	return github.Check{Name: name, Kind: "CheckRun", Status: "COMPLETED", Conclusion: "SUCCESS"}
}

func fixtureSnapshots() map[string]github.PR {
	at := func(h, m int) time.Time { return time.Date(2026, 12, 11, h, m, 0, 0, time.UTC) }
	mk := func(number int, title, url string) github.PR {
		return github.PR{
			Number: number, Title: title, URL: url, State: "OPEN", Mergeable: "MERGEABLE",
			HeadRefOid: "head", BaseRefOid: "base", BaseRefName: "main",
			UpdatedAt: at(8, 0), Checks: []github.Check{}, LatestReviews: []github.Review{},
			ReviewRequests: []github.ReviewRequest{},
		}
	}
	prs := map[string]github.PR{}

	p := mk(7002, "email/meeting APIs v2", "https://github.com/delightiq/diq-backend/pull/7002")
	p.ReviewDecision = "CHANGES_REQUESTED"
	p.Additions, p.Deletions, p.ChangedFiles = 120, 30, 6
	p.Checks = []github.Check{greenCheck("build"), {Name: "lint", Kind: "StatusContext", State: "SUCCESS"}}
	p.LatestReviews = []github.Review{
		{AuthorLogin: "alice", State: "CHANGES_REQUESTED", SubmittedAt: at(8, 0), CommitOid: "head"},
		{AuthorLogin: "bob", State: "COMMENTED", SubmittedAt: at(8, 10), CommitOid: "head"},
	}
	p.ReviewRequests = []github.ReviewRequest{{Kind: "User", Login: "carol"}, {Kind: "Team", Slug: "backend-reviewers"}}
	p.UnresolvedThreadCount = 3
	prs[p.URL] = p

	p = mk(7003, "models + migrations", "https://github.com/delightiq/diq-backend/pull/7003")
	p.Checks = []github.Check{{Name: "test", Kind: "CheckRun", Status: "COMPLETED", Conclusion: "FAILURE"}}
	prs[p.URL] = p

	p = mk(7004, "handlers", "https://github.com/delightiq/diq-backend/pull/7004")
	p.Checks = []github.Check{{Name: "build", Kind: "CheckRun", Status: "IN_PROGRESS"}}
	prs[p.URL] = p

	p = mk(8001, "timezone picker", "https://github.com/delightiq/diq-frontend/pull/8001")
	p.ReviewDecision = "APPROVED"
	prs[p.URL] = p

	for _, n := range []int{7100, 7101} {
		p = mk(n, fmt.Sprintf("canon %d", n), fmt.Sprintf("https://github.com/delightiq/diq-backend/pull/%d", n))
		p.State = "MERGED"
		p.ReviewDecision = "APPROVED"
		p.Checks = []github.Check{greenCheck("build")}
		prs[p.URL] = p
	}
	return prs
}

// newFixture builds a temp store + core service (fixed clock,
// stub GitHubOps) matching the core read fixture's shape.
func newFixture(t *testing.T, generatedAt time.Time, pollError string) (*core.Service, *store.Store, *fakeDiff) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.New(dir)
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	if err := st.EnsureDir(); err != nil {
		t.Fatalf("ensure dir: %v", err)
	}
	writeFixtureFile(t, st.ConfigPath(), fixtureConfig)
	writeFixtureFile(t, st.TrackingPath(), fixtureTracking)

	state := &store.State{StateVersion: 1, GeneratedAt: &generatedAt, PollError: pollError, PRs: map[string]store.StatePR{}}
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

	fake := &fakeDiff{}
	svc := core.NewService(st)
	svc.Now = func() time.Time { return baseTime }
	svc.GitHub = fake
	return svc, st, fake
}

func newTestModel(svc *core.Service, st *store.Store) Model {
	return New(svc, st, Options{
		PollInterval: 50 * time.Millisecond,
		Now:          func() time.Time { return baseTime },
	})
}

// stripANSI removes CSI/OSC escape sequences and CRs so teatest
// delta bytes can be matched as plain text.
func stripANSI(b []byte) string {
	var out []rune
	runes := []rune(string(b))
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '\r' {
			continue
		}
		if r != 0x1b {
			out = append(out, r)
			continue
		}
		if i+1 >= len(runes) {
			break
		}
		switch runes[i+1] {
		case '[': // CSI ... final byte 0x40-0x7e
			i += 2
			for i < len(runes) && !(runes[i] >= 0x40 && runes[i] <= 0x7e) {
				i++
			}
		case ']': // OSC ... BEL or ESC \
			i += 2
			for i < len(runes) && runes[i] != 0x07 && runes[i] != 0x1b {
				i++
			}
			if i < len(runes) && runes[i] == 0x1b {
				i++
			}
		default:
			i++
		}
	}
	return string(out)
}

// testOutput accumulates a teatest program's output in the
// background. teatest's Output() is a destructive buffer:
// teatest.WaitFor drains it (io.ReadAll) on every call, so bytes
// consumed by one wait are invisible to the next — and BubbleTea's
// diff renderer never re-emits unchanged lines. Successive waits
// could therefore starve (e.g. startup output carrying both the
// keybindings notice and the loaded tree, drained by the first
// wait, leaves the second wait with empty output forever).
// Draining continuously into an accumulator fixes that: waits
// search the accumulated (ANSI-stripped) text from a cursor that
// advances just past each successful match, so text emitted after
// a previous wait's match stays visible to later waits while a
// repeated wait still requires a fresh emission.
type testOutput struct {
	mu     sync.Mutex
	raw    []byte
	cursor int
	stopCh chan struct{}
	doneCh chan struct{}
	once   sync.Once
}

func startTestOutput(r io.Reader) *testOutput {
	o := &testOutput{stopCh: make(chan struct{}), doneCh: make(chan struct{})}
	go o.drain(r)
	return o
}

func (o *testOutput) drain(r io.Reader) {
	defer close(o.doneCh)
	buf := make([]byte, 32*1024)
	for {
		select {
		case <-o.stopCh:
			return
		default:
		}
		n, _ := r.Read(buf) // empty buffer reports EOF; just retry
		if n > 0 {
			o.mu.Lock()
			o.raw = append(o.raw, buf[:n]...)
			o.mu.Unlock()
			continue
		}
		select {
		case <-o.stopCh:
			return
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (o *testOutput) halt() {
	o.once.Do(func() { close(o.stopCh) })
	<-o.doneCh
}

// search checks substrs against the accumulated stripped text at
// or after the cursor. On success the cursor advances past the
// latest match end.
func (o *testOutput) search(substrs []string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	text := stripANSI(o.raw)
	if o.cursor > len(text) {
		o.cursor = len(text)
	}
	end := o.cursor
	for _, s := range substrs {
		i := strings.Index(text[o.cursor:], s)
		if i < 0 {
			return false
		}
		if e := o.cursor + i + len(s); e > end {
			end = e
		}
	}
	o.cursor = end
	return true
}

func (o *testOutput) unconsumed() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	text := stripANSI(o.raw)
	if o.cursor > len(text) {
		return ""
	}
	return text[o.cursor:]
}

var (
	testOutputsMu sync.Mutex
	testOutputs   = map[*teatest.TestModel]*testOutput{}
)

func outputFor(t *testing.T, tm *teatest.TestModel) *testOutput {
	t.Helper()
	testOutputsMu.Lock()
	defer testOutputsMu.Unlock()
	if o, ok := testOutputs[tm]; ok {
		return o
	}
	o := startTestOutput(tm.Output())
	testOutputs[tm] = o
	t.Cleanup(func() {
		o.halt()
		dropOutput(tm)
	})
	return o
}

func dropOutput(tm *teatest.TestModel) {
	testOutputsMu.Lock()
	delete(testOutputs, tm)
	testOutputsMu.Unlock()
}

func waitForText(t *testing.T, tm *teatest.TestModel, substrs ...string) {
	t.Helper()
	acc := outputFor(t, tm)
	deadline := time.Now().Add(5 * time.Second)
	for {
		if acc.search(substrs) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("WaitFor: condition not met after %s. Last output:\n%s", 5*time.Second, acc.unconsumed())
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func sendKey(tm *teatest.TestModel, key string) {
	switch key {
	case "down":
		tm.Send(tea.KeyMsg{Type: tea.KeyDown})
	case "up":
		tm.Send(tea.KeyMsg{Type: tea.KeyUp})
	case "enter":
		tm.Send(tea.KeyMsg{Type: tea.KeyEnter})
	case "esc":
		tm.Send(tea.KeyMsg{Type: tea.KeyEsc})
	case "ctrl+c":
		tm.Send(tea.KeyMsg{Type: tea.KeyCtrlC})
	default:
		tm.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
	}
}

func startProgram(t *testing.T, m Model, w, h int) *teatest.TestModel {
	t.Helper()
	tm := teatest.NewTestModel(t, m, teatest.WithInitialTermSize(w, h))
	acc := outputFor(t, tm)
	t.Cleanup(func() {
		_ = tm.Quit()
		tm.WaitFinished(t, teatest.WithFinalTimeout(3*time.Second))
		acc.halt()
		dropOutput(tm)
	})
	return tm
}

func finalModel(t *testing.T, tm *teatest.TestModel) Model {
	t.Helper()
	_ = tm.Quit()
	m, ok := tm.FinalModel(t, teatest.WithFinalTimeout(3*time.Second)).(Model)
	if !ok {
		t.Fatalf("final model is %T, want tui.Model", tm.FinalModel)
	}
	return m
}

func rowPRNumbers(m Model) []int {
	var out []int
	for _, r := range m.rows {
		if r.kind == rowPR {
			out = append(out, r.pr.Number)
		}
	}
	return out
}

func containsInt(list []int, n int) bool {
	for _, v := range list {
		if v == n {
			return true
		}
	}
	return false
}

func TestInitialRenderShowsFixtureTree(t *testing.T) {
	svc, st, _ := newFixture(t, baseTime.Add(-time.Minute), "")
	tm := startProgram(t, newTestModel(svc, st), 110, 28)

	waitForText(t, tm, "Entity resolution", "#7002", "CHANGES REQ", "⚠3",
		"1/3", "☾", "✓", "carol", "Done", "2/2 merged")

	m := finalModel(t, tm)
	// Selection starts on the first feature row.
	if r := m.selectedRow(); r == nil || r.kind != rowFeature || r.feature != "Entity resolution" {
		t.Fatalf("initial selection = %+v, want Entity resolution feature row", r)
	}
	// Archived feature hidden (core ListPRs excludes it).
	for _, f := range m.view.Features {
		if f.Name == "Old stuff" {
			t.Fatalf("archived feature visible in tree: %+v", m.view.Features)
		}
	}
	// No stale banner for a fresh fixture.
	if m.effectiveStale() {
		t.Fatalf("fresh fixture reported stale: %+v", m.view.Freshness)
	}
	// Done feature (Canon timezone, 2/2 merged) auto-collapsed.
	if containsInt(rowPRNumbers(m), 7100) {
		t.Fatalf("Done feature PRs should start auto-collapsed, rows=%v", rowPRNumbers(m))
	}
	if !m.collapsed[collapseKey{feature: "Canon timezone"}] {
		t.Fatalf("Canon timezone not in collapsed map: %v", m.collapsed)
	}
}

func TestNavigationCollapsePersistAcrossRestart(t *testing.T) {
	svc, st, _ := newFixture(t, baseTime.Add(-time.Minute), "")
	tm := startProgram(t, newTestModel(svc, st), 80, 24)
	waitForText(t, tm, "Entity resolution", "#7002")

	// j j lands on the first backend PR; k returns to the repo row.
	sendKey(tm, "j")
	sendKey(tm, "j")
	waitForText(t, tm, "› #7002")
	sendKey(tm, "k")
	waitForText(t, tm, "›   ▾ delightiq/diq-backend")

	// h collapses the backend repo; its PRs leave the row set.
	sendKey(tm, "h")
	waitForText(t, tm, "›   ▸ delightiq/diq-backend")

	m := finalModel(t, tm)
	if got := rowPRNumbers(m); containsInt(got, 7002) || containsInt(got, 7003) {
		t.Fatalf("collapsed repo PRs still rows: %v", got)
	}
	if !m.collapsed[collapseKey{feature: "Entity resolution", repo: "delightiq/diq-backend", repoLevel: true}] {
		t.Fatalf("repo collapse missing from map: %v", m.collapsed)
	}

	// Persisted as structured ui.yaml entries (feature + repo,
	// including the Done feature-level repo:null entry).
	raw, err := os.ReadFile(st.UIPath())
	if err != nil {
		t.Fatalf("read ui.yaml: %v", err)
	}
	for _, want := range []string{"feature: Entity resolution", "repo: delightiq/diq-backend", "feature: Canon timezone", "repo: null"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("ui.yaml missing %q:\n%s", want, raw)
		}
	}

	// Restart: the collapse survives.
	svc2 := core.NewService(st)
	svc2.Now = func() time.Time { return baseTime }
	tm2 := startProgram(t, newTestModel(svc2, st), 80, 24)
	waitForText(t, tm2, "Entity resolution", "#8001")
	m2 := finalModel(t, tm2)
	if got := rowPRNumbers(m2); containsInt(got, 7002) {
		t.Fatalf("restart lost repo collapse, rows=%v", got)
	}
	if !containsInt(rowPRNumbers(m2), 8001) {
		t.Fatalf("restart: frontend PR should remain visible, rows=%v", rowPRNumbers(m2))
	}
}

func TestDoneAutoCollapseOncePersistedChoice(t *testing.T) {
	svc, st, _ := newFixture(t, baseTime.Add(-time.Minute), "")
	tm := startProgram(t, newTestModel(svc, st), 80, 24)
	waitForText(t, tm, "Canon timezone", "Done")

	// Rows: Entity, backend, 7002, 7003, 7004, frontend, 8001,
	// Canon (collapsed Done) at index 7.
	for i := 0; i < 7; i++ {
		sendKey(tm, "j")
	}
	waitForText(t, tm, "› ▸ Canon timezone")
	// The marker text may have coalesced; expanding is the act
	// under test: l expands the Done feature.
	sendKey(tm, "l")
	// Table rows take 2 lines each; #7100 sits below the fold
	// until the cursor moves onto it.
	sendKey(tm, "j")
	sendKey(tm, "j")
	waitForText(t, tm, "#7100")

	m := finalModel(t, tm)
	if !containsInt(rowPRNumbers(m), 7100) {
		t.Fatalf("expand failed, rows=%v", rowPRNumbers(m))
	}

	// Restart: the owner's re-expand persists (not re-collapsed).
	svc2 := core.NewService(st)
	svc2.Now = func() time.Time { return baseTime }
	tm2 := startProgram(t, newTestModel(svc2, st), 80, 24)
	waitForText(t, tm2, "Entity resolution")
	for i := 0; i < 9; i++ {
		sendKey(tm2, "j") // scroll the expanded #7100 into the table view
	}
	waitForText(t, tm2, "#7100")
	m2 := finalModel(t, tm2)
	if !containsInt(rowPRNumbers(m2), 7100) {
		t.Fatalf("Done re-expand did not persist across restart, rows=%v", rowPRNumbers(m2))
	}
}

func TestDetailPaneToggleShowsDerivation(t *testing.T) {
	svc, st, _ := newFixture(t, baseTime.Add(-time.Minute), "")
	tm := startProgram(t, newTestModel(svc, st), 120, 50)
	waitForText(t, tm, "#7002")

	sendKey(tm, "j")
	sendKey(tm, "j")
	waitForText(t, tm, "› #7002")

	sendKey(tm, "v")
	waitForText(t, tm, "Derivation", "Effective Changes Requested", "CR Reviewers: alice", "Unresolved Threads: 3")

	m := finalModel(t, tm)
	if !m.detailOpen {
		t.Fatalf("detail pane not open after v")
	}
	if m.detail == nil {
		t.Fatalf("detail not loaded")
	}
	if m.detail.Derivation.Status != "changes_requested" || len(m.detail.Derivation.CRReviewers) != 1 {
		t.Fatalf("detail derivation = %+v", m.detail.Derivation)
	}
	if m.detail.StackNeighbors.Higher == nil || m.detail.StackNeighbors.Higher.Number != 7003 {
		t.Fatalf("detail neighbours = %+v", m.detail.StackNeighbors)
	}
}

func TestDetailPaneLabelsTitleCaseAndNoSnake(t *testing.T) {
	svc, st, _ := newFixture(t, baseTime.Add(-time.Minute), "")
	tm := startProgram(t, newTestModel(svc, st), 120, 50)
	waitForText(t, tm, "#7002")
	sendKey(tm, "j")
	sendKey(tm, "j")
	waitForText(t, tm, "› #7002")
	sendKey(tm, "v")
	waitForText(t, tm, "Derivation", "CI Category")
	m := finalModel(t, tm)
	view := m.View()
	for _, bad := range []string{"ci_category", "review_decision", "effective_changes_requested", "latest_reviews", "stack_neighbors", "unresolved_count", "✓ true", "✗ false"} {
		if strings.Contains(view, bad) {
			t.Fatalf("detail view contains %q:\n%s", bad, view)
		}
	}
}

func TestDetailPaneScrollsWithPgDn(t *testing.T) {
	svc, st, _ := newFixture(t, baseTime.Add(-time.Minute), "")
	tm := startProgram(t, newTestModel(svc, st), 120, 24)
	waitForText(t, tm, "#7002")
	sendKey(tm, "j")
	sendKey(tm, "j")
	waitForText(t, tm, "› #7002")
	sendKey(tm, "v")
	waitForText(t, tm, "Derivation")
	// Freshness is below the fold at this height until scrolled.
	tm.Send(tea.KeyMsg{Type: tea.KeyPgDown})
	tm.Send(tea.KeyMsg{Type: tea.KeyPgDown})
	waitForText(t, tm, "Freshness")
	m := finalModel(t, tm)
	if m.detailYOffset == 0 {
		t.Fatalf("detailYOffset = 0 after PgDn, want scrolled")
	}
}

func TestWrapDetailLinesAlignsContinuations(t *testing.T) {
	out := wrapDetailLines([]string{"  Blocking PRs: #1111, #2222, #3333, #4444, #5555"}, 24)
	if len(out) < 2 {
		t.Fatalf("wrapped = %v, want >=2 lines", out)
	}
	for i, l := range out[1:] {
		if !strings.HasPrefix(l, "  ") || strings.HasPrefix(l, "   ") {
			t.Fatalf("continuation %d = %q, want exactly 2-space indent", i+1, l)
		}
	}
}

func TestDiffPaneStubRefreshAndEsc(t *testing.T) {
	svc, st, fake := newFixture(t, baseTime.Add(-time.Minute), "")
	tm := startProgram(t, newTestModel(svc, st), 80, 24)
	waitForText(t, tm, "#7002")

	// d on a feature row is a no-op (no PR selected); Task 13
	// keys (o) are ignored quietly too.
	sendKey(tm, "d")
	sendKey(tm, "o")
	time.Sleep(150 * time.Millisecond)
	if n := fake.diffCalls(); n != 0 {
		t.Fatalf("d/o on feature row called diff %d times, want 0", n)
	}

	sendKey(tm, "j")
	sendKey(tm, "j")
	waitForText(t, tm, "› #7002")

	sendKey(tm, "d")
	waitForText(t, tm, "stub added line v1")
	if n := fake.diffCalls(); n != 1 {
		t.Fatalf("diff calls after d = %d, want 1", n)
	}

	// Pane-local r re-calls the stub while the diff pane is open.
	sendKey(tm, "r")
	waitForText(t, tm, "stub added line v2")
	if n := fake.diffCalls(); n != 2 {
		t.Fatalf("diff calls after pane-local r = %d, want 2", n)
	}

	// j/k scroll the long diff while it has focus.
	sendKey(tm, "j")
	sendKey(tm, "j")
	sendKey(tm, "j")
	waitForText(t, tm, "stub filler line 2")
	// (filler lines are also visible unscrolled; the YOffset
	// assertion after esc is the scroll proof.)

	sendKey(tm, "esc")
	m := finalModel(t, tm)
	if m.diffOpen {
		t.Fatalf("esc did not close diff pane (focus back to tree)")
	}
	if m.diffVP.YOffset == 0 {
		t.Fatalf("diff viewport never scrolled (YOffset=0 after jjj)")
	}
}

func TestStaleBannerAppears(t *testing.T) {
	t.Run("old generated_at", func(t *testing.T) {
		svc, st, _ := newFixture(t, baseTime.Add(-2*time.Hour), "")
		tm := startProgram(t, newTestModel(svc, st), 80, 24)
		waitForText(t, tm, "daemon stale", "ago")
		m := finalModel(t, tm)
		if !m.effectiveStale() {
			t.Fatalf("expected stale, freshness=%+v", m.view.Freshness)
		}
	})
	t.Run("poll_error", func(t *testing.T) {
		svc, st, _ := newFixture(t, baseTime.Add(-time.Minute), "gh boom")
		tm := startProgram(t, newTestModel(svc, st), 80, 24)
		waitForText(t, tm, "daemon stale", "gh error: gh boom")
		_ = finalModel(t, tm)
	})
}

func TestTrackingReloadNoticeOnHandEdit(t *testing.T) {
	svc, st, _ := newFixture(t, baseTime.Add(-time.Minute), "")
	tm := startProgram(t, newTestModel(svc, st), 80, 24)
	waitForText(t, tm, "Entity resolution")

	edited := fixtureTracking + `  - name: HandEdited
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/9999
        stack: 1
`
	writeFixtureFile(t, st.TrackingPath(), edited)
	// Force a clearly newer mtime even on coarse filesystems.
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(st.TrackingPath(), future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}

	waitForText(t, tm, "tracking.yaml reloaded")
	// HandEdited appends at the end; table shows ~9 rows at
	// this size, so scroll to the bottom to render it.
	for i := 0; i < 20; i++ {
		sendKey(tm, "j")
	}
	waitForText(t, tm, "HandEdited")
	m := finalModel(t, tm)
	found := false
	for _, f := range m.view.Features {
		if f.Name == "HandEdited" {
			found = true
		}
	}
	if !found {
		t.Fatalf("reloaded view missing HandEdited feature: %+v", m.view.Features)
	}
}

func TestTinyTerminalResizeDoesNotPanic(t *testing.T) {
	svc, st, _ := newFixture(t, baseTime.Add(-time.Minute), "")
	tm := startProgram(t, newTestModel(svc, st), 24, 8)
	waitForText(t, tm, "Entity")
	tm.Send(tea.WindowSizeMsg{Width: 8, Height: 3})
	tm.Send(tea.WindowSizeMsg{Width: 3, Height: 2})
	tm.Send(tea.WindowSizeMsg{Width: 80, Height: 24})
	waitForText(t, tm, "#7002")
	m := finalModel(t, tm)
	if m.effectiveWidth() != 80 {
		t.Fatalf("width after resize = %d, want 80", m.effectiveWidth())
	}

	// Direct View() at degenerate sizes must not panic either.
	direct := newTestModel(svc, st)
	view, err := svc.ListPRs(core.PRListFilter{})
	if err != nil {
		t.Fatalf("ListPRs: %v", err)
	}
	updated, _ := direct.Update(listLoadedMsg{view: view})
	dm := updated.(Model)
	for _, size := range [][2]int{{0, 0}, {1, 1}, {3, 2}, {10, 4}, {1, 40}} {
		dm.width, dm.height = size[0], size[1]
		_ = dm.View() // a panic here fails the test
	}
}

// A batched multi-rune KeyMsg (fast typing / scripted pty
// writes delivering "jj" in one packet) must fold into
// sequential keypresses, not be ignored as an unknown key.
func TestBatchedRunesFoldIntoKeypresses(t *testing.T) {
	svc, st, _ := newFixture(t, baseTime.Add(-time.Minute), "")
	m := newTestModel(svc, st)
	view, err := svc.ListPRs(core.PRListFilter{})
	if err != nil {
		t.Fatalf("ListPRs: %v", err)
	}
	updated, _ := m.Update(listLoadedMsg{view: view})
	m = updated.(Model)
	if r := m.selectedRow(); r == nil || r.kind != rowFeature {
		t.Fatalf("setup selection = %+v, want first feature row", r)
	}
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j', 'j'}})
	m = updated.(Model)
	if pr := m.selectedPR(); pr == nil || pr.Number != 7002 {
		t.Fatalf("after batched \"jj\" selection = %+v, want PR #7002", m.selectedRow())
	}
}

func TestCtrlCQuits(t *testing.T) {
	svc, st, _ := newFixture(t, baseTime.Add(-time.Minute), "")
	tm := startProgram(t, newTestModel(svc, st), 80, 24)
	waitForText(t, tm, "Entity resolution")
	sendKey(tm, "ctrl+c")
	// FinalModel only returns once the program has finished.
	m := finalModel(t, tm)
	if m.effectiveWidth() != 80 {
		t.Fatalf("width = %d", m.effectiveWidth())
	}
}
