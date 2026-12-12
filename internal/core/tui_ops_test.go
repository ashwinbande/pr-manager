package core

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"pr-manager/internal/engine"
	"pr-manager/internal/github"
	"pr-manager/internal/hooks"
	"pr-manager/internal/store"
)

// Task 13 core additions (SPEC sections 6, 8.5, 9.4, 12): the shared
// live merge preflight behind MergePR and the TUI modal, plus the
// keybinding / daemon-status / action-log read ops the TUI overlays
// call. All GitHub effects go through fakeGitHubOps (write_test.go);
// keybinding execution uses temp shell commands only.

func TestMergePreflightViewCleanBlockedAndStack(t *testing.T) {
	// Clean: no blocks, method/delete resolved from config, one
	// live fetch, zero merge calls (preflight is reads-only).
	configSquash := "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\nmerge:\n  method: squash\n  delete_branch: true\n"
	fake := &fakeGitHubOps{fetched: []github.PR{livePR(7002, []github.Check{greenCheck()})}}
	svc, _ := newWriteService(t, fake, configSquash)
	pf, err := svc.MergePreflight(context.Background(), writeRef7002)
	if err != nil {
		t.Fatalf("MergePreflight: %v", err)
	}
	if pf.HardBlocked() || pf.StackBlocked || pf.Method != "squash" || !pf.DeleteBranch {
		t.Fatalf("pf = %+v, want clean squash+delete", pf)
	}
	if pf.CICategory != "green" || pf.ReviewDecision != "APPROVED" || pf.CheckCount != 1 {
		t.Fatalf("pf ci/review/checks = %q/%q/%d", pf.CICategory, pf.ReviewDecision, pf.CheckCount)
	}
	if fake.mergeCalls != 0 || fake.fetchCalls != 1 {
		t.Fatalf("fetches=%d merges=%d, want 1/0 (reads only)", fake.fetchCalls, fake.mergeCalls)
	}

	// Blocked: every hard block named, in SPEC 12 order.
	blockedPR := livePR(7002, []github.Check{failedCheck()})
	blockedPR.Mergeable = "CONFLICTING"
	blockedPR.UnresolvedThreadCount = 3
	fake2 := &fakeGitHubOps{fetched: []github.PR{blockedPR}}
	svc2, _ := newWriteService(t, fake2, "")
	pf2, err := svc2.MergePreflight(context.Background(), writeRef7002)
	if err != nil {
		t.Fatalf("MergePreflight blocked: %v", err)
	}
	if len(pf2.HardBlocks) != 3 ||
		pf2.HardBlocks[0].Code != CodeCINotGreen ||
		pf2.HardBlocks[1].Code != CodeConflicting ||
		pf2.HardBlocks[2].Code != CodeUnresolvedThreads {
		t.Fatalf("hard blocks = %+v, want ci/conflicting/unresolved in order", pf2.HardBlocks)
	}
	if !pf2.Conflicting || pf2.UnresolvedCount != 3 || len(pf2.FailingChecks) != 1 {
		t.Fatalf("pf2 = %+v", pf2)
	}
	if fake2.mergeCalls != 0 {
		t.Fatalf("preflight called merge %d times", fake2.mergeCalls)
	}

	// Stack-blocked: 7003 over open 7002.
	fake3 := &fakeGitHubOps{fetched: []github.PR{livePR(7003, []github.Check{greenCheck()})}}
	svc3, s3 := newWriteService(t, fake3, "")
	seedSnapshot(t, s3, backend7002, github.PR{Number: 7002, State: "OPEN"})
	pf3, err := svc3.MergePreflight(context.Background(), writeRef7003)
	if err != nil {
		t.Fatalf("MergePreflight stack: %v", err)
	}
	if pf3.HardBlocked() || !pf3.StackBlocked || pf3.BlockedBy != 7002 {
		t.Fatalf("pf3 = %+v, want stack-blocked by 7002, no hard blocks", pf3)
	}
}

func TestLoadKeybindingsNormalisesAndRejectsReserved(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.ConfigPath(), "config_version: 1\nkeybindings:\n  G: \"echo hi\"\n  F5: \"echo f5\"\n  ctrl+X: \"echo x\"\n")
	bindings, err := svc.LoadKeybindings()
	if err != nil {
		t.Fatalf("LoadKeybindings: %v", err)
	}
	if bindings["G"] != "echo hi" || bindings["f5"] != "echo f5" || bindings["ctrl+x"] != "echo x" {
		t.Fatalf("bindings = %v, want normalised keys", bindings)
	}

	// Reserved collision: error (the TUI surfaces it, never crashes).
	writeFile(t, s.ConfigPath(), "config_version: 1\nkeybindings:\n  q: \"echo nope\"\n")
	if _, err := svc.LoadKeybindings(); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("reserved keybinding err = %v, want reserved error", err)
	}
}

func TestRunKeybindingExecutesLogsAndFailsSafe(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.ConfigPath(), "config_version: 1\nkeybindings:\n  G: \"echo x\"\n")
	writeFile(t, s.TrackingPath(), `tracking_version: 1
features:
  - name: F
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
`)
	built, err := svc.HookContextForTest(PRRef{Raw: backend7002}, "keybinding")
	if err != nil {
		t.Fatalf("HookContextForTest: %v", err)
	}
	// Command writes the rendered title + env number into the
	// config dir (the hook cwd) so execution is observable.
	res, err := svc.RunKeybinding(context.Background(),
		`printf %s "$PR_MANAGER_TITLE" > kb-out.txt; printf %s {{pr_url}} >> kb-out.txt`, built.Context)
	if err != nil {
		t.Fatalf("RunKeybinding: %v", err)
	}
	if res.Error != "" || res.ExitCode != 0 {
		t.Fatalf("result = %+v, want clean exit 0", res)
	}
	data, err := os.ReadFile(s.Dir + "/kb-out.txt")
	if err != nil {
		t.Fatalf("kb-out.txt: %v", err)
	}
	if !strings.Contains(string(data), backend7002) {
		t.Fatalf("kb-out = %q, want PR URL from placeholder", data)
	}
	// Logged with via=keybinding.
	entries, err := svc.ActionLogTail(backend7002, 10)
	if err != nil {
		t.Fatalf("ActionLogTail: %v", err)
	}
	if len(entries) != 1 || entries[0].Via != hooks.ViaKeybinding || entries[0].Event != "keybinding" {
		t.Fatalf("log entries = %+v, want one via=keybinding", entries)
	}

	// Render failure (quoted placeholder): Error surfaced, nothing
	// executed, no log record — and no Go error / crash.
	before, _ := svc.ActionLogTail("", 10)
	res2, err := svc.RunKeybinding(context.Background(), `echo "{{title}}"`, built.Context)
	if err != nil {
		t.Fatalf("RunKeybinding render failure err = %v, want nil (result carries it)", err)
	}
	if res2.Error == "" {
		t.Fatalf("quoted placeholder result = %+v, want Error", res2)
	}
	after, _ := svc.ActionLogTail("", 10)
	if len(after) != len(before) {
		t.Fatalf("render failure wrote a log record: before=%d after=%d", len(before), len(after))
	}
}

// A7/D26: keybinding runs resolve the selected row's vars (PR row
// G+F+P, feature/repo row G+F) through the same merge + A6 drop
// rules as poll snapshots, carry PR_MANAGER_SCOPE=keybinding in the
// env and scope=keybinding (via still keybinding) in the log, and
// skip+log a referenced unset var without executing.
func TestRunKeybindingResolvesRowVarsScopeAndUnsetSkip(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.ConfigPath(), `config_version: 1
vars:
  greeting: G
  shared: G
keybindings:
  G: "echo hi"
`)
	writeFile(t, s.TrackingPath(), `tracking_version: 1
features:
  - name: F
    archived: false
    vars:
      feat_only: FVAL
      shared: F
      a-b: one
      a_b: two
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
        vars:
          pr_only: PVAL
          shared: P
`)
	// PR row (G+F+P): feature-only and PR-only vars render, nearer
	// scope wins per key, env form sees the global var, and the
	// scope env is keybinding.
	built, err := svc.HookContextForTest(PRRef{Raw: backend7002}, "keybinding")
	if err != nil {
		t.Fatalf("HookContextForTest: %v", err)
	}
	res, err := svc.RunKeybinding(context.Background(),
		`printf '%s|%s|%s|%s' {{vars.feat_only}} {{vars.pr_only}} {{vars.shared}} "$PR_MANAGER_SCOPE" > kb.txt; printf %s "$PR_MANAGER_VAR_GREETING" > kb-env.txt`,
		built.Context)
	if err != nil {
		t.Fatalf("RunKeybinding PR row: %v", err)
	}
	if res.Error != "" || res.ExitCode != 0 || res.Outcome != "" {
		t.Fatalf("PR-row result = %+v, want clean run", res)
	}
	if res.Scope != "keybinding" {
		t.Errorf("PR-row result scope = %q, want keybinding", res.Scope)
	}
	data, err := os.ReadFile(s.Dir + "/kb.txt")
	if err != nil {
		t.Fatalf("kb.txt: %v", err)
	}
	if string(data) != "FVAL|PVAL|P|keybinding" {
		t.Errorf("kb.txt = %q, want FVAL|PVAL|P|keybinding", data)
	}
	data, err = os.ReadFile(s.Dir + "/kb-env.txt")
	if err != nil || string(data) != "G" {
		t.Errorf("kb-env.txt = %q err=%v, want G (global var via env)", data, err)
	}
	entries, err := svc.ActionLogTail(backend7002, 10)
	if err != nil {
		t.Fatalf("ActionLogTail: %v", err)
	}
	if len(entries) != 1 || entries[0].Via != hooks.ViaKeybinding || entries[0].Scope != "keybinding" {
		t.Fatalf("log entries = %+v, want one via/scope=keybinding", entries)
	}

	// Feature row (G+F, no P): the feature var runs; the PR-only var
	// is unset there, so that command skips without executing and
	// logs skipped_unset_var with scope=keybinding.
	ectx := engine.EventContext{Event: engine.EventName("keybinding"), Feature: "F"}
	res, err = svc.RunKeybinding(context.Background(), `printf %s {{vars.feat_only}} > kb-feat.txt`, ectx)
	if err != nil {
		t.Fatalf("RunKeybinding feature row (set var): %v", err)
	}
	if res.ExitCode != 0 || res.Outcome != "" {
		t.Fatalf("feature-row set-var result = %+v, want clean run with G+F", res)
	}
	res, err = svc.RunKeybinding(context.Background(), `printf %s {{vars.pr_only}} > kb-skip.txt`, ectx)
	if err != nil {
		t.Fatalf("RunKeybinding feature row (unset var): %v", err)
	}
	if res.Outcome != hooks.OutcomeSkippedUnsetVar || res.Var != "pr_only" || res.Scope != "keybinding" {
		t.Errorf("feature-row unset result = %+v, want skipped_unset_var pr_only scope keybinding", res)
	}
	if _, err := os.Stat(s.Dir + "/kb-skip.txt"); !os.IsNotExist(err) {
		t.Errorf("kb-skip.txt exists (err=%v): unset-var keybinding executed", err)
	}
	entries, err = svc.ActionLogTail("", 10)
	if err != nil {
		t.Fatalf("ActionLogTail: %v", err)
	}
	foundSkip := false
	for _, e := range entries {
		if e.Outcome == hooks.OutcomeSkippedUnsetVar && e.Var == "pr_only" && e.Via == hooks.ViaKeybinding && e.Scope == "keybinding" {
			foundSkip = true
		}
	}
	if !foundSkip {
		t.Errorf("log = %+v, want skipped_unset_var pr_only via/scope=keybinding record", entries)
	}

	// A6 drop rules apply to the merged row set: a-b and a_b collide
	// on one env name, so both drop (all colliding keys) and a
	// reference to either is unset on the PR row too.
	res, err = svc.RunKeybinding(context.Background(), `printf %s {{vars.a-b}} > kb-collide.txt`, built.Context)
	if err != nil {
		t.Fatalf("RunKeybinding collision: %v", err)
	}
	if res.Outcome != hooks.OutcomeSkippedUnsetVar || res.Var != "a-b" {
		t.Errorf("collision result = %+v, want skipped_unset_var a-b (colliding keys dropped all)", res)
	}
	if _, err := os.Stat(s.Dir + "/kb-collide.txt"); !os.IsNotExist(err) {
		t.Errorf("kb-collide.txt exists (err=%v): collision-dropped var executed", err)
	}
}

// A7 review probes promoted to shipped tests: RunKeybinding row-var
// resolution edge cases — structural tracking errors refuse to run,
// a missing tracking file resolves G-only, an untracked PR URL falls
// back to the ectx-named feature (G+F, no P), and an archived
// feature's PR resolves vars from its containing archived feature.
func TestRunKeybindingResolutionEdgeCases(t *testing.T) {
	const globalConfig = `config_version: 1
vars:
  greeting: G
keybindings:
  G: "echo hi"
`
	setup := func(t *testing.T, tracking string) (*Service, *store.Store) {
		t.Helper()
		svc, s, _ := newTestService(t, baseTime)
		writeFile(t, s.ConfigPath(), globalConfig)
		if tracking != "" {
			writeFile(t, s.TrackingPath(), tracking)
		}
		return svc, s
	}
	kbCtx := func(prURL, feature string) engine.EventContext {
		return engine.EventContext{Event: engine.EventName("keybinding"), PRURL: prURL, Feature: feature}
	}

	t.Run("StructuralTrackingErrorRefusesToRun", func(t *testing.T) {
		// features is not a list: the tolerant decode's structural
		// abort surfaces as RunKeybinding's Go error — the command
		// never executes and writes no log record.
		svc, s := setup(t, "tracking_version: 1\nfeatures: nope\n")
		res, err := svc.RunKeybinding(context.Background(), `printf %s {{vars.greeting}} > kb.txt`, kbCtx(backend7002, "F"))
		if err == nil {
			t.Fatalf("structural tracking error: err = nil (result %+v), want Go error", res)
		}
		if _, serr := os.Stat(s.Dir + "/kb.txt"); !os.IsNotExist(serr) {
			t.Errorf("kb.txt exists (err=%v): command executed despite structural tracking error", serr)
		}
		entries, lerr := svc.ActionLogTail("", 10)
		if lerr != nil || len(entries) != 0 {
			t.Errorf("log entries = %+v err=%v, want none written", entries, lerr)
		}
	})

	t.Run("MissingTrackingFileResolvesGlobalOnly", func(t *testing.T) {
		svc, s := setup(t, "") // no tracking.yaml at all
		res, err := svc.RunKeybinding(context.Background(), `printf %s {{vars.greeting}} > kb.txt`, kbCtx(backend7002, "F"))
		if err != nil {
			t.Fatalf("missing tracking: %v, want clean G-only run", err)
		}
		if res.ExitCode != 0 || res.Outcome != "" {
			t.Fatalf("missing tracking result = %+v, want clean run", res)
		}
		data, err := os.ReadFile(s.Dir + "/kb.txt")
		if err != nil || string(data) != "G" {
			t.Fatalf("kb.txt = %q err=%v, want G (global var renders with no tracking file)", data, err)
		}
		// No tracking ⇒ no feature vars exist: a feature-var
		// reference is unset and skips (G-only, nothing phantom).
		res, err = svc.RunKeybinding(context.Background(), `printf %s {{vars.feat_only}} > kb-skip.txt`, kbCtx(backend7002, "F"))
		if err != nil {
			t.Fatalf("missing tracking unset var: %v", err)
		}
		if res.Outcome != hooks.OutcomeSkippedUnsetVar || res.Var != "feat_only" {
			t.Errorf("missing tracking unset result = %+v, want skipped_unset_var feat_only", res)
		}
	})

	t.Run("UntrackedURLFallsBackToNamedFeature", func(t *testing.T) {
		svc, s := setup(t, `tracking_version: 1
features:
  - name: F
    archived: false
    vars:
      feat_only: FVAL
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
        vars:
          pr_only: PVAL
`)
		// PRURL is tracked nowhere, but ectx names feature F:
		// resolution falls back to G+F of the named feature.
		ectx := kbCtx("https://github.com/delightiq/diq-backend/pull/9999", "F")
		res, err := svc.RunKeybinding(context.Background(), `printf %s {{vars.feat_only}} > kb.txt`, ectx)
		if err != nil {
			t.Fatalf("untracked URL fallback: %v", err)
		}
		if res.ExitCode != 0 || res.Outcome != "" {
			t.Fatalf("untracked URL fallback result = %+v, want clean run with named feature's vars", res)
		}
		data, err := os.ReadFile(s.Dir + "/kb.txt")
		if err != nil || string(data) != "FVAL" {
			t.Errorf("kb.txt = %q err=%v, want FVAL (named feature's var)", data, err)
		}
		// No P attaches to an untracked URL: the tracked PR's var
		// stays unset on this row.
		res, err = svc.RunKeybinding(context.Background(), `printf %s {{vars.pr_only}} > kb-skip.txt`, ectx)
		if err != nil {
			t.Fatalf("untracked URL PR var: %v", err)
		}
		if res.Outcome != hooks.OutcomeSkippedUnsetVar || res.Var != "pr_only" {
			t.Errorf("untracked URL PR-var result = %+v, want skipped_unset_var pr_only (no P)", res)
		}
	})

	t.Run("ArchivedFeaturePRResolvesContainingFeature", func(t *testing.T) {
		svc, s := setup(t, `tracking_version: 1
features:
  - name: Old
    archived: true
    vars:
      feat_only: AVAL
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
        vars:
          pr_only: PVAL
`)
		// The PR is located by URL across all features, so its
		// containing (archived) feature supplies F even when
		// ectx.Feature is stale — archived suppresses poll
		// fetching, not keybinding row resolution.
		res, err := svc.RunKeybinding(context.Background(), `printf '%s|%s' {{vars.feat_only}} {{vars.pr_only}} > kb.txt`, kbCtx(backend7002, "WrongName"))
		if err != nil {
			t.Fatalf("archived feature PR: %v", err)
		}
		if res.ExitCode != 0 || res.Outcome != "" {
			t.Fatalf("archived feature PR result = %+v, want clean run", res)
		}
		data, err := os.ReadFile(s.Dir + "/kb.txt")
		if err != nil || string(data) != "AVAL|PVAL" {
			t.Errorf("kb.txt = %q err=%v, want AVAL|PVAL (containing archived feature + PR vars)", data, err)
		}
	})
}

func TestDaemonStatusAndActionLogTailCore(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.ConfigPath(), "config_version: 1\npoll_interval_seconds: 90\n")
	polledAt := baseTime.Add(-time.Minute)
	st := &store.State{StateVersion: 1, GeneratedAt: &polledAt, PRs: map[string]store.StatePR{}}
	if err := s.SaveState(st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	if err := os.WriteFile(s.DaemonPIDPath(), []byte("999999\n"), 0o644); err != nil {
		t.Fatalf("pidfile: %v", err)
	}
	status, err := svc.DaemonStatus()
	if err != nil {
		t.Fatalf("DaemonStatus: %v", err)
	}
	if status.ConfigDir != s.Dir || status.PIDFilePID == nil || *status.PIDFilePID != 999999 || status.Running {
		t.Fatalf("status = %+v, want pid 999999 not running", status)
	}
	if status.LastPollAt == nil || !status.LastPollAt.Equal(polledAt) {
		t.Fatalf("last poll = %v, want %v", status.LastPollAt, polledAt)
	}
	if status.PollIntervalSeconds != 90 {
		t.Fatalf("interval = %d, want 90", status.PollIntervalSeconds)
	}
}
