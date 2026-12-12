package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pr-manager/internal/config"
)

// Ticket A9 CLI tests (SPEC-HOOKS-V2 §9 hooks block): add-hook
// bindable matrix + identity noop, mode storage (per_pr omitted,
// feature stored), remove-hook index rules + block deletion,
// list-hooks scoping/order, `hooks test --scope/--feature`,
// `hooks log --scope/--feature` legacy normalization, and comment
// preservation on add/remove round-trips.

func runHookJSON(t *testing.T, dir string, rest ...string) map[string]any {
	t.Helper()
	code, stdout, stderr := runCapture(argsFor(dir, append([]string{"--json"}, rest...)...)...)
	if code != 0 {
		t.Fatalf("args %v exit=%d stdout=%q stderr=%q, want 0", rest, code, stdout, stderr)
	}
	env := decodeJSONEnvelope(t, stdout)
	if !env.OK {
		t.Fatalf("args %v envelope=%+v", rest, env)
	}
	return dataMap(t, env)
}

func runHookExpect2(t *testing.T, dir string, rest ...string) jsonEnvelope {
	t.Helper()
	code, stdout, stderr := runCapture(argsFor(dir, append([]string{"--json"}, rest...)...)...)
	if code != 2 {
		t.Fatalf("args %v exit=%d, want 2; stdout=%q stderr=%q", rest, code, stdout, stderr)
	}
	env := decodeJSONEnvelope(t, stderr)
	if env.OK {
		t.Fatalf("args %v error envelope ok=true", rest)
	}
	return env
}

func hooksScopes(t *testing.T, data map[string]any) []map[string]any {
	t.Helper()
	raw, _ := data["scopes"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, s := range raw {
		m, _ := s.(map[string]any)
		if m == nil {
			t.Fatalf("scopes entry not a map: %v", s)
		}
		out = append(out, m)
	}
	return out
}

func scopeCommands(t *testing.T, scope map[string]any, event string) []map[string]any {
	t.Helper()
	for _, e := range scope["events"].([]any) {
		em := e.(map[string]any)
		if em["event"] == event {
			cmds := []map[string]any{}
			for _, c := range em["commands"].([]any) {
				cmds = append(cmds, c.(map[string]any))
			}
			return cmds
		}
	}
	return nil
}

func TestPRAddHookMatrixIdentityNoop(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")

	data := runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo one", "--timeout", "5")
	if data["index"].(float64) != 0 || data["noop"] == true || data["scope"] != "pr" {
		t.Errorf("add-hook data = %v, want index 0 non-noop pr scope", data)
	}
	before, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	// Identical triple = noop exit 0, no write.
	data = runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo one", "--timeout", "5")
	if data["noop"] != true || data["index"].(float64) != 0 {
		t.Errorf("identical add-hook = %v, want noop index 0", data)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml")); string(after) != string(before) {
		t.Errorf("tracking changed on identity noop")
	}
	// Same command, different timeout = appends. No timeout also appends.
	if data = runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo one", "--timeout", "9"); data["index"].(float64) != 1 {
		t.Errorf("diff-timeout add index = %v, want 1", data["index"])
	}
	if data = runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo one"); data["index"].(float64) != 2 {
		t.Errorf("no-timeout add index = %v, want 2", data["index"])
	}
	// Unset vars are NOT rejected at add time (added later; runtime skips).
	runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo {{vars.later}}")

	// Matrix + validation rejections, all exit 2.
	cases := []struct {
		what string
		rest []string
		code string
	}{
		{"feature event on PR", []string{"pr", "add-hook", cliBackend7002, "all_ci_passed", "--command", "echo x"}, "event_not_bindable"},
		{"schedule_due on PR", []string{"pr", "add-hook", cliBackend7002, "schedule_due", "--command", "echo x"}, "event_not_bindable"},
		{"unknown event", []string{"pr", "add-hook", cliBackend7002, "bogus_event", "--command", "echo x"}, "unknown_event"},
		{"zero timeout", []string{"pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo x", "--timeout", "0"}, "invalid_timeout"},
		{"negative timeout", []string{"pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo x", "--timeout", "-3"}, "invalid_timeout"},
		{"quoted placeholder", []string{"pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo '{{title}}'"}, "invalid_hook_command"},
	}
	for _, tc := range cases {
		env := runHookExpect2(t, dir, tc.rest...)
		if env.Error.Code != tc.code {
			t.Errorf("%s: code = %q, want %q (err=%v)", tc.what, env.Error.Code, tc.code, env.Error)
		}
	}
	runHookExpect2(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo x", "--timeout", "abc")
	runHookExpect2(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed") // missing --command
	env := runHookExpect2(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo x", "--mode", "feature")
	if env.Error.Code != "invalid_hook_mode" {
		t.Errorf("pr add-hook --mode code = %q, want invalid_hook_mode (core bar, not unknown flag)", env.Error.Code)
	}
	// None of the rejected commands landed: 3 + vars.later = 4 hooks.
	view := runHookJSON(t, dir, "pr", "list-hooks", cliBackend7002)
	scopes := hooksScopes(t, view)
	if got := len(scopeCommands(t, scopes[2], "ci_failed")); got != 4 {
		t.Errorf("pr ci_failed hooks = %d, want 4 (%v)", got, scopes[2])
	}
}

func TestFeatureAddHookModeStorage(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")

	// Default per_pr on a PR event: stored WITHOUT a mode field.
	runHookJSON(t, dir, "feature", "add-hook", "Alpha", "ci_failed", "--command", "echo pp")
	// Explicit per_pr also stores no mode (documented omit-if-default).
	runHookJSON(t, dir, "feature", "add-hook", "Alpha", "ci_failed", "--command", "echo pp2", "--mode", "per_pr")
	// Explicit feature mode on a PR event stores mode: feature.
	runHookJSON(t, dir, "feature", "add-hook", "Alpha", "review_approved", "--command", "echo fm", "--mode", "feature")
	// Feature event with no --mode stores mode: feature.
	runHookJSON(t, dir, "feature", "add-hook", "Alpha", "all_ci_passed", "--command", "echo fe")

	content, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	s := string(content)
	if strings.Contains(s, "mode: per_pr") {
		t.Errorf("per_pr mode stored in file, want omitted:\n%s", s)
	}
	if !strings.Contains(s, "mode: feature") {
		t.Errorf("feature mode not stored:\n%s", s)
	}
	// Identity: re-adding the per_pr default hook is a noop even
	// though the file stores no mode field.
	data := runHookJSON(t, dir, "feature", "add-hook", "Alpha", "ci_failed", "--command", "echo pp")
	if data["noop"] != true {
		t.Errorf("default-mode re-add = %v, want noop", data)
	}
	// Explicit per_pr on the stored-feature hook is a DIFFERENT
	// triple on a PR event: appends (runs in both modes, owner choice).
	runHookJSON(t, dir, "feature", "add-hook", "Alpha", "review_approved", "--command", "echo fm", "--mode", "per_pr")

	// Rejections.
	env := runHookExpect2(t, dir, "feature", "add-hook", "Alpha", "all_ci_passed", "--command", "echo x", "--mode", "per_pr")
	if env.Error.Code != "invalid_hook_mode" {
		t.Errorf("per_pr on feature-event code = %q, want invalid_hook_mode", env.Error.Code)
	}
	env = runHookExpect2(t, dir, "feature", "add-hook", "Alpha", "schedule_due", "--command", "echo x")
	if env.Error.Code != "event_not_bindable" {
		t.Errorf("schedule_due code = %q", env.Error.Code)
	}
	runHookExpect2(t, dir, "feature", "add-hook", "Alpha", "bogus", "--command", "echo x")
	runHookExpect2(t, dir, "feature", "add-hook", "Alpha", "ci_failed", "--command", "echo x", "--mode", "bogus")
	runHookExpect2(t, dir, "feature", "add-hook", "Nope", "ci_failed", "--command", "echo x")

	// Effective modes in list-hooks: per_pr default shows, feature shows.
	view := runHookJSON(t, dir, "feature", "list-hooks", "Alpha")
	scopes := hooksScopes(t, view)
	feat := scopes[1]
	if got := scopeCommands(t, feat, "ci_failed")[0]["mode"]; got != "per_pr" {
		t.Errorf("ci_failed[0].mode = %v, want per_pr", got)
	}
	if got := scopeCommands(t, feat, "review_approved")[0]["mode"]; got != "feature" {
		t.Errorf("review_approved[0].mode = %v, want feature", got)
	}
	if got := scopeCommands(t, feat, "all_ci_passed")[0]["mode"]; got != "feature" {
		t.Errorf("all_ci_passed[0].mode = %v, want feature", got)
	}
}

func TestRemoveHookIndexRulesAndBlockDeletion(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")
	runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo one")
	runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo two")

	// >1 entries: missing index = exit 2; out-of-range = exit 2.
	env := runHookExpect2(t, dir, "pr", "remove-hook", cliBackend7002, "ci_failed")
	if env.Error.Code != "hook_index_required" {
		t.Errorf("missing-index code = %q, want hook_index_required", env.Error.Code)
	}
	runHookExpect2(t, dir, "pr", "remove-hook", cliBackend7002, "ci_failed", "--index", "2")
	runHookExpect2(t, dir, "pr", "remove-hook", cliBackend7002, "ci_failed", "--index", "-1")
	runHookExpect2(t, dir, "pr", "remove-hook", cliBackend7002, "review_approved") // absent event

	data := runHookJSON(t, dir, "pr", "remove-hook", cliBackend7002, "ci_failed", "--index", "1")
	if data["command"] != "echo two" || data["index"].(float64) != 1 {
		t.Errorf("remove --index 1 data = %v", data)
	}
	// One left: no index needed. Removing it deletes event + block.
	runHookJSON(t, dir, "pr", "remove-hook", cliBackend7002, "ci_failed")
	content, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	for _, line := range strings.Split(string(content), "\n") {
		if strings.TrimSpace(line) == "hooks:" {
			t.Errorf("active hooks: block left after last removal:\n%s", content)
		}
	}
	runHookExpect2(t, dir, "pr", "remove-hook", cliBackend7002, "ci_failed")

	// Feature scope: same rules; last removal deletes the block.
	runHookJSON(t, dir, "feature", "add-hook", "Alpha", "ci_failed", "--command", "echo f1")
	runHookJSON(t, dir, "feature", "remove-hook", "Alpha", "ci_failed")
	content, _ = os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	for _, line := range strings.Split(string(content), "\n") {
		if strings.TrimSpace(line) == "hooks:" {
			t.Errorf("active feature hooks: block left:\n%s", content)
		}
	}
	runHookExpect2(t, dir, "feature", "remove-hook", "Nope", "ci_failed")
}

func TestListHooksScopingAndOrder(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), `config_version: 1
hooks:
  ci_failed:
    - command: "echo global"
      timeout_seconds: 3
`)
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    hooks:
      ci_failed:
        - command: "echo feat"
    prs:
      - url: `+cliBackend7002+`
        stack: 1
        hooks:
          ci_failed:
            - command: "echo pr"
              timeout_seconds: 8
`)
	view := runHookJSON(t, dir, "pr", "list-hooks", cliBackend7002)
	scopes := hooksScopes(t, view)
	if len(scopes) != 3 || scopes[0]["scope"] != "global" || scopes[1]["scope"] != "feature" || scopes[2]["scope"] != "pr" {
		t.Fatalf("pr list-hooks scopes = %v, want global/feature/pr order", scopes)
	}
	g := scopeCommands(t, scopes[0], "ci_failed")[0]
	if g["command"] != "echo global" || g["timeout_seconds"].(float64) != 3 {
		t.Errorf("global hook = %v", g)
	}
	f := scopeCommands(t, scopes[1], "ci_failed")[0]
	if f["command"] != "echo feat" || f["mode"] != "per_pr" {
		t.Errorf("feature hook = %v, want echo feat per_pr", f)
	}
	p := scopeCommands(t, scopes[2], "ci_failed")[0]
	if p["command"] != "echo pr" || p["timeout_seconds"].(float64) != 8 {
		t.Errorf("pr hook = %v", p)
	}
	if _, hasMode := p["mode"]; hasMode {
		t.Errorf("pr hook carries mode field: %v", p)
	}

	// Feature list: global + feature only.
	fview := runHookJSON(t, dir, "feature", "list-hooks", "Alpha")
	fscopes := hooksScopes(t, fview)
	if len(fscopes) != 2 || fscopes[0]["scope"] != "global" || fscopes[1]["scope"] != "feature" {
		t.Fatalf("feature list-hooks scopes = %v, want global/feature", fscopes)
	}
	// Text mode shows the same sections.
	stdout, _ := mustRun(t, dir, "pr", "list-hooks", cliBackend7002)
	for _, want := range []string{"global:", "feature:", "pr:", "echo global", "echo feat", "echo pr"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("text list-hooks missing %q:\n%s", want, stdout)
		}
	}
	// Unknown PR / feature exit 2.
	runHookExpect2(t, dir, "pr", "list-hooks", cliBackend7003)
	runHookExpect2(t, dir, "feature", "list-hooks", "Nope")
}

func TestHooksPreserveCommentsOnAddRemove(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\n")
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
# top comment
features:
  - name: Alpha
    archived: false
    prs:
      - url: `+cliBackend7002+`
        stack: 1
        hooks:
          # keep this hook comment
          ci_failed:
            - command: "echo keep"
`)
	runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo added")
	runHookJSON(t, dir, "pr", "remove-hook", cliBackend7002, "ci_failed", "--index", "1")
	content, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	s := string(content)
	for _, want := range []string{"# top comment", "# keep this hook comment", "echo keep"} {
		if !strings.Contains(s, want) {
			t.Errorf("comment/content %q lost:\n%s", want, s)
		}
	}
	if strings.Contains(s, "echo added") {
		t.Errorf("removed hook still present:\n%s", s)
	}
}

// --- hooks test scopes -----------------------------------------------------------

func writeScopedHooksFixture(t *testing.T, dir string) {
	t.Helper()
	writeHooksFixture(t, dir, `config_version: 1
repos:
  - name: delightiq/diq-backend
hooks:
  ci_failed:
    - command: "printf %s {{vars.greeting}} > global.txt"
  all_ci_passed:
    - command: "printf %s {{feature}} > featglobal.txt"
`)
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Entity resolution
    archived: false
    vars:
      greeting: featval
    hooks:
      ci_failed:
        - command: "printf %s {{pr_number}} > feat.txt"
        - command: "printf %s {{pr_url}} > featmode.txt"
          mode: feature
      all_ci_passed:
        - command: "printf %s {{pr_url}} > feat.txt"
          mode: feature
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
        vars:
          greeting: prval
        hooks:
          ci_failed:
            - command: "printf %s {{title}} > pr.txt"
      - url: https://github.com/delightiq/diq-backend/pull/7003
        stack: 2
`)
}

func hooksTestJSON(t *testing.T, dir string, rest ...string) map[string]any {
	t.Helper()
	code, stdout, stderr := runPinned(argsFor(dir, append([]string{"--json"}, rest...)...)...)
	if code != 0 {
		t.Fatalf("args %v exit=%d stdout=%q stderr=%q, want 0", rest, code, stdout, stderr)
	}
	return dataMap(t, decodeJSONEnvelope(t, stdout))
}

func testCommands(t *testing.T, data map[string]any) []map[string]any {
	t.Helper()
	out := []map[string]any{}
	for _, c := range data["commands"].([]any) {
		out = append(out, c.(map[string]any))
	}
	return out
}

func TestHooksTestScopesDryRun(t *testing.T) {
	dir := t.TempDir()
	writeScopedHooksFixture(t, dir)

	// Default all: global, feature(per_pr), feature(mode), pr in order.
	data := hooksTestJSON(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002")
	cmds := testCommands(t, data)
	if len(cmds) != 4 {
		t.Fatalf("all-scope commands = %d, want 4 (%v)", len(cmds), cmds)
	}
	wantScopes := []string{"global", "feature", "feature", "pr"}
	for i, want := range wantScopes {
		if cmds[i]["scope"] != want {
			t.Errorf("cmd[%d].scope = %v, want %s", i, cmds[i]["scope"], want)
		}
	}
	// D4: the global run renders the PR-scope var in PR context.
	if cmds[0]["rendered_command"] != "printf %s 'prval' > global.txt" {
		t.Errorf("global rendered = %v, want PR var prval", cmds[0]["rendered_command"])
	}
	// per_pr feature run renders with the PR context.
	if cmds[1]["rendered_command"] != "printf %s '7002' > feat.txt" {
		t.Errorf("per_pr rendered = %v", cmds[1]["rendered_command"])
	}
	// mode: feature renders with the pure feature context (empty pr_url).
	if cmds[2]["rendered_command"] != "printf %s '' > featmode.txt" {
		t.Errorf("feature-mode rendered = %v, want empty pr_url", cmds[2]["rendered_command"])
	}
	if cmds[3]["rendered_command"] != "printf %s 'email/meeting APIs v2' > pr.txt" {
		t.Errorf("pr rendered = %v", cmds[3]["rendered_command"])
	}
	// Dry-run executed nothing.
	for _, f := range []string{"global.txt", "feat.txt", "pr.txt"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("dry-run created %s", f)
		}
	}

	// --scope pr / global / feature filter to that scope only.
	for scope, wantN := range map[string]int{"pr": 1, "global": 1, "feature": 2} {
		data = hooksTestJSON(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002", "--scope", scope)
		cmds = testCommands(t, data)
		if len(cmds) != wantN || data["scope"] != scope {
			t.Errorf("scope %s: %d commands scope=%v, want %d/%s", scope, len(cmds), data["scope"], wantN, scope)
		}
		for _, cm := range cmds {
			if cm["scope"] != scope {
				t.Errorf("scope %s: cmd scope = %v", scope, cm["scope"])
			}
		}
	}
	// Global scope in PR context still resolves G+F+P (prval above);
	// feature scope alone resolves only feature runs.
	data = hooksTestJSON(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002", "--scope", "feature")
	cmds = testCommands(t, data)
	if cmds[0]["rendered_command"] != "printf %s '7002' > feat.txt" {
		t.Errorf("feature-scope first rendered = %v", cmds[0]["rendered_command"])
	}
}

// B7: `hooks test` (dry-run) accepts every config.KnownEvents name
// for a PR — rendering configured commands or reporting none — and
// schedule_due stays rejected (stage (d) owns the schedule form).
func TestHooksTestAcceptsEveryKnownEvent(t *testing.T) {
	dir := t.TempDir()
	writeScopedHooksFixture(t, dir)

	for _, event := range config.KnownEvents {
		data := hooksTestJSON(t, dir, "hooks", "test", event, "--pr", "delightiq/diq-backend#7002")
		if data["event"] != event {
			t.Errorf("event %s: data.event = %v", event, data["event"])
		}
		if data["executed"] != false {
			t.Errorf("event %s: executed = %v, want dry-run false", event, data["executed"])
		}
	}
	if code, _, _ := runCapture(argsFor(dir, "--json", "hooks", "test", "schedule_due", "--pr", "delightiq/diq-backend#7002")...); code != 2 {
		t.Errorf("schedule_due hooks test exit = %d, want 2 (not bindable until stage d)", code)
	}
}

// B6 LOW-1 / B7: `hooks test status_changed` dry-run renders
// {{from_status}} from the stored EventValues observed value and
// {{to_status}} from the current derived status.
func TestHooksTestStatusChangedFromToDryRun(t *testing.T) {
	dir := t.TempDir()
	writeHooksFixture(t, dir, `config_version: 1
repos:
  - name: delightiq/diq-backend
hooks:
  status_changed:
    - command: "echo {{from_status}}->{{to_status}}"
`)
	statePath := filepath.Join(dir, "state.yaml")
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	// Stored observed under the 7002 entry (appending at file end lands
	// inside that entry: it is the only PR in the fixture state).
	writeTextFile(t, statePath, string(raw)+`    event_values:
      status_changed: {observed: awaiting_review, fired: awaiting_review}
`)
	data := hooksTestJSON(t, dir, "hooks", "test", "status_changed", "--pr", "delightiq/diq-backend#7002")
	cmds := testCommands(t, data)
	if len(cmds) != 1 {
		t.Fatalf("commands = %v, want 1", cmds)
	}
	rendered, _ := cmds[0]["rendered_command"].(string)
	if want := "echo 'awaiting_review'->'ci_failed'"; rendered != want {
		t.Errorf("rendered = %q, want %q (stored from_status, current derived to_status)", rendered, want)
	}
}

func TestHooksTestScopeExecuteAndUnset(t *testing.T) {
	dir := t.TempDir()
	writeScopedHooksFixture(t, dir)

	// Execute only the pr scope: only pr.txt appears; log is pr-scoped.
	stdout, _ := mustRunPinned(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002", "--scope", "pr", "--execute")
	if !strings.Contains(stdout, "scope: pr") {
		t.Errorf("execute text missing scope line:\n%s", stdout)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "pr.txt")); err != nil || string(got) != "email/meeting APIs v2" {
		t.Fatalf("pr.txt = %q err=%v\n%s", got, err, stdout)
	}
	for _, f := range []string{"global.txt", "feat.txt", "featmode.txt"} {
		if _, err := os.Stat(filepath.Join(dir, f)); !os.IsNotExist(err) {
			t.Errorf("--scope pr execute created %s", f)
		}
	}
	logData, err := os.ReadFile(filepath.Join(dir, "actions.log"))
	if err != nil {
		t.Fatalf("read actions.log: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(logData), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("actions.log lines = %d, want 1\n%s", len(lines), logData)
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &entry); err != nil {
		t.Fatalf("log line JSON: %v", err)
	}
	if entry["scope"] != "pr" || entry["via"] != "hooks-test" {
		t.Errorf("log entry = %v, want scope=pr via=hooks-test", entry)
	}

	// Unset var in a scoped run: dry-run warns per command (A5 shape).
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Entity resolution
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
        hooks:
          ci_passed:
            - command: "echo {{vars.missing}}"
`)
	stdout, _ = mustRunPinned(t, dir, "hooks", "test", "ci_passed", "--pr", "delightiq/diq-backend#7002", "--scope", "pr")
	if !strings.Contains(stdout, "unset var: missing") {
		t.Errorf("dry-run missing unset line:\n%s", stdout)
	}

	// LOW-4a execute path: the unset-var command skips+logs via
	// hooks-test and never runs (no marker file).
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Entity resolution
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
        hooks:
          ci_passed:
            - command: "touch marker-{{vars.missing}}.txt"
`)
	if err := os.Remove(filepath.Join(dir, "actions.log")); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove log: %v", err)
	}
	stdout, _ = mustRunPinned(t, dir, "hooks", "test", "ci_passed", "--pr", "delightiq/diq-backend#7002", "--scope", "pr", "--execute")
	if !strings.Contains(stdout, "unset_var=missing") {
		t.Errorf("execute missing unset_var status:\n%s", stdout)
	}
	if _, err := os.Stat(filepath.Join(dir, "marker-.txt")); !os.IsNotExist(err) {
		t.Errorf("unset-var command executed (marker exists)")
	}
	logData, err = os.ReadFile(filepath.Join(dir, "actions.log"))
	if err != nil {
		t.Fatalf("read actions.log: %v", err)
	}
	lines = strings.Split(strings.TrimRight(string(logData), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("actions.log lines = %d, want 1 skip record\n%s", len(lines), logData)
	}
	var skipEntry map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &skipEntry); err != nil {
		t.Fatalf("skip log JSON: %v", err)
	}
	if skipEntry["outcome"] != "skipped_unset_var" || skipEntry["var"] != "missing" || skipEntry["via"] != "hooks-test" || skipEntry["scope"] != "pr" {
		t.Errorf("execute skip log = %v, want skipped_unset_var/missing via=hooks-test scope=pr", skipEntry)
	}
}

func TestHooksTestFeatureForm(t *testing.T) {
	dir := t.TempDir()
	writeScopedHooksFixture(t, dir)

	// Feature event with --feature: pure feature context, counts from
	// state (7002 OPEN snapshot present; 7003 never polled -> degraded).
	data := hooksTestJSON(t, dir, "hooks", "test", "all_ci_passed", "--feature", "Entity resolution")
	cmds := testCommands(t, data)
	if len(cmds) != 2 || cmds[0]["scope"] != "global" || cmds[1]["scope"] != "feature" {
		t.Fatalf("feature-form commands = %v, want global+feature", cmds)
	}
	if cmds[0]["rendered_command"] != "printf %s 'Entity resolution' > featglobal.txt" {
		t.Errorf("global feature-event rendered = %v", cmds[0]["rendered_command"])
	}
	if cmds[1]["rendered_command"] != "printf %s '' > feat.txt" {
		t.Errorf("feature-hook rendered = %v, want empty pr_url", cmds[1]["rendered_command"])
	}
	if data["feature_pr_count"].(float64) != 2 || data["feature_open_count"].(float64) != 1 || data["feature_merged_count"].(float64) != 0 {
		t.Errorf("counts = pr:%v open:%v merged:%v, want 2/1/0", data["feature_pr_count"], data["feature_open_count"], data["feature_merged_count"])
	}
	if data["degraded"] != true {
		t.Errorf("degraded = %v, want true (7003 never polled)", data["degraded"])
	}
	if data["pr_url"] != "" || data["feature"] != "Entity resolution" {
		t.Errorf("pr_url/feature = %v/%v", data["pr_url"], data["feature"])
	}

	// Execute writes with the empty PR identity.
	mustRunPinned(t, dir, "hooks", "test", "all_ci_passed", "--feature", "Entity resolution", "--execute")
	if got, err := os.ReadFile(filepath.Join(dir, "featglobal.txt")); err != nil || string(got) != "Entity resolution" {
		t.Fatalf("featglobal.txt = %q err=%v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "feat.txt")); err != nil || string(got) != "" {
		t.Fatalf("feat.txt = %q err=%v, want empty (pr_url empty)", got, err)
	}

	// Mutual exclusion + form errors all exit 2.
	for _, rest := range [][]string{
		{"hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002", "--feature", "Entity resolution"},
		{"hooks", "test", "all_ci_passed", "--pr", "delightiq/diq-backend#7002"},
		{"hooks", "test", "all_ci_passed"},
		{"hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002", "--scope", "bogus"},
		{"hooks", "test", "all_ci_passed", "--feature", "Entity resolution", "--scope", "pr"},
		{"hooks", "test", "schedule_due", "--pr", "delightiq/diq-backend#7002"},
		{"hooks", "test", "schedule", "x", "--pr", "delightiq/diq-backend#7002"},
	} {
		code, _, stderr := runCapture(argsFor(dir, rest...)...)
		if code != 2 {
			t.Errorf("args %v exit=%d stderr=%q, want 2", rest, code, stderr)
		}
	}
}

func TestHooksLogScopeFeatureFiltersLegacy(t *testing.T) {
	dir := t.TempDir()
	writeHooksFixture(t, dir, hooksTestConfig)
	mk := func(extra, via, cmd string) string {
		return `{"ts":"2026-12-11T12:00:00Z","event":"ci_failed","pr_url":"` + cliBackend7002 + `","rendered_command":"` + cmd + `","exit_code":0,"timed_out":false,"duration_ms":3,"stdout_tail":"","stderr_tail":"","via":"` + via + `"` + extra + `}`
	}
	lines := []string{
		mk(`,"feature":"Alpha"`, "daemon", "cmd-legacy-global"),
		mk(``, "keybinding", "cmd-legacy-keybinding"),
		mk(`,"scope":"pr","feature":"Alpha"`, "daemon", "cmd-pr"),
		mk(`,"scope":"none"`, "daemon", "cmd-none"),
		mk(`,"scope":"feature","feature":"Beta"`, "daemon", "cmd-feat-beta"),
	}
	writeTextFile(t, filepath.Join(dir, "actions.log"), strings.Join(lines, "\n")+"\n")

	commandsOf := func(rest ...string) []string {
		data := hooksTestJSON(t, dir, append([]string{"hooks", "log", "--tail", "50"}, rest...)...)
		out := []string{}
		for _, e := range data["entries"].([]any) {
			out = append(out, e.(map[string]any)["rendered_command"].(string))
		}
		return out
	}
	join := strings.Join
	if got := join(commandsOf("--scope", "global"), ","); got != "cmd-legacy-global" {
		t.Errorf("scope global = %q, want legacy daemon line only", got)
	}
	if got := join(commandsOf("--scope", "keybinding"), ","); got != "cmd-legacy-keybinding" {
		t.Errorf("scope keybinding = %q, want legacy keybinding line", got)
	}
	if got := join(commandsOf("--scope", "pr"), ","); got != "cmd-pr" {
		t.Errorf("scope pr = %q", got)
	}
	if got := join(commandsOf("--scope", "none"), ","); got != "cmd-none" {
		t.Errorf("scope none = %q", got)
	}
	if got := join(commandsOf("--feature", "Alpha"), ","); got != "cmd-legacy-global,cmd-pr" {
		t.Errorf("feature Alpha = %q", got)
	}
	if got := join(commandsOf("--scope", "feature", "--feature", "Beta"), ","); got != "cmd-feat-beta" {
		t.Errorf("scope feature + Beta = %q", got)
	}
	// Unfiltered: scopes normalized on read (legacy daemon -> global,
	// legacy keybinding -> keybinding).
	data := hooksTestJSON(t, dir, "hooks", "log", "--tail", "50")
	entries := data["entries"].([]any)
	if len(entries) != 5 {
		t.Fatalf("entries = %d, want 5", len(entries))
	}
	if entries[0].(map[string]any)["scope"] != "global" || entries[1].(map[string]any)["scope"] != "keybinding" {
		t.Errorf("normalized scopes = %v / %v, want global/keybinding", entries[0].(map[string]any)["scope"], entries[1].(map[string]any)["scope"])
	}
	if data["scope"] != nil {
		t.Errorf("unfiltered log data scope = %v, want omitted", data["scope"])
	}
	// LOW-4b: --tail 2 with --scope returns the last 2 MATCHING
	// lines over interleaved non-matching lines.
	writeTextFile(t, filepath.Join(dir, "actions.log"), strings.Join([]string{
		mk(`,"scope":"global"`, "daemon", "g1"),
		mk(`,"scope":"pr"`, "daemon", "p1"),
		mk(`,"scope":"global"`, "daemon", "g2"),
		mk(``, "keybinding", "k1"),
		mk(`,"scope":"global"`, "daemon", "g3"),
	}, "\n")+"\n")
	data = hooksTestJSON(t, dir, "hooks", "log", "--tail", "2", "--scope", "global")
	entries = data["entries"].([]any)
	if len(entries) != 2 || entries[0].(map[string]any)["rendered_command"] != "g2" || entries[1].(map[string]any)["rendered_command"] != "g3" {
		t.Errorf("tail2+global = %v, want g2,g3 (last 2 matching)", entries)
	}
	// Bad scope exits 2.
	code, _, _ := runCapture(argsFor(dir, "hooks", "log", "--scope", "bogus")...)
	if code != 2 {
		t.Errorf("bad --scope exit=%d, want 2", code)
	}
}

func TestHookEntryHelpSurfaces(t *testing.T) {
	dir := t.TempDir()
	for _, rest := range [][]string{
		{"pr", "add-hook", "--help"}, {"pr", "remove-hook", "--help"}, {"pr", "list-hooks", "--help"},
		{"feature", "add-hook", "--help"}, {"feature", "remove-hook", "--help"}, {"feature", "list-hooks", "--help"},
		{"hooks", "test", "--help"}, {"hooks", "log", "--help"},
	} {
		code, stdout, _ := runCapture(argsFor(dir, rest...)...)
		if code != 0 || !strings.Contains(stdout, "Usage:") {
			t.Errorf("args %v exit=%d stdout=%q, want help", rest, code, stdout)
		}
	}
}

// MED-1 mixed case: a hand-written feature-event hook with NO mode
// field reads effective mode feature everywhere — CLI re-add of the
// same command (no --mode) is a noop (file unchanged, no duplicate)
// and list-hooks reports mode feature.
func TestFeatureEventAbsentModeIsEffectiveFeature(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\n")
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    hooks:
      all_ci_passed:
        - command: "echo hand"
    prs:
      - url: `+cliBackend7002+`
        stack: 1
`)
	before, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	data := runHookJSON(t, dir, "feature", "add-hook", "Alpha", "all_ci_passed", "--command", "echo hand")
	if data["noop"] != true {
		t.Errorf("absent-mode feature-event re-add = %v, want noop:true", data)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml")); string(after) != string(before) {
		t.Errorf("file changed on absent-mode noop:\nbefore:\n%s\nafter:\n%s", before, after)
	}
	view := runHookJSON(t, dir, "feature", "list-hooks", "Alpha")
	scopes := hooksScopes(t, view)
	cmds := scopeCommands(t, scopes[1], "all_ci_passed")
	if len(cmds) != 1 {
		t.Fatalf("all_ci_passed hooks = %d, want 1 (no duplicate): %v", len(cmds), cmds)
	}
	if cmds[0]["mode"] != "feature" {
		t.Errorf("list-hooks mode = %v, want feature (effective)", cmds[0]["mode"])
	}
	// Removal reports the effective mode too.
	removed := runHookJSON(t, dir, "feature", "remove-hook", "Alpha", "all_ci_passed")
	if removed["mode"] != "feature" {
		t.Errorf("remove reporting mode = %v, want feature", removed["mode"])
	}
}

// LOW-1: PR-form counts are omitted when a sibling PR was never
// polled (incomplete); present when every PR has a snapshot.
func TestHooksTestPRFormCountsOmittedWhenDegraded(t *testing.T) {
	dir := t.TempDir()
	writeScopedHooksFixture(t, dir) // 7003 has no snapshot
	data := hooksTestJSON(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002")
	for _, k := range []string{"feature_pr_count", "feature_open_count", "feature_merged_count"} {
		if _, present := data[k]; present {
			t.Errorf("PR-form degraded: %s present (%v), want omitted", k, data[k])
		}
	}
	// Single-PR feature (7002 polled OPEN): counts present.
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Entity resolution
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
`)
	data = hooksTestJSON(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002")
	if data["feature_pr_count"].(float64) != 1 || data["feature_open_count"].(float64) != 1 || data["feature_merged_count"].(float64) != 0 {
		t.Errorf("PR-form counts = %v/%v/%v, want 1/1/0", data["feature_pr_count"], data["feature_open_count"], data["feature_merged_count"])
	}
}

// LOW-2: hooks dropped during test resolution are reported in JSON
// and text (mode-bearing PR hook here). LOW-5: removing it reports
// the raw stored mode.
func TestHooksTestSkippedModeBearingPRHook(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\n")
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    prs:
      - url: `+cliBackend7002+`
        stack: 1
        hooks:
          ci_failed:
            - command: "echo withmode"
              mode: feature
            - command: "echo plain"
`)
	data := hooksTestJSON(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002")
	cmds := testCommands(t, data)
	if len(cmds) != 1 || cmds[0]["command"] != "echo plain" {
		t.Fatalf("commands = %v, want only echo plain", cmds)
	}
	skipped, _ := data["skipped"].([]any)
	if len(skipped) != 1 {
		t.Fatalf("skipped = %v, want 1 entry", data["skipped"])
	}
	sk := skipped[0].(map[string]any)
	if sk["scope"] != "pr" || sk["event"] != "ci_failed" || sk["command"] != "echo withmode" || !strings.Contains(sk["reason"].(string), "mode") {
		t.Errorf("skipped[0] = %v", sk)
	}
	stdout, _ := mustRunPinned(t, dir, "hooks", "test", "ci_failed", "--pr", "delightiq/diq-backend#7002")
	if !strings.Contains(stdout, "skipped: 1") || !strings.Contains(stdout, "echo withmode") {
		t.Errorf("text missing skipped report:\n%s", stdout)
	}
	// LOW-5: PR remove reports the raw stored mode.
	removed := runHookJSON(t, dir, "pr", "remove-hook", cliBackend7002, "ci_failed", "--index", "0")
	if removed["mode"] != "feature" {
		t.Errorf("pr remove mode = %v, want raw stored feature", removed["mode"])
	}
}

// A10 review M3: `pr show` / `feature show` carry the additive
// `hooks` view (list-hooks shape) only when some scope configures
// hooks; hook-free shows are byte-identical (no `hooks` key, no
// text lines). PR show sees global+feature+pr scopes; feature show
// sees global+feature only (PR hooks never leak in).
func TestShowHooksViews(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")

	// Absent: no hooks key in either show, no text lines.
	for _, rest := range [][]string{{"pr", "show", cliBackend7002}, {"feature", "show", "Alpha"}} {
		code, stdout, _ := runCapture(argsFor(dir, append([]string{"--json"}, rest...)...)...)
		if code != 0 {
			t.Fatalf("%v exit=%d", rest, code)
		}
		if strings.Contains(stdout, `"hooks"`) {
			t.Errorf("hook-free %v JSON gained a hooks key:\n%s", rest, stdout)
		}
		stdout, _ = mustRun(t, dir, rest...)
		if strings.Contains(stdout, "hooks (") {
			t.Errorf("hook-free %v text gained hooks lines:\n%s", rest, stdout)
		}
	}

	// Global hook via config.yaml, feature hook, PR hook.
	cfgPath := filepath.Join(dir, "config.yaml")
	cfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Replace(string(cfgBytes), "\nhooks: {}\n",
		"\nhooks:\n  ci_failed:\n    - command: \"echo global-hook\"\n", 1)
	if cfgText == string(cfgBytes) {
		t.Fatalf("stock config missing hooks: {}:\n%s", cfgBytes)
	}
	if err := os.WriteFile(cfgPath, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	mustRun(t, dir, "feature", "add-hook", "Alpha", "ci_failed", "--command", "echo feature-hook")
	mustRun(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo pr-hook")

	// pr show: all three scopes present with their commands.
	data := runHookJSON(t, dir, "pr", "show", cliBackend7002)
	scopes := hooksScopes(t, nestedMap(t, data, "hooks"))
	if len(scopes) != 3 {
		t.Fatalf("pr show hooks scopes = %d, want 3 (global/feature/pr): %v", len(scopes), scopes)
	}
	for i, want := range []struct{ scope, cmd string }{
		{"global", "echo global-hook"}, {"feature", "echo feature-hook"}, {"pr", "echo pr-hook"},
	} {
		if scopes[i]["scope"] != want.scope {
			t.Errorf("pr show hooks scopes[%d].scope = %v, want %s", i, scopes[i]["scope"], want.scope)
		}
		cmds := scopeCommands(t, scopes[i], "ci_failed")
		if len(cmds) != 1 || cmds[0]["command"] != want.cmd {
			t.Errorf("pr show hooks %s ci_failed = %v, want [%s]", want.scope, cmds, want.cmd)
		}
	}
	stdout, _ := mustRun(t, dir, "pr", "show", cliBackend7002)
	for _, want := range []string{
		"hooks (global): ci_failed: echo global-hook",
		"hooks (feature): ci_failed: echo feature-hook",
		"hooks (pr): ci_failed: echo pr-hook",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("text pr show missing %q:\n%s", want, stdout)
		}
	}

	// feature show: global+feature only; the PR hook must not appear.
	data = runHookJSON(t, dir, "feature", "show", "Alpha")
	scopes = hooksScopes(t, nestedMap(t, data, "hooks"))
	if len(scopes) != 2 {
		t.Fatalf("feature show hooks scopes = %d, want 2 (global/feature): %v", len(scopes), scopes)
	}
	for i, want := range []string{"global", "feature"} {
		if scopes[i]["scope"] != want {
			t.Errorf("feature show hooks scopes[%d].scope = %v, want %s", i, scopes[i]["scope"], want)
		}
	}
	code, stdout, _ := runCapture(argsFor(dir, "--json", "feature", "show", "Alpha")...)
	if code != 0 || strings.Contains(stdout, "echo pr-hook") {
		t.Errorf("feature show leaked the PR hook:\n%s", stdout)
	}
	stdout, _ = mustRun(t, dir, "feature", "show", "Alpha")
	if !strings.Contains(stdout, "hooks (feature): ci_failed: echo feature-hook") || strings.Contains(stdout, "echo pr-hook") {
		t.Errorf("text feature show hooks wrong:\n%s", stdout)
	}
}

// --- SPEC-ACTIONS T4: add-hook notify flags + JSON shapes -------------------

// assertNoKey fails when key is present in a decoded JSON object.
func assertNoKey(t *testing.T, obj map[string]any, key string) {
	t.Helper()
	if _, has := obj[key]; has {
		t.Errorf("key %q present in %v, want omitted", key, obj)
	}
}

// readTrackingText reads tracking.yaml for stored-form checks.
func readTrackingText(t *testing.T, dir string) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestPRNotifyAddHookRoundTrip(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")

	// Add a notify hook: JSON carries kind + notify payload, no
	// command key and no timeout_seconds.
	data := runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed",
		"--notify-body", "PR {{pr_number}} failed", "--notify-title", "CI")
	if data["kind"] != "notify" || data["notify_title"] != "CI" || data["notify_body"] != "PR {{pr_number}} failed" ||
		data["index"].(float64) != 0 || data["noop"] == true {
		t.Errorf("notify add-hook data = %v", data)
	}
	assertNoKey(t, data, "command")
	assertNoKey(t, data, "timeout_seconds")
	stored := readTrackingText(t, dir)
	for _, want := range []string{"notify:", "title: CI", "body: PR {{pr_number}} failed"} {
		if !strings.Contains(stored, want) {
			t.Errorf("stored notify missing %q:\n%s", want, stored)
		}
	}

	// Identical re-add is a noop (no write).
	before := stored
	data = runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed",
		"--notify-body", "PR {{pr_number}} failed", "--notify-title", "CI")
	if data["noop"] != true || data["index"].(float64) != 0 {
		t.Errorf("identical notify re-add = %v, want noop index 0", data)
	}
	if after := readTrackingText(t, dir); after != before {
		t.Errorf("tracking changed on notify noop")
	}
	// Different body appends; different title appends.
	if data = runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "other body", "--notify-title", "CI"); data["index"].(float64) != 1 {
		t.Errorf("diff-body add index = %v, want 1", data["index"])
	}
	if data = runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "PR {{pr_number}} failed", "--notify-title", "Other"); data["index"].(float64) != 2 {
		t.Errorf("diff-title add index = %v, want 2", data["index"])
	}

	// list-hooks JSON + text carry the notify payload.
	view := runHookJSON(t, dir, "pr", "list-hooks", cliBackend7002)
	scopes := hooksScopes(t, view)
	prCmds := scopeCommands(t, scopes[2], "ci_failed")
	if len(prCmds) != 3 {
		t.Fatalf("pr ci_failed notify hooks = %d, want 3 (%v)", len(prCmds), scopes[2])
	}
	first := prCmds[0]
	if first["kind"] != "notify" || first["notify_title"] != "CI" || first["notify_body"] != "PR {{pr_number}} failed" {
		t.Errorf("list entry[0] = %v", first)
	}
	assertNoKey(t, first, "command")
	stdout, _ := mustRun(t, dir, "pr", "list-hooks", cliBackend7002)
	if !strings.Contains(stdout, "notify: CI — PR {{pr_number}} failed") {
		t.Errorf("text list-hooks missing notify line:\n%s", stdout)
	}

	// remove-hook round-trips the notify payload, then empties the block.
	data = runHookJSON(t, dir, "pr", "remove-hook", cliBackend7002, "ci_failed", "--index", "0")
	if data["kind"] != "notify" || data["notify_title"] != "CI" || data["notify_body"] != "PR {{pr_number}} failed" || data["index"].(float64) != 0 {
		t.Errorf("remove notify data = %v", data)
	}
	assertNoKey(t, data, "command")
	runHookJSON(t, dir, "pr", "remove-hook", cliBackend7002, "ci_failed", "--index", "0")
	data = runHookJSON(t, dir, "pr", "remove-hook", cliBackend7002, "ci_failed")
	if data["kind"] != "notify" || data["notify_body"] != "PR {{pr_number}} failed" {
		t.Errorf("last remove data = %v", data)
	}
	if s := readTrackingText(t, dir); strings.Contains(s, "notify:") {
		t.Errorf("notify block left after removals:\n%s", s)
	}
}

func TestPRNotifyFlagMatrix(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")
	before := readTrackingText(t, dir)

	cases := []struct {
		what string
		rest []string
		code string // "" = exit 2 only
	}{
		{"command + notify-body", []string{"pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo x", "--notify-body", "hi"}, "conflicting_hook_kinds"},
		{"command + notify-title", []string{"pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo x", "--notify-title", "T"}, "conflicting_hook_kinds"},
		{"notify-title without body", []string{"pr", "add-hook", cliBackend7002, "ci_failed", "--notify-title", "T"}, "invalid_notify_body"},
		{"empty notify-body", []string{"pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", ""}, "invalid_notify_body"},
		{"whitespace notify-body", []string{"pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "   "}, "invalid_notify_body"},
		{"timeout with notify", []string{"pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "hi", "--timeout", "5"}, "invalid_timeout"},
		{"zero timeout with notify", []string{"pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "hi", "--timeout", "0"}, "invalid_timeout"},
		{"bad plain grammar body", []string{"pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "hi {{bogus}}"}, "invalid_notify_body"},
		{"bad plain grammar title", []string{"pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "hi", "--notify-title", "{{vars.}}"}, "invalid_notify_title"},
		{"neither kind", []string{"pr", "add-hook", cliBackend7002, "ci_failed"}, "usage_error"},
		{"empty command", []string{"pr", "add-hook", cliBackend7002, "ci_failed", "--command", ""}, "invalid_hook_command"},
	}
	for _, tc := range cases {
		env := runHookExpect2(t, dir, tc.rest...)
		if tc.code != "" && env.Error.Code != tc.code {
			t.Errorf("%s: code = %q, want %q (err=%v)", tc.what, env.Error.Code, tc.code, env.Error)
		}
	}
	// Unparseable timeout with notify is still exit 2 and writes nothing.
	runHookExpect2(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "hi", "--timeout", "abc")
	if after := readTrackingText(t, dir); after != before {
		t.Errorf("rejected matrix cells wrote to tracking:\nbefore:\n%s\nafter:\n%s", before, after)
	}

	// Empty notify-title is treated as absent: ok with a body, stored
	// without a title, JSON omits notify_title.
	data := runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "hi", "--notify-title", "")
	if data["kind"] != "notify" || data["notify_body"] != "hi" {
		t.Errorf("empty-title add data = %v", data)
	}
	assertNoKey(t, data, "notify_title")
	stored := readTrackingText(t, dir)
	if strings.Contains(stored, "title:") {
		t.Errorf("empty title stored in file:\n%s", stored)
	}
	// Absent title ≡ explicit "pr-manager" for identity (noop).
	before = readTrackingText(t, dir)
	data = runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "hi", "--notify-title", "pr-manager")
	if data["noop"] != true || data["index"].(float64) != 0 {
		t.Errorf("explicit pr-manager re-add = %v, want noop index 0", data)
	}
	data = runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "hi")
	if data["noop"] != true {
		t.Errorf("absent-title re-add = %v, want noop", data)
	}
	if after := readTrackingText(t, dir); after != before {
		t.Errorf("tracking changed on title-normalization noop")
	}

	// Reverse direction on a fresh event: explicit pr-manager first,
	// then absent title is the same action.
	runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "review_approved", "--notify-body", "rev", "--notify-title", "pr-manager")
	if data = runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "review_approved", "--notify-body", "rev"); data["noop"] != true {
		t.Errorf("absent re-add of explicit-title hook = %v, want noop", data)
	}

	// Quoted placeholders are literal text in notify (no ScanCommand).
	runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "echo '{{title}}'")
	// Empty notify-title with --command is absent-title: plain command.
	runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--command", "echo x", "--notify-title", "", "--timeout", "5")
}

func TestFeatureNotifyAddHook(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")

	// Default per_pr notify on a PR event: stored without mode.
	data := runHookJSON(t, dir, "feature", "add-hook", "Alpha", "ci_failed", "--notify-body", "feat failed")
	if data["kind"] != "notify" || data["scope"] != "feature" {
		t.Errorf("feature notify add data = %v", data)
	}
	assertNoKey(t, data, "mode")
	if s := readTrackingText(t, dir); strings.Contains(s, "mode:") {
		t.Errorf("per_pr notify stored a mode field:\n%s", s)
	}
	// Feature-mode notify is allowed and stored.
	data = runHookJSON(t, dir, "feature", "add-hook", "Alpha", "review_approved", "--notify-body", "fm", "--mode", "feature")
	if data["mode"] != "feature" || data["kind"] != "notify" {
		t.Errorf("feature-mode notify data = %v", data)
	}
	// per_pr on a feature-event notify is rejected.
	env := runHookExpect2(t, dir, "feature", "add-hook", "Alpha", "all_ci_passed", "--notify-body", "x", "--mode", "per_pr")
	if env.Error.Code != "invalid_hook_mode" {
		t.Errorf("per_pr feature-event notify code = %q, want invalid_hook_mode", env.Error.Code)
	}
	// Feature-event notify with no --mode stores mode: feature.
	data = runHookJSON(t, dir, "feature", "add-hook", "Alpha", "all_ci_passed", "--notify-body", "all green")
	if data["mode"] != "feature" {
		t.Errorf("feature-event notify mode = %v, want feature", data)
	}
	// Mode is part of identity: explicit feature re-add is a noop.
	if data = runHookJSON(t, dir, "feature", "add-hook", "Alpha", "review_approved", "--notify-body", "fm", "--mode", "feature"); data["noop"] != true {
		t.Errorf("identical feature-mode notify = %v, want noop", data)
	}

	// list-hooks: notify payload + effective modes.
	view := runHookJSON(t, dir, "feature", "list-hooks", "Alpha")
	scopes := hooksScopes(t, view)
	feat := scopes[1]
	ci := scopeCommands(t, feat, "ci_failed")
	if len(ci) != 1 || ci[0]["kind"] != "notify" || ci[0]["mode"] != "per_pr" || ci[0]["notify_body"] != "feat failed" {
		t.Errorf("feature ci_failed notify = %v", ci)
	}
	assertNoKey(t, ci[0], "command")
	acp := scopeCommands(t, feat, "all_ci_passed")
	if len(acp) != 1 || acp[0]["mode"] != "feature" || acp[0]["kind"] != "notify" {
		t.Errorf("feature all_ci_passed notify = %v", acp)
	}

	// remove round-trip at feature scope.
	data = runHookJSON(t, dir, "feature", "remove-hook", "Alpha", "all_ci_passed")
	if data["kind"] != "notify" || data["notify_body"] != "all green" || data["mode"] != "feature" {
		t.Errorf("feature remove notify data = %v", data)
	}
	runHookJSON(t, dir, "feature", "remove-hook", "Alpha", "ci_failed")
	if s := readTrackingText(t, dir); strings.Contains(s, "feat failed") {
		t.Errorf("removed feature notify still stored:\n%s", s)
	}
}

func TestPRNotifyHandWrittenIdentityAndMalformed(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\n")
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    prs:
      - url: `+cliBackend7002+`
        stack: 1
        hooks:
          ci_failed:
            - notify:
                title: "pr-manager"
                body: "hand body"
`)
	before := readTrackingText(t, dir)
	// Hand-written explicit "pr-manager" title ≡ CLI absent title.
	data := runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "hand body")
	if data["noop"] != true || data["index"].(float64) != 0 {
		t.Errorf("hand-written explicit-title re-add = %v, want noop index 0", data)
	}
	if after := readTrackingText(t, dir); after != before {
		t.Errorf("tracking changed on hand-written identity noop")
	}

	// A both-kind hand-written entry is malformed for the node
	// reader: add-hook exits 2 and writes nothing.
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    prs:
      - url: `+cliBackend7002+`
        stack: 1
        hooks:
          ci_failed:
            - command: "echo both"
              notify:
                body: "both body"
`)
	before = readTrackingText(t, dir)
	runHookExpect2(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "other")
	runHookExpect2(t, dir, "pr", "remove-hook", cliBackend7002, "ci_failed")
	if after := readTrackingText(t, dir); after != before {
		t.Errorf("malformed both-kind entry was rewritten:\n%s", after)
	}
}

func TestGlobalNotifyHooksList(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), `config_version: 1
hooks:
  ci_failed:
    - notify:
        body: "global {{pr_number}} failed"
    - notify:
        title: "Deploy"
        body: "deploy failed"
    - command: "echo global-cmd"
      timeout_seconds: 4
`)
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    prs:
      - url: `+cliBackend7002+`
        stack: 1
`)

	// Read back through `hooks list` (no global add-hook CLI exists).
	data := runHookJSON(t, dir, "hooks", "list")
	events, ok := data["events"].([]any)
	if !ok || len(events) != 1 {
		t.Fatalf("hooks list events = %v", data["events"])
	}
	cmds := events[0].(map[string]any)["commands"].([]any)
	if len(cmds) != 3 {
		t.Fatalf("global commands = %v, want 3", cmds)
	}
	first := cmds[0].(map[string]any)
	if first["kind"] != "notify" || first["notify_body"] != "global {{pr_number}} failed" || first["timeout_seconds"].(float64) != 0 {
		t.Errorf("global notify[0] = %v", first)
	}
	assertNoKey(t, first, "command")
	assertNoKey(t, first, "notify_title")
	second := cmds[1].(map[string]any)
	if second["kind"] != "notify" || second["notify_title"] != "Deploy" || second["timeout_seconds"].(float64) != 0 {
		t.Errorf("global notify[1] = %v", second)
	}
	third := cmds[2].(map[string]any)
	if third["command"] != "echo global-cmd" || third["timeout_seconds"].(float64) != 4 {
		t.Errorf("global command[2] = %v", third)
	}
	assertNoKey(t, third, "kind")

	stdout, _ := mustRun(t, dir, "hooks", "list")
	for _, want := range []string{"notify: pr-manager — global {{pr_number}} failed", "notify: Deploy — deploy failed", "echo global-cmd"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("text hooks list missing %q:\n%s", want, stdout)
		}
	}

	// The same hand-edited global entries surface in pr list-hooks.
	view := runHookJSON(t, dir, "pr", "list-hooks", cliBackend7002)
	scopes := hooksScopes(t, view)
	g := scopeCommands(t, scopes[0], "ci_failed")
	if len(g) != 3 || g[1]["kind"] != "notify" || g[1]["notify_title"] != "Deploy" {
		t.Errorf("pr list-hooks global notify = %v", g)
	}
}

func TestShowNotifyViews(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")

	// Global notify (hand-edited), feature notify (absent title), PR
	// notify (explicit title).
	cfgPath := filepath.Join(dir, "config.yaml")
	cfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Replace(string(cfgBytes), "\nhooks: {}\n",
		"\nhooks:\n  ci_failed:\n    - notify:\n        body: \"global body\"\n", 1)
	if cfgText == string(cfgBytes) {
		t.Fatalf("stock config missing hooks: {}:\n%s", cfgBytes)
	}
	if err := os.WriteFile(cfgPath, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	runHookJSON(t, dir, "feature", "add-hook", "Alpha", "ci_failed", "--notify-body", "feature body")
	runHookJSON(t, dir, "pr", "add-hook", cliBackend7002, "ci_failed", "--notify-body", "pr body", "--notify-title", "PR Title")

	// pr show JSON: notify shapes at every scope.
	data := runHookJSON(t, dir, "pr", "show", cliBackend7002)
	scopes := hooksScopes(t, nestedMap(t, data, "hooks"))
	if len(scopes) != 3 {
		t.Fatalf("pr show scopes = %d, want 3: %v", len(scopes), scopes)
	}
	for i, want := range []struct{ scope, title, body string }{
		{"global", "", "global body"},
		{"feature", "", "feature body"},
		{"pr", "PR Title", "pr body"},
	} {
		if scopes[i]["scope"] != want.scope {
			t.Errorf("pr show scopes[%d].scope = %v, want %s", i, scopes[i]["scope"], want.scope)
		}
		cmds := scopeCommands(t, scopes[i], "ci_failed")
		if len(cmds) != 1 || cmds[0]["kind"] != "notify" || cmds[0]["notify_body"] != want.body {
			t.Errorf("pr show %s notify = %v", want.scope, cmds)
			continue
		}
		if want.title == "" {
			assertNoKey(t, cmds[0], "notify_title")
		} else if cmds[0]["notify_title"] != want.title {
			t.Errorf("pr show %s notify_title = %v, want %s", want.scope, cmds[0]["notify_title"], want.title)
		}
		assertNoKey(t, cmds[0], "command")
	}

	// pr show text: notify lines at every scope.
	stdout, _ := mustRun(t, dir, "pr", "show", cliBackend7002)
	for _, want := range []string{
		"hooks (global): ci_failed: notify: pr-manager — global body",
		"hooks (feature): ci_failed: notify: pr-manager — feature body",
		"hooks (pr): ci_failed: notify: PR Title — pr body",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("text pr show missing %q:\n%s", want, stdout)
		}
	}

	// feature show text/JSON: global + feature notify, no PR leak.
	stdout, _ = mustRun(t, dir, "feature", "show", "Alpha")
	for _, want := range []string{
		"hooks (global): ci_failed: notify: pr-manager — global body",
		"hooks (feature): ci_failed: notify: pr-manager — feature body",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("text feature show missing %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "pr body") {
		t.Errorf("text feature show leaked the PR notify:\n%s", stdout)
	}
	fdata := runHookJSON(t, dir, "feature", "show", "Alpha")
	fscopes := hooksScopes(t, nestedMap(t, fdata, "hooks"))
	if len(fscopes) != 2 {
		t.Fatalf("feature show scopes = %d, want 2: %v", len(fscopes), fscopes)
	}
}

func TestAddHookNotifyCatalogAndCompletion(t *testing.T) {
	for _, path := range []string{"pr add-hook", "feature add-hook"} {
		node := completionNodeFor(path)
		if node == nil {
			t.Fatalf("completionSpec missing %q", path)
		}
		for _, f := range []string{"--notify-body", "--notify-title"} {
			found := false
			for _, have := range node.flags {
				if have == f {
					found = true
				}
			}
			if !found {
				t.Errorf("%s flags missing %s: %v", path, f, node.flags)
			}
			if !flagTakesValueFor(f) {
				t.Errorf("flag %s must take a value", f)
			}
		}
	}
	// Catalog derives from completionSpec: both commands list the flags.
	for _, cmd := range buildCommandsCatalog().Commands {
		if cmd.Path != "pr add-hook" && cmd.Path != "feature add-hook" {
			continue
		}
		names := []string{}
		for _, f := range cmd.Flags {
			names = append(names, f.Name)
			if f.Name == "--notify-body" || f.Name == "--notify-title" {
				if !f.TakesValue {
					t.Errorf("catalog %s flag %s takes_value=false, want true", cmd.Path, f.Name)
				}
			}
		}
		for _, want := range []string{"--notify-body", "--notify-title"} {
			found := false
			for _, n := range names {
				if n == want {
					found = true
				}
			}
			if !found {
				t.Errorf("catalog %s flags missing %s: %v", cmd.Path, want, names)
			}
		}
	}
	if script := bashCompletionScript(); !strings.Contains(script, "--notify-body") || !strings.Contains(script, "--notify-title") {
		t.Errorf("bash completion missing notify flags")
	}
	// Usage strings name the notify form.
	for _, want := range []string{"--notify-body"} {
		if !strings.Contains(prUsage, want) || !strings.Contains(featureUsage, want) {
			t.Errorf("top-level usage missing %q (pr/feature)", want)
		}
	}
}
