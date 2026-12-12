package core

import (
	"context"
	"errors"
	"strings"
	"testing"

	"pr-manager/internal/github"
	"pr-manager/internal/store"
)

func wantStacks(t *testing.T, svc *Service, feature string, want map[string]int) {
	t.Helper()
	got := stacksOf(t, svc, feature)
	for u, w := range want {
		if got[u] != w {
			t.Errorf("stacks = %v, want %v", got, want)
			return
		}
	}
}

func intPtr(n int) *int { return &n }

func TestAddPRsExplicitStackZeroAndDefault(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "F", backend7002)
	// --stack 0 forces independent even with no determination data.
	res, err := svc.AddPRsWithOptions("F", []string{backend7003}, AddPRsOptions{Stack: intPtr(0)})
	if err != nil {
		t.Fatalf("AddPRsWithOptions stack 0: %v", err)
	}
	if len(res.Added) != 1 || res.Added[0].Stack != 0 {
		t.Fatalf("added = %+v, want one PR at stack 0", res.Added)
	}
	wantStacks(t, svc, "F", map[string]int{backend7002: 1, backend7003: 0})
	if content := readFile(t, s.TrackingPath()); !strings.Contains(content, "stack: 0") {
		t.Errorf("tracking file missing explicit stack: 0:\n%s", content)
	}
	// Default add (no GitHub client wired) is independent too.
	if _, err := svc.AddPRs("F", []string{backend7004}); err != nil {
		t.Fatalf("default AddPRs: %v", err)
	}
	wantStacks(t, svc, "F", map[string]int{backend7002: 1, backend7003: 0, backend7004: 0})
}

func TestAddPRsExplicitStackPosition(t *testing.T) {
	svc, _, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "F", backend7002, backend7003)
	// Insert at position 1: existing numbered renumber up.
	res, err := svc.AddPRsWithOptions("F", []string{backend7004}, AddPRsOptions{Stack: intPtr(1)})
	if err != nil {
		t.Fatalf("AddPRsWithOptions stack 1: %v", err)
	}
	if res.Added[0].Stack != 1 {
		t.Fatalf("added stack = %d, want 1", res.Added[0].Stack)
	}
	wantStacks(t, svc, "F", map[string]int{backend7004: 1, backend7002: 2, backend7003: 3})
}

func TestAddPRsExplicitStackValidation(t *testing.T) {
	svc, _, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "F", backend7002)
	// Positive position with multiple URLs: ambiguous, rejected.
	if _, err := svc.AddPRsWithOptions("F", []string{backend7003, backend7004}, AddPRsOptions{Stack: intPtr(1)}); err == nil || errExit(t, err) != 2 {
		t.Errorf("multi-URL --stack 1 err = %v, want exit 2", err)
	}
	// Out of range (only 1 numbered PR: positions 1..2).
	if _, err := svc.AddPRsWithOptions("F", []string{backend7003}, AddPRsOptions{Stack: intPtr(3)}); err == nil || errExit(t, err) != 2 {
		t.Errorf("--stack 3 err = %v, want exit 2", err)
	}
	// Negative.
	if _, err := svc.AddPRsWithOptions("F", []string{backend7003}, AddPRsOptions{Stack: intPtr(-1)}); err == nil || errExit(t, err) != 2 {
		t.Errorf("--stack -1 err = %v, want exit 2", err)
	}
	// --stack 0 with multiple URLs is unambiguous: all independent.
	if _, err := svc.AddPRsWithOptions("F", []string{backend7003, backend7004}, AddPRsOptions{Stack: intPtr(0)}); err != nil {
		t.Fatalf("--stack 0 multi: %v", err)
	}
	wantStacks(t, svc, "F", map[string]int{backend7002: 1, backend7003: 0, backend7004: 0})
}

func TestCreateFeatureExplicitStackZero(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	res, err := svc.CreateFeatureWithOptions("Solo", []string{backend7002, backend7003}, CreateFeatureOptions{Stack: intPtr(0)})
	if err != nil {
		t.Fatalf("CreateFeatureWithOptions stack 0: %v", err)
	}
	for _, pr := range res.Feature.PRs {
		if pr.Stack != 0 {
			t.Errorf("PR %s stack = %d, want 0", pr.URL, pr.Stack)
		}
	}
	if content := readFile(t, s.TrackingPath()); strings.Count(content, "stack: 0") != 2 {
		t.Errorf("tracking file want two stack: 0 lines:\n%s", content)
	}
	// Positive --stack on a new feature: multiple --add is ambiguous.
	if _, err := svc.CreateFeatureWithOptions("Bad", []string{backend7004, frontend7002}, CreateFeatureOptions{Stack: intPtr(1)}); err == nil || errExit(t, err) != 2 {
		t.Errorf("create multi --stack 1 err = %v, want exit 2", err)
	}
	// Single --add at position 1 works; position 2 does not (empty group).
	if _, err := svc.CreateFeatureWithOptions("Bad2", []string{backend7004}, CreateFeatureOptions{Stack: intPtr(2)}); err == nil {
		t.Error("create single --stack 2 err = nil, want out of range")
	}
	res, err = svc.CreateFeatureWithOptions("One", []string{backend7004}, CreateFeatureOptions{Stack: intPtr(1)})
	if err != nil {
		t.Fatalf("create single --stack 1: %v", err)
	}
	if len(res.Feature.PRs) != 1 || res.Feature.PRs[0].Stack != 1 {
		t.Errorf("created = %+v, want one PR at stack 1", res.Feature.PRs)
	}
}

func TestSetStackZeroIndependent(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "F", backend7002, backend7003, backend7004)

	// Unstack the middle PR: it leaves numbering at 0, the rest
	// renumber contiguous.
	res, err := svc.SetStack(PRRef{Raw: backend7003}, 0)
	if err != nil {
		t.Fatalf("SetStack 0: %v", err)
	}
	if res.Noop || res.PR.Stack != 0 {
		t.Fatalf("unstack res = %+v, want stack 0 non-noop", res.PR)
	}
	wantStacks(t, svc, "F", map[string]int{backend7002: 1, backend7003: 0, backend7004: 2})
	if content := readFile(t, s.TrackingPath()); !strings.Contains(content, "stack: 0") {
		t.Errorf("tracking file missing stack: 0 after unstack:\n%s", content)
	}

	// Unstacking again is a noop, file untouched.
	before := readFile(t, s.TrackingPath())
	res, err = svc.SetStack(PRRef{Raw: backend7003}, 0)
	if err != nil || !res.Noop {
		t.Fatalf("second unstack = %+v err=%v, want noop", res, err)
	}
	if got := readFile(t, s.TrackingPath()); got != before {
		t.Error("file changed on noop unstack")
	}

	// Out of range for numbered positions: only 2 numbered PRs, so
	// positions 1..3 (target is independent, re-entry allows 3).
	if _, err := svc.SetStack(PRRef{Raw: backend7003}, 4); err == nil || errExit(t, err) != 2 {
		t.Errorf("position 4 err = %v, want exit 2", err)
	}

	// Re-stack the independent PR at position 1: numbered group
	// renumbers contiguously around it.
	res, err = svc.SetStack(PRRef{Raw: backend7003}, 1)
	if err != nil {
		t.Fatalf("re-stack at 1: %v", err)
	}
	if res.PR.Stack != 1 {
		t.Fatalf("re-stacked PR stack = %d, want 1", res.PR.Stack)
	}
	wantStacks(t, svc, "F", map[string]int{backend7003: 1, backend7002: 2, backend7004: 3})

	// And back out at the bottom end (position 3), then unstack.
	if _, err := svc.SetStack(PRRef{Raw: backend7003}, 3); err != nil {
		t.Fatalf("move to 3: %v", err)
	}
	wantStacks(t, svc, "F", map[string]int{backend7002: 1, backend7004: 2, backend7003: 3})
	if _, err := svc.SetStack(PRRef{Raw: backend7003}, 0); err != nil {
		t.Fatalf("unstack again: %v", err)
	}
	wantStacks(t, svc, "F", map[string]int{backend7002: 1, backend7004: 2, backend7003: 0})
}

func TestMoveFeaturePreservesIndependent(t *testing.T) {
	svc, _, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "Src", backend7002, backend7003)
	mustCreate(t, svc, "Dst", backend7004)
	if _, err := svc.SetStack(PRRef{Raw: backend7003}, 0); err != nil {
		t.Fatalf("unstack: %v", err)
	}
	res, err := svc.MovePR(PRRef{Raw: backend7003}, "Dst")
	if err != nil {
		t.Fatalf("MovePR: %v", err)
	}
	if res.PR.Stack != 0 {
		t.Errorf("moved PR stack = %d, want 0 preserved", res.PR.Stack)
	}
	wantStacks(t, svc, "Dst", map[string]int{backend7004: 1, backend7003: 0})
	wantStacks(t, svc, "Src", map[string]int{backend7002: 1})
}

func TestMergeStackZeroNotBlocked(t *testing.T) {
	fake := &fakeGitHubOps{fetched: []github.PR{livePR(7003, []github.Check{greenCheck()})}}
	svc, s := newWriteService(t, fake, "")
	// Lower sibling 7002 is OPEN per state.yaml, but 7003 becomes
	// independent: merge must not be stack-blocked.
	seedSnapshot(t, s, backend7002, github.PR{Number: 7002, State: "OPEN"})
	if _, err := svc.SetStack(writeRef7003, 0); err != nil {
		t.Fatalf("unstack 7003: %v", err)
	}
	// Preflight view agrees.
	pf, err := svc.MergePreflight(context.Background(), writeRef7003)
	if err != nil {
		t.Fatalf("MergePreflight: %v", err)
	}
	if pf.StackBlocked || pf.BlockedBy != 0 || len(pf.BlockingPRs) != 0 {
		t.Errorf("preflight stack = blocked=%v by=%d blockers=%v, want unblocked", pf.StackBlocked, pf.BlockedBy, pf.BlockingPRs)
	}
	res, err := svc.MergePR(context.Background(), writeRef7003, MergeOptions{Confirmed: true})
	if err != nil {
		t.Fatalf("MergePR independent: %v", err)
	}
	if fake.mergeCalls != 1 || res.StackBlocked {
		t.Fatalf("merges=%d res=%+v, want 1 merge not stack-blocked", fake.mergeCalls, res)
	}
}

func TestMergeIndependentSiblingDoesNotBlock(t *testing.T) {
	fake := &fakeGitHubOps{fetched: []github.PR{livePR(7003, []github.Check{greenCheck()})}}
	svc, s := newWriteService(t, fake, "")
	seedSnapshot(t, s, backend7002, github.PR{Number: 7002, State: "OPEN"})
	// 7002 leaves the stack; 7003 renumbers to position 1 and the
	// (open) independent sibling must not block it.
	if _, err := svc.SetStack(writeRef7002, 0); err != nil {
		t.Fatalf("unstack 7002: %v", err)
	}
	wantStacks(t, svc, "F", map[string]int{backend7002: 0, backend7003: 1})
	if _, err := svc.MergePR(context.Background(), writeRef7003, MergeOptions{Confirmed: true}); err != nil {
		t.Fatalf("MergePR over independent sibling: %v", err)
	}
	if fake.mergeCalls != 1 {
		t.Fatal("merge not called over independent sibling")
	}
}

const backend7005 = "https://github.com/delightiq/diq-backend/pull/7005"

// branchPR builds a fetched PR carrying only branch identity.
func branchPR(number int, base, head string) github.PR {
	return github.PR{Number: number, State: "OPEN", BaseRefName: base, HeadRefName: head}
}

func TestAddDeterminedByBaseBranch(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	svc.GitHub = &fakeGitHubOps{fetched: []github.PR{
		branchPR(7003, "feat-a", "feat-b"),
		branchPR(7004, "main", "feat-c"),
		branchPR(7005, "feat-b", "feat-d"),
	}}
	mustCreate(t, svc, "F", backend7002) // stack 1 via helper
	// Sibling 7002's head (from its snapshot) is feat-a.
	seedSnapshot(t, s, backend7002, branchPR(7002, "main", "feat-a"))

	// 7003's base is 7002's head: stacked directly above it.
	if _, err := svc.AddPRs("F", []string{backend7003}); err != nil {
		t.Fatalf("add determined: %v", err)
	}
	wantStacks(t, svc, "F", map[string]int{backend7002: 1, backend7003: 2})

	// 7004's base is the repo base branch: matches no sibling head.
	if _, err := svc.AddPRs("F", []string{backend7004}); err != nil {
		t.Fatalf("add repo-base: %v", err)
	}
	wantStacks(t, svc, "F", map[string]int{backend7002: 1, backend7003: 2, backend7004: 0})

	// Chain of 3: 7005's base is 7003's head. Across separate adds
	// the sibling head comes from its polled snapshot (the daemon
	// poll between adds); seed it as the poll would.
	seedSnapshot(t, s, backend7003, branchPR(7003, "feat-a", "feat-b"))
	if _, err := svc.AddPRs("F", []string{backend7005}); err != nil {
		t.Fatalf("add chain: %v", err)
	}
	wantStacks(t, svc, "F", map[string]int{backend7002: 1, backend7003: 2, backend7005: 3, backend7004: 0})
}

func TestAddDeterminedMixedExistingZeros(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	svc.GitHub = &fakeGitHubOps{fetched: []github.PR{
		branchPR(7004, "feat-a", "feat-c"),
		branchPR(7005, "feat-ind", "feat-d"),
	}}
	mustCreate(t, svc, "F", backend7002, backend7003)
	if _, err := svc.SetStack(PRRef{Raw: backend7003}, 0); err != nil {
		t.Fatalf("unstack 7003: %v", err)
	}
	if err := s.SaveState(&store.State{StateVersion: 1, PRs: map[string]store.StatePR{
		backend7002: {Snapshot: branchPR(7002, "main", "feat-a")},
		backend7003: {Snapshot: branchPR(7003, "main", "feat-ind")},
	}}); err != nil {
		t.Fatalf("seed snapshots: %v", err)
	}

	// Above numbered sibling 7002; the existing 0 stays 0.
	if _, err := svc.AddPRs("F", []string{backend7004}); err != nil {
		t.Fatalf("add above numbered: %v", err)
	}
	wantStacks(t, svc, "F", map[string]int{backend7002: 1, backend7004: 2, backend7003: 0})

	// Base matches only the independent sibling's head: the sibling
	// is promoted into the numbering directly below the new PR.
	if _, err := svc.AddPRs("F", []string{backend7005}); err != nil {
		t.Fatalf("add above independent: %v", err)
	}
	wantStacks(t, svc, "F", map[string]int{backend7002: 1, backend7004: 2, backend7003: 3, backend7005: 4})
}

func TestAddDeterminedFetchFailureFallsBackToIndependent(t *testing.T) {
	svc, _, _ := newTestService(t, baseTime)
	svc.GitHub = &fakeGitHubOps{fetchErr: errFetchBoom}
	mustCreate(t, svc, "F", backend7002)
	if _, err := svc.AddPRs("F", []string{backend7003}); err != nil {
		t.Fatalf("add with fetch failure must not fail: %v", err)
	}
	wantStacks(t, svc, "F", map[string]int{backend7002: 1, backend7003: 0})
}

var errFetchBoom = errors.New("gh boom")

func TestCreateFeatureDeterminedBatchChain(t *testing.T) {
	svc, _, _ := newTestService(t, baseTime)
	svc.GitHub = &fakeGitHubOps{fetched: []github.PR{
		branchPR(7002, "main", "feat-a"),
		branchPR(7003, "feat-a", "feat-b"),
		branchPR(7004, "feat-b", "feat-c"),
		branchPR(7005, "develop", "feat-d"),
	}}
	res, err := svc.CreateFeatureWithOptions("Chain",
		[]string{backend7002, backend7003, backend7004, backend7005}, CreateFeatureOptions{})
	if err != nil {
		t.Fatalf("create determined batch: %v", err)
	}
	got := map[string]int{}
	for _, pr := range res.Feature.PRs {
		got[pr.URL] = pr.Stack
	}
	want := map[string]int{backend7002: 1, backend7003: 2, backend7004: 3, backend7005: 0}
	for u, w := range want {
		if got[u] != w {
			t.Errorf("created stacks = %v, want %v", got, want)
			break
		}
	}
}
