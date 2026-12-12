package poll_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
)

// A4 poll-snapshot tests (SPEC-HOOKS-V2 section 4): PollOnce resolves
// the ordered (scope, command, timeout) + merged-vars snapshot for
// every returned event from its own decode; the runner executes
// exactly that snapshot even when tracking/config change between
// PollOnce and execution.

func appendLine(label string) string {
	return "printf '" + label + "\\n' >> order.txt"
}

func hookBlock(command, extra string) string {
	s := "command: " + strconv.Quote(command)
	if extra != "" {
		s += "\n" + extra
	}
	return s
}

var failedCI = []checkSpec{{name: "ci", status: "COMPLETED", conclusion: "FAILURE", completedAt: "2026-12-11T15:30:00Z"}}

func pendingSpec(number int) prSpec {
	return prSpec{repo: backendRepo, number: number, checks: pendingCI()}
}

func failedSpec(number int) prSpec {
	return prSpec{repo: backendRepo, number: number, checks: failedCI}
}

// pollFailing polls pending (seed), then failing CI, so every PR in
// the chunks fires ci_failed on the second poll. The seed poll
// fires pr_added once per PR (B4) and nothing else. Returns the
// store and the second poll's Result (hooks not yet executed).
func pollFailing(t *testing.T, configYAML, trackingYAML string, seed, failing []prSpec) (*store.Store, poll.Result) {
	t.Helper()
	responses := writeScenario(t, chunkPayload(seed), chunkPayload(failing))
	st, now, poller, _ := newEventEnv(t, responses, configYAML, trackingYAML)
	seedRes := mustPoll(t, &poller)
	wantSeed := make([]string, 0, len(seed))
	for range seed {
		wantSeed = append(wantSeed, "pr_added")
	}
	if got := pollEventNames(seedRes.Events); !reflect.DeepEqual(got, wantSeed) {
		t.Fatalf("seed poll events = %v, want %v (pending CI)", got, wantSeed)
	}
	*now = now.Add(time.Hour)
	return st, mustPoll(t, &poller)
}

func scopesOf(runs []engine.ResolvedRun) []string {
	out := make([]string, 0, len(runs))
	for _, r := range runs {
		out = append(out, string(r.Scope))
	}
	return out
}

func commandsOf(runs []engine.ResolvedRun) []string {
	out := make([]string, 0, len(runs))
	for _, r := range runs {
		out = append(out, r.Command)
	}
	return out
}

func readOrder(t *testing.T, st *store.Store) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(st.Dir, "order.txt"))
	if err != nil {
		t.Fatalf("read order.txt: %v", err)
	}
	return strings.Fields(string(data))
}

// runSnapshot executes with a deliberately mutated Runner.Config:
// snapshot events must ignore it.
func runSnapshot(t *testing.T, st *store.Store, res poll.Result) []hooks.EventResult {
	t.Helper()
	r := &hooks.Runner{Store: st, Dir: st.Dir, Config: store.Config{Hooks: map[string][]store.HookConfig{
		"ci_failed": {{Command: appendLine("mutated-config")}},
	}}}
	return r.RunSnapshot(context.Background(), res.Events)
}

func snapshotConfigYAML(globalCmd string) string {
	return "config_version: 1\n" +
		"poll_interval_seconds: 90\n" +
		"hook_defaults:\n  timeout_seconds: 12\n" +
		"vars:\n  shared: G\n  g_only: G\n" +
		"repos:\n  - name: " + backendRepo + "\n" +
		"hooks:\n  ci_failed:\n    - " + hookBlock(globalCmd, "") + "\n"
}

func snapshotTrackingYAML() string {
	return "tracking_version: 1\nfeatures:\n" +
		"  - name: Feature\n" +
		"    vars:\n      shared: F\n      f_only: F\n" +
		"    hooks:\n      ci_failed:\n" +
		"        - " + hookBlock(appendLine("feature"), "          timeout_seconds: 7") + "\n" +
		"    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n" +
		"        vars:\n          shared: P\n          p_only: P\n" +
		"        hooks:\n          ci_failed:\n" +
		"            - " + hookBlock(appendLine("pr"), "") + "\n"
}

func varValue(t *testing.T, run engine.ResolvedRun, key string) string {
	t.Helper()
	node, ok := run.Vars[key]
	if !ok || node == nil {
		t.Fatalf("run %s vars missing %q (have %v)", run.Scope, key, run.Vars)
	}
	return node.Value
}

func TestPollSnapshotResolvedOrderTimeoutsVars(t *testing.T) {
	_, res := pollFailing(t, snapshotConfigYAML(appendLine("global")), snapshotTrackingYAML(),
		[]prSpec{pendingSpec(7002)}, []prSpec{failedSpec(7002)})
	wantPollEvents(t, res, "ci_failed", "status_changed", "any_ci_failed")
	runs := res.Events[0].Runs
	if runs == nil {
		t.Fatal("event Runs = nil, want poll snapshot (non-nil)")
	}
	if got := scopesOf(runs); !reflect.DeepEqual(got, []string{"global", "feature", "pr"}) {
		t.Fatalf("run scopes = %v, want [global feature pr]", got)
	}
	wantCmds := []string{appendLine("global"), appendLine("feature"), appendLine("pr")}
	if got := commandsOf(runs); !reflect.DeepEqual(got, wantCmds) {
		t.Fatalf("run commands = %v, want %v", got, wantCmds)
	}
	wantTimeouts := []int{12, 7, 12} // hook_defaults, hook, hook_defaults
	for i, run := range runs {
		if run.TimeoutSeconds != wantTimeouts[i] {
			t.Errorf("run %d timeout = %d, want %d", i, run.TimeoutSeconds, wantTimeouts[i])
		}
		if run.Feature != "Feature" {
			t.Errorf("run %d feature = %q, want Feature", i, run.Feature)
		}
		// D4: PR-context runs at every scope carry G+F+P, nearer wins.
		if got := varValue(t, run, "shared"); got != "P" {
			t.Errorf("run %d vars.shared = %q, want P (PR wins)", i, got)
		}
		if got := varValue(t, run, "g_only"); got != "G" {
			t.Errorf("run %d vars.g_only = %q, want G", i, got)
		}
		if got := varValue(t, run, "f_only"); got != "F" {
			t.Errorf("run %d vars.f_only = %q, want F", i, got)
		}
		if got := varValue(t, run, "p_only"); got != "P" {
			t.Errorf("run %d vars.p_only = %q, want P", i, got)
		}
		if run.Context.PRURL != backend7002 {
			t.Errorf("run %d context PRURL = %q, want %s", i, run.Context.PRURL, backend7002)
		}
	}
	// Explicit: the global-only var (defined in no entry scope) is
	// visible in the PR-context run (D4 — vars resolve from the
	// event context at every scope, so the PR-scope run sees G).
	if got := varValue(t, runs[2], "g_only"); got != "G" {
		t.Errorf("PR run vars.g_only = %q, want G (global-only var in PR context)", got)
	}
	// Clone proof: each run's vars nodes are independent copies, so
	// mutating one run's node value cannot leak into a sibling run.
	runs[0].Vars["shared"].Value = "MUTATED"
	runs[0].Vars["g_only"].Value = "MUTATED"
	for i, run := range runs[1:] {
		if got := varValue(t, run, "shared"); got != "P" {
			t.Errorf("sibling run %d vars.shared = %q after mutating run 0, want P (clone leaked)", i+1, got)
		}
		if got := varValue(t, run, "g_only"); got != "G" {
			t.Errorf("sibling run %d vars.g_only = %q after mutating run 0, want G (clone leaked)", i+1, got)
		}
		if runs[0].Vars["shared"] == run.Vars["shared"] {
			t.Errorf("run 0 and run %d share the same shared var node pointer, want clones", i+1)
		}
	}
}

// A6 runtime drop rule: invalid vars (bad charset, env collision,
// oversize) are dropped from the merged snapshot vars — only the
// offending keys — and each drop surfaces once in Result.Skipped.
func TestSnapshotDropsInvalidVars(t *testing.T) {
	big := strings.Repeat("x", 200<<10)
	configYAML := "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: " + backendRepo + "\n" +
		"vars:\n  good_g: G\n  shared: G\n"
	trackingYAML := "tracking_version: 1\nfeatures:\n" +
		"  - name: Feature\n" +
		"    vars:\n      shared: F\n      \"bad key\": x\n" +
		"    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n" +
		"        vars:\n          a-b: one\n          a_b: two\n          big: " + big + "\n          good_p: P\n" +
		"        hooks:\n          ci_failed:\n" +
		"            - " + hookBlock(appendLine("pr"), "") + "\n"
	_, res := pollFailing(t, configYAML, trackingYAML,
		[]prSpec{pendingSpec(7002)}, []prSpec{failedSpec(7002)})
	wantPollEvents(t, res, "ci_failed", "status_changed", "any_ci_failed")
	runs := res.Events[0].Runs
	if len(runs) != 1 {
		t.Fatalf("runs = %+v, want the single PR hook", runs)
	}
	vars := runs[0].Vars
	for _, k := range []string{"bad key", "a-b", "a_b", "big"} {
		if _, ok := vars[k]; ok {
			t.Errorf("snapshot vars carry dropped key %q (vars=%v)", k, keysOfVars(vars))
		}
	}
	for key, want := range map[string]string{"good_g": "G", "shared": "F", "good_p": "P"} {
		if got := varValue(t, runs[0], key); got != want {
			t.Errorf("vars.%s = %q, want %q (survivors unaffected)", key, got, want)
		}
	}
	// Each drop recorded exactly once, as a vars SkippedUnit naming
	// the entry.
	droppedItems := map[string]int{}
	for _, unit := range res.Skipped {
		if unit.Block != "vars" {
			t.Errorf("unexpected skip unit: %+v", unit)
		}
		droppedItems[unit.Item]++
		if unit.Feature != "Feature" || unit.PRURL != backend7002 {
			t.Errorf("skip unit entry = %+v, want Feature + %s", unit, backend7002)
		}
		if !strings.Contains(unit.Reason, "dropped invalid var") {
			t.Errorf("skip unit reason = %q, want dropped-invalid-var reason", unit.Reason)
		}
	}
	for _, k := range []string{"bad key", "a-b", "a_b", "big"} {
		if droppedItems[k] != 1 {
			t.Errorf("drops for %q = %d, want exactly 1 (all: %v)", k, droppedItems[k], res.Skipped)
		}
	}
}

func keysOfVars(vars store.VarMap) []string {
	out := make([]string, 0, len(vars))
	for k := range vars {
		out = append(out, k)
	}
	return out
}

func countSkipsContaining(skips []store.SkippedUnit, substr string) int {
	n := 0
	for _, u := range skips {
		if strings.Contains(u.String(), substr) {
			n++
		}
	}
	return n
}

// MED-1: a non-empty Mode on a global or PR hook never runs (mode is
// feature-scope only); each such hook gets one skip record per poll.
func TestSnapshotSkipsModeOnGlobalAndPRHooks(t *testing.T) {
	configYAML := "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: " + backendRepo + "\n" +
		"hooks:\n  ci_failed:\n" +
		"    - " + hookBlock(appendLine("global-mode"), "      mode: x") + "\n" +
		"    - " + hookBlock(appendLine("global"), "") + "\n"
	trackingYAML := "tracking_version: 1\nfeatures:\n" +
		"  - name: Feature\n" +
		"    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n" +
		"        hooks:\n          ci_failed:\n" +
		"            - " + hookBlock(appendLine("pr-mode-foo"), "              mode: foo") + "\n" +
		"            - " + hookBlock(appendLine("pr-mode-feature"), "              mode: feature") + "\n" +
		"            - " + hookBlock(appendLine("pr"), "") + "\n"
	_, res := pollFailing(t, configYAML, trackingYAML,
		[]prSpec{pendingSpec(7002)}, []prSpec{failedSpec(7002)})
	wantPollEvents(t, res, "ci_failed", "status_changed", "any_ci_failed")
	runs := res.Events[0].Runs
	if got := commandsOf(runs); !reflect.DeepEqual(got, []string{appendLine("global"), appendLine("pr")}) {
		t.Fatalf("run commands = %v, want only the modeless global+pr hooks", got)
	}
	for _, want := range []string{
		`global hook with mode "x"`,
		`PR hook with mode "foo"`,
		`PR hook with mode "feature"`,
	} {
		if n := countSkipsContaining(res.Skipped, want); n != 1 {
			t.Errorf("skips containing %q = %d, want exactly 1 (skips=%v)", want, n, res.Skipped)
		}
	}
}

// MED-2: the static per-poll bindable scan records unbindable event
// keys at every scope even though no detected event matches them;
// a valid global feature-event hook produces no skip.
func TestSnapshotStaticBindableScan(t *testing.T) {
	configYAML := "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: " + backendRepo + "\n" +
		"hooks:\n  all_ci_passed:\n    - " + hookBlock(appendLine("global-feat"), "") + "\n" +
		"  ci_failed:\n    - " + hookBlock(appendLine("global"), "") + "\n"
	trackingYAML := "tracking_version: 1\nfeatures:\n" +
		"  - name: Feature\n" +
		"    hooks:\n      schedule_due:\n        - " + hookBlock(appendLine("feat-sched"), "") + "\n" +
		"    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n" +
		"        hooks:\n" +
		"          bogus_event:\n            - " + hookBlock(appendLine("bogus"), "") + "\n" +
		"          all_ci_passed:\n            - " + hookBlock(appendLine("pr-feat-event"), "") + "\n" +
		"          ci_failed:\n            - " + hookBlock(appendLine("pr"), "") + "\n"
	_, res := pollFailing(t, configYAML, trackingYAML,
		[]prSpec{pendingSpec(7002)}, []prSpec{failedSpec(7002)})
	wantPollEvents(t, res, "ci_failed", "status_changed", "any_ci_failed")

	for _, want := range []string{"schedule_due", "bogus_event"} {
		if n := countSkipsContaining(res.Skipped, want); n != 1 {
			t.Errorf("skips containing %q = %d, want exactly 1 (skips=%v)", want, n, res.Skipped)
		}
	}
	// all_ci_passed: exactly one skip (the PR-scope one), none for the
	// valid global binding.
	prSkips, globalSkips := 0, 0
	for _, u := range res.Skipped {
		if u.Item != "all_ci_passed" {
			continue
		}
		if u.PRURL == backend7002 {
			prSkips++
			if !strings.Contains(u.Reason, "cannot be bound on a PR hook") {
				t.Errorf("PR all_ci_passed skip reason = %q, want bindable-matrix reason", u.Reason)
			}
		} else {
			globalSkips++
		}
	}
	if prSkips != 1 || globalSkips != 0 {
		t.Errorf("all_ci_passed skips: pr=%d global=%d, want 1/0 (skips=%v)", prSkips, globalSkips, res.Skipped)
	}
	// Valid hooks still run.
	if got := commandsOf(res.Events[0].Runs); !reflect.DeepEqual(got, []string{appendLine("global"), appendLine("pr")}) {
		t.Fatalf("run commands = %v, want valid global+pr ci_failed hooks", got)
	}
}

func TestSnapshotExecutesDespiteMidPollEdits(t *testing.T) {
	st, res := pollFailing(t, snapshotConfigYAML(appendLine("global")), snapshotTrackingYAML(),
		[]prSpec{pendingSpec(7002)}, []prSpec{failedSpec(7002)})
	wantPollEvents(t, res, "ci_failed", "status_changed", "any_ci_failed")

	// Mid-poll edits: config global command changed, tracking hooks
	// replaced wholesale. Neither may change what fires.
	mutatedTracking := "tracking_version: 1\nfeatures:\n" +
		"  - name: Feature\n" +
		"    hooks:\n      ci_failed:\n" +
		"        - " + hookBlock(appendLine("mutated-feature"), "") + "\n" +
		"    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n" +
		"        hooks:\n          ci_failed:\n" +
		"            - " + hookBlock(appendLine("mutated-pr"), "") + "\n"
	if err := os.WriteFile(st.TrackingPath(), []byte(mutatedTracking), 0o644); err != nil {
		t.Fatalf("mutate tracking: %v", err)
	}
	if err := os.WriteFile(st.ConfigPath(), []byte(snapshotConfigYAML(appendLine("mutated-global"))), 0o644); err != nil {
		t.Fatalf("mutate config: %v", err)
	}

	results := runSnapshot(t, st, res)
	if got := readOrder(t, st); !reflect.DeepEqual(got, []string{"global", "feature", "pr"}) {
		t.Fatalf("executed order = %v, want snapshot [global feature pr]", got)
	}
	// B6: the same poll also produced status_changed (no hooks
	// configured for it), so results carry a second, no-hooks
	// event after the ci_failed snapshot runs. C2 adds the
	// any_ci_failed feature event (also no hooks bound) last.
	if len(results) != 3 || len(results[0].Commands) != 3 || !results[1].NoHooks || !results[2].NoHooks {
		t.Fatalf("results = %+v, want ci_failed x 3 commands + status_changed/any_ci_failed no-hooks", results)
	}
	gotScopes := []string{}
	for _, cr := range results[0].Commands {
		gotScopes = append(gotScopes, cr.Scope)
		if cr.ExitCode != 0 {
			t.Errorf("command %q exit = %d, want 0 (stderr %q)", cr.Command, cr.ExitCode, cr.StderrTail)
		}
	}
	if !reflect.DeepEqual(gotScopes, []string{"global", "feature", "pr"}) {
		t.Errorf("result scopes = %v, want [global feature pr]", gotScopes)
	}
	entries, err := hooks.ReadTail(hooks.LogPath(st.Dir), "", 10)
	if err != nil {
		t.Fatalf("ReadTail: %v", err)
	}
	// 3 ci_failed runs + the synthesised no-hooks records for the
	// same poll's status_changed and any_ci_failed events.
	if len(entries) != 5 {
		t.Fatalf("actions.log entries = %+v, want 5 (3 runs + 2 no-hooks)", entries)
	}
	logScopes := []string{}
	for _, e := range entries {
		logScopes = append(logScopes, e.Scope)
		if e.Feature != "Feature" {
			t.Errorf("entry feature = %q, want Feature", e.Feature)
		}
	}
	if !reflect.DeepEqual(logScopes, []string{"global", "feature", "pr", "none", "none"}) {
		t.Errorf("actions.log scopes = %v, want [global feature pr none none]", logScopes)
	}
}

func TestSnapshotFiresForPRUntrackedMidPoll(t *testing.T) {
	st, res := pollFailing(t, snapshotConfigYAML(appendLine("global")), snapshotTrackingYAML(),
		[]prSpec{pendingSpec(7002)}, []prSpec{failedSpec(7002)})
	wantPollEvents(t, res, "ci_failed", "status_changed", "any_ci_failed")

	// Untrack the PR after PollOnce (feature with no PRs): the
	// already-spent event still fires from its snapshot
	// (documented at-most-once semantics, SPEC-HOOKS-V2 section 4).
	untracked := "tracking_version: 1\nfeatures:\n  - name: Feature\n"
	if err := os.WriteFile(st.TrackingPath(), []byte(untracked), 0o644); err != nil {
		t.Fatalf("untrack: %v", err)
	}
	results := runSnapshot(t, st, res)
	if got := readOrder(t, st); !reflect.DeepEqual(got, []string{"global", "feature", "pr"}) {
		t.Fatalf("executed order = %v, want snapshot [global feature pr] despite untrack", got)
	}
	// results[0] is the ci_failed snapshot event (results[1] is
	// the same poll's no-hooks status_changed, B6; results[2] the
	// no-hooks any_ci_failed feature event, C2).
	if len(results) != 3 || results[0].NoHooks {
		t.Fatalf("results = %+v, want snapshot runs, not no-hooks", results)
	}
}

func TestSnapshotFailureIsolationPerScope(t *testing.T) {
	failingGlobal := appendLine("global") + "; exit 3"
	st, res := pollFailing(t, snapshotConfigYAML(failingGlobal), snapshotTrackingYAML(),
		[]prSpec{pendingSpec(7002)}, []prSpec{failedSpec(7002)})
	wantPollEvents(t, res, "ci_failed", "status_changed", "any_ci_failed")

	results := runSnapshot(t, st, res)
	// results[1] is the same poll's no-hooks status_changed (B6)
	// and results[2] its no-hooks any_ci_failed feature event (C2).
	if len(results) != 3 || len(results[0].Commands) != 3 {
		t.Fatalf("results = %+v, want ci_failed x 3 commands + status_changed no-hooks", results)
	}
	wantExits := []int{3, 0, 0}
	for i, cr := range results[0].Commands {
		if cr.ExitCode != wantExits[i] {
			t.Errorf("command %d (%s) exit = %d, want %d", i, cr.Scope, cr.ExitCode, wantExits[i])
		}
	}
	if got := readOrder(t, st); !reflect.DeepEqual(got, []string{"global", "feature", "pr"}) {
		t.Fatalf("executed order = %v, want all scopes despite global exit 3", got)
	}
}

func TestSnapshotModeFeatureOncePerPoll(t *testing.T) {
	featCmd := func(label string) string {
		return fmt.Sprintf("printf \"%s:%%s\\n\" \"$PR_MANAGER_PR_URL\" >> order.txt", label)
	}
	configYAML := "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: " + backendRepo + "\n"
	trackingYAML := "tracking_version: 1\nfeatures:\n" +
		"  - name: Feature\n" +
		"    vars:\n      shared: F\n      f_only: F\n" +
		"    hooks:\n      ci_failed:\n" +
		"        - " + hookBlock(featCmd("feat-a"), "          mode: feature") + "\n" +
		"        - " + hookBlock(featCmd("feat-b"), "          mode: feature") + "\n" +
		"        - " + hookBlock(featCmd("per-pr"), "") + "\n" +
		"    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n" +
		"        vars:\n          shared: P\n          p_only: P\n" +
		"      - url: " + backend7003 + "\n        stack: 2\n"
	st, res := pollFailing(t, configYAML, trackingYAML,
		[]prSpec{pendingSpec(7002), pendingSpec(7003)},
		[]prSpec{failedSpec(7002), failedSpec(7003)})
	// B6: each PR's status also flips ci_pending -> ci_failed, so
	// its status_changed event interleaves after its ci_failed.
	wantPollEvents(t, res, "ci_failed", "status_changed", "ci_failed", "status_changed", "any_ci_failed")

	// Snapshot shape: first ci_failed event carries both
	// mode:feature runs (pure feature context) + per_pr; the
	// second PR's ci_failed (Events[2]) carries per_pr only.
	first, second := res.Events[0].Runs, res.Events[2].Runs
	if len(first) != 3 || len(second) != 1 {
		t.Fatalf("runs = %d / %d, want 3 / 1 (%+v / %+v)", len(first), len(second), first, second)
	}
	for _, run := range first[:2] {
		if run.Context.PRURL != "" || run.Context.Feature != "Feature" || string(run.Context.Event) != "ci_failed" {
			t.Errorf("mode:feature context = %+v, want feature-only ci_failed context", run.Context)
		}
		// FIX-A: feature counts/prs stamped on the mode:feature
		// feature context too (both PRs OPEN non-draft here).
		if run.Context.FeaturePRCount != 2 || run.Context.FeatureOpenCount != 2 || run.Context.FeatureMergedCount != 0 || !reflect.DeepEqual(run.Context.Prs, []string{backend7002, backend7003}) {
			t.Errorf("mode:feature counts/prs = %+v, want 2/2/0 [7002 7003]", run.Context)
		}
		// Feature context vars = G+F only (D4): PR vars absent.
		if got := varValue(t, run, "shared"); got != "F" {
			t.Errorf("mode:feature vars.shared = %q, want F (no PR scope in feature context)", got)
		}
		if _, ok := run.Vars["p_only"]; ok {
			t.Errorf("mode:feature vars carry p_only, want G+F only: %v", run.Vars)
		}
	}
	if got := varValue(t, first[2], "shared"); got != "P" {
		t.Errorf("per-pr vars.shared = %q, want P", got)
	}
	if !strings.Contains(first[0].Command, "feat-a") || !strings.Contains(first[1].Command, "feat-b") {
		t.Errorf("first runs = %v, want feat-a then feat-b in ordinal order", commandsOf(first))
	}
	if !strings.Contains(second[0].Command, "per-pr") || second[0].Context.PRURL != backend7003 {
		t.Errorf("second run = %+v, want per-pr for %s", second[0], backend7003)
	}

	results := runSnapshot(t, st, res)
	// 2 ci_failed results + 2 no-hooks status_changed results (B6)
	// + 1 no-hooks any_ci_failed feature result (C2).
	if len(results) != 5 {
		t.Fatalf("results = %+v, want 5", results)
	}
	lines, err := os.ReadFile(filepath.Join(st.Dir, "order.txt"))
	if err != nil {
		t.Fatalf("read order.txt: %v", err)
	}
	text := string(lines)
	for _, want := range []string{"feat-a:\n", "feat-b:\n", "per-pr:" + backend7002 + "\n", "per-pr:" + backend7003 + "\n"} {
		if n := strings.Count(text, want); n != 1 {
			t.Errorf("order.txt has %d x %q, want 1\n%s", n, want, text)
		}
	}
	if got := strings.Count(text, "feat-a"); got != 1 {
		t.Errorf("feat-a fired %d times, want once per poll", got)
	}
	if got := strings.Count(text, "feat-b"); got != 1 {
		t.Errorf("feat-b fired %d times, want once per poll", got)
	}
}
