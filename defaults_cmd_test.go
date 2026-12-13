package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pr-manager/internal/store"
)

// Issue #11 CLI tests: config defaults writers (single + bulk
// atomic), pr add copy + --skip-global-defaults, feature create
// copy, apply-defaults backfill. Copy semantics proper are
// pinned in internal/core/defaults_test.go.

func writeDefaultsCLIConfig(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func readDefaultsConfigText(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	return string(data)
}

const cliDefaultsConfig = `config_version: 1
# owner comment must survive writers
repos:
  - name: delightiq/diq-backend
defaults:
  hooks:
    pr_merged:
      - notify: {body: "Merged {{pr_url}}"}
  vars:
    repo_path: /work/backend
`

func TestConfigDefaultsWriters(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	cfg := readDefaultsConfigText(t, dir)
	writeDefaultsCLIConfig(t, dir, strings.Replace(cfg, "config_version: 1", "config_version: 1\n# owner comment must survive writers", 1))

	mustRun(t, dir, "config", "defaults", "add-hook", "review_approved", "--command", "echo approved {{pr_number}}")
	mustRun(t, dir, "config", "defaults", "add-hooks", "--hooks", `[{"event":"pr_closed","notify":{"body":"Closed"}}]`)
	mustRun(t, dir, "config", "defaults", "add-schedule", "daily_nudge", "--cron", "0 9 * * 1-5", "--command", "echo nudge")
	mustRun(t, dir, "config", "defaults", "add-schedule-action", "daily_nudge", "--notify-body", "standup")
	mustRun(t, dir, "config", "defaults", "set-var", "repo_path", "/work/backend")
	mustRun(t, dir, "config", "defaults", "set-vars", "--vars", `[{"key":"team","value":"core"},{"key":"ids","value":["a","b"]}]`)

	got := readDefaultsConfigText(t, dir)
	if !strings.Contains(got, "# owner comment must survive writers") {
		t.Errorf("writer stripped owner comment:\n%s", got)
	}
	for _, want := range []string{"defaults:", "review_approved", "echo approved {{pr_number}}", "pr_closed", "daily_nudge", "repo_path", "team"} {
		if !strings.Contains(got, want) {
			t.Errorf("config missing %q after writers:\n%s", want, got)
		}
	}

	// Structural pin: decoded template shape (bulk hook event,
	// schedule action order/content), not just substrings.
	{
		st, serr := store.New(dir)
		if serr != nil {
			t.Fatalf("store.New: %v", serr)
		}
		f, lerr := st.LoadConfig()
		if lerr != nil {
			t.Fatalf("LoadConfig: %v", lerr)
		}
		cfg, derr := store.DecodeConfig(f)
		if derr != nil {
			t.Fatalf("DecodeConfig: %v", derr)
		}
		tpl := cfg.Defaults
		if tpl == nil {
			t.Fatal("defaults template nil after writers")
		}
		if got := tpl.Hooks["review_approved"]; len(got) != 1 || got[0].Command != "echo approved {{pr_number}}" {
			t.Errorf("review_approved template hooks = %+v", got)
		}
		if got := tpl.Hooks["pr_closed"]; len(got) != 1 || got[0].Notify == nil || got[0].Notify.Body != "Closed" {
			t.Errorf("bulk pr_closed template hooks = %+v", got)
		}
		sched := tpl.Schedules["daily_nudge"]
		if len(sched.Actions) != 2 || sched.Actions[0].Command != "echo nudge" || sched.Actions[1].Notify == nil || sched.Actions[1].Notify.Body != "standup" {
			t.Errorf("daily_nudge actions = %+v, want [command, notify] in order", sched.Actions)
		}
	}

	// Read views show the template (scope defaults).
	hooks := runVarsJSON(t, dir, "config", "defaults", "list-hooks")
	scopes := hooks["scopes"].([]any)
	if len(scopes) != 1 || scopes[0].(map[string]any)["scope"] != "defaults" {
		t.Fatalf("list-hooks scopes = %v, want one defaults scope", scopes)
	}
	vars := runVarsJSON(t, dir, "config", "defaults", "list-vars")
	if vars["vars"].(map[string]any)["repo_path"] != "/work/backend" {
		t.Errorf("list-vars = %v", vars)
	}
	scheds := runVarsJSON(t, dir, "config", "defaults", "list-schedules")
	if got := scheds["schedules"].([]any); len(got) != 1 {
		t.Errorf("list-schedules = %v, want 1", got)
	}

	// Removes + last-item prune: emptying the block deletes defaults:.
	mustRun(t, dir, "config", "defaults", "remove-hook", "review_approved")
	mustRun(t, dir, "config", "defaults", "remove-hook", "pr_closed")
	mustRun(t, dir, "config", "defaults", "remove-schedule", "daily_nudge")
	mustRun(t, dir, "config", "defaults", "unset-var", "repo_path")
	mustRun(t, dir, "config", "defaults", "unset-var", "team")
	mustRun(t, dir, "config", "defaults", "unset-var", "ids")
	got = readDefaultsConfigText(t, dir)
	// A real top-level defaults: key (the stock commented exemplar
	// is a `# defaults:` comment and must not count).
	if strings.Contains(got, "\ndefaults:") || strings.HasPrefix(got, "defaults:") {
		t.Errorf("emptied defaults block not pruned:\n%s", got)
	}
	if !strings.Contains(got, "# owner comment must survive writers") {
		t.Errorf("removals stripped owner comment:\n%s", got)
	}
}

func TestConfigDefaultsBulkAtomicAndRejects(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	writeDefaultsCLIConfig(t, dir, cliDefaultsConfig)
	before := readDefaultsConfigText(t, dir)

	// One bad item (feature event) fails the whole bulk call.
	runVarsExpect2(t, dir, "config", "defaults", "add-hooks", "--hooks",
		`[{"event":"review_commented","command":"echo ok"},{"event":"all_approved","command":"echo bad"}]`)
	// Null / empty bulk var values are rejected, not stored.
	runVarsExpect2(t, dir, "config", "defaults", "set-vars", "--vars",
		`[{"key":"x","value":null}]`)
	runVarsExpect2(t, dir, "config", "defaults", "set-vars", "--vars",
		`[{"key":"x","value":[]}]`)
	// Duplicate key in bulk vars fails atomically.
	runVarsExpect2(t, dir, "config", "defaults", "set-vars", "--vars",
		`[{"key":"x","value":"1"},{"key":"x","value":"2"}]`)
	// Single add-hook rejects feature events and --mode.
	runVarsExpect2(t, dir, "config", "defaults", "add-hook", "all_ci_passed", "--command", "echo x")
	runVarsExpect2(t, dir, "config", "defaults", "add-hook", "pr_merged", "--command", "echo x", "--mode", "feature")
	// add-schedules with an existing name fails atomically.
	runVarsExpect2(t, dir, "config", "defaults", "add-schedules", "--schedules",
		`[{"name":"s1","cron":"0 9 * * *","actions":[{"command":"echo 1"}]},{"name":"s1","cron":"0 10 * * *","actions":[{"command":"echo 2"}]}]`)

	if after := readDefaultsConfigText(t, dir); after != before {
		t.Errorf("config changed on rejected defaults writes\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestPRAddCopiesDefaultsAndSkipFlag(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	writeDefaultsCLIConfig(t, dir, cliDefaultsConfig)
	mustRun(t, dir, "feature", "create", "Alpha")

	data := runVarsJSON(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")
	applied := nestedMap(t, data, "defaults_applied")
	if _, ok := applied[cliBackend7002]; !ok {
		t.Fatalf("defaults_applied missing for added PR: %v", data["defaults_applied"])
	}
	if !strings.Contains(readTrackingText(t, dir), "Merged {{pr_url}}") {
		t.Errorf("copied defaults hook missing from tracking:\n%s", readTrackingText(t, dir))
	}
	// Live global hooks list is unchanged by the template (never fires).
	hooksList := runVarsJSON(t, dir, "hooks", "list")
	if s := hooksList["scopes"]; s != nil {
		t.Errorf("hooks list shows template hooks: %v", s)
	}

	// --skip-global-defaults: plain add, no copy.
	data2 := runVarsJSON(t, dir, "pr", "add", cliBackend7003, "--feature", "Alpha", "--skip-global-defaults")
	if _, ok := data2["defaults_applied"]; ok {
		t.Errorf("defaults_applied present with --skip-global-defaults: %v", data2["defaults_applied"])
	}
	got := runVarsJSON(t, dir, "pr", "list-hooks", cliBackend7003)
	scopes := got["scopes"].([]any)
	for _, s := range scopes {
		sc := s.(map[string]any)
		if sc["scope"] == "pr" && len(sc["events"].([]any)) != 0 {
			t.Errorf("skipped PR 7003 carries copied hooks: %v", sc)
		}
	}
}

func TestFeatureCreateCopiesDefaultsToPR(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	writeDefaultsCLIConfig(t, dir, cliDefaultsConfig)

	data := runVarsJSON(t, dir, "feature", "create", "Beta", "--add", cliBackend7002)
	if _, ok := nestedMap(t, data, "defaults_applied")[cliBackend7002]; !ok {
		t.Errorf("feature create defaults_applied missing: %v", data)
	}
	// Feature-scope hooks list must not show the template hook.
	fHooks := runVarsJSON(t, dir, "feature", "list-hooks", "Beta")
	for _, s := range fHooks["scopes"].([]any) {
		sc := s.(map[string]any)
		for _, ev := range sc["events"].([]any) {
			if ev.(map[string]any)["event"] == "pr_merged" && sc["scope"] == "feature" {
				t.Errorf("defaults hook landed at feature scope: %v", sc)
			}
		}
	}
}

func TestApplyDefaultsCommands(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	writeDefaultsCLIConfig(t, dir, cliDefaultsConfig)
	mustRun(t, dir, "feature", "create", "Alpha")
	// Add without the copy, then backfill on demand.
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha", "--skip-global-defaults")

	res := runVarsJSON(t, dir, "pr", "apply-defaults", cliBackend7002)
	if res["noop"] == true {
		t.Fatalf("first apply-defaults reported noop: %v", res)
	}
	res2 := runVarsJSON(t, dir, "pr", "apply-defaults", cliBackend7002)
	if res2["noop"] != true {
		t.Errorf("second apply-defaults not noop: %v", res2)
	}
	// Feature-level apply is now a noop too.
	res3 := runVarsJSON(t, dir, "feature", "apply-defaults", "Alpha")
	if res3["noop"] != true {
		t.Errorf("feature apply-defaults after pr apply not noop: %v", res3)
	}
	// Archived rejects, nothing written.
	mustRun(t, dir, "feature", "archive", "Alpha", "--yes")
	runVarsExpect2(t, dir, "feature", "apply-defaults", "Alpha")
	runVarsExpect2(t, dir, "pr", "apply-defaults", cliBackend7002)
}
