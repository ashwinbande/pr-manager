package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pr-manager/internal/store"
)

// Task 10 plist/manager tests: golden plist generation (default and
// custom config dir), PATH capture/override/dedup, plist parsing of
// hand-written fixtures, and the full install/status/restart/
// uninstall lifecycle against a fake launchctl (no real launchd).

const goldenPlistDefault = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
<key>Label</key>
<string>com.pr-manager.daemon</string>
<key>ProgramArguments</key>
<array>
<string>/opt/homebrew/bin/pr-manager</string>
<string>daemon</string>
<string>run</string>
</array>
<key>RunAtLoad</key>
<true/>
<key>KeepAlive</key>
<true/>
<key>StandardOutPath</key>
<string>/Users/test/.config/pr-manager/daemon.log</string>
<key>StandardErrorPath</key>
<string>/Users/test/.config/pr-manager/daemon.log</string>
<key>EnvironmentVariables</key>
<dict>
<key>PATH</key>
<string>/stub-gh:/usr/bin:/opt/homebrew/bin:/usr/local/bin</string>
</dict>
</dict>
</plist>
`

const goldenPlistCustom = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
<key>Label</key>
<string>com.pr-manager.daemon</string>
<key>ProgramArguments</key>
<array>
<string>/opt/homebrew/bin/pr-manager</string>
<string>daemon</string>
<string>run</string>
<string>--config-dir</string>
<string>/tmp/pr-manager-cfg</string>
</array>
<key>RunAtLoad</key>
<true/>
<key>KeepAlive</key>
<true/>
<key>StandardOutPath</key>
<string>/tmp/pr-manager-cfg/daemon.log</string>
<key>StandardErrorPath</key>
<string>/tmp/pr-manager-cfg/daemon.log</string>
<key>EnvironmentVariables</key>
<dict>
<key>PATH</key>
<string>/custom-only</string>
</dict>
</dict>
</plist>
`

func TestGeneratePlistGoldenDefaultAndCustom(t *testing.T) {
	def, err := GeneratePlist(PlistParams{
		BinaryPath:       "/opt/homebrew/bin/pr-manager",
		ConfigDir:        "/Users/test/.config/pr-manager",
		IncludeConfigDir: false,
		Environment:      map[string]string{"PATH": "/stub-gh:/usr/bin:/opt/homebrew/bin:/usr/local/bin"},
	})
	if err != nil {
		t.Fatalf("GeneratePlist default: %v", err)
	}
	if string(def) != goldenPlistDefault {
		t.Errorf("default plist mismatch:\n--- got ---\n%s\n--- want ---\n%s", def, goldenPlistDefault)
	}

	custom, err := GeneratePlist(PlistParams{
		BinaryPath:       "/opt/homebrew/bin/pr-manager",
		ConfigDir:        "/tmp/pr-manager-cfg",
		IncludeConfigDir: true,
		Environment:      map[string]string{"PATH": "/custom-only"},
	})
	if err != nil {
		t.Fatalf("GeneratePlist custom: %v", err)
	}
	if string(custom) != goldenPlistCustom {
		t.Errorf("custom plist mismatch:\n--- got ---\n%s\n--- want ---\n%s", custom, goldenPlistCustom)
	}

	// Round-trip: our own parser reads the goldens back.
	for name, data := range map[string][]byte{"default": def, "custom": custom} {
		info, err := ParsePlist(data)
		if err != nil {
			t.Fatalf("ParsePlist %s golden: %v", name, err)
		}
		if info.Label != Label || !info.RunAtLoad || !info.KeepAlive {
			t.Errorf("%s golden info = %+v, want label/runatload/keepalive", name, info)
		}
	}
	info, err := ParsePlist(def)
	if err != nil {
		t.Fatalf("ParsePlist default: %v", err)
	}
	if got := strings.Join(info.ProgramArguments, " "); got != "/opt/homebrew/bin/pr-manager daemon run" {
		t.Errorf("default args = %q, want no --config-dir", got)
	}
}

func TestBuildPATHCaptureOverrideDedup(t *testing.T) {
	cases := []struct{ name, captured, override, want string }{
		{"fallbacks appended", "/usr/bin:/bin", "", "/usr/bin:/bin:/opt/homebrew/bin:/usr/local/bin"},
		{"captured duplicates deduped", "/a:/b:/a:/opt/homebrew/bin", "", "/a:/b:/opt/homebrew/bin:/usr/local/bin"},
		{"empty entries dropped", ":/a::/b:", "", "/a:/b:/opt/homebrew/bin:/usr/local/bin"},
		{"empty captured gets fallbacks", "", "", "/opt/homebrew/bin:/usr/local/bin"},
		{"override verbatim (no dedup, no fallbacks)", "/a:/b", "/custom:/custom:/x", "/custom:/custom:/x"},
	}
	for _, tc := range cases {
		if got := BuildPATH(tc.captured, tc.override); got != tc.want {
			t.Errorf("%s: BuildPATH(%q, %q) = %q, want %q", tc.name, tc.captured, tc.override, got, tc.want)
		}
	}
	if !PATHContains("/a:/b/:/opt/homebrew/bin", "/b") {
		t.Errorf("PATHContains should match a trailing-slash entry")
	}
	if PATHContains("/a:/bb", "/b") {
		t.Errorf("PATHContains must not match a prefix of an entry")
	}
}

const fixturePlistNoPATH = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>com.pr-manager.daemon</string>
  <key>ProgramArguments</key>
  <array>
    <string>/tmp/pr-manager</string>
    <string>daemon</string>
    <string>run</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>/tmp/cfg/daemon.log</string>
  <key>StandardErrorPath</key>
  <string>/tmp/cfg/daemon.log</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>OTHER</key>
    <string>value</string>
  </dict>
</dict>
</plist>
`

func TestParsePlistFixtureWithoutPATH(t *testing.T) {
	info, err := ParsePlist([]byte(fixturePlistNoPATH))
	if err != nil {
		t.Fatalf("ParsePlist fixture: %v", err)
	}
	if info.EnvPATH() != "" {
		t.Errorf("EnvPATH = %q, want \"\" (fixture has no PATH)", info.EnvPATH())
	}
	if info.Environment["OTHER"] != "value" {
		t.Errorf("OTHER env = %+v, want value", info.Environment)
	}
	if _, present, err := ReadPlist(filepath.Join(t.TempDir(), "absent.plist")); present || err != nil {
		t.Errorf("ReadPlist absent = present=%v err=%v, want false/nil", present, err)
	}
	badPath := filepath.Join(t.TempDir(), "bad.plist")
	writeTestFile(t, badPath, "<plist><dict><key>Label</key>")
	if _, present, err := ReadPlist(badPath); !present || err == nil {
		t.Errorf("ReadPlist malformed = present=%v err=%v, want true/non-nil", present, err)
	}
}

// fakeLaunchctl simulates `launchctl bootstrap/bootout/print/kickstart`
// for one service, recording every call.
type fakeLaunchctl struct {
	mu           sync.Mutex
	calls        []string
	loaded       bool
	kickstartErr error
}

func (f *fakeLaunchctl) run(name string, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join(append([]string{name}, args...), " "))
	if name != "launchctl" || len(args) == 0 {
		return "", errors.New("fakeLaunchctl: unexpected command " + name)
	}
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
			return "Bad request", errors.New("print: not loaded")
		}
		return "com.pr-manager.daemon = {\n\tstate = running\n}", nil
	case "kickstart":
		if !f.loaded {
			return "Could not find service", errors.New("kickstart: not loaded")
		}
		if f.kickstartErr != nil {
			return "", f.kickstartErr
		}
		return "", nil
	}
	return "", errors.New("fakeLaunchctl: unexpected subcommand " + args[0])
}

func (f *fakeLaunchctl) countCall(substr string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, substr) {
			n++
		}
	}
	return n
}

func newTestManager(home, configDir string, fake *fakeLaunchctl) *Manager {
	return &Manager{
		Store:        &store.Store{Dir: configDir},
		HomeDir:      home,
		UID:          501,
		BinaryPath:   "/tmp/pr-manager-under-test",
		CapturedPATH: "/tmp/stub-gh:/usr/bin:/opt/homebrew/bin",
		Runner:       fake.run,
	}
}

func TestManagerInstallStatusRestartUninstallWithFakeLaunchctl(t *testing.T) {
	home := t.TempDir()
	configDir := t.TempDir()
	st := &store.Store{Dir: configDir}
	fake := &fakeLaunchctl{}
	mgr := newTestManager(home, configDir, fake)

	result, err := mgr.Install()
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	wantPlist := filepath.Join(home, "Library", "LaunchAgents", "com.pr-manager.daemon.plist")
	if result.PlistPath != wantPlist || !result.Loaded {
		t.Fatalf("install result = %+v, want plist %s loaded", result, wantPlist)
	}
	data, err := os.ReadFile(wantPlist)
	if err != nil {
		t.Fatalf("read installed plist: %v", err)
	}
	info, err := ParsePlist(data)
	if err != nil {
		t.Fatalf("parse installed plist: %v", err)
	}
	wantArgs := []string{"/tmp/pr-manager-under-test", "daemon", "run", "--config-dir", configDir}
	if strings.Join(info.ProgramArguments, "\x00") != strings.Join(wantArgs, "\x00") {
		t.Errorf("plist args = %v, want %v", info.ProgramArguments, wantArgs)
	}
	wantPATH := "/tmp/stub-gh:/usr/bin:/opt/homebrew/bin:/usr/local/bin"
	if info.EnvPATH() != wantPATH {
		t.Errorf("plist PATH = %q, want %q (stub dir first, fallbacks deduped)", info.EnvPATH(), wantPATH)
	}
	if info.StandardOutPath != filepath.Join(configDir, "daemon.log") || info.StandardErrorPath != info.StandardOutPath {
		t.Errorf("plist log paths = %q/%q, want both %s", info.StandardOutPath, info.StandardErrorPath, filepath.Join(configDir, "daemon.log"))
	}
	if fake.countCall("launchctl bootstrap gui/501 "+wantPlist) != 1 {
		t.Errorf("bootstrap calls = %v, want one bootstrap gui/501 <plist>", fake.calls)
	}

	// Idempotent reinstall replaces and reloads.
	if _, err := mgr.Install(); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if fake.countCall("launchctl bootstrap") != 2 {
		t.Errorf("bootstrap calls after reinstall = %d, want 2", fake.countCall("launchctl bootstrap"))
	}

	// Status: loaded (fake print), running pid (this process, alive),
	// last-poll fields from a seeded state.yaml, honest next-poll
	// estimate anchored at poll_error_at + stored delay.
	if err := store.WriteFileAtomic(st.DaemonPIDPath(), []byte(itoa(os.Getpid())+"\n")); err != nil {
		t.Fatalf("seed pidfile: %v", err)
	}
	generated := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)
	pollErrAt := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	if err := st.SaveState(&store.State{
		StateVersion:            1,
		GeneratedAt:             &generated,
		PollError:               pollErrAt.Format(time.RFC3339) + ": delightiq/diq-backend: simulated failure",
		PollErrorAt:             &pollErrAt,
		ConsecutivePollFailures: 2,
		NextPollDelaySeconds:    180,
		PRs:                     map[string]store.StatePR{},
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
	status, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if !status.Installed || !status.Loaded || !status.Running {
		t.Errorf("status installed/loaded/running = %v/%v/%v, want true/true/true (%+v)", status.Installed, status.Loaded, status.Running, status)
	}
	if status.PlistPATH != wantPATH {
		t.Errorf("status plist PATH = %q, want %q", status.PlistPATH, wantPATH)
	}
	if status.LastPollAt == nil || !status.LastPollAt.Equal(generated) || status.ConsecutivePollFailures != 2 {
		t.Errorf("status last poll = %v failures=%d, want %v/2", status.LastPollAt, status.ConsecutivePollFailures, generated)
	}
	wantNext := pollErrAt.Add(180 * time.Second)
	if status.NextPollAt == nil || !status.NextPollAt.Equal(wantNext) || status.NextPollUnknown {
		t.Errorf("status next poll = %v unknown=%v, want estimate %v", status.NextPollAt, status.NextPollUnknown, wantNext)
	}

	// Not running => next poll explicitly unknown (no fabrication).
	mgr.PIDAliveFunc = func(int) bool { return false }
	statusDead, err := mgr.Status()
	if err != nil {
		t.Fatalf("Status (dead pid): %v", err)
	}
	if statusDead.Running || statusDead.NextPollAt != nil || !statusDead.NextPollUnknown || !strings.Contains(statusDead.NextPollUnknownReason, "not running") {
		t.Errorf("dead-pid status = %+v, want running=false next unknown with reason", statusDead)
	}
	mgr.PIDAliveFunc = nil

	// Restart kicks the loaded service.
	if _, err := mgr.Restart(); err != nil {
		t.Fatalf("Restart loaded: %v", err)
	}
	if fake.countCall("launchctl kickstart -k gui/501/com.pr-manager.daemon") != 1 {
		t.Errorf("kickstart calls = %v, want one kickstart -k", fake.calls)
	}

	// Uninstall removes plist + unloads; a second uninstall (and a
	// restart afterwards) behave idempotently/clearly.
	un, err := mgr.Uninstall()
	if err != nil || !un.PlistRemoved {
		t.Fatalf("Uninstall = %+v err=%v, want removed", un, err)
	}
	if _, err := os.Stat(wantPlist); !os.IsNotExist(err) {
		t.Fatalf("plist after uninstall: stat err=%v, want absent", err)
	}
	un2, err := mgr.Uninstall()
	if err != nil || un2.PlistRemoved {
		t.Fatalf("second Uninstall = %+v err=%v, want tolerant no-op", un2, err)
	}
	if _, err := mgr.Restart(); !errors.Is(err, ErrNotLoaded) || !strings.Contains(err.Error(), "daemon install") {
		t.Fatalf("Restart unloaded err=%v, want ErrNotLoaded naming the install fix", err)
	}
}

func TestManagerInstallPathOverrideVerbatim(t *testing.T) {
	home := t.TempDir()
	configDir := t.TempDir()
	fake := &fakeLaunchctl{}
	mgr := newTestManager(home, configDir, fake)
	mgr.Environment = map[string]string{"PATH": "/custom/only", "OTHER": "x"}
	result, err := mgr.Install()
	if err != nil {
		t.Fatalf("Install with override: %v", err)
	}
	if result.PlistPATH != "/custom/only" {
		t.Errorf("override PATH = %q, want verbatim /custom/only", result.PlistPATH)
	}
	info, _, err := ReadPlist(result.PlistPath)
	if err != nil || info.Environment["OTHER"] != "x" {
		t.Errorf("plist env after override install = %+v err=%v, want OTHER=x carried verbatim", info.Environment, err)
	}
}

// The lean daemon binary (cmd/pr-manager-daemon), when present and
// executable next to the resolved pr-manager binary, is what
// install points the plist at; without it the main binary is used.
func TestBinaryPathPrefersLeanDaemonSibling(t *testing.T) {
	dir := t.TempDir()
	main := filepath.Join(dir, "pr-manager")
	if err := os.WriteFile(main, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	// binaryPath EvalSymlinks-resolves (issue #1), so expected
	// values are the resolved paths (macOS temp dirs differ).
	mainResolved, err := filepath.EvalSymlinks(main)
	if err != nil {
		t.Fatal(err)
	}
	mgr := &Manager{BinaryPath: main}
	got, err := mgr.binaryPath()
	if err != nil {
		t.Fatalf("binaryPath without sibling: %v", err)
	}
	if got != mainResolved {
		t.Errorf("binaryPath without sibling = %q, want main binary %q", got, mainResolved)
	}

	lean := filepath.Join(dir, LeanDaemonBinary)
	if err := os.WriteFile(lean, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = mgr.binaryPath()
	if err != nil {
		t.Fatalf("binaryPath with non-executable sibling: %v", err)
	}
	if got != mainResolved {
		t.Errorf("binaryPath with non-executable sibling = %q, want main binary %q", got, mainResolved)
	}

	if err := os.Chmod(lean, 0o755); err != nil {
		t.Fatal(err)
	}
	leanResolved, err := filepath.EvalSymlinks(lean)
	if err != nil {
		t.Fatal(err)
	}
	got, err = mgr.binaryPath()
	if err != nil {
		t.Fatalf("binaryPath with executable sibling: %v", err)
	}
	if got != leanResolved {
		t.Errorf("binaryPath with executable sibling = %q, want lean binary %q", got, leanResolved)
	}
}

// Issue #1: sibling lookup must happen beside the *resolved*
// binary, not beside a symlink to it (Homebrew/stow/~/bin farms),
// and falling back to the main binary must produce a warning.
func TestBinaryPathResolvesSymlinksAndWarnsOnFallback(t *testing.T) {
	realDir := t.TempDir()
	linkDir := t.TempDir()
	realMain := filepath.Join(realDir, "pr-manager")
	if err := os.WriteFile(realMain, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	realLean := filepath.Join(realDir, LeanDaemonBinary)
	if err := os.WriteFile(realLean, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(linkDir, "pr-manager")
	if err := os.Symlink(realMain, link); err != nil {
		t.Fatalf("symlink main binary: %v", err)
	}
	// A stale non-executable sibling beside the *link* must not win.
	if err := os.WriteFile(filepath.Join(linkDir, LeanDaemonBinary), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := &Manager{BinaryPath: link}
	got, warning, err := mgr.resolvedBinaryPath()
	if err != nil {
		t.Fatalf("resolvedBinaryPath via symlink: %v", err)
	}
	// EvalSymlinks resolves realDir too (e.g. /private on macOS).
	wantLean, err := filepath.EvalSymlinks(realLean)
	if err != nil {
		t.Fatal(err)
	}
	if got != wantLean {
		t.Errorf("resolvedBinaryPath via symlink = %q, want real sibling %q", got, wantLean)
	}
	if warning != "" {
		t.Errorf("warning with executable real sibling = %q, want empty", warning)
	}

	// Remove the real sibling: fallback to the main binary, warned.
	if err := os.Remove(realLean); err != nil {
		t.Fatal(err)
	}
	got, warning, err = mgr.resolvedBinaryPath()
	if err != nil {
		t.Fatalf("resolvedBinaryPath fallback: %v", err)
	}
	wantMain, err := filepath.EvalSymlinks(realMain)
	if err != nil {
		t.Fatal(err)
	}
	if got != wantMain {
		t.Errorf("fallback = %q, want main binary %q", got, wantMain)
	}
	if !strings.Contains(warning, "falling back to the main binary") {
		t.Errorf("fallback warning = %q, want fallback explanation", warning)
	}

	// Non-executable real sibling: fallback, also warned.
	if err := os.WriteFile(realLean, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, warning, err = mgr.resolvedBinaryPath()
	if err != nil {
		t.Fatalf("resolvedBinaryPath non-exec sibling: %v", err)
	}
	if got != wantMain || !strings.Contains(warning, "not executable") {
		t.Errorf("non-exec sibling got=%q warning=%q, want main binary + not-executable warning", got, warning)
	}
}
