package core

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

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
