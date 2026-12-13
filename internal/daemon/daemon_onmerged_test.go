package daemon

// Issue #9: the daemon removes merged candidates from
// tracking.yaml only after the poll's pr_merged hooks ran.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pr-manager/internal/engine"
	"pr-manager/internal/poll"
)

const onMergedTracking = `tracking_version: 1
features:
  - name: Feature
    on_merged: remove
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
      - url: https://github.com/delightiq/diq-backend/pull/7003
        stack: 2
`

func TestRunCycleRemovesAfterHooksAndRenumbers(t *testing.T) {
	st := newLoopStore(t, loopTestConfig)
	writeTestFile(t, st.TrackingPath(), onMergedTracking)

	const mergedURL = "https://github.com/delightiq/diq-backend/pull/7002"
	ectx := engine.EventContext{
		Event:   engine.EventPRMerged,
		PRURL:   mergedURL,
		Number:  7002,
		Repo:    "delightiq/diq-backend",
		Feature: "Feature",
	}
	loop := &Loop{Store: st}
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		return poll.Result{
			Failures:               map[string]string{},
			MergedRemoveCandidates: []poll.MergedRemoveCandidate{{URL: mergedURL, Feature: "Feature"}},
			Events: []engine.Event{{
				Name:    engine.EventPRMerged,
				Context: ectx,
				Runs: []engine.ResolvedRun{{
					Scope:          engine.ScopePR,
					Feature:        "Feature",
					Command:        "grep -q 7002 tracking.yaml && echo present >> order.txt || echo absent >> order.txt",
					TimeoutSeconds: 5,
					Context:        ectx,
				}},
			}},
		}, nil
	}

	loop.runCycle(context.Background())

	// Hook ran first, while the PR was still tracked.
	data, err := os.ReadFile(filepath.Join(st.Dir, "order.txt"))
	if err != nil {
		t.Fatalf("hook command did not run: %v", err)
	}
	if got := strings.TrimSpace(string(data)); got != "present" {
		t.Fatalf("order.txt = %q, want present (hook saw the entry before removal)", data)
	}

	after, err := os.ReadFile(st.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking.yaml: %v", err)
	}
	content := string(after)
	if strings.Contains(content, mergedURL) {
		t.Fatalf("tracking.yaml still lists merged PR after cycle:\n%s", content)
	}
	if !strings.Contains(content, "pull/7003") {
		t.Fatalf("tracking.yaml lost the open sibling:\n%s", content)
	}
	if !strings.Contains(content, "stack: 1") || strings.Contains(content, "stack: 2") {
		t.Fatalf("sibling not renumbered to stack 1:\n%s", content)
	}
	// on_merged setting survives removal writes.
	if !strings.Contains(content, "on_merged: remove") {
		t.Fatalf("on_merged setting lost:\n%s", content)
	}
}

const mergedURL7002 = "https://github.com/delightiq/diq-backend/pull/7002"

func mergedEvent(command string) engine.Event {
	ectx := engine.EventContext{
		Event:   engine.EventPRMerged,
		PRURL:   mergedURL7002,
		Number:  7002,
		Repo:    "delightiq/diq-backend",
		Feature: "Feature",
	}
	return engine.Event{
		Name:    engine.EventPRMerged,
		Context: ectx,
		Runs: []engine.ResolvedRun{{
			Scope:          engine.ScopePR,
			Feature:        "Feature",
			Command:        command,
			TimeoutSeconds: 5,
			Context:        ectx,
		}},
	}
}

// Review major 1: a failing pr_merged hook defers removal to the
// next poll instead of deleting the entry whose hooks just failed.
func TestRunCycleDefersRemovalOnHookFailure(t *testing.T) {
	st := newLoopStore(t, loopTestConfig)
	writeTestFile(t, st.TrackingPath(), onMergedTracking)

	loop := &Loop{Store: st}
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		return poll.Result{
			Failures:               map[string]string{},
			MergedRemoveCandidates: []poll.MergedRemoveCandidate{{URL: mergedURL7002, Feature: "Feature"}},
			Events:                 []engine.Event{mergedEvent("false")},
		}, nil
	}
	loop.runCycle(context.Background())

	after, err := os.ReadFile(st.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking.yaml: %v", err)
	}
	if !strings.Contains(string(after), mergedURL7002) {
		t.Fatalf("entry removed despite hook failure:\n%s", after)
	}
}

// Review major 2 (TOCTOU): owner flipped the feature to keep
// while hooks ran; the stale candidate must not delete.
func TestRunCycleStaleCandidateAfterFlipToKeep(t *testing.T) {
	st := newLoopStore(t, loopTestConfig)
	keepTracking := strings.Replace(onMergedTracking, "on_merged: remove", "on_merged: keep", 1)
	writeTestFile(t, st.TrackingPath(), keepTracking)

	loop := &Loop{Store: st}
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		return poll.Result{
			Failures:               map[string]string{},
			MergedRemoveCandidates: []poll.MergedRemoveCandidate{{URL: mergedURL7002, Feature: "Feature"}},
		}, nil
	}
	loop.runCycle(context.Background())

	after, err := os.ReadFile(st.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking.yaml: %v", err)
	}
	if !strings.Contains(string(after), mergedURL7002) {
		t.Fatalf("entry removed after owner flipped to keep:\n%s", after)
	}
}

// Empty-feature decision: removing the last PR leaves the empty
// feature in tracking (not archived).
func TestRunCycleEmptyFeatureStays(t *testing.T) {
	st := newLoopStore(t, loopTestConfig)
	single := `tracking_version: 1
features:
  - name: Feature
    on_merged: remove
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
`
	writeTestFile(t, st.TrackingPath(), single)

	loop := &Loop{Store: st}
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		return poll.Result{
			Failures:               map[string]string{},
			MergedRemoveCandidates: []poll.MergedRemoveCandidate{{URL: mergedURL7002, Feature: "Feature"}},
		}, nil
	}
	loop.runCycle(context.Background())

	after, err := os.ReadFile(st.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking.yaml: %v", err)
	}
	content := string(after)
	if strings.Contains(content, mergedURL7002) {
		t.Fatalf("last PR not removed:\n%s", content)
	}
	if !strings.Contains(content, "name: Feature") || strings.Contains(content, "archived: true") {
		t.Fatalf("empty feature did not stay visible/unarchived:\n%s", content)
	}
}

func TestRunCycleRemoveAbsentCandidateIsNoop(t *testing.T) {
	st := newLoopStore(t, loopTestConfig)
	writeTestFile(t, st.TrackingPath(), onMergedTracking)
	before, err := os.ReadFile(st.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking.yaml: %v", err)
	}

	loop := &Loop{Store: st}
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		return poll.Result{
			Failures:               map[string]string{},
			MergedRemoveCandidates: []poll.MergedRemoveCandidate{{URL: "https://github.com/delightiq/diq-backend/pull/9999", Feature: "Feature"}},
		}, nil
	}
	loop.runCycle(context.Background())

	// Sentinel no-op: nothing is written at all.
	after, err := os.ReadFile(st.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking.yaml: %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("tracking.yaml changed for absent candidate:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// Shutdown-skip defers removal (review major 1, second branch).
func TestRunCycleDefersRemovalOnShutdownSkip(t *testing.T) {
	st := newLoopStore(t, loopTestConfig)
	writeTestFile(t, st.TrackingPath(), onMergedTracking)

	loop := &Loop{Store: st}
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		return poll.Result{
			Failures:               map[string]string{},
			MergedRemoveCandidates: []poll.MergedRemoveCandidate{{URL: mergedURL7002, Feature: "Feature"}},
			Events:                 []engine.Event{mergedEvent("true")},
		}, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	loop.runCycle(ctx)

	after, err := os.ReadFile(st.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking.yaml: %v", err)
	}
	if !strings.Contains(string(after), mergedURL7002) {
		t.Fatalf("entry removed despite shutdown-skip:\n%s", after)
	}
}

// Per-candidate defer (review minor 7): a failing hook for PR
// 7003 must not starve removal of merged PR 7002.
func TestRunCycleOtherPRHookFailureDoesNotBlockRemoval(t *testing.T) {
	st := newLoopStore(t, loopTestConfig)
	writeTestFile(t, st.TrackingPath(), onMergedTracking)

	other := mergedEvent("false")
	other.Context.PRURL = "https://github.com/delightiq/diq-backend/pull/7003"
	other.Context.Number = 7003
	other.Runs[0].Context = other.Context

	loop := &Loop{Store: st}
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		return poll.Result{
			Failures:               map[string]string{},
			MergedRemoveCandidates: []poll.MergedRemoveCandidate{{URL: mergedURL7002, Feature: "Feature"}},
			Events:                 []engine.Event{other},
		}, nil
	}
	loop.runCycle(context.Background())

	after, err := os.ReadFile(st.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking.yaml: %v", err)
	}
	if strings.Contains(string(after), mergedURL7002) {
		t.Fatalf("7002 not removed despite unrelated hook failure:\n%s", after)
	}
	if !strings.Contains(string(after), "pull/7003") {
		t.Fatalf("7003 wrongly removed:\n%s", after)
	}
}
