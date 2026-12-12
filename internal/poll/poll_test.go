package poll_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"pr-manager/internal/github"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
	"strings"
	"testing"
	"time"
)

// Fake-gh harness (SPEC section 16), mirroring internal/github's test
// helper: the stub is first on PATH and serves canned GraphQL JSON in
// invocation order. No test here touches real GitHub.

func fakeGHDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fakegh"))
	if err != nil {
		t.Fatalf("resolve fakegh dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gh")); err != nil {
		t.Fatalf("fake gh stub not found at %s: %v", dir, err)
	}
	return dir
}

func setupFakeGH(t *testing.T, responsesDir string) string {
	t.Helper()
	dir := fakeGHDir(t)
	logPath := filepath.Join(t.TempDir(), "invocations.log")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKEGH_LOG", logPath)
	t.Setenv("FAKEGH_RESPONSES", responsesDir)
	t.Setenv("FAKEGH_STATE", logPath+".seq")
	return logPath
}

type invocation struct {
	argv  string
	owner string
	name  string
}

func readInvocations(t *testing.T, logPath string) []invocation {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read invocation log: %v", err)
	}
	var out []invocation
	for _, block := range strings.Split(string(data), "=== invocation ===\n") {
		block = strings.TrimSpace(block)
		if block == "" {
			continue
		}
		block = strings.TrimSuffix(block, "=== end invocation ===")
		lines := strings.SplitN(block, "\n", 3)
		if len(lines) < 3 || !strings.HasPrefix(lines[0], "argv:") || lines[1] != "stdin:" {
			t.Fatalf("malformed invocation log block:\n%s", block)
		}
		inv := invocation{argv: strings.TrimSpace(strings.TrimPrefix(lines[0], "argv:"))}
		var payload struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.Unmarshal([]byte(lines[2]), &payload); err != nil {
			t.Fatalf("invocation stdin is not GraphQL request JSON: %v\n%s", err, lines[2])
		}
		if owner, _ := payload.Variables["owner"].(string); owner != "" {
			inv.owner = owner
		}
		if name, _ := payload.Variables["name"].(string); name != "" {
			inv.name = name
		}
		out = append(out, inv)
	}
	return out
}

// --- canned GraphQL payloads -------------------------------------------------

type reviewSpec struct{ login, state, submitted string }
type requestSpec struct {
	kind, login, slug string
}
type checkSpec struct {
	name, kind  string // kind: CheckRun (default) | StatusContext
	status      string
	conclusion  string
	state       string // StatusContext state
	completedAt string // CheckRun completedAt / StatusContext createdAt
}
type prSpec struct {
	repo              string // owner/name, for the payload URL
	number            int
	title             string
	state             string // default OPEN
	decision          string // default null
	reviews           []reviewSpec
	requests          []requestSpec
	unresolvedThreads int
	checks            []checkSpec
	mergeable         string // default MERGEABLE
	isDraft           bool
	headOid           string // default head<number>
	baseRefOid        string // default base<number>
}

func emptyConn(nodes []any) map[string]any {
	if nodes == nil {
		nodes = []any{}
	}
	return map[string]any{
		"nodes":    nodes,
		"pageInfo": map[string]any{"hasNextPage": false, "endCursor": nil},
	}
}

func prPayload(spec prSpec) map[string]any {
	title := spec.title
	if title == "" {
		title = fmt.Sprintf("PR %d", spec.number)
	}
	state := spec.state
	if state == "" {
		state = "OPEN"
	}
	var decision any
	if spec.decision != "" {
		decision = spec.decision
	}
	headOid := spec.headOid
	if headOid == "" {
		headOid = fmt.Sprintf("head%d", spec.number)
	}
	baseRefOid := spec.baseRefOid
	if baseRefOid == "" {
		baseRefOid = fmt.Sprintf("base%d", spec.number)
	}
	mergeable := spec.mergeable
	if mergeable == "" {
		mergeable = "MERGEABLE"
	}
	var reviewNodes []any
	for _, r := range spec.reviews {
		reviewNodes = append(reviewNodes, map[string]any{
			"author":      map[string]any{"login": r.login},
			"state":       r.state,
			"submittedAt": r.submitted,
			"commitOid":   headOid,
		})
	}
	var checkNodes []any
	for _, c := range spec.checks {
		kind := c.kind
		if kind == "" {
			kind = "CheckRun"
		}
		if kind == "StatusContext" {
			checkNodes = append(checkNodes, map[string]any{
				"__typename": "StatusContext",
				"context":    c.name,
				"state":      c.state,
				"createdAt":  c.completedAt,
			})
		} else {
			var completedAt any
			if c.completedAt != "" {
				completedAt = c.completedAt
			}
			checkNodes = append(checkNodes, map[string]any{
				"__typename":  "CheckRun",
				"name":        c.name,
				"status":      c.status,
				"conclusion":  c.conclusion,
				"completedAt": completedAt,
			})
		}
	}
	var requestNodes []any
	for _, r := range spec.requests {
		reviewer := map[string]any{"__typename": r.kind}
		if r.login != "" {
			reviewer["login"] = r.login
		}
		if r.slug != "" {
			reviewer["slug"] = r.slug
		}
		requestNodes = append(requestNodes, map[string]any{"requestedReviewer": reviewer})
	}
	var threadNodes []any
	for i := 0; i < spec.unresolvedThreads; i++ {
		threadNodes = append(threadNodes, map[string]any{"isResolved": false})
	}
	return map[string]any{
		"number":         spec.number,
		"title":          title,
		"url":            fmt.Sprintf("https://github.com/%s/pull/%d", spec.repo, spec.number),
		"state":          state,
		"isDraft":        spec.isDraft,
		"mergeable":      mergeable,
		"reviewDecision": decision,
		"headRefOid":     headOid,
		"baseRefOid":     baseRefOid,
		"baseRefName":    "main",
		"headRefName":    fmt.Sprintf("feat/pr-%d", spec.number),
		"updatedAt":      "2026-12-11T10:00:00Z",
		"additions":      10,
		"deletions":      2,
		"changedFiles":   3,
		"commits": map[string]any{
			"nodes": []any{
				map[string]any{
					"commit": map[string]any{
						"statusCheckRollup": map[string]any{"contexts": emptyConn(checkNodes)},
					},
				},
			},
		},
		"latestReviews":  emptyConn(reviewNodes),
		"reviewRequests": emptyConn(requestNodes),
		"reviewThreads":  emptyConn(threadNodes),
	}
}

// chunkPayload builds one batched-query response (one invocation) for a
// repo's PRs.
func chunkPayload(specs []prSpec) map[string]any {
	repo := map[string]any{}
	for _, spec := range specs {
		repo[fmt.Sprintf("p%d", spec.number)] = prPayload(spec)
	}
	return map[string]any{"data": map[string]any{"repository": repo}}
}

// writeScenario writes invocation responses 001.json, 002.json, ... in
// order into a fresh temp dir and returns it.
func writeScenario(t *testing.T, payloads ...map[string]any) string {
	t.Helper()
	dir := t.TempDir()
	for i, payload := range payloads {
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal canned response %d: %v", i+1, err)
		}
		path := filepath.Join(dir, fmt.Sprintf("%03d.json", i+1))
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatalf("write canned response %d: %v", i+1, err)
		}
	}
	return dir
}

// --- config/tracking/state helpers -------------------------------------------

const (
	backendRepo  = "delightiq/diq-backend"
	frontendRepo = "delightiq/diq-frontend"
	backend7002  = "https://github.com/delightiq/diq-backend/pull/7002"
	backend7003  = "https://github.com/delightiq/diq-backend/pull/7003"
	backend7004  = "https://github.com/delightiq/diq-backend/pull/7004"
	frontend8001 = "https://github.com/delightiq/diq-frontend/pull/8001"
)

func writeConfig(t *testing.T, st *store.Store) {
	t.Helper()
	content := "config_version: 1\n" +
		"poll_interval_seconds: 90\n" +
		"repos:\n" +
		"  - name: " + backendRepo + "\n" +
		"  - name: " + frontendRepo + "\n"
	if err := os.MkdirAll(st.Dir, 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	if err := os.WriteFile(st.ConfigPath(), []byte(content), 0o644); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}
}

func writeTracking(t *testing.T, st *store.Store, urls ...string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("tracking_version: 1\nfeatures:\n  - name: Feature\n")
	if len(urls) > 0 {
		b.WriteString("    prs:\n")
		for i, u := range urls {
			fmt.Fprintf(&b, "      - url: %s\n        stack: %d\n", u, i+1)
		}
	}
	if err := os.WriteFile(st.TrackingPath(), []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write tracking.yaml: %v", err)
	}
}

func newEnv(t *testing.T, responsesDir string, urls ...string) (*store.Store, *time.Time, poll.Poller, string) {
	t.Helper()
	logPath := setupFakeGH(t, responsesDir)
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	writeConfig(t, st)
	writeTracking(t, st, urls...)
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	p := poll.Poller{
		Store:  st,
		Client: github.NewClient(),
		Now:    func() time.Time { return now },
	}
	return st, &now, p, logPath
}

func mustPoll(t *testing.T, p *poll.Poller) poll.Result {
	t.Helper()
	res, err := p.PollOnce(context.Background())
	if err != nil {
		t.Fatalf("PollOnce: %v", err)
	}
	return res
}

func mustState(t *testing.T, st *store.Store) *store.State {
	t.Helper()
	got, err := st.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	return got
}

func snapshotOf(t *testing.T, st *store.Store, url string) (store.StatePR, github.PR) {
	t.Helper()
	entry, ok := mustState(t, st).PRs[url]
	if !ok {
		t.Fatalf("state.yaml missing PR %s (have %v)", url, keysOf(mustState(t, st).PRs))
	}
	pr, ok := poll.SnapshotPR(entry.Snapshot)
	if !ok {
		t.Fatalf("state.yaml snapshot for %s does not decode: %#v", url, entry.Snapshot)
	}
	return entry, pr
}

func keysOf(m map[string]store.StatePR) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// --- tests -------------------------------------------------------------------

func TestOpenToMergedStoredOnceAndNotRefetched(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1", state: "OPEN"}}),
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "v1 merged", state: "MERGED", decision: "APPROVED"}}),
	)
	st, now, poller, logPath := newEnv(t, responses, backend7002)

	res := mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 || res.Baseline != 0 || res.Pruned != 0 {
		t.Fatalf("poll1 result = %+v, want Fetched=1 no failures", res)
	}
	if len(res.Events) != 1 || res.Events[0].Name != "pr_added" {
		t.Fatalf("poll1 events = %+v, want [pr_added] for a plain first-seen open PR", res.Events)
	}
	if len(res.Transitions) != 1 || res.Transitions[0].FromState != "" || res.Transitions[0].ToState != "OPEN" {
		t.Fatalf("poll1 transitions = %+v, want first-seen OPEN", res.Transitions)
	}
	_, snap := snapshotOf(t, st, backend7002)
	if snap.State != "OPEN" || snap.Title != "v1" {
		t.Fatalf("poll1 snapshot = %+v, want OPEN v1", snap)
	}

	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 || res.Baseline != 0 {
		t.Fatalf("poll2 result = %+v, want Fetched=1 (merged transition stored)", res)
	}
	if len(res.Transitions) != 1 || res.Transitions[0].FromState != "OPEN" ||
		res.Transitions[0].ToState != "MERGED" || res.Transitions[0].Baseline {
		t.Fatalf("poll2 transitions = %+v, want non-baseline OPEN->MERGED", res.Transitions)
	}
	// Title also changed v1 -> "v1 merged", so title_changed fires
	// after pr_merged in poll order (B4), B6 status_changed
	// (ci_pending -> merged) fires last for this PR, and C2's
	// feature_completed (the only tracked PR is now MERGED) fires
	// after all PR events.
	if len(res.Events) != 5 || res.Events[0].Name != "pr_merged" || res.Events[1].Name != "review_approved" || res.Events[2].Name != "title_changed" || res.Events[3].Name != "status_changed" || res.Events[4].Name != "feature_completed" {
		t.Fatalf("poll2 events = %+v, want [pr_merged review_approved title_changed status_changed feature_completed] in poll order", res.Events)
	}
	entry, snap := snapshotOf(t, st, backend7002)
	if snap.State != "MERGED" {
		t.Fatalf("poll2 snapshot state = %q, want MERGED", snap.State)
	}
	if entry.Baseline {
		t.Error("poll2 entry baseline = true, want false for an observed transition")
	}
	if invs := readInvocations(t, logPath); len(invs) != 2 {
		t.Fatalf("invocations after poll2 = %d, want 2", len(invs))
	}

	// Terminal snapshots are never refetched: poll3 must not call gh.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 0 || len(res.Transitions) != 0 {
		t.Fatalf("poll3 result = %+v, want no fetch for merged PR", res)
	}
	if invs := readInvocations(t, logPath); len(invs) != 2 {
		t.Fatalf("invocations after poll3 = %d, want 2 (merged PR not refetched)", len(invs))
	}
	if _, snap := snapshotOf(t, st, backend7002); snap.State != "MERGED" {
		t.Fatalf("poll3 snapshot state = %q, want MERGED kept", snap.State)
	}
	if !res.GeneratedAt.Equal(*now) {
		t.Errorf("poll3 GeneratedAt = %v, want %v (successful no-fetch poll)", res.GeneratedAt, *now)
	}
}

func TestFirstSeenTerminalPRsBaselined(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{
			{repo: backendRepo, number: 7003, title: "already merged", state: "MERGED", decision: "APPROVED"},
			{repo: backendRepo, number: 7004, title: "already closed", state: "CLOSED"},
		}),
	)
	st, now, poller, logPath := newEnv(t, responses, backend7003, backend7004)

	res := mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 2 || res.Baseline != 2 {
		t.Fatalf("poll1 result = %+v, want Fetched=2 Baseline=2", res)
	}
	if len(res.Events) != 0 {
		t.Fatalf("poll1 events = %+v, want silent baseline: no pr_merged/pr_closed/review events for first-seen terminal PRs", res.Events)
	}
	for url, wantState := range map[string]string{backend7003: "MERGED", backend7004: "CLOSED"} {
		entry, snap := snapshotOf(t, st, url)
		if snap.State != wantState {
			t.Errorf("%s snapshot state = %q, want %q", url, snap.State, wantState)
		}
		if !entry.Baseline {
			t.Errorf("%s baseline = false, want true (first-ever terminal snapshot)", url)
		}
	}
	for _, tr := range res.Transitions {
		if !tr.Baseline {
			t.Errorf("transition %+v should be marked baseline", tr)
		}
	}

	// Baselined terminal PRs are not refetched either.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 0 || res.Baseline != 0 {
		t.Fatalf("poll2 result = %+v, want no fetch", res)
	}
	if invs := readInvocations(t, logPath); len(invs) != 1 {
		t.Fatalf("invocations = %d, want 1 (baselined PRs never refetched)", len(invs))
	}
}

func TestUntrackedPrunedThenRetrackStartsClean(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "open", state: "OPEN"}}),
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "merged meanwhile", state: "MERGED", decision: "APPROVED",
			reviews: []reviewSpec{{login: "alice", state: "APPROVED", submitted: "2026-12-11T09:00:00Z"}}}}),
	)
	st, now, poller, logPath := newEnv(t, responses, backend7002)

	res := mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 {
		t.Fatalf("poll1 result = %+v, want Fetched=1", res)
	}

	// Simulate Task 8 having recorded lifecycle/dedup state, then untrack.
	state := mustState(t, st)
	entry := state.PRs[backend7002]
	waiting := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	reminded := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	entry.WaitingSince = &waiting
	entry.LastRemindedAt = &reminded
	entry.UnresolvedEpoch = 5
	entry.CRReviewers = []string{"alice"}
	entry.Fired = map[string]string{"review_approved": "alice:2026-12-11T09:00:00Z"}
	entry.EventValues = map[string]store.EventValue{
		"review_approved": {Observed: "alice:2026-12-11T09:00:00Z", Fired: "alice:2026-12-11T09:00:00Z"},
	}
	state.PRs[backend7002] = entry
	if err := st.SaveState(state); err != nil {
		t.Fatalf("seed lifecycle state: %v", err)
	}

	writeTracking(t, st) // untracked: feature with no PRs
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Pruned != 1 || res.Fetched != 0 {
		t.Fatalf("poll2 (untracked) result = %+v, want Pruned=1 Fetched=0", res)
	}
	if got := mustState(t, st); len(got.PRs) != 0 {
		t.Fatalf("state after prune = %v, want empty", keysOf(got.PRs))
	}
	if invs := readInvocations(t, logPath); len(invs) != 1 {
		t.Fatalf("invocations after prune poll = %d, want 1 (nothing tracked, no fetch)", len(invs))
	}

	// Re-track starts clean: no waiting_since/fired/epoch carry-over,
	// and the now-terminal PR follows the baseline rule afresh.
	writeTracking(t, st, backend7002)
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 || res.Baseline != 1 {
		t.Fatalf("poll3 (re-tracked) result = %+v, want Fetched=1 Baseline=1", res)
	}
	entry, snap := snapshotOf(t, st, backend7002)
	if snap.State != "MERGED" {
		t.Fatalf("re-tracked snapshot state = %q, want MERGED", snap.State)
	}
	if !entry.Baseline {
		t.Error("re-tracked merged PR baseline = false, want true (clean first snapshot)")
	}
	if entry.WaitingSince != nil || entry.LastRemindedAt != nil {
		t.Errorf("re-tracked waiting fields = %v/%v, want nil (clean start)", entry.WaitingSince, entry.LastRemindedAt)
	}
	if entry.UnresolvedEpoch != 0 || len(entry.Fired) != 0 || len(entry.CRReviewers) != 0 {
		t.Errorf("re-tracked entry = %+v, want epoch 0, no fired keys, no CR reviewers", entry)
	}
	// B2: the pruned lifecycle (legacy Fired and EventValues alike)
	// does not carry over; the baseline re-track seeds fresh
	// EventValues from the terminal snapshot.
	if ev := entry.EventValues["pr_merged"]; ev != (store.EventValue{Observed: "terminal", Fired: "terminal"}) {
		t.Errorf("re-tracked pr_merged event value = %+v, want freshly seeded terminal", ev)
	}
}

func TestPerRepoFailureIsolationAndBackoff(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "backend v1", state: "OPEN"}}),   // 001 poll1 backend
		chunkPayload([]prSpec{{repo: frontendRepo, number: 8001, title: "frontend v1", state: "OPEN"}}), // 002 poll1 frontend
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "backend v2", state: "OPEN"}}),   // 003 poll2 backend (fails)
		chunkPayload([]prSpec{{repo: frontendRepo, number: 8001, title: "frontend v2", state: "OPEN"}}), // 004 poll2 frontend
		chunkPayload([]prSpec{{repo: backendRepo, number: 7002, title: "backend v3", state: "OPEN"}}),   // 005 poll3 backend
		chunkPayload([]prSpec{{repo: frontendRepo, number: 8001, title: "frontend v3", state: "OPEN"}}), // 006 poll3 frontend
	)
	st, now, poller, logPath := newEnv(t, responses, backend7002, frontend8001)

	res := mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 2 {
		t.Fatalf("poll1 result = %+v, want Fetched=2", res)
	}
	invs := readInvocations(t, logPath)
	if len(invs) != 2 || invs[0].owner != "delightiq" || invs[0].name != "diq-backend" ||
		invs[1].owner != "delightiq" || invs[1].name != "diq-frontend" {
		t.Fatalf("poll1 invocations = %+v, want one per repo in tracking order (backend, frontend)", invs)
	}
	poll1Generated := *now

	// Poll 2: backend fetch (invocation 3) fails; frontend must still update.
	if err := os.Setenv("FAKEGH_FAIL_ON", "3"); err != nil {
		t.Fatalf("set FAKEGH_FAIL_ON: %v", err)
	}
	defer func() { _ = os.Unsetenv("FAKEGH_FAIL_ON") }()
	*now = now.Add(time.Hour)
	poll2Now := *now
	res = mustPoll(t, &poller)
	if err := os.Unsetenv("FAKEGH_FAIL_ON"); err != nil {
		t.Fatalf("unset FAKEGH_FAIL_ON: %v", err)
	}
	if res.OK() || res.Fetched != 1 {
		t.Fatalf("poll2 result = %+v, want failure with Fetched=1 (frontend only)", res)
	}
	failMsg, ok := res.Failures[backendRepo]
	if !ok || !strings.Contains(failMsg, "simulated gh failure") {
		t.Fatalf("poll2 Failures = %v, want backend simulated failure", res.Failures)
	}
	if _, bad := res.Failures[frontendRepo]; bad {
		t.Errorf("poll2 Failures unexpectedly include good repo frontend: %v", res.Failures)
	}
	if _, snap := snapshotOf(t, st, backend7002); snap.Title != "backend v1" {
		t.Errorf("backend snapshot after failed poll = %q, want prior %q kept", snap.Title, "backend v1")
	}
	if _, snap := snapshotOf(t, st, frontend8001); snap.Title != "frontend v2" {
		t.Errorf("frontend snapshot after partial poll = %q, want updated %q", snap.Title, "frontend v2")
	}
	state := mustState(t, st)
	if !strings.Contains(state.PollError, poll2Now.Format(time.RFC3339)) ||
		!strings.Contains(state.PollError, backendRepo) ||
		!strings.Contains(state.PollError, "simulated gh failure") {
		t.Errorf("state poll_error = %q, want timestamp + backend failure", state.PollError)
	}
	if state.PollErrorAt == nil || !state.PollErrorAt.Equal(poll2Now) {
		t.Errorf("state poll_error_at = %v, want %v", state.PollErrorAt, poll2Now)
	}
	if state.GeneratedAt == nil || !state.GeneratedAt.Equal(poll1Generated) {
		t.Errorf("state generated_at = %v, want last full success %v (partial failure must not advance it)", state.GeneratedAt, poll1Generated)
	}
	if state.ConsecutivePollFailures != 1 || state.NextPollDelaySeconds != 180 {
		t.Errorf("backoff bookkeeping = failures %d delay %ds, want 1 / 180s (90 doubled once)",
			state.ConsecutivePollFailures, state.NextPollDelaySeconds)
	}
	if res.ConsecutivePollFailures != 1 || res.NextPollDelaySeconds != 180 || !res.GeneratedAt.Equal(poll1Generated) {
		t.Errorf("result bookkeeping = %+v, want consecutive 1 delay 180 generated %v", res, poll1Generated)
	}

	// Poll 3: both succeed again; error/backoff reset, generated_at advances.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 2 {
		t.Fatalf("poll3 result = %+v, want Fetched=2 recovered", res)
	}
	if _, snap := snapshotOf(t, st, backend7002); snap.Title != "backend v3" {
		t.Errorf("backend snapshot after recovery = %q, want backend v3", snap.Title)
	}
	state = mustState(t, st)
	if state.PollError != "" || state.PollErrorAt != nil ||
		state.ConsecutivePollFailures != 0 || state.NextPollDelaySeconds != 0 {
		t.Errorf("state after recovery = poll_error %q at %v failures %d delay %d, want clean reset",
			state.PollError, state.PollErrorAt, state.ConsecutivePollFailures, state.NextPollDelaySeconds)
	}
	if state.GeneratedAt == nil || !state.GeneratedAt.Equal(*now) {
		t.Errorf("state generated_at after recovery = %v, want %v", state.GeneratedAt, *now)
	}
	if invs := readInvocations(t, logPath); len(invs) != 6 {
		t.Errorf("invocations = %d, want 6 (2 repos x 3 polls)", len(invs))
	}
}

func TestCRReviewersAddPersistRemoveAcrossPolls(t *testing.T) {
	const ts = "2026-12-11T09:00:00Z"
	responses := writeScenario(t,
		chunkPayload([]prSpec{{repo: backendRepo, number: 7004, title: "cr", state: "OPEN", decision: "CHANGES_REQUESTED",
			reviews: []reviewSpec{{login: "alice", state: "CHANGES_REQUESTED", submitted: ts}}}}),
		chunkPayload([]prSpec{{repo: backendRepo, number: 7004, title: "cr", state: "OPEN", decision: "CHANGES_REQUESTED",
			reviews: []reviewSpec{{login: "alice", state: "COMMENTED", submitted: "2026-12-11T10:00:00Z"}}}}),
		chunkPayload([]prSpec{{repo: backendRepo, number: 7004, title: "cr", state: "OPEN", decision: "APPROVED",
			reviews: []reviewSpec{{login: "alice", state: "APPROVED", submitted: "2026-12-11T11:00:00Z"}}}}),
	)
	st, now, poller, _ := newEnv(t, responses, backend7004)

	res := mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 {
		t.Fatalf("poll1 result = %+v, want Fetched=1", res)
	}
	entry, _ := snapshotOf(t, st, backend7004)
	if len(entry.CRReviewers) != 1 || entry.CRReviewers[0] != "alice" {
		t.Fatalf("poll1 cr_reviewers = %v, want [alice] added while decision CR", entry.CRReviewers)
	}

	// Seed lifecycle fields. Task 8 detection owns them now: poll2
	// (effective changes-requested) and poll3 (approved) must each
	// CLEAR the seeded clock per SPEC 7.3, while the epoch carries
	// through untouched. B2: the seeded CR EventValue does NOT
	// carry through — poll1 seeded it silently (first observation),
	// and poll2's COMMENTED latest exits the CR dimension, so the
	// D17 silent reset stores fired=observed="".
	state := mustState(t, st)
	entry = state.PRs[backend7004]
	waiting := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	reminded := time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)
	entry.WaitingSince = &waiting
	entry.LastRemindedAt = &reminded
	entry.UnresolvedEpoch = 7
	entry.EventValues = map[string]store.EventValue{
		"review_changes_requested": {Observed: "alice:" + ts + ":head7004", Fired: "alice:" + ts + ":head7004"},
	}
	state.PRs[backend7004] = entry
	if err := st.SaveState(state); err != nil {
		t.Fatalf("seed lifecycle fields: %v", err)
	}
	assertClockCleared := func(stage string) {
		t.Helper()
		got, _ := snapshotOf(t, st, backend7004)
		if got.WaitingSince != nil {
			t.Errorf("%s waiting_since = %v, want cleared by Task 8 lifecycle (seeded %v)", stage, got.WaitingSince, waiting)
		}
		if got.LastRemindedAt != nil {
			t.Errorf("%s last_reminded_at = %v, want cleared with the clock (seeded %v)", stage, got.LastRemindedAt, reminded)
		}
		if got.UnresolvedEpoch != 7 {
			t.Errorf("%s unresolved_epoch = %d, want preserved 7 (thread count never changed)", stage, got.UnresolvedEpoch)
		}
		if ev := got.EventValues["review_changes_requested"]; ev != (store.EventValue{}) {
			t.Errorf("%s CR event value = %+v, want silent-reset zero (no latest CR review)", stage, ev)
		}
		if len(got.Fired) != 0 {
			t.Errorf("%s legacy fired = %v, want cleared by B2 detection", stage, got.Fired)
		}
	}

	// Alice COMMENTs: latest is no longer CR, but per SPEC section 5
	// maintenance only an APPROVED latest review removes her.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 {
		t.Fatalf("poll2 result = %+v, want Fetched=1", res)
	}
	entry, snap := snapshotOf(t, st, backend7004)
	if snap.ReviewDecision != "CHANGES_REQUESTED" {
		t.Fatalf("poll2 decision = %q, want CHANGES_REQUESTED", snap.ReviewDecision)
	}
	if len(entry.CRReviewers) != 1 || entry.CRReviewers[0] != "alice" {
		t.Errorf("poll2 cr_reviewers = %v, want [alice] persisted through COMMENTED", entry.CRReviewers)
	}
	if len(res.Events) != 0 {
		t.Errorf("poll2 events = %+v, want none (alice's latest is COMMENTED, nothing transitioned)", res.Events)
	}
	assertClockCleared("poll2")

	// Alice APPROVES: removed from the persisted set.
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	if !res.OK() || res.Fetched != 1 {
		t.Fatalf("poll3 result = %+v, want Fetched=1", res)
	}
	entry, snap = snapshotOf(t, st, backend7004)
	if snap.ReviewDecision != "APPROVED" {
		t.Fatalf("poll3 decision = %q, want APPROVED", snap.ReviewDecision)
	}
	if len(entry.CRReviewers) != 0 {
		t.Errorf("poll3 cr_reviewers = %v, want empty after reviewer's APPROVED", entry.CRReviewers)
	}
	// B6: the changes_requested -> ci_pending flip (checks still
	// pending) also fires status_changed, last among the PR events,
	// with the honest stored from-status. C2: approval of the
	// single open PR also flips all_approved after the PR events.
	if len(res.Events) != 3 || res.Events[0].Name != "review_approved" ||
		res.Events[0].Context.Reviewer != "alice" ||
		res.Events[1].Name != "status_changed" ||
		res.Events[1].Context.FromStatus != "changes_requested" ||
		res.Events[1].Context.ToStatus != "ci_pending" ||
		res.Events[2].Name != "all_approved" {
		t.Errorf("poll3 events = %+v, want [review_approved status_changed changes_requested->ci_pending all_approved] by alice", res.Events)
	}
	assertClockCleared("poll3")
	if got, _ := snapshotOf(t, st, backend7004); got.EventValues["review_approved"] != (store.EventValue{Observed: "alice:2026-12-11T11:00:00Z", Fired: "alice:2026-12-11T11:00:00Z"}) {
		t.Errorf("poll3 event_values review_approved = %+v, want alice approval key persisted", got.EventValues["review_approved"])
	}
}

func TestParsePRURLAndBackoffHelpers(t *testing.T) {
	repo, n, err := poll.ParsePRURL("https://github.com/delightiq/diq-backend/pull/7002")
	if err != nil || repo != backendRepo || n != 7002 {
		t.Errorf("ParsePRURL valid = %q %d %v, want %s 7002 nil", repo, n, err, backendRepo)
	}
	for _, bad := range []string{
		"https://example.com/delightiq/diq-backend/pull/7002",
		"http://github.com/delightiq/diq-backend/pull/7002",
		"https://github.com/delightiq/diq-backend/issues/7002",
		"https://github.com/delightiq/diq-backend/pull/0",
		"https://github.com/delightiq/diq-backend/pull/7002/files",
		"https://github.com/delightiq/diq-backend/pull/abc",
		"",
	} {
		if _, _, err := poll.ParsePRURL(bad); err == nil {
			t.Errorf("ParsePRURL(%q) succeeded, want error", bad)
		}
	}

	clampCases := []struct{ in, want int }{
		{0, 90}, {5, 15}, {90, 90}, {7200, 3600},
	}
	for _, c := range clampCases {
		if got := poll.ClampPollIntervalSeconds(c.in); got != c.want {
			t.Errorf("ClampPollIntervalSeconds(%d) = %d, want %d", c.in, got, c.want)
		}
	}
	backoffCases := []struct{ base, failures, want int }{
		{90, 0, 90}, {90, 1, 180}, {90, 2, 360}, {90, 3, 720}, {90, 4, 900}, {90, 10, 900},
		{0, 1, 180}, {5, 1, 30},
	}
	for _, c := range backoffCases {
		if got := poll.BackoffDelaySeconds(c.base, c.failures); got != c.want {
			t.Errorf("BackoffDelaySeconds(%d, %d) = %d, want %d", c.base, c.failures, got, c.want)
		}
	}
}

// A3 (SPEC-HOOKS-V2 section 4a) at poll level: a bad schedule/hook
// unit in tracking no longer aborts the poll; the skip lands in
// Result.Skipped for the daemon to log. Structural errors (missing
// url) still abort the poll with an error.

func TestPollBadUnitsSkippedNotAborted(t *testing.T) {
	spec := prSpec{repo: backendRepo, number: 7002, title: "w", checks: pendingCI()}
	responses := writeScenario(t, chunkPayload([]prSpec{spec}))
	configYAML := "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: " + backendRepo + "\n"
	trackingYAML := `tracking_version: 1
features:
  - name: Feature
    schedules:
      bad: {cron: "0 9 * * *", actions: [{command: "echo bad", timeout_seconds: soon}]}
      good: {cron: "0 9 * * *", actions: [{command: "echo good"}]}
    prs:
      - url: ` + backend7002 + `
        stack: 1
        hooks: "not-a-mapping"
`
	_, _, poller, _ := newEventEnv(t, responses, configYAML, trackingYAML)

	res := mustPoll(t, &poller)
	if res.Fetched != 1 {
		t.Fatalf("fetched = %d, want 1 (poll ran despite bad units): %+v", res.Fetched, res)
	}
	if len(res.Skipped) != 2 {
		t.Fatalf("skipped = %+v, want bad schedule + malformed hooks block", res.Skipped)
	}
	found := map[string]bool{}
	for _, s := range res.Skipped {
		found[s.Block] = true
		switch s.Block {
		case "schedules":
			if s.Item != "bad" || s.Feature != "Feature" || s.PRURL != "" {
				t.Errorf("schedule skip = %+v, want feature-scope item bad", s)
			}
		case "hooks":
			if s.Item != "" || s.PRURL != backend7002 {
				t.Errorf("hooks skip = %+v, want whole PR hooks block", s)
			}
		}
	}
	if !found["schedules"] || !found["hooks"] {
		t.Fatalf("skipped blocks = %v, want schedules+hooks (%+v)", found, res.Skipped)
	}
}

// M1: skips collected before a structural decode abort reach the
// caller in Result (daemon logs them), alongside the error.
func TestPollSkipsReturnedWithDecodeError(t *testing.T) {
	spec := prSpec{repo: backendRepo, number: 7002, title: "w", checks: pendingCI()}
	responses := writeScenario(t, chunkPayload([]prSpec{spec}))
	configYAML := "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: " + backendRepo + "\n"
	trackingYAML := `tracking_version: 1
features:
  - name: F1
    schedules:
      bad: {cron: "0 9 * * *", actions: [{command: "echo bad", timeout_seconds: soon}]}
    prs: []
  - name: F2
    prs:
      - stack: 1
`
	_, _, poller, _ := newEventEnv(t, responses, configYAML, trackingYAML)

	res, err := poller.PollOnce(context.Background())
	if err == nil || !strings.Contains(err.Error(), "missing url") {
		t.Fatalf("PollOnce err = %v, want missing-url structural abort", err)
	}
	if len(res.Skipped) != 1 {
		t.Fatalf("Result.Skipped = %+v, want exactly the F1 bad schedule", res.Skipped)
	}
	s := res.Skipped[0]
	if s.Block != "schedules" || s.Item != "bad" || s.Feature != "F1" {
		t.Fatalf("skip = %+v, want F1 schedule bad", s)
	}
}

func TestPollMissingURLStillAborts(t *testing.T) {
	spec := prSpec{repo: backendRepo, number: 7002, title: "w", checks: pendingCI()}
	responses := writeScenario(t, chunkPayload([]prSpec{spec}))
	configYAML := "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: " + backendRepo + "\n"
	trackingYAML := "tracking_version: 1\nfeatures:\n  - name: Feature\n    prs:\n      - stack: 1\n"
	_, _, poller, _ := newEventEnv(t, responses, configYAML, trackingYAML)

	if _, err := poller.PollOnce(context.Background()); err == nil || !strings.Contains(err.Error(), "missing url") {
		t.Fatalf("PollOnce err = %v, want missing-url structural abort", err)
	}
}
