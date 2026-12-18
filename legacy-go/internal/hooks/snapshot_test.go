package hooks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pr-manager/internal/engine"
	"pr-manager/internal/store"
)

// A4 runner snapshot tests: a snapshot event executes exactly its
// resolved runs (scope order, snapshot timeout, per-run context)
// and ignores Runner.Config; an empty snapshot synthesises the
// no-hooks record with scope "none".

func TestRunSnapshotExecutesResolvedRunsIgnoringConfig(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	ev := engine.Event{
		Name:    engine.EventCIFailed,
		Context: ectx,
		Runs: []engine.ResolvedRun{
			{Scope: engine.ScopeGlobal, Feature: "Entity resolution", Command: "printf 'g\\n' >> order.txt; exit 3", TimeoutSeconds: 5, Context: ectx},
			{Scope: engine.ScopeFeature, Feature: "Entity resolution", Command: "printf 'f\\n' >> order.txt", TimeoutSeconds: 5, Context: engine.EventContext{Event: engine.EventCIFailed, Feature: "Entity resolution"}},
			{Scope: engine.ScopePR, Feature: "Entity resolution", Command: "printf 'p\\n' >> order.txt", TimeoutSeconds: 5, Context: ectx},
		},
	}
	// Config would fire a different command if consulted.
	r := testRunner(t, dir, store.Config{Hooks: map[string][]store.HookConfig{
		"ci_failed": {{Command: "printf 'cfg\\n' >> order.txt"}},
	}})
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	if len(results) != 1 || len(results[0].Commands) != 3 {
		t.Fatalf("results = %+v, want 1x3", results)
	}
	wantExits := []int{3, 0, 0}
	wantScopes := []string{"global", "feature", "pr"}
	for i, cr := range results[0].Commands {
		if cr.ExitCode != wantExits[i] || cr.Scope != wantScopes[i] {
			t.Errorf("command %d = %+v, want exit %d scope %s", i, cr, wantExits[i], wantScopes[i])
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "order.txt"))
	if err != nil {
		t.Fatalf("read order.txt: %v", err)
	}
	if got := strings.Fields(string(data)); len(got) != 3 || got[0] != "g" || got[1] != "f" || got[2] != "p" {
		t.Fatalf("order.txt = %q, want g/f/p (failure isolation per scope)", data)
	}
	entries := readLogEntries(t, dir)
	if len(entries) != 3 {
		t.Fatalf("log = %+v, want 3", entries)
	}
	for i, e := range entries {
		if e.Scope != wantScopes[i] || e.Feature != "Entity resolution" {
			t.Errorf("entry %d scope/feature = %q/%q, want %s/Entity resolution", i, e.Scope, e.Feature, wantScopes[i])
		}
	}
	// Feature-scope run logged with empty PR URL (its own context).
	if entries[1].PRURL != "" {
		t.Errorf("feature entry pr_url = %q, want empty", entries[1].PRURL)
	}
}

func TestRunSnapshotEmptySynthesisesNoneRecord(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	ev := engine.Event{Name: engine.EventCIFailed, Context: ectx, Runs: []engine.ResolvedRun{}}
	r := testRunner(t, dir, store.Config{Hooks: map[string][]store.HookConfig{
		"ci_failed": {{Command: "printf 'cfg\\n' >> order.txt"}},
	}})
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	if len(results) != 1 || !results[0].NoHooks || len(results[0].Commands) != 0 {
		t.Fatalf("results = %+v, want synthesised no-hooks", results)
	}
	if _, err := os.Stat(filepath.Join(dir, "order.txt")); !os.IsNotExist(err) {
		t.Errorf("order.txt exists: empty snapshot must not fall back to Config")
	}
	entries := readLogEntries(t, dir)
	if len(entries) != 1 || entries[0].Scope != "none" || entries[0].RenderedCommand != NoHooksRenderedCommand {
		t.Fatalf("log = %+v, want one scope=none synthesised record", entries)
	}
}

// Strict daemon path: RunSnapshot with a nil-Runs event must not
// fall back to Runner.Config (the stale-config class A4 removes) —
// nothing executes and the error is recorded on the result.
func TestRunSnapshotNilRunsRecordsErrorAndExecutesNothing(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	ev := engine.Event{Name: engine.EventCIFailed, Context: ectx} // Runs nil
	r := testRunner(t, dir, store.Config{Hooks: map[string][]store.HookConfig{
		"ci_failed": {{Command: "printf 'cfg\\n' >> order.txt"}},
	}})
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	if len(results) != 1 {
		t.Fatalf("results = %+v, want 1", results)
	}
	res := results[0]
	if res.Error == "" {
		t.Errorf("result Error empty, want recorded missing-snapshot error (%+v)", res)
	}
	if res.NoHooks || len(res.Commands) != 0 {
		t.Errorf("result = %+v, want no commands and no synthesised no-hooks record", res)
	}
	if _, err := os.Stat(filepath.Join(dir, "order.txt")); !os.IsNotExist(err) {
		t.Errorf("order.txt exists: RunSnapshot executed a Config hook for a nil-Runs event")
	}
	if entries := readLogEntries(t, dir); len(entries) != 0 {
		t.Errorf("actions.log = %+v, want no records (nothing ran)", entries)
	}
	// Sibling snapshot events in the same call still execute.
	withRuns := ev
	withRuns.Runs = []engine.ResolvedRun{
		{Scope: engine.ScopePR, Feature: "Entity resolution", Command: "printf 'snap\\n' >> order.txt", TimeoutSeconds: 5, Context: ectx},
	}
	results = r.RunSnapshot(context.Background(), []engine.Event{ev, withRuns})
	if len(results) != 2 || results[0].Error == "" || results[1].Error != "" || len(results[1].Commands) != 1 {
		t.Fatalf("mixed results = %+v, want [error, snapshot-run]", results)
	}
	data, err := os.ReadFile(filepath.Join(dir, "order.txt"))
	if err != nil || !strings.Contains(string(data), "snap") || strings.Contains(string(data), "cfg") {
		t.Fatalf("order.txt = %q err=%v, want only the snapshot run", data, err)
	}
}

func TestRunEventsLegacyEventStillUsesConfig(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	ev := engine.Event{Name: engine.EventCIFailed, Context: ectx} // Runs nil = legacy
	r := testRunner(t, dir, store.Config{Hooks: map[string][]store.HookConfig{
		"ci_failed": {{Command: "printf 'legacy\\n' >> order.txt"}},
	}})
	results := r.RunEvents(context.Background(), []engine.Event{ev})
	if len(results) != 1 || len(results[0].Commands) != 1 || results[0].Commands[0].Scope != "global" {
		t.Fatalf("results = %+v, want legacy global run", results)
	}
	data, err := os.ReadFile(filepath.Join(dir, "order.txt"))
	if err != nil || string(data) != "legacy\n" {
		t.Fatalf("order.txt = %q err=%v, want legacy", data, err)
	}
}
