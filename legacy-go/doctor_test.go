package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pr-manager/internal/daemon"
	"pr-manager/internal/store"
)

// writeFakeGH installs a stub `gh` script dir and points PATH at it.
// mode: "authed" (auth status exits 0), "unauthed" (exits 1), "missing"
// (empty dir, no gh at all).
func writeFakeGH(t *testing.T, mode string) {
	t.Helper()
	dir := t.TempDir()
	// Isolate HOME so the doctor launchd-plist check is deterministic:
	// no plist exists under this fresh home unless a test writes one
	// (plist tests re-point HOME at their own fixture home).
	t.Setenv("HOME", t.TempDir())
	if mode == "missing" {
		t.Setenv("PATH", dir)
		return
	}
	exitCode := 0
	if mode == "unauthed" {
		exitCode = 1
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"auth\" ] && [ \"$2\" = \"status\" ]; then\n" +
		"  echo \"Logged in to github.com as fakeuser (stub)\"\n" +
		"  exit " + itoa(exitCode) + "\n" +
		"fi\n" +
		"echo \"unexpected gh args: $@\" >&2\n" +
		"exit 2\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", dir)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	return "1"
}

func TestDoctorPassesWithFakeGhAndStockConfig(t *testing.T) {
	writeFakeGH(t, "authed")
	dir := t.TempDir()
	initViaCLI(t, dir)

	code, stdout, stderr := runCapture("--config-dir", dir, "doctor")
	if code != 0 {
		t.Fatalf("doctor exit=%d stdout=%q stderr=%q, want 0", code, stdout, stderr)
	}
	for _, want := range []string{
		"config dir: " + dir,
		"config file: " + filepath.Join(dir, "config.yaml"),
		"tracking file: " + filepath.Join(dir, "tracking.yaml"),
		"state file: " + filepath.Join(dir, "state.yaml"),
		"ui file: " + filepath.Join(dir, "ui.yaml"),
		"PASS config:",
		"PASS gh present:",
		"PASS gh authed:",
		"WARN daemon plist PATH:",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("doctor stdout missing %q\n--- stdout ---\n%s", want, stdout)
		}
	}
	if stderr != "" {
		t.Errorf("doctor stderr = %q, want empty on pass", stderr)
	}

	// JSON success envelope with structured checks.
	code, stdout, _ = runCapture("--config-dir", dir, "--json", "doctor")
	if code != 0 {
		t.Fatalf("doctor --json exit=%d stdout=%q", code, stdout)
	}
	var env struct {
		SchemaVersion int  `json:"schema_version"`
		OK            bool `json:"ok"`
		Data          struct {
			ConfigPath string `json:"config_path"`
			Checks     []struct {
				Name   string `json:"name"`
				Status string `json:"status"`
				Detail string `json:"detail"`
			} `json:"checks"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("decode doctor JSON: %v (%s)", err, stdout)
	}
	if env.SchemaVersion != 1 || !env.OK || env.Data.ConfigPath != filepath.Join(dir, "config.yaml") {
		t.Fatalf("doctor envelope = %+v", env)
	}
	if len(env.Data.Checks) != 6 {
		t.Fatalf("doctor checks = %+v, want 6 (config, gh present, gh authed, daemon plist PATH, daemon binary, action queue)", env.Data.Checks)
	}
	// Daemon not installed (fresh HOME from writeFakeGH): the plist
	// checks are explicit WARNs, not failures — doctor still exits 0.
	wantStatuses := []string{"pass", "pass", "pass", "warn", "warn", "pass"}
	for i, check := range env.Data.Checks {
		if check.Status != wantStatuses[i] {
			t.Errorf("check %d %q status = %q, want %q", i, check.Name, check.Status, wantStatuses[i])
		}
	}
}

func TestDoctorUnauthedGhExits3(t *testing.T) {
	writeFakeGH(t, "unauthed")
	dir := t.TempDir()
	initViaCLI(t, dir)

	code, stdout, _ := runCapture("--config-dir", dir, "doctor")
	if code != 3 {
		t.Fatalf("doctor exit=%d, want 3 (gh failure); stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, "PASS gh present:") || !strings.Contains(stdout, "FAIL gh authed:") {
		t.Errorf("doctor stdout = %q, want gh authed FAIL", stdout)
	}

	code, stdout, stderr := runCapture("--config-dir", dir, "--json", "doctor")
	if code != 3 || stdout != "" {
		t.Fatalf("doctor --json exit=%d stdout=%q, want 3 with empty stdout", code, stdout)
	}
	env := decodeEnvelope(t, stderr)
	if env.OK || env.Error.Code != "gh_auth_failed" {
		t.Fatalf("doctor --json envelope = %+v", env)
	}
}

func TestDoctorMissingGhExits3(t *testing.T) {
	writeFakeGH(t, "missing")
	dir := t.TempDir()
	initViaCLI(t, dir)

	code, stdout, _ := runCapture("--config-dir", dir, "doctor")
	if code != 3 {
		t.Fatalf("doctor exit=%d, want 3; stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, "FAIL gh present:") {
		t.Errorf("doctor stdout = %q, want gh present FAIL", stdout)
	}
}

func TestDoctorConfigProblemsExit2(t *testing.T) {
	writeFakeGH(t, "authed")

	// Missing config.
	dir := t.TempDir()
	code, stdout, _ := runCapture("--config-dir", dir, "doctor")
	if code != 2 {
		t.Fatalf("doctor (no config) exit=%d, want 2; stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, "FAIL config:") || !strings.Contains(stdout, "not found") {
		t.Errorf("doctor stdout = %q, want config not-found FAIL", stdout)
	}
	// Paths are still reported.
	if !strings.Contains(stdout, "tracking file: "+filepath.Join(dir, "tracking.yaml")) {
		t.Errorf("doctor stdout does not report paths:\n%s", stdout)
	}

	// Invalid config (quoted placeholder).
	writeConfigFile(t, dir, "config_version: 1\nhooks:\n  ci_failed:\n    - command: 'echo \"{{title}}\"'\n")
	code, stdout, _ = runCapture("--config-dir", dir, "doctor")
	if code != 2 {
		t.Fatalf("doctor (invalid config) exit=%d, want 2; stdout=%q", code, stdout)
	}
	if !strings.Contains(stdout, "FAIL config:") || !strings.Contains(stdout, "must not be quoted") {
		t.Errorf("doctor stdout = %q, want the config validation failure", stdout)
	}
}

// --- Task 10: launchd plist PATH check (fixture plists, fake gh) ---------------

// writeDoctorPlistFixture writes a hand-written plist under home (which
// must be the current $HOME) with the given EnvironmentVariables.PATH
// value; pathValue "" writes a plist with no PATH entry at all. The
// program is this test binary (exists for the daemon-binary check).
func writeDoctorPlistFixture(t *testing.T, home, pathValue string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	writeDoctorPlistFixtureProgram(t, home, pathValue, exe)
}

// writeDoctorPlistFixtureProgram is writeDoctorPlistFixture with an
// explicit plist program path.
func writeDoctorPlistFixtureProgram(t *testing.T, home, pathValue, program string) {
	t.Helper()
	esc := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	envDict := ""
	if pathValue != "" {
		envDict = "<key>EnvironmentVariables</key>\n<dict>\n<key>PATH</key>\n<string>" + esc.Replace(pathValue) + "</string>\n</dict>\n"
	}
	content := `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
<key>Label</key>
<string>com.pr-manager.daemon</string>
<key>ProgramArguments</key>
<array><string>` + esc.Replace(program) + `</string><string>daemon</string><string>run</string></array>
<key>RunAtLoad</key>
<true/>
<key>KeepAlive</key>
<true/>
` + envDict + `</dict>
</plist>
`
	writeTextFile(t, filepath.Join(home, "Library", "LaunchAgents", "com.pr-manager.daemon.plist"), content)
}

func TestDoctorPlistPathPassFailAbsent(t *testing.T) {
	writeFakeGH(t, "authed") // PATH is exactly the fake-gh dir
	ghDir := os.Getenv("PATH")
	if filepath.Base(ghDir) == ghDir {
		t.Fatalf("fake gh PATH %q is not a directory path", ghDir)
	}
	dir := t.TempDir()
	initViaCLI(t, dir)

	// PASS: plist PATH contains the fake gh directory.
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeDoctorPlistFixture(t, home, ghDir+":/usr/bin:/bin")
	code, stdout, _ := runCapture("--config-dir", dir, "doctor")
	if code != 0 {
		t.Fatalf("doctor (plist PATH ok) exit=%d stdout=%q, want 0", code, stdout)
	}
	if !strings.Contains(stdout, "PASS daemon plist PATH:") || !strings.Contains(stdout, ghDir) {
		t.Errorf("doctor stdout = %q, want PASS daemon plist PATH naming gh dir", stdout)
	}

	// FAIL: installed plist PATH lacks the gh directory. Config-class
	// failure: exit 2 (not gh's 3), naming the install fix.
	writeDoctorPlistFixture(t, home, "/usr/bin:/bin")
	code, stdout, _ = runCapture("--config-dir", dir, "doctor")
	if code != 2 {
		t.Fatalf("doctor (plist PATH missing gh dir) exit=%d stdout=%q, want 2", code, stdout)
	}
	if !strings.Contains(stdout, "FAIL daemon plist PATH:") || !strings.Contains(stdout, "pr-manager daemon install") || !strings.Contains(stdout, ghDir) {
		t.Errorf("doctor stdout = %q, want FAIL naming gh dir and the install fix", stdout)
	}
	code, stdout, stderr := runCapture("--config-dir", dir, "--json", "doctor")
	if code != 2 || stdout != "" {
		t.Fatalf("doctor --json (plist fail) exit=%d stdout=%q, want 2 with empty stdout", code, stdout)
	}
	if env := decodeEnvelope(t, stderr); env.OK || env.Error.Code != "daemon_plist_path_invalid" {
		t.Fatalf("doctor --json envelope = %+v, want daemon_plist_path_invalid", env)
	}

	// FAIL: installed plist with no PATH entry at all.
	writeDoctorPlistFixture(t, home, "")
	code, stdout, _ = runCapture("--config-dir", dir, "doctor")
	if code != 2 || !strings.Contains(stdout, "FAIL daemon plist PATH:") {
		t.Errorf("doctor (plist no PATH) exit=%d stdout=%q, want 2 FAIL", code, stdout)
	}

	// ABSENT: no plist under HOME -> explicit WARN, still exit 0.
	t.Setenv("HOME", t.TempDir())
	code, stdout, _ = runCapture("--config-dir", dir, "doctor")
	if code != 0 {
		t.Fatalf("doctor (no plist) exit=%d stdout=%q, want 0 (not-installed is a warning)", code, stdout)
	}
	if !strings.Contains(stdout, "WARN daemon plist PATH:") || !strings.Contains(stdout, "not installed") {
		t.Errorf("doctor stdout = %q, want WARN daemon not installed", stdout)
	}
}

// Issue #1: a plist whose program binary does not exist fails
// doctor (config-class exit 2) even when its PATH is correct.
func TestDoctorDaemonBinaryMissingFails(t *testing.T) {
	writeFakeGH(t, "authed")
	ghDir := os.Getenv("PATH")
	dir := t.TempDir()
	initViaCLI(t, dir)
	home := t.TempDir()
	t.Setenv("HOME", home)
	missing := filepath.Join(home, "no-such-pr-manager")
	writeDoctorPlistFixtureProgram(t, home, ghDir+":/usr/bin:/bin", missing)

	code, stdout, _ := runCapture("--config-dir", dir, "doctor")
	if code != 2 {
		t.Fatalf("doctor (plist program missing) exit=%d stdout=%q, want 2", code, stdout)
	}
	if !strings.Contains(stdout, "FAIL daemon binary:") || !strings.Contains(stdout, missing) || !strings.Contains(stdout, "pr-manager daemon install") {
		t.Errorf("doctor stdout = %q, want FAIL daemon binary naming the missing program and the install fix", stdout)
	}
	if !strings.Contains(stdout, "PASS daemon plist PATH:") {
		t.Errorf("doctor stdout = %q, want plist PATH itself passing", stdout)
	}
	code, stdout, stderr := runCapture("--config-dir", dir, "--json", "doctor")
	if code != 2 || stdout != "" {
		t.Fatalf("doctor --json (binary missing) exit=%d stdout=%q, want 2 with empty stdout", code, stdout)
	}
	if env := decodeEnvelope(t, stderr); env.OK || env.Error.Code != "daemon_binary_missing" {
		t.Fatalf("doctor --json envelope = %+v, want daemon_binary_missing", env)
	}
}

func TestDoctorPlistFailureOutranksGhFailure(t *testing.T) {
	// Ranking (Task 10): plist PATH is a config-class (exit 2)
	// failure, above gh auth (exit 3) — with both failing, exit 2.
	writeFakeGH(t, "unauthed")
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeDoctorPlistFixture(t, home, "/usr/bin:/bin")
	dir := t.TempDir()
	initViaCLI(t, dir)

	code, stdout, _ := runCapture("--config-dir", dir, "doctor")
	if code != 2 {
		t.Fatalf("doctor (plist fail + unauthed gh) exit=%d stdout=%q, want 2 (plist config-class outranks gh)", code, stdout)
	}
	if !strings.Contains(stdout, "FAIL daemon plist PATH:") || !strings.Contains(stdout, "FAIL gh authed:") {
		t.Errorf("doctor stdout = %q, want both failures reported", stdout)
	}
}

func TestDoctorQueueCheckCounts(t *testing.T) {
	dir := t.TempDir()
	s, err := store.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Empty queue: pass.
	if got := doctorQueueCheck(s); got.Status != "pass" {
		t.Fatalf("empty queue check = %+v, want pass", got)
	}
	// One fresh + one expired + one undecodable: warn with counts.
	qdir := daemon.QueueDir(dir)
	if err := os.MkdirAll(qdir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	mk := func(name string, e daemon.QueuedAction) {
		e.EnqueuedAt = now
		if err := daemon.EnqueueAction(dir, e); err != nil {
			t.Fatal(err)
		}
		_ = name
	}
	mk("fresh", daemon.QueuedAction{Type: daemon.QueueEntryRun, Action: "fresh"})
	old := daemon.QueuedAction{Type: daemon.QueueEntryRun, Action: "old", EnqueuedAt: now.Add(-2 * daemon.QueueMaxAge)}
	if err := daemon.EnqueueAction(dir, old); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(qdir, "broken.json"), []byte("{nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := doctorQueueCheck(s)
	if got.Status != "warn" || !strings.Contains(got.Detail, "2 queued (1 expired, 1 undecodable)") {
		t.Fatalf("queue check = %+v, want warn with counts", got)
	}
}
