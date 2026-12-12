package main

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pr-manager/internal/config"
)

type envelope struct {
	SchemaVersion int  `json:"schema_version"`
	OK            bool `json:"ok"`
	Data          struct {
		Path        string   `json:"path"`
		ConfigDir   string   `json:"config_dir"`
		ConfigPath  string   `json:"config_path"`
		Overwritten bool     `json:"overwritten"`
		Valid       bool     `json:"valid"`
		Warnings    []any    `json:"warnings"`
		Errors      []any    `json:"errors"`
		UnknownKeys []string `json:"unknown_keys"`
	} `json:"data"`
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Hint    string `json:"hint"`
	} `json:"error"`
}

func decodeEnvelope(t *testing.T, s string) envelope {
	t.Helper()
	var env envelope
	if err := json.Unmarshal([]byte(s), &env); err != nil {
		t.Fatalf("decode JSON envelope %q: %v", s, err)
	}
	if env.SchemaVersion != 1 {
		t.Fatalf("envelope schema_version = %d, want 1: %s", env.SchemaVersion, s)
	}
	return env
}

func initViaCLI(t *testing.T, dir string) {
	t.Helper()
	code, stdout, stderr := runCapture("--config-dir", dir, "config", "init")
	if code != 0 {
		t.Fatalf("config init exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
}

func TestConfigLoadHintSelection(t *testing.T) {
	path := "/cfg/config.yaml"
	initHint := "MISSING-HINT"
	fallback := "PARSE-HINT"

	// Permission (wrapped, deterministic — no chmod): names the
	// path + read permission and the re-run command, for both
	// doctor and validate rerun strings.
	permErr := fmt.Errorf("open %s: %w", path, fs.ErrPermission)
	if got, want := configLoadHint(permErr, path, initHint, fallback, "pr-manager doctor"),
		"Check read permission on "+path+", then re-run 'pr-manager doctor'"; got != want {
		t.Errorf("doctor permission hint = %q, want %q", got, want)
	}
	if got, want := configLoadHint(permErr, path, initHint, fallback, "pr-manager config validate"),
		"Check read permission on "+path+", then re-run 'pr-manager config validate'"; got != want {
		t.Errorf("validate permission hint = %q, want %q", got, want)
	}

	// Missing keeps the init hint.
	missingErr := fmt.Errorf("open %s: %w", path, fs.ErrNotExist)
	if got := configLoadHint(missingErr, path, initHint, fallback, "pr-manager doctor"); got != initHint {
		t.Errorf("missing hint = %q, want %q", got, initHint)
	}

	// Parse/other errors keep the caller's fallback.
	parseErr := fmt.Errorf("%s: yaml: line 3: bad", path)
	if got := configLoadHint(parseErr, path, initHint, fallback, "pr-manager doctor"); got != fallback {
		t.Errorf("parse hint = %q, want %q", got, fallback)
	}
}

func TestConfigInitViaCLI(t *testing.T) {
	dir := t.TempDir()
	code, stdout, stderr := runCapture("--config-dir", dir, "config", "init")
	if code != 0 {
		t.Fatalf("init exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "Created "+filepath.Join(dir, "config.yaml")) {
		t.Errorf("stdout = %q, want the Created line with the path", stdout)
	}
	if !strings.Contains(stdout, "Shipped defaults execute nothing external") {
		t.Errorf("stdout does not carry the SPEC section 14 statement:\n%s", stdout)
	}
	got, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("read written config: %v", err)
	}
	if string(got) != config.StockConfigText {
		t.Error("init did not write the stock config text")
	}

	// Second init without --force refuses and changes nothing.
	code, _, stderr = runCapture("--config-dir", dir, "config", "init")
	if code != 2 {
		t.Fatalf("second init exit=%d, want 2; stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, "already exists") {
		t.Errorf("second init stderr = %q, want an already-exists error", stderr)
	}

	// --force overwrites, and flags after the subcommand work too.
	code, stdout, _ = runCapture("config", "init", "--force", "--config-dir", dir)
	if code != 0 || !strings.Contains(stdout, "Overwrote ") {
		t.Fatalf("forced init exit=%d stdout=%q", code, stdout)
	}
}

func TestConfigInitJSON(t *testing.T) {
	dir := t.TempDir()
	code, stdout, stderr := runCapture("--config-dir", dir, "--json", "config", "init")
	if code != 0 {
		t.Fatalf("init --json exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	env := decodeEnvelope(t, stdout)
	if !env.OK || env.Data.ConfigPath != "" && env.Data.Path != filepath.Join(dir, "config.yaml") {
		t.Fatalf("envelope = %+v", env)
	}
	if env.Data.ConfigDir != dir {
		t.Errorf("data.config_dir = %q, want %q", env.Data.ConfigDir, dir)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty on JSON success", stderr)
	}
}

func TestConfigPathViaCLI(t *testing.T) {
	dir := t.TempDir()
	code, stdout, _ := runCapture("--config-dir", dir, "config", "path")
	if code != 0 {
		t.Fatalf("config path exit=%d", code)
	}
	if strings.TrimSpace(stdout) != filepath.Join(dir, "config.yaml") {
		t.Errorf("config path stdout = %q", stdout)
	}

	code, stdout, _ = runCapture("--config-dir", dir, "--json", "config", "path")
	if code != 0 {
		t.Fatalf("config path --json exit=%d", code)
	}
	env := decodeEnvelope(t, stdout)
	if !env.OK || env.Data.ConfigPath != filepath.Join(dir, "config.yaml") || env.Data.ConfigDir != dir {
		t.Fatalf("envelope = %+v", env)
	}
}

func writeConfigFile(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestConfigValidateCleanStock(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	for _, args := range [][]string{
		{"--config-dir", dir, "config", "validate"},
		{"--config-dir", dir, "config", "validate", "--strict"},
	} {
		code, stdout, stderr := runCapture(args...)
		if code != 0 {
			t.Errorf("args %v exit=%d stdout=%q stderr=%q, want clean validate", args, code, stdout, stderr)
		}
		if !strings.Contains(stdout, "config OK:") {
			t.Errorf("args %v stdout = %q, want config OK", args, stdout)
		}
	}
}

func TestConfigValidateUnknownKeyDefaultVsStrict(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, "config_version: 1\npoll_interval_second: 90\nrepos:\n  - name: delightiq/diq-backend\n")

	// Default: warning listed, exit 0.
	code, stdout, stderr := runCapture("--config-dir", dir, "config", "validate")
	if code != 0 {
		t.Fatalf("default validate exit=%d stdout=%q stderr=%q, want 0", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "config OK:") {
		t.Errorf("default stdout = %q, want config OK", stdout)
	}
	if !strings.Contains(stderr, "warning:") || !strings.Contains(stderr, "poll_interval_second") {
		t.Errorf("default stderr = %q, want the unknown-key warning listed", stderr)
	}

	// Strict: exit 2, error on stderr, nothing on stdout (text mode).
	code, stdout, stderr = runCapture("--config-dir", dir, "config", "validate", "--strict")
	if code != 2 {
		t.Fatalf("strict validate exit=%d, want 2", code)
	}
	if stdout != "" {
		t.Errorf("strict stdout = %q, want empty", stdout)
	}
	if !strings.Contains(stderr, "poll_interval_second") {
		t.Errorf("strict stderr = %q, want the typo key named", stderr)
	}

	// JSON modes.
	code, stdout, _ = runCapture("--config-dir", dir, "--json", "config", "validate")
	if code != 0 {
		t.Fatalf("default --json exit=%d", code)
	}
	env := decodeEnvelope(t, stdout)
	if !env.OK || !env.Data.Valid || len(env.Data.UnknownKeys) != 1 || env.Data.UnknownKeys[0] != "poll_interval_second" {
		t.Fatalf("default --json envelope = %+v", env)
	}

	code, stdout, stderr = runCapture("--config-dir", dir, "--json", "config", "validate", "--strict")
	if code != 2 {
		t.Fatalf("strict --json exit=%d, want 2", code)
	}
	if stdout != "" {
		t.Errorf("strict --json stdout = %q, want empty (errors go to stderr)", stdout)
	}
	env = decodeEnvelope(t, stderr)
	if env.OK || env.Error.Code != "config_invalid" || !strings.Contains(env.Error.Message, "poll_interval_second") {
		t.Fatalf("strict --json envelope = %+v", env)
	}
}

func TestConfigValidateQuotedPlaceholderViaCLI(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\nhooks:\n  ci_failed:\n    - command: 'echo \"Hello {{title}}\"'\n")
	code, stdout, stderr := runCapture("--config-dir", dir, "config", "validate")
	if code != 2 {
		t.Fatalf("quoted placeholder validate exit=%d stdout=%q stderr=%q, want 2", code, stdout, stderr)
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty on validation failure", stdout)
	}
	if !strings.Contains(stderr, "must not be quoted") || !strings.Contains(stderr, "hooks.ci_failed[0].command") {
		t.Errorf("stderr = %q, want the quoted-placeholder error with its path", stderr)
	}

	// Bare placeholder + quoted env var is accepted.
	writeConfigFile(t, dir, "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\nhooks:\n  ci_failed:\n    - command: 'echo {{title}} \"$PR_MANAGER_TITLE\"'\n")
	code, stdout, stderr = runCapture("--config-dir", dir, "config", "validate")
	if code != 0 {
		t.Fatalf("bare/env validate exit=%d stdout=%q stderr=%q, want 0", code, stdout, stderr)
	}
}

func writeTrackingFile(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "tracking.yaml"), []byte(content), 0o644); err != nil {
		t.Fatalf("write tracking: %v", err)
	}
}

// A6 warn-first staging (SPEC-HOOKS-V2 D24): tracking findings are
// listed at exit 0 by default and exit 2 under --strict; config
// findings are unchanged.
func TestConfigValidateTrackingWarnFirst(t *testing.T) {
	dir := t.TempDir()
	writeConfigFile(t, dir, "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\n")
	writeTrackingFile(t, dir, "tracking_version: 1\nfeatures:\n  - name: Feature\n    prs:\n"+
		"      - url: https://github.com/delightiq/diq-backend/pull/7002\n        stack: 1\n"+
		"        hooks:\n          bogus_event:\n            - command: 'echo hi'\n")

	code, stdout, stderr := runCapture("--config-dir", dir, "config", "validate")
	if code != 0 {
		t.Fatalf("default validate exit=%d stdout=%q stderr=%q, want 0 (warn-first)", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "config OK:") {
		t.Errorf("stdout = %q, want config OK", stdout)
	}
	if !strings.Contains(stderr, "bogus_event") || !strings.Contains(stderr, "tracking.yaml") {
		t.Errorf("stderr = %q, want the tracking finding listed with its file", stderr)
	}

	code, stdout, stderr = runCapture("--config-dir", dir, "config", "validate", "--strict")
	if code != 2 {
		t.Fatalf("strict validate exit=%d stdout=%q stderr=%q, want 2", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "bogus_event") {
		t.Errorf("strict stderr = %q, want the tracking finding as an error", stderr)
	}

	// JSON default: findings listed under tracking_issues, exit 0.
	code, stdout, _ = runCapture("--config-dir", dir, "--json", "config", "validate")
	if code != 0 {
		t.Fatalf("default --json exit=%d stdout=%q, want 0", code, stdout)
	}
	if !strings.Contains(stdout, `"tracking_issues"`) || !strings.Contains(stdout, "bogus_event") {
		t.Errorf("json = %q, want tracking_issues naming bogus_event", stdout)
	}

	// Clean tracking validates clean under --strict.
	writeTrackingFile(t, dir, "tracking_version: 1\nfeatures:\n  - name: Feature\n    prs:\n"+
		"      - url: https://github.com/delightiq/diq-backend/pull/7002\n        stack: 1\n")
	code, stdout, stderr = runCapture("--config-dir", dir, "config", "validate", "--strict")
	if code != 0 || !strings.Contains(stdout, "config OK:") {
		t.Fatalf("clean strict exit=%d stdout=%q stderr=%q, want 0", code, stdout, stderr)
	}
}

func TestConfigValidateMissingAndMalformed(t *testing.T) {
	dir := t.TempDir()
	code, _, stderr := runCapture("--config-dir", dir, "config", "validate")
	if code != 2 {
		t.Fatalf("missing config validate exit=%d, want 2", code)
	}
	if !strings.Contains(stderr, "config.yaml") || !strings.Contains(stderr, "config init") {
		t.Errorf("missing config stderr = %q, want the path + init hint", stderr)
	}

	malformed := "config_version: 1\nrepos: [unclosed\n"
	path := writeConfigFile(t, dir, malformed)
	code, _, stderr = runCapture("--config-dir", dir, "config", "validate")
	if code != 2 {
		t.Fatalf("malformed validate exit=%d, want 2", code)
	}
	if !strings.Contains(stderr, "config.yaml") || !strings.Contains(stderr, "line") {
		t.Errorf("malformed stderr = %q, want a precise file:line error", stderr)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != malformed {
		t.Errorf("malformed config was modified by validate")
	}
}

func TestConfigCommandUsageErrors(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"--config-dir", dir, "config"},
		{"--config-dir", dir, "config", "bogus"},
		{"--config-dir", dir, "config", "validate", "--bogus"},
		{"--config-dir", dir, "config", "init", "extra"},
	} {
		code, _, _ := runCapture(args...)
		if code != 2 {
			t.Errorf("args %v exit=%d, want 2 (usage error)", args, code)
		}
	}

	code, stdout, _ := runCapture("config", "--help")
	if code != 0 || !strings.Contains(stdout, "Usage: pr-manager config") || !strings.Contains(stdout, "validate [--strict]") {
		t.Errorf("config --help exit=%d stdout=%q", code, stdout)
	}
	code, stdout, _ = runCapture("config", "validate", "--help")
	if code != 0 || !strings.Contains(stdout, "Usage: pr-manager config validate") {
		t.Errorf("config validate --help exit=%d stdout=%q", code, stdout)
	}
}

// A10 schema audit: `config validate --strict` is clean (exit 0, no
// unknown keys in either file) for a stage-(a) config carrying global
// vars plus a tracking.yaml with entry vars/hooks. Locks ConfigSchema
// vars (A2) and the derived TrackingSchema dynamic blocks (A1) against
// orphan unknown-key strict errors.
func TestConfigValidateStrictStageAFilesClean(t *testing.T) {
	dir := t.TempDir()
	configText := "config_version: 1\n" +
		"poll_interval_seconds: 90\n" +
		"repos:\n" +
		"  - name: a/b\n" +
		"    require_ci: true\n" +
		"vars:\n" +
		"  team: G\n" +
		"hooks: {}\n"
	trackingText := "tracking_version: 1\n" +
		"features:\n" +
		"  - name: Alpha\n" +
		"    archived: false\n" +
		"    vars:\n" +
		"      ws: ws-1\n" +
		"    hooks:\n" +
		"      ci_failed:\n" +
		"        - command: \"echo {{vars.ws}}\"\n" +
		"    prs:\n" +
		"      - url: https://github.com/a/b/pull/1\n" +
		"        stack: 1\n" +
		"        vars:\n" +
		"          local: x\n" +
		"        hooks:\n" +
		"          ci_failed:\n" +
		"            - command: \"echo hi\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(configText), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tracking.yaml"), []byte(trackingText), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runCapture(argsFor(dir, "--json", "config", "validate", "--strict")...)
	if code != 0 {
		t.Fatalf("validate --strict exit=%d stdout=%q stderr=%q, want 0 (clean)", code, stdout, stderr)
	}
	data := dataMap(t, decodeJSONEnvelope(t, stdout))
	if !data["valid"].(bool) {
		t.Errorf("validate data.valid = %v, want true (%v)", data["valid"], data)
	}
	if uk, _ := data["unknown_keys"].([]any); len(uk) != 0 {
		t.Errorf("unknown_keys = %v, want empty", uk)
	}
	if uk, _ := data["unknown_tracking_keys"].([]any); len(uk) != 0 {
		t.Errorf("unknown_tracking_keys = %v, want empty", uk)
	}
	if issues, _ := data["tracking_issues"].([]any); len(issues) != 0 {
		t.Errorf("tracking_issues = %v, want empty", issues)
	}
}
