package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"pr-manager/internal/daemon"
	"pr-manager/internal/store"
)

// Task 10 CLI tests for `daemon install/uninstall/restart/status`
// against a fake launchctl (no real launchd in unit tests), plus the
// second-instance refusal through the real `run` wiring (pidfile
// seeded with this test process's live PID, so Run returns at once).

type fakeCLIKendctl struct {
	mu     sync.Mutex
	calls  []string
	loaded bool
}

func (f *fakeCLIKendctl) run(name string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join(append([]string{name}, args...), " "))
	switch args[0] {
	case "bootstrap":
		f.loaded = true
		return "", nil
	case "bootout":
		if !f.loaded {
			return "Boot-out failed: 3: No such process", errors.New("bootout: not loaded")
		}
		f.loaded = false
		return "", nil
	case "print":
		if !f.loaded {
			return "", errors.New("print: not loaded")
		}
		return "state = running", nil
	case "kickstart":
		if !f.loaded {
			return "Could not find service", errors.New("kickstart: not loaded")
		}
		return "", nil
	}
	return "", errors.New("unexpected launchctl args: " + strings.Join(args, " "))
}

func runDaemonCLI(dir string, fake *fakeCLIKendctl, jsonMode bool, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	c := &cli{
		stdout:       &stdout,
		stderr:       &stderr,
		opts:         globalOptions{configDir: dir, json: jsonMode},
		stdin:        strings.NewReader(""),
		daemonRunner: fake.run,
		daemonUID:    501,
		daemonBinary: "/tmp/pr-manager-under-test",
	}
	code := c.cmdDaemon(args)
	return code, stdout.String(), stderr.String()
}

func runDaemonPollCLI(dir string, jsonMode bool, sig func(int, syscall.Signal) error, args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	c := &cli{
		stdout:       &stdout,
		stderr:       &stderr,
		opts:         globalOptions{configDir: dir, json: jsonMode},
		stdin:        strings.NewReader(""),
		daemonSignal: sig,
	}
	code := c.cmdDaemon(args)
	return code, stdout.String(), stderr.String()
}

// Issue #6: `daemon poll` signals a live pidfile PID (SIGUSR1) and
// exits 2 daemon_not_running (signalling nothing) otherwise.
func TestDaemonPollCLI(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\npoll_interval_seconds: 90\n")
	var gotPID int
	var gotSig syscall.Signal
	sig := func(pid int, s syscall.Signal) error {
		gotPID, gotSig = pid, s
		return nil
	}

	// No pidfile yet: exit 2, code + hint, nothing signalled.
	// (JSON error envelopes go to stderr, success to stdout.)
	code, _, stderr := runDaemonPollCLI(dir, true, sig, "poll")
	env := decodeJSONEnvelope(t, stderr)
	if code != 2 || env.Error.Code != "daemon_not_running" || !strings.Contains(env.Error.Hint, "daemon install") {
		t.Fatalf("poll no-daemon exit=%d env=%+v, want 2 daemon_not_running with install hint", code, env.Error)
	}
	if gotPID != 0 {
		t.Fatalf("poll no-daemon signalled pid %d, want nothing signalled", gotPID)
	}

	// Live pidfile (this process): JSON + text shapes, SIGUSR1 sent.
	if err := os.WriteFile(filepath.Join(dir, "daemon.pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		t.Fatalf("seed pidfile: %v", err)
	}
	code, stdout, stderr := runDaemonPollCLI(dir, true, sig, "poll")
	if code != 0 {
		t.Fatalf("daemon poll --json exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	data := dataMap(t, decodeJSONEnvelope(t, stdout))
	if data["label"] != "com.pr-manager.daemon" || data["pid"] != float64(os.Getpid()) || data["signalled"] != true {
		t.Errorf("poll data = %v, want label/pid/signalled for pid %d", data, os.Getpid())
	}
	if gotPID != os.Getpid() || gotSig != syscall.SIGUSR1 {
		t.Errorf("signal = pid %d sig %v, want pid %d SIGUSR1", gotPID, gotSig, os.Getpid())
	}
	code, stdout, _ = runDaemonPollCLI(dir, false, sig, "poll")
	if code != 0 || !strings.Contains(stdout, "signalled daemon pid "+strconv.Itoa(os.Getpid())+"; poll queued") {
		t.Errorf("text poll exit=%d stdout=%q, want signalled line", code, stdout)
	}
	code, stdout, _ = runDaemonPollCLI(dir, false, sig, "poll", "--help")
	if code != 0 || !strings.Contains(stdout, "Async") {
		t.Errorf("poll --help exit=%d stdout=%q, want async contract text", code, stdout)
	}

	// Review m3: CLI mappings for stale pidfile and kill failures.
	// Stale: pidfile records a just-exited child's PID (dead), so
	// nothing is signalled and the code is daemon_not_running.
	child := exec.Command("true")
	if err := child.Start(); err != nil {
		t.Fatalf("start dead-pid child: %v", err)
	}
	deadPID := child.Process.Pid
	_ = child.Wait()
	if err := os.WriteFile(filepath.Join(dir, "daemon.pid"), []byte(strconv.Itoa(deadPID)+"\n"), 0o644); err != nil {
		t.Fatalf("seed stale pidfile: %v", err)
	}
	gotPID = 0
	code, _, stderr = runDaemonPollCLI(dir, true, sig, "poll")
	env = decodeJSONEnvelope(t, stderr)
	if code != 2 || env.Error.Code != "daemon_not_running" {
		t.Errorf("poll stale exit=%d code=%q, want 2 daemon_not_running", code, env.Error.Code)
	}
	if gotPID != 0 {
		t.Errorf("poll stale signalled pid %d, want nothing signalled", gotPID)
	}

	// ESRCH (died after liveness check): still daemon_not_running.
	// EPERM: daemon_poll_failed. Both via the fake signaler seam.
	if err := os.WriteFile(filepath.Join(dir, "daemon.pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		t.Fatalf("reseed pidfile: %v", err)
	}
	esrch := func(int, syscall.Signal) error { return syscall.ESRCH }
	code, _, stderr = runDaemonPollCLI(dir, true, esrch, "poll")
	env = decodeJSONEnvelope(t, stderr)
	if code != 2 || env.Error.Code != "daemon_not_running" {
		t.Errorf("poll ESRCH exit=%d code=%q, want 2 daemon_not_running", code, env.Error.Code)
	}
	eperm := func(int, syscall.Signal) error { return syscall.EPERM }
	code, _, stderr = runDaemonPollCLI(dir, true, eperm, "poll")
	env = decodeJSONEnvelope(t, stderr)
	if code != 2 || env.Error.Code != "daemon_poll_failed" {
		t.Errorf("poll EPERM exit=%d code=%q, want 2 daemon_poll_failed", code, env.Error.Code)
	}
}

func TestDaemonInstallStatusRestartUninstallCLI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/tmp/stub-gh:/usr/bin:/bin")
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: delightiq/diq-backend\n")
	fake := &fakeCLIKendctl{}

	code, stdout, stderr := runDaemonCLI(dir, fake, true, "install")
	if code != 0 {
		t.Fatalf("daemon install --json exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	env := decodeJSONEnvelope(t, stdout)
	data := dataMap(t, env)
	plistPath := filepath.Join(home, "Library", "LaunchAgents", "com.pr-manager.daemon.plist")
	if data["plist_path"] != plistPath || data["loaded"] != true {
		t.Errorf("install data = %v, want plist %s loaded", data, plistPath)
	}
	if got, _ := data["plist_environment_path"].(string); got != "/tmp/stub-gh:/usr/bin:/bin:/opt/homebrew/bin:/usr/local/bin" {
		t.Errorf("install PATH = %q, want stub dir first + fallbacks deduped", got)
	}
	info, present, err := daemon.ReadPlist(plistPath)
	if err != nil || !present {
		t.Fatalf("installed plist present=%v err=%v", present, err)
	}
	wantArgs := "/tmp/pr-manager-under-test daemon run --config-dir " + dir
	if strings.Join(info.ProgramArguments, " ") != wantArgs {
		t.Errorf("plist args = %v, want %q", info.ProgramArguments, wantArgs)
	}
	// Issue #1: chosen binary is visible in install JSON.
	if data["binary_path"] != info.ProgramArguments[0] {
		t.Errorf("install binary_path = %v, want plist program %q", data["binary_path"], info.ProgramArguments[0])
	}
	if warn, _ := data["binary_warning"].(string); warn == "" {
		t.Errorf("install binary_warning empty, want visible lean-fallback warning (no sibling beside the test binary)")
	}

	// Status (JSON): loaded via fake print, running via a live
	// pidfile (this process), last-poll fields from seeded state.
	st, err := store.New(dir)
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	if err := os.WriteFile(st.DaemonPIDPath(), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		t.Fatalf("seed pidfile: %v", err)
	}
	gen := time.Date(2026, 12, 11, 11, 59, 0, 0, time.UTC)
	if err := st.SaveState(&store.State{StateVersion: 1, GeneratedAt: &gen, PRs: map[string]store.StatePR{}}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	code, stdout, stderr = runDaemonCLI(dir, fake, true, "status")
	if code != 0 {
		t.Fatalf("daemon status --json exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	sdata := dataMap(t, decodeJSONEnvelope(t, stdout))
	if sdata["loaded"] != true || sdata["running"] != true || sdata["installed"] != true {
		t.Errorf("status data = %v, want loaded/running/installed true", sdata)
	}
	if sdata["last_poll_at"] != "2026-12-11T11:59:00Z" {
		t.Errorf("status last_poll_at = %v, want the seeded generated_at", sdata["last_poll_at"])
	}
	if sdata["next_poll_at"] == nil || sdata["next_poll_unknown"] == true {
		t.Errorf("status next poll = %v unknown=%v, want an estimate while running", sdata["next_poll_at"], sdata["next_poll_unknown"])
	}

	// Text status shows the same facts human-readably.
	code, stdout, _ = runDaemonCLI(dir, fake, false, "status")
	if code != 0 || !strings.Contains(stdout, "loaded: yes") || !strings.Contains(stdout, "pid: "+strconv.Itoa(os.Getpid())+" (running") {
		t.Errorf("text status exit=%d stdout=%q, want loaded+running lines", code, stdout)
	}
	if !strings.Contains(stdout, "binary: /tmp/pr-manager-under-test") {
		t.Errorf("text status = %q, want installed binary path line (issue #1)", stdout)
	}

	// Restart succeeds while loaded; uninstall removes the plist;
	// restart afterwards fails clearly (exit 2, install hint).
	code, stdout, _ = runDaemonCLI(dir, fake, false, "restart")
	if code != 0 || !strings.Contains(stdout, "restarted com.pr-manager.daemon") {
		t.Errorf("restart exit=%d stdout=%q, want restarted line", code, stdout)
	}
	code, stdout, stderr = runDaemonCLI(dir, fake, true, "uninstall")
	if code != 0 {
		t.Fatalf("uninstall exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	udata := dataMap(t, decodeJSONEnvelope(t, stdout))
	if udata["plist_removed"] != true || udata["loaded"] != false {
		t.Errorf("uninstall data = %v, want plist_removed true loaded false", udata)
	}
	if _, err := os.Stat(plistPath); !os.IsNotExist(err) {
		t.Fatalf("plist after uninstall: stat err=%v, want absent", err)
	}
	code, _, stderr = runDaemonCLI(dir, fake, false, "restart")
	if code != 2 || !strings.Contains(stderr, "daemon install") {
		t.Errorf("restart after uninstall exit=%d stderr=%q, want 2 naming the install fix", code, stderr)
	}
	// Uninstall again is a tolerant no-op (exit 0).
	code, stdout, _ = runDaemonCLI(dir, fake, false, "uninstall")
	if code != 0 || !strings.Contains(stdout, "nothing to remove") {
		t.Errorf("second uninstall exit=%d stdout=%q, want tolerant no-op", code, stdout)
	}
}

func TestRenderDaemonStatusTextPlistPathBranches(t *testing.T) {
	base := daemon.Status{Label: "com.pr-manager.daemon", ConfigDir: "/cfg", PlistPath: "/plist", PIDFile: "/cfg/daemon.pid", DaemonLogPath: "/cfg/daemon.log"}
	cases := []struct {
		name    string
		st      daemon.Status
		want    string
		notWant string
	}{
		{
			name: "installed but unreadable",
			st: func() daemon.Status {
				s := base
				s.Installed = true
				s.PlistError = "open /plist: operation not permitted"
				return s
			}(),
			want:    "plist PATH: unknown (plist unreadable: open /plist: operation not permitted)",
			notWant: "daemon not installed",
		},
		{
			name: "installed, readable, no PATH",
			st:   func() daemon.Status { s := base; s.Installed = true; return s }(),
			want: "plist PATH: unknown (no EnvironmentVariables.PATH in plist)",
		},
		{
			name: "not installed",
			st:   base,
			want: "plist PATH: unknown (daemon not installed)",
		},
		{
			name: "installed with PATH",
			st:   func() daemon.Status { s := base; s.Installed = true; s.PlistPATH = "/usr/bin:/bin"; return s }(),
			want: "plist PATH: /usr/bin:/bin",
		},
	}
	for _, tc := range cases {
		got := renderDaemonStatusText(tc.st)
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s: rendered status missing %q\n---\n%s", tc.name, tc.want, got)
		}
		if tc.notWant != "" && strings.Contains(got, tc.notWant) {
			t.Errorf("%s: rendered status unexpectedly contains %q\n---\n%s", tc.name, tc.notWant, got)
		}
	}
}

func TestDaemonRunSecondInstanceRefusedByCLI(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\npoll_interval_seconds: 90\n")
	if err := os.WriteFile(filepath.Join(dir, "daemon.pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		t.Fatalf("seed pidfile: %v", err)
	}
	code, stdout, stderr := runCapture("--config-dir", dir, "daemon", "run")
	if code != 2 {
		t.Fatalf("second daemon run exit=%d stdout=%q stderr=%q, want 2", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "already running") || !strings.Contains(stderr, strconv.Itoa(os.Getpid())) {
		t.Errorf("stderr = %q, want refusal naming holder pid %d", stderr, os.Getpid())
	}
	// The holder's pidfile must survive the refused start.
	if data, err := os.ReadFile(filepath.Join(dir, "daemon.pid")); err != nil || !strings.Contains(string(data), strconv.Itoa(os.Getpid())) {
		t.Errorf("pidfile after refusal = %q err=%v, want holder intact", data, err)
	}
}

func TestDaemonCLIHelpAndUnknown(t *testing.T) {
	code, stdout, _ := runCapture("daemon", "--help")
	if code != 0 || !strings.Contains(stdout, "kickstart") {
		t.Errorf("daemon --help exit=%d stdout=%q, want usage", code, stdout)
	}
	code, _, stderr := runCapture("daemon", "frobnicate")
	if code != 2 || !strings.Contains(stderr, "unknown subcommand") {
		t.Errorf("daemon frobnicate exit=%d stderr=%q, want 2", code, stderr)
	}
	code, _, _ = runCapture("daemon")
	if code != 2 {
		t.Errorf("daemon (no subcommand) exit=%d, want 2", code)
	}
}
