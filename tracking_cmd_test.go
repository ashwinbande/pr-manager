package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Task 6 CLI tests: the agent sequence against a temp config dir,
// atomic failures, duplicate errors, confirm-gating (non-TTY buffers
// in runCapture are never interactive), PRREF variants, snooze flags,
// and repo auto-append warnings. Core semantics are tested in
// internal/core; these pin the CLI envelope/exit-code surface.

type jsonEnvelope struct {
	SchemaVersion int             `json:"schema_version"`
	OK            bool            `json:"ok"`
	Data          json.RawMessage `json:"data"`
	Error         struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Hint    string `json:"hint"`
	} `json:"error"`
}

func decodeJSONEnvelope(t *testing.T, s string) jsonEnvelope {
	t.Helper()
	var env jsonEnvelope
	if err := json.Unmarshal([]byte(s), &env); err != nil {
		t.Fatalf("decode envelope %q: %v", s, err)
	}
	if env.SchemaVersion != 1 {
		t.Fatalf("schema_version = %d, want 1 (%s)", env.SchemaVersion, s)
	}
	return env
}

func dataMap(t *testing.T, env jsonEnvelope) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(env.Data, &m); err != nil {
		t.Fatalf("decode data %s: %v", env.Data, err)
	}
	return m
}

func argsFor(dir string, rest ...string) []string {
	return append([]string{"--config-dir", dir}, rest...)
}

func mustRun(t *testing.T, dir string, rest ...string) (string, string) {
	t.Helper()
	code, stdout, stderr := runCapture(argsFor(dir, rest...)...)
	if code != 0 {
		t.Fatalf("args %v exit=%d stdout=%q stderr=%q, want 0", rest, code, stdout, stderr)
	}
	return stdout, stderr
}

const (
	cliBackend7002 = "https://github.com/delightiq/diq-backend/pull/7002"
	cliBackend7003 = "https://github.com/delightiq/diq-backend/pull/7003"
)

func TestCLIAgentSequence(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)

	// create feature (text)
	stdout, _ := mustRun(t, dir, "feature", "create", "Entity resolution")
	if !strings.Contains(stdout, "Entity resolution") {
		t.Errorf("create stdout = %q", stdout)
	}
	// add PRs (json): stacks 1 and 2 assigned
	code, stdout, stderr := runCapture(argsFor(dir, "--json", "pr", "add", cliBackend7002, cliBackend7003, "--feature", "Entity resolution")...)
	if code != 0 {
		t.Fatalf("pr add exit=%d stderr=%q", code, stderr)
	}
	env := decodeJSONEnvelope(t, stdout)
	if !env.OK {
		t.Fatalf("pr add envelope=%+v", env)
	}
	data := dataMap(t, env)
	added, _ := data["added"].([]any)
	if len(added) != 2 {
		t.Fatalf("added = %v, want 2 PRs", data["added"])
	}

	// mark self-reviewed via owner/repo#number (json)
	code, stdout, stderr = runCapture(argsFor(dir, "--json", "pr", "mark", "self-reviewed", "delightiq/diq-backend#7002")...)
	if code != 0 {
		t.Fatalf("mark exit=%d stderr=%q", code, stderr)
	}
	env = decodeJSONEnvelope(t, stdout)
	pr := dataMap(t, env)["pr"].(map[string]any)
	if pr["self_reviewed_at"] == nil || pr["self_reviewed_at"] == "" {
		t.Fatalf("pr.self_reviewed_at missing: %v", pr)
	}
	// Re-mark: idempotent noop.
	code, stdout, stderr = runCapture(argsFor(dir, "--json", "pr", "mark", "self-reviewed", "delightiq/diq-backend#7002")...)
	if code != 0 {
		t.Fatalf("re-mark exit=%d stderr=%q", code, stderr)
	}
	env = decodeJSONEnvelope(t, stdout)
	if dataMap(t, env)["noop"] != true {
		t.Errorf("re-mark data.noop = %v, want true (%s)", dataMap(t, env)["noop"], stdout)
	}

	// show the feature (json + text)
	code, stdout, stderr = runCapture(argsFor(dir, "--json", "feature", "show", "Entity resolution")...)
	if code != 0 {
		t.Fatalf("feature show exit=%d stderr=%q", code, stderr)
	}
	env = decodeJSONEnvelope(t, stdout)
	shown := dataMap(t, env)
	if shown["name"] != "Entity resolution" || shown["pr_count"] == nil {
		t.Fatalf("feature show data = %v", shown)
	}
	prs, _ := shown["prs"].([]any)
	if len(prs) != 2 {
		t.Fatalf("shown prs = %v, want 2", shown["prs"])
	}
	first := prs[0].(map[string]any)
	if first["self_reviewed_at"] == nil {
		t.Errorf("shown first PR missing self_reviewed_at: %v", first)
	}
	stdout, _ = mustRun(t, dir, "feature", "show", "Entity resolution")
	if !strings.Contains(stdout, "self-reviewed=") {
		t.Errorf("text show missing self-reviewed flag: %q", stdout)
	}
}

func TestCLIAtomicFailureAndDuplicateExit2(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "feature", "create", "Beta")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")

	trackingPath := filepath.Join(dir, "tracking.yaml")
	before, err := os.ReadFile(trackingPath)
	if err != nil {
		t.Fatalf("read tracking: %v", err)
	}

	// Multi-add where the second URL duplicates Alpha's PR: fail,
	// name Alpha, leave tracking byte-identical.
	code, stdout, stderr := runCapture(argsFor(dir, "--json", "pr", "add", cliBackend7003, cliBackend7002, "--feature", "Beta")...)
	if code != 2 {
		t.Fatalf("duplicate add exit=%d, want 2; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty on JSON error", stdout)
	}
	env := decodeJSONEnvelope(t, stderr)
	if env.OK || env.Error.Code != "duplicate_pr_url" {
		t.Fatalf("error envelope = %+v", env.Error)
	}
	if !strings.Contains(env.Error.Message, "Alpha") {
		t.Errorf("error message %q does not name owning feature", env.Error.Message)
	}
	after, _ := os.ReadFile(trackingPath)
	if string(after) != string(before) {
		t.Errorf("tracking.yaml changed on atomic failure\nbefore:\n%s\nafter:\n%s", before, after)
	}

	// Text mode error also exit 2 and names the feature.
	code, _, stderr = runCapture(argsFor(dir, "pr", "add", cliBackend7002, "--feature", "Beta")...)
	if code != 2 || !strings.Contains(stderr, "Alpha") {
		t.Errorf("text duplicate exit=%d stderr=%q, want 2 naming Alpha", code, stderr)
	}

	// Invalid URL host in a multi-add also fails atomically.
	code, _, _ = runCapture(argsFor(dir, "pr", "add", cliBackend7003, "https://example.com/a/b/pull/9", "--feature", "Beta")...)
	if code != 2 {
		t.Errorf("invalid-host add exit=%d, want 2", code)
	}
	if after, _ := os.ReadFile(trackingPath); string(after) != string(before) {
		t.Error("tracking.yaml changed on invalid-host atomic failure")
	}
}

func TestCLINonTTYConfirmGatedExit4(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "F")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "F")

	// untrack without --yes in JSON mode: exit 4 confirmation_required.
	code, stdout, stderr := runCapture(argsFor(dir, "--json", "pr", "untrack", cliBackend7002)...)
	if code != 4 {
		t.Fatalf("untrack exit=%d, want 4; stdout=%q stderr=%q", code, stdout, stderr)
	}
	env := decodeJSONEnvelope(t, stderr)
	if env.Error.Code != "confirmation_required" {
		t.Errorf("code = %q, want confirmation_required", env.Error.Code)
	}
	// archive without --yes: exit 4 (text mode too).
	code, _, stderr = runCapture(argsFor(dir, "feature", "archive", "F")...)
	if code != 4 || !strings.Contains(stderr, "confirmation") {
		t.Errorf("archive exit=%d stderr=%q, want 4 confirmation", code, stderr)
	}
	// Nothing changed.
	stdout, _ = mustRun(t, dir, "feature", "show", "F")
	if !strings.Contains(stdout, cliBackend7002) || strings.Contains(stdout, "(archived)") {
		t.Errorf("feature changed despite gated failures: %q", stdout)
	}

	// With --yes both succeed.
	mustRun(t, dir, "pr", "untrack", "--yes", cliBackend7002)
	mustRun(t, dir, "feature", "archive", "--yes", "F")
	stdout, _ = mustRun(t, dir, "feature", "list", "--archived")
	if !strings.Contains(stdout, "F") || !strings.Contains(stdout, "archived") {
		t.Errorf("archived list = %q, want F marked archived", stdout)
	}
	// Default list hides it.
	stdout, _ = mustRun(t, dir, "feature", "list")
	if strings.Contains(stdout, "\nF (") || strings.HasPrefix(stdout, "F (") {
		t.Errorf("default list still shows archived feature: %q", stdout)
	}
}

func TestCLICorruptTrackingCarriesHint(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	// Corrupt tracking.yaml (unclosed flow sequence): store parse
	// errors reach failCore without a core.Error hint.
	if err := os.WriteFile(filepath.Join(dir, "tracking.yaml"), []byte("tracking_version: 1\nfeatures:\n  - name: [unclosed\n"), 0o644); err != nil {
		t.Fatalf("write corrupt tracking: %v", err)
	}
	for _, rest := range [][]string{
		{"feature", "list"},
		{"pr", "list"},
	} {
		code, stdout, stderr := runCapture(argsFor(dir, append([]string{"--json"}, rest...)...)...)
		if code != 2 {
			t.Fatalf("%v exit=%d, want 2; stdout=%q stderr=%q", rest, code, stdout, stderr)
		}
		if stdout != "" {
			t.Errorf("%v stdout = %q, want empty on JSON error", rest, stdout)
		}
		env := decodeJSONEnvelope(t, stderr)
		if env.OK || env.Error.Code != "tracking_invalid" {
			t.Fatalf("%v error envelope = %+v, want tracking_invalid", rest, env.Error)
		}
		if strings.TrimSpace(env.Error.Hint) == "" || !strings.Contains(env.Error.Hint, "tracking.yaml") {
			t.Errorf("%v error hint = %q, want a non-empty hint naming tracking.yaml", rest, env.Error.Hint)
		}
	}
}

func TestCLIArchivedCollisionHint(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Canon timezone")
	mustRun(t, dir, "--yes", "feature", "archive", "Canon timezone")
	code, _, stderr := runCapture(argsFor(dir, "--json", "feature", "create", "Canon timezone")...)
	if code != 2 {
		t.Fatalf("colliding create exit=%d, want 2; stderr=%q", code, stderr)
	}
	env := decodeJSONEnvelope(t, stderr)
	if env.Error.Code != "feature_exists" || !strings.Contains(env.Error.Hint, "unarchive") {
		t.Errorf("error = %+v, want feature_exists with unarchive hint", env.Error)
	}
}

func TestCLIRepoAutoAppendWarnings(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "F")

	// JSON: warning in data.warnings, config edited preserving stock comments.
	code, stdout, stderr := runCapture(argsFor(dir, "--json", "pr", "add", "https://github.com/acme/widgets/pull/9001", "--feature", "F")...)
	if code != 0 {
		t.Fatalf("add exit=%d stderr=%q", code, stderr)
	}
	env := decodeJSONEnvelope(t, stdout)
	warningsRaw := dataMap(t, env)["warnings"]
	warnings, _ := warningsRaw.([]any)
	if len(warnings) != 1 || !strings.Contains(warnings[0].(string), "acme/widgets") {
		t.Fatalf("data.warnings = %v, want acme/widgets auto-add", warningsRaw)
	}
	configGot, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	for _, want := range []string{"# pr-manager configuration", "acme/widgets", "require_ci: true"} {
		if !strings.Contains(string(configGot), want) {
			t.Errorf("config.yaml missing %q after auto-append:\n%s", want, configGot)
		}
	}

	// Text: warning line on stdout.
	stdout, _ = mustRun(t, dir, "pr", "add", "https://github.com/acme/gadgets/pull/7", "--feature", "F")
	if !strings.Contains(stdout, "warning: repo acme/gadgets added") {
		t.Errorf("text add stdout = %q, want warning line", stdout)
	}
}

func TestCLIPRREFVariants(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")
	mustRun(t, dir, "pr", "add", "https://github.com/delightiq/diq-frontend/pull/7002", "--feature", "Alpha")

	// Bare number without --repo: exit 2 with both candidates.
	code, _, stderr := runCapture(argsFor(dir, "pr", "mark", "self-reviewed", "7002")...)
	if code != 2 {
		t.Fatalf("bare number exit=%d, want 2; stderr=%q", code, stderr)
	}
	for _, want := range []string{"diq-backend#7002", "diq-frontend#7002"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("bare-number stderr %q missing candidate %s", stderr, want)
		}
	}

	// Number with --repo resolves the frontend one.
	stdout, _ := mustRun(t, dir, "--json", "pr", "mark", "self-reviewed", "7002", "--repo", "delightiq/diq-frontend")
	env := decodeJSONEnvelope(t, stdout)
	u := dataMap(t, env)["pr"].(map[string]any)["url"]
	if u != "https://github.com/delightiq/diq-frontend/pull/7002" {
		t.Errorf("resolved url = %v, want frontend 7002", u)
	}
	// owner/repo#number and full URL forms.
	mustRun(t, dir, "pr", "mark", "team-asked", "delightiq/diq-backend#7002")
	mustRun(t, dir, "pr", "mark", "team-asked", cliBackend7002) // within a minute: noop, still exit 0

	// Unknown PRREF: exit 2.
	code, _, stderr = runCapture(argsFor(dir, "pr", "mark", "self-reviewed", "delightiq/diq-backend#424242")...)
	if code != 2 || !strings.Contains(stderr, "candidates") {
		t.Errorf("unknown PRREF exit=%d stderr=%q, want 2 with candidates", code, stderr)
	}
}

func TestCLISnoozeFlags(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "F")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "F")

	stdout, _ := mustRun(t, dir, "pr", "snooze", cliBackend7002, "--for", "24h")
	if !strings.Contains(stdout, "Snoozed") || !strings.Contains(stdout, "until") {
		t.Errorf("snooze stdout = %q", stdout)
	}
	stdout, _ = mustRun(t, dir, "feature", "show", "F")
	if !strings.Contains(stdout, "snoozed-until=") {
		t.Errorf("show after snooze = %q, want snoozed-until", stdout)
	}
	// Bad duration, both flags, neither flag: exit 2.
	for _, rest := range [][]string{
		{"pr", "snooze", cliBackend7002, "--for", "banana"},
		{"pr", "snooze", cliBackend7002, "--for", "1h", "--until", "2999-01-01T00:00:00Z"},
		{"pr", "snooze", cliBackend7002},
		{"pr", "snooze", cliBackend7002, "--until", "not-a-time"},
	} {
		if code, _, stderr := runCapture(argsFor(dir, rest...)...); code != 2 {
			t.Errorf("args %v exit=%d, want 2; stderr=%q", rest, code, stderr)
		}
	}
	// --until in the future works; unsnooze; unsnooze again is a noop.
	mustRun(t, dir, "pr", "snooze", "--until", "2999-01-01T00:00:00Z", cliBackend7002)
	mustRun(t, dir, "pr", "unsnooze", cliBackend7002)
	code, stdout, stderr := runCapture(argsFor(dir, "--json", "pr", "unsnooze", cliBackend7002)...)
	if code != 0 {
		t.Fatalf("re-unsnooze exit=%d stderr=%q", code, stderr)
	}
	env := decodeJSONEnvelope(t, stdout)
	if dataMap(t, env)["noop"] != true {
		t.Errorf("re-unsnooze noop = %v, want true", dataMap(t, env)["noop"])
	}
	// Combined duration syntax.
	mustRun(t, dir, "pr", "snooze", cliBackend7002, "--for", "1h30m")
}

func TestCLIPRMarkWording(t *testing.T) {
	dir := t.TempDir()
	code, _, stderr := runCapture(argsFor(dir, "pr", "mark")...)
	if code != 2 || !strings.Contains(stderr, "missing mark name (self-reviewed, team-asked)") {
		t.Errorf("pr mark exit=%d stderr=%q, want 2 with 'missing mark name'", code, stderr)
	}
	code, _, stderr = runCapture(argsFor(dir, "pr", "mark", "snooze", cliBackend7002)...)
	if code != 2 || !strings.Contains(stderr, `unknown mark "snooze" (self-reviewed, team-asked)`) {
		t.Errorf("pr mark snooze exit=%d stderr=%q, want 2 with 'unknown mark'", code, stderr)
	}
	if strings.Contains(stderr, "unknown flag") {
		t.Errorf("pr mark snooze stderr = %q, must not say 'unknown flag'", stderr)
	}
}

func TestCLIMoveStackAndUsage(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "A")
	mustRun(t, dir, "feature", "create", "B")
	mustRun(t, dir, "pr", "add", cliBackend7002, cliBackend7003, "--feature", "A")

	// pr add without --feature: exit 2.
	code, _, stderr := runCapture(argsFor(dir, "pr", "add", "https://github.com/delightiq/diq-backend/pull/7004")...)
	if code != 2 || !strings.Contains(stderr, "--feature") {
		t.Errorf("add without feature exit=%d stderr=%q, want 2 naming --feature", code, stderr)
	}
	// Unknown feature: exit 2 with candidates.
	code, _, stderr = runCapture(argsFor(dir, "pr", "add", "https://github.com/delightiq/diq-backend/pull/7004", "--feature", "Nope")...)
	if code != 2 || !strings.Contains(stderr, "Alpha") && !strings.Contains(stderr, "A, B") && !strings.Contains(stderr, "known features") {
		t.Errorf("add to unknown feature exit=%d stderr=%q, want 2 with candidates", code, stderr)
	}

	// Move 7002 A->B, then stack-set 7003 to position 1 in A. Both
	// PRs were added independent (stack 0, determined default), and
	// the move preserves stack 0.
	stdout, _ := mustRun(t, dir, "pr", "move-feature", cliBackend7002, "--feature", "B")
	if !strings.Contains(stdout, "Moved") {
		t.Errorf("move stdout = %q", stdout)
	}
	mustRun(t, dir, "pr", "stack", cliBackend7003, "1")
	// Out-of-range stack: exit 2.
	code, _, _ = runCapture(argsFor(dir, "pr", "stack", cliBackend7003, "9")...)
	if code != 2 {
		t.Errorf("stack 9 exit=%d, want 2", code)
	}
	// Verify via feature show JSON.
	stdout2, _ := mustRun(t, dir, "--json", "feature", "show", "B")
	env := decodeJSONEnvelope(t, stdout2)
	prs, _ := dataMap(t, env)["prs"].([]any)
	if len(prs) != 1 {
		t.Fatalf("B prs = %v, want the moved PR only", dataMap(t, env)["prs"])
	}
	if prs[0].(map[string]any)["stack"].(float64) != 0 {
		t.Errorf("moved PR stack = %v, want 0 (independent preserved on move)", prs[0])
	}
}

func TestCLIHelpAndUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"feature", "--help"},
		{"feature", "create", "--help"},
		{"pr", "--help"},
		{"pr", "snooze", "--help"},
	} {
		code, stdout, _ := runCapture(args...)
		if code != 0 || !strings.Contains(stdout, "Usage:") {
			t.Errorf("args %v exit=%d stdout=%q, want help", args, code, stdout)
		}
	}
	dir := t.TempDir()
	for _, rest := range [][]string{
		{"feature"},
		{"feature", "bogus"},
		{"feature", "create"},
		{"feature", "show"},
		{"pr"},
		{"pr", "bogus"},
		{"pr", "show"}, // Task 7 command: missing PRREF is exit 2
		{"pr", "mark"},
		{"pr", "mark", "bogus", cliBackend7002},
		{"pr", "add", cliBackend7002, "--bogus", "x", "--feature", "F"},
	} {
		if code, _, _ := runCapture(argsFor(dir, rest...)...); code != 2 {
			t.Errorf("args %v exit=%d, want 2", rest, code)
		}
	}
}
