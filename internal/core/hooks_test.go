package core

import (
	"slices"
	"testing"
	"time"
)

// Task 9 hook test-context building (SPEC section 8.4): context from
// the current snapshot + tracking via the pr-show join; degraded
// (explicitly empty GitHub fields) when the PR was never polled.

func TestHookContextForTestFromSnapshot(t *testing.T) {
	svc, s, _ := newTestService(t, time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC))
	writeReadFixture(t, s, "2026-12-11T11:59:00Z", "")

	built, err := svc.HookContextForTest(PRRef{Raw: "delightiq/diq-backend#7002"}, "review_changes_requested")
	if err != nil {
		t.Fatalf("HookContextForTest: %v", err)
	}
	ctx := built.Context
	if built.Degraded {
		t.Errorf("Degraded = true, want false for a polled PR")
	}
	if len(built.EmptyFields) != 0 {
		t.Errorf("EmptyFields = %v, want none", built.EmptyFields)
	}
	if ctx.Event != "review_changes_requested" || ctx.Number != 7002 || ctx.Repo != "delightiq/diq-backend" || ctx.Feature != "Entity resolution" {
		t.Errorf("ctx identity = %+v", ctx)
	}
	if ctx.Title != "email/meeting APIs v2" {
		t.Errorf("title = %q", ctx.Title)
	}
	if ctx.Reviewer != "alice" {
		t.Errorf("reviewer = %q, want alice (latest CHANGES_REQUESTED)", ctx.Reviewer)
	}
	if got := ctx.Reviewers; len(got) != 2 || got[0] != "carol" || got[1] != "backend-reviewers" {
		t.Errorf("reviewers = %v, want [carol backend-reviewers]", got)
	}
	if ctx.UnresolvedCount != 3 {
		t.Errorf("unresolved = %d, want 3", ctx.UnresolvedCount)
	}
	if ctx.WaitingHours != 24 {
		t.Errorf("waiting hours = %d, want 24 (2026-12-10T12:00 -> 2026-12-11T12:00)", ctx.WaitingHours)
	}
	if ctx.Status != "changes_requested" {
		t.Errorf("status = %q", ctx.Status)
	}
	if ctx.ConfigDir != s.Dir {
		t.Errorf("config_dir = %q, want store dir %q", ctx.ConfigDir, s.Dir)
	}
	if len(ctx.FailingChecks) != 0 {
		t.Errorf("failing checks = %v, want none (build+lint green)", ctx.FailingChecks)
	}

	// Non-review events carry no single reviewer.
	built, err = svc.HookContextForTest(PRRef{Raw: backend7002}, "ci_failed")
	if err != nil {
		t.Fatalf("HookContextForTest ci_failed: %v", err)
	}
	if built.Context.Reviewer != "" {
		t.Errorf("ci_failed reviewer = %q, want empty", built.Context.Reviewer)
	}
}

func TestHookContextForTestDegradedWhenNeverPolled(t *testing.T) {
	svc, s, _ := newTestService(t, time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC))
	writeReadFixture(t, s, "2026-12-11T11:59:00Z", "")

	built, err := svc.HookContextForTest(PRRef{Raw: "delightiq/diq-backend#7200"}, "ci_failed")
	if err != nil {
		t.Fatalf("HookContextForTest: %v", err)
	}
	if !built.Degraded {
		t.Errorf("Degraded = false, want true for never-polled PR")
	}
	ctx := built.Context
	// Tracking-derived identity is present even when degraded.
	if ctx.Number != 7200 || ctx.Repo != "delightiq/diq-backend" || ctx.Feature != "Never polled" || ctx.PRURL == "" {
		t.Errorf("degraded identity = %+v", ctx)
	}
	if ctx.Title != "" || ctx.Reviewer != "" || len(ctx.Reviewers) != 0 || ctx.UnresolvedCount != 0 {
		t.Errorf("degraded GitHub fields not empty: %+v", ctx)
	}
	if ctx.Status != StatusUnknown {
		t.Errorf("status = %q, want %q", ctx.Status, StatusUnknown)
	}
	for _, field := range []string{"title", "reviewer", "reviewers", "failing_checks", "unresolved_count", "waiting", "blocked_by"} {
		if !slices.Contains(built.EmptyFields, field) {
			t.Errorf("EmptyFields = %v, want it to list %q", built.EmptyFields, field)
		}
	}
}

func TestHookContextForTestUnknownPR(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeReadFixture(t, s, "2026-12-11T11:59:00Z", "")
	if _, err := svc.HookContextForTest(PRRef{Raw: "delightiq/diq-backend#9999"}, "ci_failed"); err == nil {
		t.Errorf("HookContextForTest for untracked PR succeeded, want error")
	}
}
