package daemon

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"pr-manager/internal/engine"
	"pr-manager/internal/poll"
	"pr-manager/internal/store"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Task 10 loop tests: stub-gh foreground loop (immediate poll fires
// hooks, wake/SIGUSR1 polls early despite a long interval, SIGTERM
// via ctx cancel exits clean and removes the pidfile), deterministic
// wake coalescing during a blocked poll, failure backoff recorded in
// state, single-instance pidfile rules, and log rotation. No test
// touches real GitHub or real launchd (manager tests fake launchctl).

func waitFor(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", timeout, desc)
}

func tryWake(wake chan<- struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func fakeGHDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fakegh"))
	if err != nil {
		t.Fatalf("resolve fakegh dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gh")); err != nil {
		t.Fatalf("fake gh stub not found at %s: %v", dir, err)
	}
	return dir
}

func setupFakeGH(t *testing.T, responsesDir string) string {
	t.Helper()
	dir := fakeGHDir(t)
	logPath := filepath.Join(t.TempDir(), "invocations.log")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKEGH_LOG", logPath)
	t.Setenv("FAKEGH_RESPONSES", responsesDir)
	t.Setenv("FAKEGH_STATE", logPath+".seq")
	return logPath
}

// writeBasicResponses copies the committed `basic` scenario payload
// (OPEN, APPROVED by alice, CI green) as responses 001..n for
// repeated polls. Response 001 is rewritten with a null
// reviewDecision: under B2/D15 the first poll only seeds silently,
// so the seed poll must precede the approval transition the loop
// test waits its hook on.
func writeBasicResponses(t *testing.T, n int) string {
	t.Helper()
	payload, err := os.ReadFile(filepath.Join(fakeGHDir(t), "scenarios", "basic", "001.json"))
	if err != nil {
		t.Fatalf("read basic scenario: %v", err)
	}
	seed := strings.Replace(string(payload), `"reviewDecision": "APPROVED"`, `"reviewDecision": null`, 1)
	if seed == string(payload) {
		t.Fatal("basic scenario payload missing APPROVED reviewDecision to rewrite")
	}
	dir := t.TempDir()
	for i := 1; i <= n; i++ {
		body := string(payload)
		if i == 1 {
			body = seed
		}
		writeTestFile(t, filepath.Join(dir, sprintf3(i)+".json"), body)
	}
	return dir
}

func sprintf3(i int) string {
	s := "00" + itoa(i)
	return s[len(s)-3:]
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	if neg {
		return "-" + string(digits)
	}
	return string(digits)
}

func invocationCount(logPath string) int {
	data, err := os.ReadFile(logPath)
	if err != nil {
		return 0
	}
	return strings.Count(string(data), "=== invocation ===")
}

const loopTestConfig = `config_version: 1
poll_interval_seconds: 90
repos:
  - name: owner/my-app
hooks:
  review_approved:
    - command: "echo $PR_MANAGER_EVENT-$PR_MANAGER_PR_NUMBER >> hooks.txt"
`

const loopTestTracking = `tracking_version: 1
features:
  - name: Feature
    prs:
      - url: https://github.com/owner/my-app/pull/7002
        stack: 1
`

func newLoopStore(t *testing.T, configYAML string) *store.Store {
	t.Helper()
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	writeTestFile(t, st.ConfigPath(), configYAML)
	writeTestFile(t, st.TrackingPath(), loopTestTracking)
	return st
}

func TestLoopPollsImmediatelyFiresHooksWakePollsEarlyAndCancelCleansUp(t *testing.T) {
	logPath := setupFakeGH(t, writeBasicResponses(t, 8))
	st := newLoopStore(t, loopTestConfig)

	loop := &Loop{Store: st}
	loop.delayOverride = func(result poll.Result, cfg store.Config, fallback time.Duration) time.Duration {
		return time.Hour // only the immediate poll and wakes may poll
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wake := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx, wake) }()

	// Immediate poll on start only seeds silently (B2/D15): it
	// fetches once and fires no hook.
	waitFor(t, 10*time.Second, "first (seed) poll fetch", func() bool {
		return invocationCount(logPath) >= 1
	})
	if got := invocationCount(logPath); got != 1 {
		t.Fatalf("invocations after first poll = %d, want 1", got)
	}
	if _, err := os.Stat(filepath.Join(st.Dir, "hooks.txt")); !os.IsNotExist(err) {
		t.Fatalf("hooks.txt after seed poll: stat err=%v, want absent (seed fires nothing)", err)
	}
	if _, present, err := ReadPIDFile(st.DaemonPIDPath()); err != nil || !present {
		t.Fatalf("pidfile during run: present=%v err=%v, want present", present, err)
	}

	// Wake (the SIGUSR1 path) polls early despite the hour delay;
	// that poll sees the APPROVED transition and fires the hook.
	tryWake(wake)
	waitFor(t, 10*time.Second, "hook file from approval poll", func() bool {
		data, err := os.ReadFile(filepath.Join(st.Dir, "hooks.txt"))
		return err == nil && strings.Contains(string(data), "review_approved-7002")
	})
	if got := invocationCount(logPath); got != 2 {
		t.Fatalf("invocations after approval poll = %d, want 2", got)
	}

	// Another wake polls early again (identical snapshot: no new
	// hook line, but the fetch happens).
	tryWake(wake)
	waitFor(t, 10*time.Second, "third poll after wake", func() bool {
		return invocationCount(logPath) >= 3
	})

	// Cancel (the SIGTERM path) stops cleanly and removes the pidfile.
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("loop Run error = %v, want nil (clean exit)", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("loop did not stop after cancel")
	}
	if _, err := os.Stat(st.DaemonPIDPath()); !os.IsNotExist(err) {
		t.Fatalf("pidfile after clean stop: stat err=%v, want absent", err)
	}
	state, err := st.LoadState()
	if err != nil || state.GeneratedAt == nil {
		t.Fatalf("state after polls: generated_at=%v err=%v, want a successful poll recorded", state.GeneratedAt, err)
	}
}

func TestLoopCoalescesWakesDuringPoll(t *testing.T) {
	st := newLoopStore(t, "config_version: 1\npoll_interval_seconds: 90\n")

	var calls atomic.Int32
	started := make(chan int, 10)
	release := make(chan struct{})
	loop := &Loop{Store: st}
	loop.delayOverride = func(result poll.Result, cfg store.Config, fallback time.Duration) time.Duration {
		return time.Hour
	}
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		n := int(calls.Add(1))
		started <- n
		<-release // block until the test lets this poll finish
		return poll.Result{Failures: map[string]string{}, Events: []engine.Event{}}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wake := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx, wake) }()

	nextStarted := func(want int) {
		t.Helper()
		select {
		case n := <-started:
			if n != want {
				t.Fatalf("poll started #%d, want #%d", n, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("poll #%d never started", want)
		}
	}

	nextStarted(1)
	// Three wakes during poll 1 (non-blocking, as the SIGUSR1
	// forwarder sends): exactly one follow-up poll may result.
	tryWake(wake)
	tryWake(wake)
	tryWake(wake)
	release <- struct{}{}
	nextStarted(2)

	tryWake(wake)
	tryWake(wake)
	release <- struct{}{}
	nextStarted(3)

	// Cancel during poll 3: the poll finishes, then the loop exits
	// without a fourth poll.
	cancel()
	release <- struct{}{}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("loop Run error = %v, want nil", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("loop did not stop after cancel during poll")
	}
	if got := calls.Load(); got != 3 {
		t.Fatalf("poll calls = %d, want 3 (wakes coalesced per poll)", got)
	}
}

func TestLoopBackoffDelaysAndStateAfterStubFailures(t *testing.T) {
	// Empty responses dir: every gh invocation fails (stub exit 42),
	// so every poll fails and the persisted backoff must double.
	logPath := setupFakeGH(t, t.TempDir())
	st := newLoopStore(t, `config_version: 1
poll_interval_seconds: 15
repos:
  - name: owner/my-app
`)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var mu sync.Mutex
	var delays []time.Duration
	loop := &Loop{Store: st}
	loop.delayOverride = func(result poll.Result, cfg store.Config, fallback time.Duration) time.Duration {
		mu.Lock()
		delays = append(delays, fallback)
		n := len(delays)
		mu.Unlock()
		if n == 3 {
			cancel() // stop after exactly three failed polls
		}
		return 10 * time.Millisecond // record the real delay, don't wait it
	}
	wake := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx, wake) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("loop Run error = %v, want nil", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("loop did not stop after cancel in delay override")
	}
	if got := invocationCount(logPath); got != 3 {
		t.Fatalf("invocations = %d, want 3 failed polls", got)
	}
	mu.Lock()
	defer mu.Unlock()
	wantDelays := []time.Duration{30 * time.Second, 60 * time.Second, 120 * time.Second}
	if len(delays) != len(wantDelays) {
		t.Fatalf("computed delays = %v, want %v", delays, wantDelays)
	}
	for i := range wantDelays {
		if delays[i] != wantDelays[i] {
			t.Errorf("delay[%d] = %s, want %s (base 15s doubled per failure)", i, delays[i], wantDelays[i])
		}
	}
	state, err := st.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if state.ConsecutivePollFailures != 3 || state.NextPollDelaySeconds != 120 {
		t.Errorf("state backoff = failures %d delay %ds, want 3 / 120s", state.ConsecutivePollFailures, state.NextPollDelaySeconds)
	}
	if state.PollError == "" || state.GeneratedAt != nil {
		t.Errorf("state poll_error=%q generated_at=%v, want error set and no successful poll", state.PollError, state.GeneratedAt)
	}
}

func TestAcquirePIDFileRefusesLiveReplacesDead(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	// Live holder (this test process): refuse, naming the holder,
	// and leave its pidfile untouched.
	holder := os.Getpid()
	if err := store.WriteFileAtomic(st.DaemonPIDPath(), []byte(itoa(holder)+"\n")); err != nil {
		t.Fatalf("seed live pidfile: %v", err)
	}
	if _, err := AcquirePIDFile(st, holder+1000); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("AcquirePIDFile with live holder err=%v, want ErrAlreadyRunning", err)
	} else if !strings.Contains(err.Error(), itoa(holder)) {
		t.Errorf("refusal %q does not name holder pid %d", err, holder)
	}
	if pid, present, _ := ReadPIDFile(st.DaemonPIDPath()); !present || pid != holder {
		t.Errorf("pidfile after refusal = %d present=%v, want untouched holder %d", pid, present, holder)
	}

	// Dead holder (an exited child): replaced by our claim.
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatalf("run true child: %v", err)
	}
	deadPID := dead.Process.Pid
	if store.PIDAlive(deadPID) {
		t.Fatalf("child pid %d unexpectedly alive", deadPID)
	}
	if err := store.WriteFileAtomic(st.DaemonPIDPath(), []byte(itoa(deadPID)+"\n")); err != nil {
		t.Fatalf("seed dead pidfile: %v", err)
	}
	release, err := AcquirePIDFile(st, holder)
	if err != nil {
		t.Fatalf("AcquirePIDFile with dead holder: %v", err)
	}
	if pid, _, _ := ReadPIDFile(st.DaemonPIDPath()); pid != holder {
		t.Fatalf("pidfile after takeover = %d, want %d", pid, holder)
	}
	// Release removes only our own record: overwrite with someone
	// else's pid and confirm release leaves it alone.
	if err := store.WriteFileAtomic(st.DaemonPIDPath(), []byte("424242\n")); err != nil {
		t.Fatalf("overwrite pidfile: %v", err)
	}
	if err := release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	if pid, present, _ := ReadPIDFile(st.DaemonPIDPath()); !present || pid != 424242 {
		t.Errorf("pidfile after release with successor = %d present=%v, want 424242 untouched", pid, present)
	}
}

func TestLoopSecondInstanceRefused(t *testing.T) {
	st := newLoopStore(t, loopTestConfig)
	holder := os.Getpid()
	if err := store.WriteFileAtomic(st.DaemonPIDPath(), []byte(itoa(holder)+"\n")); err != nil {
		t.Fatalf("seed live pidfile: %v", err)
	}
	err := (&Loop{Store: st, PID: holder + 1000}).Run(context.Background(), make(chan struct{}, 1))
	if !errors.Is(err, ErrAlreadyRunning) || !strings.Contains(err.Error(), itoa(holder)) {
		t.Fatalf("second instance err=%v, want ErrAlreadyRunning naming %d", err, holder)
	}
	if pid, present, _ := ReadPIDFile(st.DaemonPIDPath()); !present || pid != holder {
		t.Errorf("holder pidfile disturbed: pid=%d present=%v", pid, present)
	}
}

func TestValidateConfigMissingAndInvalid(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	if err := ValidateConfig(st); !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("missing config err=%v, want ErrInvalidConfig", err)
	}
	writeTestFile(t, st.ConfigPath(), "config_version: 1\nhooks:\n  ci_failed:\n    - command: 'echo \"{{title}}\"'\n")
	if err := ValidateConfig(st); !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("quoted-placeholder config err=%v, want ErrInvalidConfig", err)
	}
	writeTestFile(t, st.ConfigPath(), "config_version: 1\nnotifications_history_days: 0\n")
	if err := ValidateConfig(st); !errors.Is(err, ErrInvalidConfig) {
		t.Errorf("notifications_history_days=0 err=%v, want ErrInvalidConfig (daemon startup refusal, issue #29)", err)
	}
	writeTestFile(t, st.ConfigPath(), "config_version: 1\npoll_interval_seconds: 90\n")
	if err := ValidateConfig(st); err != nil {
		t.Errorf("valid config err=%v, want nil", err)
	}
}

func TestRotateDaemonLogShiftsAndCapsAt3(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "daemon.log")
	big := strings.Repeat("x", int(MaxDaemonLogBytes)+1)
	writeTestFile(t, path, big)
	writeTestFile(t, path+".1", "one")
	writeTestFile(t, path+".2", "two")
	writeTestFile(t, path+".3", "three-old")

	if err := RotateDaemonLog(path); err != nil {
		t.Fatalf("RotateDaemonLog: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("live log after rotation: stat err=%v, want absent (renamed to .1)", err)
	}
	check := func(p, want string) {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Errorf("read %s: %v", p, err)
			return
		}
		if string(data) != want {
			t.Errorf("%s = %q..., want %q", p, string(data[:minInt(10, len(data))]), want)
		}
	}
	if data, err := os.ReadFile(path + ".1"); err != nil || string(data) != big {
		t.Errorf(".1 after rotation: err=%v len=%d, want the old live log", err, len(data))
	}
	check(path+".2", "one")
	check(path+".3", "two")
	if _, err := os.Stat(path + ".4"); !os.IsNotExist(err) {
		t.Errorf(".4 exists: rotation must keep max 3 generations")
	}

	// Small logs are untouched.
	writeTestFile(t, path, "small")
	if err := RotateDaemonLog(path); err != nil {
		t.Fatalf("RotateDaemonLog small: %v", err)
	}
	check(path, "small")
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// A6 daemon-start bar (SPEC-HOOKS-V2 D24, section 7): ValidateConfig
// stays config-only. A bad tracking entry never refuses the daemon;
// a bad config global var does.
func TestValidateConfigIgnoresBadTracking(t *testing.T) {
	s, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	writeTestFile(t, s.ConfigPath(), "config_version: 1\nrepos:\n  - name: owner/my-app\n")
	writeTestFile(t, s.TrackingPath(), "tracking_version: 1\nfeatures:\n  - name: Feature\n"+
		"    vars:\n      \"bad key\": x\n"+
		"    prs:\n      - url: https://github.com/owner/my-app/pull/7002\n"+
		"        hooks:\n          bogus_event:\n            - command: 'echo \"{{title}}\"'\n")
	if err := ValidateConfig(s); err != nil {
		t.Fatalf("ValidateConfig with bad tracking = %v, want nil (tracking must never refuse the daemon)", err)
	}
}

func TestValidateConfigRefusesBadGlobalVar(t *testing.T) {
	s, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	writeTestFile(t, s.ConfigPath(), "config_version: 1\nvars:\n  \"bad key\": x\n")
	if err := ValidateConfig(s); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("ValidateConfig with bad global var = %v, want ErrInvalidConfig (config bar)", err)
	}
}

// A3: every skipped decode unit in a poll Result gets exactly one
// daemon.log line (on success and on the error path alike).

func TestRunCycleLogsSkippedUnits(t *testing.T) {
	st := newLoopStore(t, "config_version: 1\npoll_interval_seconds: 90\n")
	unit := store.SkippedUnit{
		Feature: "F", PRURL: "https://github.com/a/b/pull/1",
		Block: "schedules", Item: "daily", Reason: "bad field type",
	}

	var log bytes.Buffer
	loop := &Loop{Store: st, Log: &log}
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		return poll.Result{
			Failures: map[string]string{},
			Events:   []engine.Event{},
			Skipped:  []store.SkippedUnit{unit},
		}, nil
	}
	loop.runCycle(context.Background())
	out := log.String()
	if n := strings.Count(out, "skipped schedules"); n != 1 {
		t.Fatalf("skip lines = %d, want exactly 1 in:\n%s", n, out)
	}
	if !strings.Contains(out, `"daily"`) || !strings.Contains(out, "https://github.com/a/b/pull/1") {
		t.Fatalf("skip line missing item/entry:\n%s", out)
	}

	// Error path: skips collected before a structural abort are
	// still logged (PollOnce returns them in Result).
	log.Reset()
	loop.pollOnce = func(ctx context.Context) (poll.Result, error) {
		return poll.Result{Skipped: []store.SkippedUnit{unit}}, context.DeadlineExceeded
	}
	loop.runCycle(context.Background())
	out = log.String()
	if n := strings.Count(out, "skipped schedules"); n != 1 {
		t.Fatalf("error-path skip lines = %d, want exactly 1 in:\n%s", n, out)
	}
}
