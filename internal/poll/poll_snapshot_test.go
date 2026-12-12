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
// the chunks fires ci_failed on the second poll. Returns the
// store and the second poll's Result (hooks not yet executed).
func pollFailing(t *testing.T, configYAML, trackingYAML string, seed, failing []prSpec) (*store.Store, poll.Result) {
	t.Helper()
	responses := writeScenario(t, chunkPayload(seed), chunkPayload(failing))
	st, now, poller, _ := newEventEnv(t, responses, configYAML, trackingYAML)
	seedRes := mustPoll(t, &poller)
	if len(seedRes.Events) != 0 {
		t.Fatalf("seed poll events = %v, want none (pending CI)", pollEventNames(seedRes.Events))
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
	wantPollEvents(t, res, "ci_failed")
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

func TestSnapshotExecutesDespiteMidPollEdits(t *testing.T) {
	st, res := pollFailing(t, snapshotConfigYAML(appendLine("global")), snapshotTrackingYAML(),
		[]prSpec{pendingSpec(7002)}, []prSpec{failedSpec(7002)})
	wantPollEvents(t, res, "ci_failed")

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
	if len(results) != 1 || len(results[0].Commands) != 3 {
		t.Fatalf("results = %+v, want 1 event x 3 commands", results)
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
	if len(entries) != 3 {
		t.Fatalf("actions.log entries = %+v, want 3", entries)
	}
	logScopes := []string{}
	for _, e := range entries {
		logScopes = append(logScopes, e.Scope)
		if e.Feature != "Feature" {
			t.Errorf("entry feature = %q, want Feature", e.Feature)
		}
	}
	if !reflect.DeepEqual(logScopes, []string{"global", "feature", "pr"}) {
		t.Errorf("actions.log scopes = %v, want [global feature pr]", logScopes)
	}
}

func TestSnapshotFiresForPRUntrackedMidPoll(t *testing.T) {
	st, res := pollFailing(t, snapshotConfigYAML(appendLine("global")), snapshotTrackingYAML(),
		[]prSpec{pendingSpec(7002)}, []prSpec{failedSpec(7002)})
	wantPollEvents(t, res, "ci_failed")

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
	if len(results) != 1 || results[0].NoHooks {
		t.Fatalf("results = %+v, want snapshot runs, not no-hooks", results)
	}
}

func TestSnapshotFailureIsolationPerScope(t *testing.T) {
	failingGlobal := appendLine("global") + "; exit 3"
	st, res := pollFailing(t, snapshotConfigYAML(failingGlobal), snapshotTrackingYAML(),
		[]prSpec{pendingSpec(7002)}, []prSpec{failedSpec(7002)})
	wantPollEvents(t, res, "ci_failed")

	results := runSnapshot(t, st, res)
	if len(results) != 1 || len(results[0].Commands) != 3 {
		t.Fatalf("results = %+v, want 1 event x 3 commands", results)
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
	wantPollEvents(t, res, "ci_failed", "ci_failed")

	// Snapshot shape: first event carries both mode:feature runs
	// (pure feature context) + per_pr; second carries per_pr only.
	first, second := res.Events[0].Runs, res.Events[1].Runs
	if len(first) != 3 || len(second) != 1 {
		t.Fatalf("runs = %d / %d, want 3 / 1 (%+v / %+v)", len(first), len(second), first, second)
	}
	for _, run := range first[:2] {
		if run.Context.PRURL != "" || run.Context.Feature != "Feature" || string(run.Context.Event) != "ci_failed" {
			t.Errorf("mode:feature context = %+v, want feature-only ci_failed context", run.Context)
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
	if len(results) != 2 {
		t.Fatalf("results = %+v, want 2", results)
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
