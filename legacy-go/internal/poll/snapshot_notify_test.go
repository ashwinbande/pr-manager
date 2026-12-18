package poll

import (
	"strings"
	"testing"

	"pr-manager/internal/engine"
	"pr-manager/internal/store"
)

// SPEC-ACTIONS T2 snapshot translation: kind guard before mode
// guards with the pinned SkippedUnit identities, full schedule
// action expansion (per context, actions in list order), and the
// notify TimeoutSeconds=0 pin at every site.

func notifyHook(title, body string) store.HookConfig {
	return store.HookConfig{Notify: &store.NotifyConfig{Title: title, Body: body}}
}

func TestSnapshotKindGuardBeforeModeGuards(t *testing.T) {
	five := 5
	cfg := store.Config{
		HookDefaults: store.HookDefaultsConfig{TimeoutSeconds: 7},
		Hooks: map[string][]store.HookConfig{
			"ci_failed": {
				// Both kinds + a global mode: kind guard must win.
				{Command: "echo x", Notify: &store.NotifyConfig{Body: "b"}, Mode: "feature"},
				notifyHook("GT", "global body"),
			},
		},
	}
	feature := store.TrackingFeature{
		Name: "feat",
		Hooks: map[string][]store.HookConfig{
			"ci_failed": {{}}, // neither kind
		},
	}
	tracked := store.TrackedPR{
		URL: "https://github.com/o/r/pull/1",
		Hooks: map[string][]store.HookConfig{
			"ci_failed": {
				notifyHook("", "pr body"),
				{Command: "echo pr", TimeoutSeconds: &five},
			},
		},
	}
	b := newSnapshotBuilder(cfg, nil)
	ectx := engine.EventContext{Event: engine.EventCIFailed, Feature: "feat", PRURL: tracked.URL}
	ev := b.resolve(engine.Event{Name: engine.EventCIFailed, Context: ectx}, feature, tracked)
	if len(ev.Runs) != 3 {
		t.Fatalf("runs = %+v, want 3 (global notify, pr notify, pr command)", ev.Runs)
	}
	if ev.Runs[0].Kind != "notify" || ev.Runs[0].TimeoutSeconds != 0 || ev.Runs[0].NotifyTitle != "GT" || ev.Runs[0].Command != "" {
		t.Errorf("run[0] = %+v, want global notify timeout 0", ev.Runs[0])
	}
	if ev.Runs[1].Kind != "notify" || ev.Runs[1].TimeoutSeconds != 0 || ev.Runs[1].Scope != engine.ScopePR {
		t.Errorf("run[1] = %+v, want pr notify", ev.Runs[1])
	}
	if ev.Runs[2].Kind != "command" || ev.Runs[2].TimeoutSeconds != 5 || ev.Runs[2].Command != "echo pr" {
		t.Errorf("run[2] = %+v, want pr command timeout 5", ev.Runs[2])
	}
	var globalSkip, featureSkip *store.SkippedUnit
	for i := range b.skipped {
		s := &b.skipped[i]
		switch {
		case strings.Contains(s.Reason, "both command and notify"):
			globalSkip = s
		case strings.Contains(s.Reason, "neither command nor notify"):
			featureSkip = s
		}
	}
	if globalSkip == nil {
		t.Fatalf("skipped = %+v, want global both-kinds skip", b.skipped)
	}
	if globalSkip.Feature != "feat" || globalSkip.PRURL != "" || globalSkip.Block != "hooks" || globalSkip.Item != "ci_failed" {
		t.Errorf("global skip identity = %+v, want Feature only", *globalSkip)
	}
	if strings.Contains(globalSkip.Reason, "mode") {
		t.Errorf("global skip reason mentions mode (kind guard must run first): %s", globalSkip.Reason)
	}
	if featureSkip == nil || featureSkip.Feature != "feat" || featureSkip.PRURL != "" {
		t.Errorf("feature skip = %+v, want Feature only neither-kind skip", featureSkip)
	}
}

func TestScheduleExpansionActionsOrderAndOncePerPollGuard(t *testing.T) {
	five := 5
	cfg := store.Config{HookDefaults: store.HookDefaultsConfig{TimeoutSeconds: 7}}
	b := newSnapshotBuilder(cfg, nil)
	feature := store.TrackingFeature{Name: "feat"}
	sched := store.ScheduleConfig{Actions: []store.HookConfig{
		notifyHook("ST", "sched body"),
		{Command: "echo due", TimeoutSeconds: &five},
		{Command: "echo both", Notify: &store.NotifyConfig{Body: "x"}}, // ordinal 2: both
		{Command: "echo last"},
	}}
	ctx := engine.EventContext{Event: engine.EventScheduleDue, Feature: "feat"}
	// Two per_pr contexts (two PRs): actions expand inside each
	// context in list order; the kind-invalid action logs once.
	for _, prURL := range []string{"https://github.com/o/r/pull/1", "https://github.com/o/r/pull/2"} {
		tracked := store.TrackedPR{URL: prURL}
		prCtx := ctx
		prCtx.PRURL = prURL
		ev := b.resolveSchedulePerPR(prCtx, feature, tracked, "daily", sched)
		if len(ev.Runs) != 3 {
			t.Fatalf("runs for %s = %+v, want 3 actions", prURL, ev.Runs)
		}
		kinds := []string{ev.Runs[0].Kind, ev.Runs[1].Kind, ev.Runs[2].Kind}
		if strings.Join(kinds, ",") != "notify,command,command" {
			t.Errorf("kinds = %v, want notify,command,command", kinds)
		}
		timeouts := []int{ev.Runs[0].TimeoutSeconds, ev.Runs[1].TimeoutSeconds, ev.Runs[2].TimeoutSeconds}
		if timeouts[0] != 0 || timeouts[1] != 5 || timeouts[2] != 7 {
			t.Errorf("timeouts = %v, want [0 5 7] (notify pinned 0)", timeouts)
		}
		for _, run := range ev.Runs {
			if run.Schedule != "daily" || run.Scope != engine.ScopeFeature || run.Feature != "feat" {
				t.Errorf("run identity = %+v", run)
			}
		}
		if ev.Runs[0].NotifyBody != "sched body" || ev.Runs[0].Command != "" {
			t.Errorf("notify run = %+v", ev.Runs[0])
		}
	}
	schedSkips := 0
	for _, s := range b.skipped {
		if s.Block == "schedules" {
			schedSkips++
			if s.Feature != "feat" || s.PRURL != "" || s.Item != "daily" || !strings.Contains(s.Reason, "ordinal 2") || !strings.Contains(s.Reason, "both command and notify: skipped") {
				t.Errorf("schedule skip = %+v, want Feature+schedules/daily, no PRURL, ordinal 2 both-kinds", s)
			}
		}
	}
	if schedSkips != 1 {
		t.Errorf("schedule skips = %d, want exactly 1 per poll (not per PR)", schedSkips)
	}

	// PR-scope and feature-scope schedule sites expand identically.
	b2 := newSnapshotBuilder(cfg, nil)
	tracked := store.TrackedPR{URL: "https://github.com/o/r/pull/1"}
	evPR := b2.resolveSchedulePR(ctx, feature, tracked, "daily", sched)
	if len(evPR.Runs) != 3 || evPR.Runs[0].Scope != engine.ScopePR {
		t.Errorf("PR schedule runs = %+v, want 3 scope pr", evPR.Runs)
	}
	evF := b2.resolveScheduleFeature(ctx, feature, "daily", sched)
	if len(evF.Runs) != 3 || evF.Runs[0].Scope != engine.ScopeFeature || evF.Runs[0].TimeoutSeconds != 0 {
		t.Errorf("feature schedule runs = %+v, want 3 scope feature timeout 0 first", evF.Runs)
	}
}
