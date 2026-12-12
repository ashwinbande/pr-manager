package engine

import (
	"testing"

	"pr-manager/internal/github"
)

// D4: PRContextForSchedule takes its snapshot by value, so there
// is no nil-snapshot path to panic on; a zero-value snapshot (the
// degraded never-polled shape) builds an empty-fielded context.
// The poll layer additionally refuses to call it without a fresh
// fetched snapshot + derived result (skip+record guard there).

func TestPRContextForScheduleZeroSnapshotNoPanic(t *testing.T) {
	ctx := PRContextForSchedule(SchedulePRContextInput{Schedule: "s"})
	if ctx.Event != EventScheduleDue || ctx.Schedule != "s" {
		t.Errorf("ctx = %+v, want schedule_due/s", ctx)
	}
	if ctx.PRURL != "" || ctx.Number != 0 || ctx.Status != "" {
		t.Errorf("ctx = %+v, want zero snapshot fields", ctx)
	}
}

func TestPRContextForScheduleCarriesScheduleAndSnapshot(t *testing.T) {
	ctx := PRContextForSchedule(SchedulePRContextInput{
		URL:      "https://github.com/o/r/pull/7",
		Feature:  "F",
		Repo:     "o/r",
		Schedule: "digest",
		Current: github.PR{
			Number: 7, Title: "t", State: "OPEN",
			ReviewRequests: []github.ReviewRequest{{Login: "carol"}},
		},
		Derived: Derived{Status: StatusCIPending, FailingChecks: []string{"ci"}},
	})
	if ctx.Schedule != "digest" || ctx.PRURL == "" || ctx.Number != 7 ||
		ctx.Status != StatusCIPending || len(ctx.Reviewers) != 1 || ctx.Reviewers[0] != "carol" ||
		len(ctx.FailingChecks) != 1 {
		t.Errorf("ctx = %+v, want digest/7/ci_pending with reviewer+checks", ctx)
	}
}
