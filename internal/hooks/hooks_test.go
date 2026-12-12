package hooks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pr-manager/internal/engine"
	"pr-manager/internal/store"
)

// Task 9 hooks runner tests (SPEC sections 8.2, 8.3, 8.5): hostile
// values cannot inject through bare placeholders (stub-recorded
// execution in a temp dir proves the quoting), PR_MANAGER_* env vars reach
// a temp script verbatim, timeouts kill the process group, a failing
// command does not stop the next one, and the no-hooks event is
// logged as event-detected.

func intPtr(v int) *int { return &v }

func testContext(dir string) engine.EventContext {
	return engine.EventContext{
		Event:           engine.EventCIFailed,
		PRURL:           "https://github.com/delightiq/diq-backend/pull/7002",
		Number:          7002,
		Title:           "email/meeting APIs v2",
		Repo:            "delightiq/diq-backend",
		Feature:         "Entity resolution",
		Reviewers:       []string{"carol", "backend-reviewers"},
		FailingChecks:   []string{"build", "lint"},
		UnresolvedCount: 3,
		WaitingHours:    49,
		Status:          engine.StatusCIFailed,
		StackPosition:   2,
		BlockedBy:       7001,
		ConfigDir:       dir,
	}
}

func testRunner(t *testing.T, dir string, cfg store.Config) *Runner {
	t.Helper()
	s, err := store.New(dir)
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	s.LockPollInterval = 5 * time.Millisecond
	return &Runner{Store: s, Dir: dir, Config: cfg}
}

func readLogEntries(t *testing.T, dir string) []LogEntry {
	t.Helper()
	entries, err := ReadTail(LogPath(dir), "", 1000)
	if err != nil {
		t.Fatalf("ReadTail: %v", err)
	}
	return entries
}

func TestHostileTitleCannotInjectThroughBarePlaceholder(t *testing.T) {
	cases := []struct {
		name  string
		title string
	}{
		{name: "quote and command substitution", title: "x' $(id)"},
		{name: "quote breakout attempt", title: "x'; echo pwned > hacked.txt; echo '"},
		{name: "backticks and semicolon", title: "`id`; touch hacked2.txt"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ectx := testContext(dir)
			ectx.Title = tc.title
			cfg := store.Config{Hooks: map[string][]store.HookConfig{
				"ci_failed": {{Command: "printf %s {{title}} > out.txt"}},
			}}
			r := testRunner(t, dir, cfg)
			results := r.RunEvents(context.Background(), []engine.Event{{Name: engine.EventCIFailed, Context: ectx}})
			if len(results) != 1 || len(results[0].Commands) != 1 {
				t.Fatalf("results = %+v, want one event one command", results)
			}
			cmd := results[0].Commands[0]
			if cmd.Error != "" {
				t.Fatalf("command error = %q, want none; rendered=%q", cmd.Error, cmd.RenderedCommand)
			}
			if cmd.ExitCode != 0 {
				t.Fatalf("exit code = %d, want 0 (stderr tail %q)", cmd.ExitCode, cmd.StderrTail)
			}
			got, err := os.ReadFile(filepath.Join(dir, "out.txt"))
			if err != nil {
				t.Fatalf("read out.txt: %v", err)
			}
			if string(got) != tc.title {
				t.Errorf("out.txt = %q, want the literal hostile title %q (quoting failed)", got, tc.title)
			}
			for _, hacked := range []string{"hacked.txt", "hacked2.txt"} {
				if _, err := os.Stat(filepath.Join(dir, hacked)); !os.IsNotExist(err) {
					t.Errorf("%s exists (injection succeeded)", hacked)
				}
			}
		})
	}
}

func TestRenderEscapesAndEmptyTokens(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	ectx.Reviewer = ""
	ectx.BlockedBy = 0
	got, err := Render("echo {{reviewer}} {{blocked_by}} {{pr_number}} {{waiting}} {{title}}", ectx)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	want := "echo '' '' '7002' '49' 'email/meeting APIs v2'"
	if got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}

	// A single quote inside a value escapes as '\'' and the value
	// otherwise stays literal.
	ectx.Title = "it's $(id)"
	got, err = Render("echo {{title}}", ectx)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if want := `echo 'it'\''s $(id)'`; got != want {
		t.Errorf("Render hostile = %q, want %q", got, want)
	}

	// Adjacent concatenation forms from SPEC 8.2 render as expected.
	got, err = Render("--flag={{title}} {{config_dir}}/notify.sh", ectx)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if want := "--flag='it'\\''s $(id)' '" + dir + "'/notify.sh"; got != want {
		t.Errorf("Render adjacent = %q, want %q", got, want)
	}
}

func TestRenderFailsSafeOnQuotedUnknownAndUnterminated(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	bad := []string{
		"printf %s '{{title}}' > out.txt",
		`printf %s "Hello {{title}}" > out.txt`,
		"printf %s {{bogus}} > out.txt",
		"printf %s {{title > out.txt",
		"printf %s {{}} > out.txt",
	}
	for _, command := range bad {
		if _, err := Render(command, ectx); err == nil {
			t.Errorf("Render(%q) succeeded, want error (fail safe, no execution)", command)
		}
	}
	// The runner must not execute a command it cannot render, and
	// must not write an actions.log execution record for it.
	cfg := store.Config{Hooks: map[string][]store.HookConfig{
		"ci_failed": {{Command: bad[1]}},
	}}
	r := testRunner(t, dir, cfg)
	results := r.RunEvents(context.Background(), []engine.Event{{Name: engine.EventCIFailed, Context: ectx}})
	cmd := results[0].Commands[0]
	if cmd.Error == "" {
		t.Errorf("result error empty, want render failure surfaced")
	}
	if len(readLogEntries(t, dir)) != 0 {
		t.Errorf("actions.log has entries for a command that never executed")
	}
	if _, err := os.Stat(filepath.Join(dir, "out.txt")); !os.IsNotExist(err) {
		t.Errorf("out.txt exists: unrenderable command was executed")
	}
}

func TestEnvVarsVisibleToTempScript(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"printf '%s|%s|%s|%s|%s|%s' \"$PR_MANAGER_TITLE\" \"$PR_MANAGER_PR_URL\" \"$PR_MANAGER_CONFIG_DIR\" \"$PR_MANAGER_REVIEWERS\" \"$PR_MANAGER_FAILING_CHECKS\" \"$PR_MANAGER_BLOCKED_BY\" > env.txt\n"
	if err := os.WriteFile(filepath.Join(dir, "env.sh"), []byte(script), 0o755); err != nil {
		t.Fatalf("write env.sh: %v", err)
	}
	ectx := testContext(dir)
	ectx.Title = "a b'c $(id)"
	cfg := store.Config{Hooks: map[string][]store.HookConfig{
		"ci_failed": {
			{Command: "{{config_dir}}/env.sh"},
			{Command: "printf %s \"$PR_MANAGER_EVENT:$PR_MANAGER_WAITING_HOURS:$PR_MANAGER_STATUS\""},
		},
	}}
	r := testRunner(t, dir, cfg)
	results := r.RunEvents(context.Background(), []engine.Event{{Name: engine.EventCIFailed, Context: ectx}})
	for i, cmd := range results[0].Commands {
		if cmd.Error != "" || cmd.ExitCode != 0 {
			t.Fatalf("command %d: error=%q exit=%d stderr=%q", i, cmd.Error, cmd.ExitCode, cmd.StderrTail)
		}
	}
	got, err := os.ReadFile(filepath.Join(dir, "env.txt"))
	if err != nil {
		t.Fatalf("read env.txt: %v", err)
	}
	want := ectx.Title + "|" + ectx.PRURL + "|" + dir + "|carol,backend-reviewers|build,lint|7001"
	if string(got) != want {
		t.Errorf("env.txt = %q, want %q", got, want)
	}
	if tail := results[0].Commands[1].StdoutTail; tail != "ci_failed:49:ci_failed" {
		t.Errorf("second command stdout = %q, want %q", tail, "ci_failed:49:ci_failed")
	}
	// A stale inherited PR_MANAGER_* must not leak: EnvFor drops them all.
	t.Setenv("PR_MANAGER_TITLE", "stale")
	env := EnvFor(testContext(dir))
	for _, kv := range env {
		if strings.HasPrefix(kv, "PR_MANAGER_TITLE=") && kv != "PR_MANAGER_TITLE=email/meeting APIs v2" {
			t.Errorf("EnvFor leaked stale PR_MANAGER_TITLE: %q", kv)
		}
	}
}

func TestTimeoutKillsSleepAndLogs(t *testing.T) {
	dir := t.TempDir()
	cfg := store.Config{Hooks: map[string][]store.HookConfig{
		"ci_failed": {{Command: "sleep 30", TimeoutSeconds: intPtr(1)}},
	}}
	r := testRunner(t, dir, cfg)
	start := time.Now()
	results := r.RunEvents(context.Background(), []engine.Event{{Name: engine.EventCIFailed, Context: testContext(dir)}})
	elapsed := time.Since(start)
	cmd := results[0].Commands[0]
	if !cmd.TimedOut {
		t.Fatalf("timed_out = false, want true (result %+v)", cmd)
	}
	if cmd.ExitCode != ExitCodeNotRun {
		t.Errorf("exit code = %d, want %d (killed)", cmd.ExitCode, ExitCodeNotRun)
	}
	if elapsed > 10*time.Second {
		t.Errorf("RunEvents took %s; the sleep was not killed at the 1s timeout", elapsed)
	}
	entries := readLogEntries(t, dir)
	if len(entries) != 1 || !entries[0].TimedOut {
		t.Fatalf("log = %+v, want one timed_out entry", entries)
	}
}

func TestFailingCommandDoesNotStopNext(t *testing.T) {
	dir := t.TempDir()
	cfg := store.Config{Hooks: map[string][]store.HookConfig{
		"ci_failed": {
			{Command: "printf out; printf err >&2; exit 3"},
			{Command: "printf second > marker.txt"},
		},
	}}
	r := testRunner(t, dir, cfg)
	results := r.RunEvents(context.Background(), []engine.Event{{Name: engine.EventCIFailed, Context: testContext(dir)}})
	if len(results[0].Commands) != 2 {
		t.Fatalf("commands = %+v, want 2", results[0].Commands)
	}
	first, second := results[0].Commands[0], results[0].Commands[1]
	if first.ExitCode != 3 {
		t.Errorf("first exit = %d, want 3", first.ExitCode)
	}
	if first.StdoutTail != "out" || first.StderrTail != "err" {
		t.Errorf("first tails = %q/%q, want out/err", first.StdoutTail, first.StderrTail)
	}
	if first.Error != "" {
		t.Errorf("first error = %q, want empty (non-zero exit is data)", first.Error)
	}
	if second.ExitCode != 0 {
		t.Errorf("second exit = %d, want 0", second.ExitCode)
	}
	if _, err := os.Stat(filepath.Join(dir, "marker.txt")); err != nil {
		t.Errorf("second command did not run: %v", err)
	}
	entries := readLogEntries(t, dir)
	if len(entries) != 2 || entries[0].ExitCode != 3 || entries[1].ExitCode != 0 {
		t.Fatalf("log = %+v, want exit 3 then exit 0", entries)
	}
	if entries[0].Via != ViaDaemon {
		t.Errorf("via = %q, want %q", entries[0].Via, ViaDaemon)
	}
}

func TestNoHooksLogsEventDetected(t *testing.T) {
	dir := t.TempDir()
	r := testRunner(t, dir, store.Config{})
	results := r.RunEvents(context.Background(), []engine.Event{{Name: engine.EventReviewApproved, Context: testContext(dir)}})
	if len(results) != 1 {
		t.Fatalf("results = %+v", results)
	}
	res := results[0]
	if !res.NoHooks {
		t.Errorf("NoHooks = false, want true")
	}
	if len(res.Commands) != 0 {
		t.Errorf("Commands = %+v, want none", res.Commands)
	}
	entries := readLogEntries(t, dir)
	if len(entries) != 1 {
		t.Fatalf("log entries = %+v, want the synthesised record", entries)
	}
	e := entries[0]
	if e.RenderedCommand != NoHooksRenderedCommand || e.Event != "review_approved" || e.Via != ViaDaemon {
		t.Errorf("entry = %+v, want event-detected record via daemon", e)
	}
}

func TestRunEventsPreservesOrderAndHooksTestVia(t *testing.T) {
	dir := t.TempDir()
	cfg := store.Config{Hooks: map[string][]store.HookConfig{
		"ci_failed":       {{Command: "true"}},
		"review_approved": {{Command: "true"}},
	}}
	r := testRunner(t, dir, cfg)
	ctx1 := testContext(dir)
	ctx2 := testContext(dir)
	ctx2.Event = engine.EventReviewApproved
	results := r.RunEvents(context.Background(), []engine.Event{
		{Name: engine.EventReviewApproved, Context: ctx2},
		{Name: engine.EventCIFailed, Context: ctx1},
	})
	if results[0].Event != "review_approved" || results[1].Event != "ci_failed" {
		t.Fatalf("order = %q, %q; want given order", results[0].Event, results[1].Event)
	}
	// hooks-test style run records via=hooks-test.
	res := r.RunEvent(context.Background(), engine.Event{Name: engine.EventCIFailed, Context: ctx1}, ViaHooksTest)
	if len(res.Commands) != 1 || res.Commands[0].ExitCode != 0 {
		t.Fatalf("hooks-test run = %+v", res)
	}
	entries := readLogEntries(t, dir)
	if len(entries) != 3 || entries[2].Via != ViaHooksTest {
		t.Fatalf("log = %+v, want third entry via=hooks-test", entries)
	}
}

func TestEffectiveTimeoutResolution(t *testing.T) {
	cfg := store.Config{}
	cfg.HookDefaults.TimeoutSeconds = 12
	cases := []struct {
		hook store.HookConfig
		cfg  store.Config
		want int
	}{
		{store.HookConfig{}, store.Config{}, 30},
		{store.HookConfig{}, cfg, 12},
		{store.HookConfig{TimeoutSeconds: intPtr(5)}, cfg, 5},
		{store.HookConfig{TimeoutSeconds: intPtr(0)}, cfg, 12},
	}
	for i, tc := range cases {
		if got := store.EffectiveTimeoutSeconds(tc.hook, tc.cfg); got != tc.want {
			t.Errorf("case %d: got %d, want %d", i, got, tc.want)
		}
	}
}

func TestStdoutTailCappedAt4KiB(t *testing.T) {
	dir := t.TempDir()
	// ~22 KB of stdout; the tail must be exactly the last 4 KiB.
	cfg := store.Config{Hooks: map[string][]store.HookConfig{
		"ci_failed": {{Command: "yes abcdefghij | head -n 2000"}},
	}}
	r := testRunner(t, dir, cfg)
	results := r.RunEvents(context.Background(), []engine.Event{{Name: engine.EventCIFailed, Context: testContext(dir)}})
	tail := results[0].Commands[0].StdoutTail
	if len(tail) != TailBytesCap {
		t.Fatalf("tail length = %d, want %d", len(tail), TailBytesCap)
	}
	full := strings.Repeat("abcdefghij\n", 2000)
	if tail != full[len(full)-TailBytesCap:] {
		t.Errorf("tail is not the last %d bytes of stdout", TailBytesCap)
	}
	entries := readLogEntries(t, dir)
	if len(entries) != 1 || len(entries[0].StdoutTail) != TailBytesCap {
		t.Fatalf("log tail = %+v, want capped stdout", entries)
	}
}

func TestStdinIsClosed(t *testing.T) {
	dir := t.TempDir()
	// With stdin closed (EOF), `read` fails immediately; with an
	// inherited terminal/pipe stdin this could block until timeout.
	cfg := store.Config{Hooks: map[string][]store.HookConfig{
		"ci_failed": {{Command: "read x; printf done", TimeoutSeconds: intPtr(5)}},
	}}
	r := testRunner(t, dir, cfg)
	results := r.RunEvents(context.Background(), []engine.Event{{Name: engine.EventCIFailed, Context: testContext(dir)}})
	cmd := results[0].Commands[0]
	if cmd.TimedOut || cmd.StdoutTail != "done" {
		t.Errorf("result = %+v, want immediate done with closed stdin", cmd)
	}
}

func TestLogFailureSurfacesAsResultErrorNotCrash(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	// Config dir under a regular file: cwd does not exist and the log
	// path cannot be created. The runner must return a result with
	// the error surfaced, not panic or abort other events.
	cfg := store.Config{Hooks: map[string][]store.HookConfig{
		"ci_failed": {{Command: "true"}},
	}}
	r := &Runner{Dir: filepath.Join(blocker, "sub"), Config: cfg}
	ectx := testContext(filepath.Join(blocker, "sub"))
	results := r.RunEvents(context.Background(), []engine.Event{{Name: engine.EventCIFailed, Context: ectx}})
	if len(results) != 1 || len(results[0].Commands) != 1 {
		t.Fatalf("results = %+v, want one result despite failures", results)
	}
	if results[0].Commands[0].Error == "" {
		t.Errorf("command error empty, want spawn/log failure surfaced (result %+v)", results[0].Commands[0])
	}
}
