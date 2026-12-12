package hooks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pr-manager/internal/engine"
	"pr-manager/internal/store"
)

// SPEC-ACTIONS T2 tests: plain render, pair precedence, notify
// dispatch, platform argv/env via the fake seam, missing-tool and
// cap records, and the log round-trip. No test ever sends a real
// notification: the seam is always faked or PATH is faked empty.

type fakeNotifier struct {
	calls int
	argv  []string
	env   []string
	code  int
	err   error
	// honorCtx blocks until ctx is done, then returns ctx.Err()
	// (the parent-cancel path; the cap path returns the sentinel
	// after checking a ~10s deadline is present).
	honorCtx bool
}

func (f *fakeNotifier) exec(ctx context.Context, argv []string, env []string) (int, error) {
	f.calls++
	f.argv = append([]string(nil), argv...)
	f.env = append([]string(nil), env...)
	if f.honorCtx {
		if _, ok := ctx.Deadline(); !ok {
			return -1, fmt.Errorf("no deadline on notify ctx")
		}
		<-ctx.Done()
		return -1, ctx.Err()
	}
	if f.err != nil && errors.Is(f.err, context.DeadlineExceeded) {
		if _, ok := ctx.Deadline(); !ok {
			return -1, fmt.Errorf("no deadline on notify ctx")
		}
	}
	return f.code, f.err
}

func setNotifyGOOS(t *testing.T, goos string) {
	t.Helper()
	old := notifyGOOS
	notifyGOOS = goos
	t.Cleanup(func() { notifyGOOS = old })
}

func notifyRun(ectx engine.EventContext, vars store.VarMap, title, body string) engine.ResolvedRun {
	return engine.ResolvedRun{
		Scope: engine.ScopePR, Feature: "Entity resolution",
		Kind: "notify", NotifyTitle: title, NotifyBody: body, TimeoutSeconds: 0,
		Context: ectx, Vars: vars,
	}
}

func envValue(env []string, key string) (string, bool) {
	for _, kv := range env {
		if strings.HasPrefix(kv, key+"=") {
			return strings.TrimPrefix(kv, key+"="), true
		}
	}
	return "", false
}

func TestRenderPlainNoEscapingLiteralText(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	ectx.Title = "x' $(id) `whoami`"
	vars := mustVars(t, "greeting: hello $world 'q'\n")
	got, err := RenderPlain(`'{{title}}' $PR_MANAGER_VAR_X \{{pr_number}} {{vars.greeting}} "dq"`, ectx, vars)
	if err != nil {
		t.Fatalf("RenderPlain: %v", err)
	}
	want := `'x' $(id) ` + "`whoami`" + `' $PR_MANAGER_VAR_X \7002 hello $world 'q' "dq"`
	if got != want {
		t.Errorf("RenderPlain = %q\nwant        %q", got, want)
	}
	// Unset var -> UnsetVarError naming the key.
	if _, err := RenderPlain("{{vars.nope}}", ectx, vars); err == nil {
		t.Fatal("RenderPlain with unset var: want error")
	} else {
		var unset *UnsetVarError
		if !errors.As(err, &unset) || unset.Var != "nope" {
			t.Errorf("err = %v, want UnsetVarError{nope}", err)
		}
	}
	// Unknown fixed placeholder -> render error (runtime parity).
	if _, err := RenderPlain("{{bogus}}", ectx, vars); err == nil || !strings.Contains(err.Error(), "unknown placeholder") {
		t.Errorf("RenderPlain unknown placeholder err = %v, want unknown-placeholder render error", err)
	}
}

func TestRenderPlainPairPrecedence(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	// Cyclic title var + unset body var -> skipped_unset_var wins
	// (all-missing check first across title+body).
	vars := cyclicVars(t)
	_, _, err := RenderPlainPair("{{vars.self}}", "{{vars.missing}}", ectx, vars)
	var unset *UnsetVarError
	if !errors.As(err, &unset) || unset.Var != "missing" {
		t.Fatalf("pair err = %v, want UnsetVarError{missing}", err)
	}
	// Title refs before body refs for the first missing var.
	_, _, err = RenderPlainPair("{{vars.tmiss}}", "{{vars.bmiss}}", ectx, vars)
	if !errors.As(err, &unset) || unset.Var != "tmiss" {
		t.Fatalf("pair err = %v, want UnsetVarError{tmiss}", err)
	}
	// Render errors are title-first once nothing is missing.
	_, _, err = RenderPlainPair("{{vars.self}}", "{{bogus}}", ectx, vars)
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("pair err = %v, want title cycle render error", err)
	}
}

func TestNotifyExecutedViaFakeSeamDarwinEnvOnly(t *testing.T) {
	setNotifyGOOS(t, "darwin")
	dir := t.TempDir()
	ectx := testContext(dir)
	vars := mustVars(t, "empty: \"\"\nwho: world\n")
	fake := &fakeNotifier{code: 0}
	r := testRunner(t, dir, store.Config{})
	r.ExecNotify = fake.exec
	ev := snapshotEvent(ectx,
		notifyRun(ectx, vars, "{{vars.empty}}", "hello {{vars.who}} #{{pr_number}}"),
	)
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	if len(results) != 1 || len(results[0].Commands) != 1 {
		t.Fatalf("results = %+v, want 1x1", results)
	}
	cmd := results[0].Commands[0]
	if cmd.Error != "" || cmd.ExitCode != 0 || cmd.TimedOut {
		t.Errorf("cmd = %+v, want clean executed notify", cmd)
	}
	if cmd.Kind != "notify" || cmd.Command != "" || cmd.NotifyTitle != "{{vars.empty}}" || cmd.NotifyBody != "hello {{vars.who}} #{{pr_number}}" {
		t.Errorf("cmd kind/payload = %+v", cmd)
	}
	// Empty rendered title -> effective pr-manager everywhere.
	if cmd.RenderedNotifyTitle != "pr-manager" || cmd.RenderedCommand != "hello world #7002" {
		t.Errorf("rendered = %q/%q, want pr-manager / hello world #7002", cmd.RenderedNotifyTitle, cmd.RenderedCommand)
	}
	if fake.calls != 1 {
		t.Fatalf("fake calls = %d, want 1", fake.calls)
	}
	wantArgv := []string{"osascript", "-e", `display notification (system attribute "PR_MANAGER_NOTIFY_BODY") with title (system attribute "PR_MANAGER_NOTIFY_TITLE")`}
	if len(fake.argv) != len(wantArgv) {
		t.Fatalf("argv = %q, want %q", fake.argv, wantArgv)
	}
	for i := range wantArgv {
		if fake.argv[i] != wantArgv[i] {
			t.Errorf("argv[%d] = %q, want %q", i, fake.argv[i], wantArgv[i])
		}
	}
	for _, arg := range fake.argv {
		if strings.Contains(arg, "hello world") || strings.Contains(arg, "pr-manager") && arg != "pr-manager" {
			t.Errorf("user text leaked into argv %q", arg)
		}
	}
	if v, ok := envValue(fake.env, "PR_MANAGER_NOTIFY_TITLE"); !ok || v != "pr-manager" {
		t.Errorf("env title = %q ok=%v, want pr-manager", v, ok)
	}
	if v, ok := envValue(fake.env, "PR_MANAGER_NOTIFY_BODY"); !ok || v != "hello world #7002" {
		t.Errorf("env body = %q ok=%v", v, ok)
	}
	// Log record mirrors the result contract.
	entries := readLogEntries(t, dir)
	if len(entries) != 1 {
		t.Fatalf("log entries = %+v, want 1", entries)
	}
	e := entries[0]
	if e.Kind != "notify" || e.RenderedNotifyTitle != "pr-manager" || e.RenderedCommand != "hello world #7002" || e.TimedOut || e.ExitCode != 0 {
		t.Errorf("log entry = %+v", e)
	}
	if e.Command != "" || e.NotifyTitle != "{{vars.empty}}" {
		t.Errorf("log raw fields = %+v", e)
	}
}

// With PR_MANAGER_NOTIFY_HELPER pointing at a bundled helper
// executable, darwin prefers it (argv = [helper], text via env only)
// over the osascript fallback.
func TestNotifyDarwinPrefersBundledHelper(t *testing.T) {
	setNotifyGOOS(t, "darwin")
	dir := t.TempDir()
	helper := filepath.Join(dir, "pr-manager-notify")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PR_MANAGER_NOTIFY_HELPER", helper)
	ectx := testContext(dir)
	vars := mustVars(t, "who: world\n")
	fake := &fakeNotifier{code: 0}
	r := testRunner(t, dir, store.Config{})
	r.ExecNotify = fake.exec
	ev := snapshotEvent(ectx,
		notifyRun(ectx, vars, "hi", "hello {{vars.who}}"),
	)
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	if len(results) != 1 || len(results[0].Commands) != 1 {
		t.Fatalf("results = %+v, want 1x1", results)
	}
	if len(fake.argv) != 1 || fake.argv[0] != helper {
		t.Fatalf("argv = %q, want [%s]", fake.argv, helper)
	}
	if v, ok := envValue(fake.env, "PR_MANAGER_NOTIFY_TITLE"); !ok || v != "hi" {
		t.Errorf("env title = %q ok=%v, want hi", v, ok)
	}
	if v, ok := envValue(fake.env, "PR_MANAGER_NOTIFY_BODY"); !ok || v != "hello world" {
		t.Errorf("env body = %q ok=%v, want hello world", v, ok)
	}
}

func TestNotifyExecutedViaFakeSeamLinuxArgv(t *testing.T) {
	setNotifyGOOS(t, "linux")
	dir := t.TempDir()
	ectx := testContext(dir)
	fake := &fakeNotifier{code: 3} // non-zero exit: recorded, no Error
	r := testRunner(t, dir, store.Config{})
	r.ExecNotify = fake.exec
	ev := snapshotEvent(ectx, notifyRun(ectx, nil, "My Title", "Body text"))
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	cmd := results[0].Commands[0]
	if cmd.ExitCode != 3 || cmd.Error != "" || cmd.TimedOut {
		t.Errorf("cmd = %+v, want exit 3 no error", cmd)
	}
	wantArgv := []string{"notify-send", "-a", "pr-manager", "My Title", "Body text"}
	if strings.Join(fake.argv, "\x00") != strings.Join(wantArgv, "\x00") {
		t.Errorf("argv = %q, want %q", fake.argv, wantArgv)
	}
	if cmd.RenderedNotifyTitle != "My Title" {
		t.Errorf("RenderedNotifyTitle = %q, want My Title", cmd.RenderedNotifyTitle)
	}
}

func TestNotifyUnsetAndEmptyNeverCallNotifier(t *testing.T) {
	setNotifyGOOS(t, "linux")
	dir := t.TempDir()
	ectx := testContext(dir)
	vars := mustVars(t, "empty: \"\"\n")
	fake := &fakeNotifier{}
	r := testRunner(t, dir, store.Config{})
	r.ExecNotify = fake.exec
	ev := snapshotEvent(ectx,
		notifyRun(ectx, vars, "T", "{{vars.missing}}"),
		notifyRun(ectx, vars, "ET", "{{vars.empty}}"),
		notifyRun(ectx, vars, "", "  {{vars.empty}}  "),
	)
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	cmds := results[0].Commands
	if len(cmds) != 3 {
		t.Fatalf("cmds = %+v, want 3", cmds)
	}
	if fake.calls != 0 {
		t.Errorf("fake calls = %d, want 0 (unset/empty never call)", fake.calls)
	}
	if cmds[0].Outcome != OutcomeSkippedUnsetVar || cmds[0].Var != "missing" || cmds[0].RenderedCommand != "" || cmds[0].RenderedNotifyTitle != "" {
		t.Errorf("unset cmd = %+v", cmds[0])
	}
	if cmds[0].NotifyBody != "{{vars.missing}}" {
		t.Errorf("unset cmd raw = %+v", cmds[0])
	}
	if cmds[1].Outcome != OutcomeSkippedEmpty || cmds[1].Var != "" || cmds[1].RenderedNotifyTitle != "ET" || cmds[1].RenderedCommand != "" {
		t.Errorf("empty cmd = %+v", cmds[1])
	}
	if cmds[2].Outcome != OutcomeSkippedEmpty || cmds[2].RenderedNotifyTitle != "" {
		t.Errorf("empty-title cmd = %+v, want no rendered title", cmds[2])
	}
	entries := readLogEntries(t, dir)
	if len(entries) != 3 {
		t.Fatalf("log = %+v, want 3 skip records", entries)
	}
	if entries[0].Outcome != OutcomeSkippedUnsetVar || entries[0].Kind != "notify" || entries[0].NotifyTitle != "T" {
		t.Errorf("log[0] = %+v", entries[0])
	}
	if entries[1].Outcome != OutcomeSkippedEmpty || entries[1].RenderedNotifyTitle != "ET" {
		t.Errorf("log[1] = %+v", entries[1])
	}
}

func TestNotifyPairPrecedenceRunnerAndUnknownPlaceholder(t *testing.T) {
	setNotifyGOOS(t, "linux")
	dir := t.TempDir()
	ectx := testContext(dir)
	fake := &fakeNotifier{}
	r := testRunner(t, dir, store.Config{})
	r.ExecNotify = fake.exec
	ev := snapshotEvent(ectx,
		// Cyclic title var + unset body var -> skipped_unset_var.
		notifyRun(ectx, cyclicVars(t), "{{vars.self}}", "{{vars.missing}}"),
		// Unknown fixed placeholder at runtime -> render error only.
		notifyRun(ectx, nil, "{{bogus}}", "ok"),
	)
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	cmds := results[0].Commands
	if cmds[0].Outcome != OutcomeSkippedUnsetVar || cmds[0].Var != "missing" || cmds[0].Error != "" {
		t.Errorf("precedence cmd = %+v, want skipped_unset_var/missing", cmds[0])
	}
	if cmds[1].Error == "" || !strings.Contains(cmds[1].Error, "unknown placeholder") || cmds[1].Outcome != "" {
		t.Errorf("unknown-placeholder cmd = %+v, want render error only", cmds[1])
	}
	if fake.calls != 0 {
		t.Errorf("fake calls = %d, want 0", fake.calls)
	}
	entries := readLogEntries(t, dir)
	if len(entries) != 1 || entries[0].Outcome != OutcomeSkippedUnsetVar {
		t.Errorf("log = %+v, want only the skipped_unset_var record (render error writes none)", entries)
	}
}

func TestNotifyCapMappingDeadlineAndCanceled(t *testing.T) {
	setNotifyGOOS(t, "linux")
	dir := t.TempDir()
	ectx := testContext(dir)

	// DeadlineExceeded (cap) via a ctx-honouring fake.
	fake := &fakeNotifier{err: fmt.Errorf("wait: %w", context.DeadlineExceeded)}
	r := testRunner(t, dir, store.Config{})
	r.ExecNotify = fake.exec
	results := r.RunSnapshot(context.Background(), []engine.Event{snapshotEvent(ectx, notifyRun(ectx, nil, "T", "B"))})
	cmd := results[0].Commands[0]
	if cmd.Error != "notify timed out after 10s" || cmd.ExitCode != ExitCodeNotRun || cmd.TimedOut {
		t.Errorf("cap cmd = %+v, want timed-out-after-10s error, exit -1, timed_out false", cmd)
	}

	// Parent cancel propagates through the child ctx to the seam.
	parent, cancel := context.WithCancel(context.Background())
	fake2 := &fakeNotifier{honorCtx: true}
	r2 := testRunner(t, dir, store.Config{})
	r2.ExecNotify = fake2.exec
	cancel()
	results = r2.RunSnapshot(parent, []engine.Event{snapshotEvent(ectx, notifyRun(ectx, nil, "T", "B"))})
	if len(results) == 0 || len(results[0].Commands) == 0 {
		t.Fatalf("results = %+v, want 1 command", results)
	}
	cmd = results[0].Commands[0]
	if cmd.Error != "notify aborted: context canceled" || cmd.ExitCode != ExitCodeNotRun || cmd.TimedOut {
		t.Errorf("canceled cmd = %+v, want aborted error, exit -1, timed_out false", cmd)
	}
	// Both failures appended log records with rendered fields set.
	entries := readLogEntries(t, dir)
	if len(entries) != 2 {
		t.Fatalf("log = %+v, want 2 failure records", entries)
	}
	for _, e := range entries {
		if e.Kind != "notify" || e.ExitCode != ExitCodeNotRun || e.TimedOut || e.RenderedCommand != "B" || e.RenderedNotifyTitle != "T" {
			t.Errorf("log entry = %+v", e)
		}
	}
}

func TestNotifyMissingToolFakePATH(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	emptyBin := t.TempDir()
	t.Setenv("PATH", emptyBin)
	for _, tc := range []struct{ goos, wantErr string }{
		{"darwin", "notify: osascript not found in PATH"},
		{"linux", "notify-send not found in PATH"},
	} {
		setNotifyGOOS(t, tc.goos)
		r := testRunner(t, dir, store.Config{})
		// ExecNotify nil: real-exec path, LookPath consults fake PATH.
		results := r.RunSnapshot(context.Background(), []engine.Event{snapshotEvent(ectx, notifyRun(ectx, nil, "T", "B"))})
		cmd := results[0].Commands[0]
		if cmd.Error != tc.wantErr || cmd.ExitCode != ExitCodeNotRun || cmd.TimedOut {
			t.Errorf("%s cmd = %+v, want %q exit -1", tc.goos, cmd, tc.wantErr)
		}
	}
	entries := readLogEntries(t, dir)
	if len(entries) != 2 {
		t.Fatalf("log = %+v, want 2 missing-tool records", entries)
	}
	for _, e := range entries {
		if e.Kind != "notify" || e.ExitCode != ExitCodeNotRun || e.TimedOut || e.RenderedCommand != "B" {
			t.Errorf("log entry = %+v", e)
		}
	}
}

func TestNotifyUnsupportedGOOS(t *testing.T) {
	setNotifyGOOS(t, "windows")
	dir := t.TempDir()
	ectx := testContext(dir)
	r := testRunner(t, dir, store.Config{})
	results := r.RunSnapshot(context.Background(), []engine.Event{snapshotEvent(ectx, notifyRun(ectx, nil, "T", "B"))})
	cmd := results[0].Commands[0]
	if cmd.Error != "notify unsupported on windows" || cmd.ExitCode != ExitCodeNotRun {
		t.Errorf("cmd = %+v", cmd)
	}
}

func TestNotifyLegacyRunOneDispatchBeforeTimeout(t *testing.T) {
	setNotifyGOOS(t, "linux")
	dir := t.TempDir()
	ectx := testContext(dir)
	fake := &fakeNotifier{}
	cfg := store.Config{
		HookDefaults: store.HookDefaultsConfig{TimeoutSeconds: 7},
		Hooks: map[string][]store.HookConfig{
			"ci_failed": {
				{Notify: &store.NotifyConfig{Body: "legacy body"}},
				{Command: "true"},
			},
		},
	}
	r := testRunner(t, dir, cfg)
	r.ExecNotify = fake.exec
	results := r.RunEvents(context.Background(), []engine.Event{{Name: engine.EventCIFailed, Context: ectx}})
	cmds := results[0].Commands
	if len(cmds) != 2 || cmds[0].Kind != "notify" || cmds[0].ExitCode != 0 || fake.calls != 1 {
		t.Fatalf("cmds = %+v fake calls=%d, want legacy notify executed via seam", cmds, fake.calls)
	}
	if cmds[0].RenderedNotifyTitle != "pr-manager" {
		t.Errorf("legacy title = %q, want pr-manager fallback", cmds[0].RenderedNotifyTitle)
	}
}

func TestNotifyLogRoundTripAndOldLines(t *testing.T) {
	setNotifyGOOS(t, "linux")
	dir := t.TempDir()
	ectx := testContext(dir)
	fake := &fakeNotifier{}
	r := testRunner(t, dir, store.Config{})
	r.ExecNotify = fake.exec
	ev := snapshotEvent(ectx,
		engine.ResolvedRun{Scope: engine.ScopeGlobal, Feature: "f", Kind: "command", Command: "echo hi", TimeoutSeconds: 5, Context: ectx},
		notifyRun(ectx, nil, "T", "B"),
	)
	r.RunSnapshot(context.Background(), []engine.Event{ev})

	rawBefore, err := os.ReadFile(LogPath(dir))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(rawBefore), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("log lines = %d, want 2\n%s", len(lines), rawBefore)
	}
	if strings.Contains(lines[0], `"kind"`) || strings.Contains(lines[0], "notify") {
		t.Errorf("command log line not byte-identical shape: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"kind":"notify"`) || !strings.Contains(lines[1], `"rendered_notify_title":"T"`) || !strings.Contains(lines[1], `"notify_body":"B"`) {
		t.Errorf("notify log line = %s", lines[1])
	}
	entries := readLogEntries(t, dir)
	if len(entries) != 2 || entries[0].Kind != "command" || entries[1].Kind != "notify" {
		t.Fatalf("entries = %+v, want command+notify kinds", entries)
	}
	// Old line (no kind) on disk reads as command; file bytes unchanged.
	old := `{"ts":"2026-12-11T12:00:00Z","event":"ci_failed","pr_url":"","rendered_command":"echo old","exit_code":0,"timed_out":false,"duration_ms":1,"stdout_tail":"","stderr_tail":"","via":"daemon"}` + "\n"
	if err := os.WriteFile(LogPath(dir), append(rawBefore, old...), 0o644); err != nil {
		t.Fatalf("append old line: %v", err)
	}
	before, _ := os.ReadFile(LogPath(dir))
	entries = readLogEntries(t, dir)
	if len(entries) != 3 || entries[2].Kind != "command" || entries[2].RenderedCommand != "echo old" {
		t.Fatalf("entries = %+v, want old line read as command", entries)
	}
	after, _ := os.ReadFile(LogPath(dir))
	if string(before) != string(after) {
		t.Errorf("log file changed on read:\nbefore %q\nafter  %q", before, after)
	}
	if !strings.Contains(string(after), `"rendered_command":"echo old"`) || strings.Contains(strings.Split(string(after), "\n")[2], `"kind"`) {
		t.Errorf("old line on disk changed:\n%s", after)
	}
}
