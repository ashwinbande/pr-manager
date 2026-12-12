package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Ticket A8 CLI tests (SPEC-HOOKS-V2 §9 vars block): every vars
// command's happy path + noop cases, --var/--as-list on pr add and
// feature create, atomicity (different-feature duplicate = exit 2
// with no vars anywhere; same-feature noop-add applies vars and
// reports vars_applied), duplicate --var, env-collision rejection,
// per-scope list-vars columns, config last-var deletion, and vars
// surviving a completer save with comments/order intact.

func runVarsJSON(t *testing.T, dir string, rest ...string) map[string]any {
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

func runVarsExpect2(t *testing.T, dir string, rest ...string) jsonEnvelope {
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

func nestedMap(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	out, _ := m[key].(map[string]any)
	if out == nil {
		t.Fatalf("data[%q] = %v, want a map (data=%v)", key, m[key], m)
	}
	return out
}

func stringList(t *testing.T, v any, what string) []string {
	t.Helper()
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, elem := range arr {
		s, _ := elem.(string)
		out = append(out, s)
	}
	if len(out) != len(arr) {
		t.Fatalf("%s = %v, want a string list", what, v)
	}
	return out
}

func TestPRAddVarsOnEveryPR(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")

	data := runVarsJSON(t, dir, "pr", "add", cliBackend7002, cliBackend7003, "--feature", "Alpha",
		"--var", "ws=ws-1", "--as-list", "ids=1,2", "--var", "code=007")
	applied := nestedMap(t, data, "vars_applied")
	for _, u := range []string{cliBackend7002, cliBackend7003} {
		keys := stringList(t, applied[u], "vars_applied["+u+"]")
		if strings.Join(keys, ",") != "ws,ids,code" {
			t.Errorf("vars_applied[%s] = %v, want [ws ids code] (command-line order)", u, keys)
		}
	}

	// Scalar "007" stays a string; the list keeps its shape.
	vars := runVarsJSON(t, dir, "pr", "list-vars", cliBackend7002)
	prVars := nestedMap(t, vars, "pr_vars")
	if prVars["code"] != "007" {
		t.Errorf("pr_vars.code = %v (%T), want string \"007\"", prVars["code"], prVars["code"])
	}
	if got := stringList(t, prVars["ids"], "pr_vars.ids"); strings.Join(got, ",") != "1,2" {
		t.Errorf("pr_vars.ids = %v, want [1 2]", got)
	}

	// pr show carries the same additive vars view (list shape kept).
	show := runVarsJSON(t, dir, "pr", "show", cliBackend7003)
	showPR := nestedMap(t, show, "vars")
	if got := stringList(t, nestedMap(t, showPR, "pr_vars")["ids"], "show vars.pr_vars.ids"); len(got) != 2 {
		t.Errorf("show vars.pr_vars.ids = %v, want a 2-element list", got)
	}
	stdout, _ := mustRun(t, dir, "pr", "show", cliBackend7002)
	if !strings.Contains(stdout, "ids=1,2") || !strings.Contains(stdout, "code=007") {
		t.Errorf("text pr show missing vars:\n%s", stdout)
	}

	// Text list-vars shows the comma-joined rendering.
	stdout, _ = mustRun(t, dir, "pr", "list-vars", cliBackend7002)
	if !strings.Contains(stdout, "ids=1,2") {
		t.Errorf("text list-vars missing ids=1,2:\n%s", stdout)
	}
}

func TestPRAddAtomicDifferentFeatureNoVars(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "feature", "create", "Beta")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")

	before, err := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	if err != nil {
		t.Fatalf("read tracking: %v", err)
	}
	env := runVarsExpect2(t, dir, "pr", "add", cliBackend7003, cliBackend7002, "--feature", "Beta", "--var", "nope=1")
	if env.Error.Code != "duplicate_pr_url" {
		t.Errorf("code = %q, want duplicate_pr_url", env.Error.Code)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	if string(after) != string(before) {
		t.Errorf("tracking.yaml changed on atomic different-feature failure\nbefore:\n%s\nafter:\n%s", before, after)
	}
	// No vars anywhere: the dup PR gained none, the would-be new PR
	// was never tracked.
	vars := runVarsJSON(t, dir, "pr", "list-vars", cliBackend7002)
	if _, present := nestedMap(t, vars, "pr_vars")["nope"]; present {
		t.Errorf("vars applied on atomic failure: %v", vars)
	}
	runVarsExpect2(t, dir, "pr", "list-vars", cliBackend7003)
}

func TestPRAddSameFeatureNoopAppliesVars(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")

	data := runVarsJSON(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha", "--var", "extra=yes")
	if data["noop"] != true {
		t.Errorf("same-feature add data.noop = %v, want true (%v)", data["noop"], data)
	}
	applied := nestedMap(t, data, "vars_applied")
	if got := stringList(t, applied[cliBackend7002], "vars_applied"); strings.Join(got, ",") != "extra" {
		t.Errorf("vars_applied = %v, want {url: [extra]}", applied)
	}
	vars := runVarsJSON(t, dir, "pr", "list-vars", cliBackend7002)
	if nestedMap(t, vars, "pr_vars")["extra"] != "yes" {
		t.Errorf("same-feature noop did not apply vars: %v", vars)
	}

	// Without vars the Task 6 same-feature duplicate rule stands.
	runVarsExpect2(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")

	// Mixed: one new URL + one same-feature URL, vars land on both.
	data = runVarsJSON(t, dir, "pr", "add", cliBackend7003, cliBackend7002, "--feature", "Alpha", "--var", "both=1")
	added, _ := data["added"].([]any)
	if len(added) != 1 {
		t.Fatalf("mixed add added = %v, want the one new PR", data["added"])
	}
	for _, u := range []string{cliBackend7002, cliBackend7003} {
		v := runVarsJSON(t, dir, "pr", "list-vars", u)
		if nestedMap(t, v, "pr_vars")["both"] != "1" {
			t.Errorf("mixed add: %s missing var both=1: %v", u, v)
		}
	}
}

func TestPRSetUnsetListVarsPrecedence(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "config", "set-var", "shared", "globalval")
	mustRun(t, dir, "config", "set-var", "gonly", "go")
	mustRun(t, dir, "--json", "feature", "create", "Alpha", "--var", "shared=featval", "--var", "fonly=fo")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha", "--var", "shared=prval")

	vars := runVarsJSON(t, dir, "pr", "list-vars", cliBackend7002)
	if got := nestedMap(t, vars, "effective_global")["shared"]; got != "globalval" {
		t.Errorf("effective_global.shared = %v, want globalval", got)
	}
	if got := nestedMap(t, vars, "effective_feature")["shared"]; got != "featval" {
		t.Errorf("effective_feature.shared = %v, want featval (F overrides G)", got)
	}
	if got := nestedMap(t, vars, "effective_pr")["shared"]; got != "prval" {
		t.Errorf("effective_pr.shared = %v, want prval (P overrides F)", got)
	}
	sources := nestedMap(t, vars, "sources")
	if sources["shared"] != "pr" || sources["fonly"] != "feature" || sources["gonly"] != "global" {
		t.Errorf("sources = %v, want shared=pr fonly=feature gonly=global", sources)
	}

	// Same-value set = noop exit 0; missing-key unset = noop exit 0.
	data := runVarsJSON(t, dir, "pr", "set-var", cliBackend7002, "shared", "prval")
	if data["noop"] != true {
		t.Errorf("same-value set-var noop = %v, want true", data["noop"])
	}
	data = runVarsJSON(t, dir, "pr", "unset-var", cliBackend7002, "missing")
	if data["noop"] != true {
		t.Errorf("missing-key unset-var noop = %v, want true", data["noop"])
	}

	// --as-list via set-var, then unset for real.
	data = runVarsJSON(t, dir, "pr", "set-var", cliBackend7002, "ids", "1,2", "--as-list")
	if got := stringList(t, data["value"], "set-var value"); strings.Join(got, ",") != "1,2" {
		t.Errorf("set-var --as-list value = %v, want [1 2]", got)
	}
	mustRun(t, dir, "pr", "unset-var", cliBackend7002, "ids")
	vars = runVarsJSON(t, dir, "pr", "list-vars", cliBackend7002)
	if _, present := nestedMap(t, vars, "pr_vars")["ids"]; present {
		t.Errorf("ids still present after unset: %v", vars)
	}

	// Bare number + --repo resolves (existing PRREF rule).
	data = runVarsJSON(t, dir, "pr", "set-var", "7002", "--repo", "delightiq/diq-backend", "viabare", "yes")
	if data["url"] != cliBackend7002 || data["noop"] == true {
		t.Errorf("bare-number set-var data = %v", data)
	}

	// An explicitly empty scalar is a set value (present in output).
	data = runVarsJSON(t, dir, "pr", "set-var", cliBackend7002, "emptykey", "")
	if v, present := data["value"]; !present || v != "" {
		t.Errorf("empty set-var value = %v (present=%v), want \"\"", v, present)
	}

	// Bad charset and oversize values reject exit 2.
	env := runVarsExpect2(t, dir, "pr", "set-var", cliBackend7002, "bad key", "x")
	if env.Error.Code != "invalid_var_key" {
		t.Errorf("bad-key code = %q, want invalid_var_key", env.Error.Code)
	}
	env = runVarsExpect2(t, dir, "pr", "set-var", cliBackend7002, "big", strings.Repeat("x", 128*1024+1))
	if env.Error.Code != "invalid_var" {
		t.Errorf("oversize code = %q, want invalid_var", env.Error.Code)
	}
}

func TestVarEnvCollisionRejected(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha", "--var", "a-b=one")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")

	env := runVarsExpect2(t, dir, "pr", "set-var", cliBackend7002, "a_b", "two")
	if env.Error.Code != "var_env_collision" {
		t.Errorf("code = %q, want var_env_collision (%v)", env.Error.Code, env.Error)
	}
	vars := runVarsJSON(t, dir, "pr", "list-vars", cliBackend7002)
	if _, present := nestedMap(t, vars, "pr_vars")["a_b"]; present {
		t.Errorf("colliding var was written: %v", vars)
	}

	// The same bar on pr add: nothing tracked, nothing written.
	mustRun(t, dir, "config", "set-var", "g-key", "g")
	env = runVarsExpect2(t, dir, "pr", "add", cliBackend7003, "--feature", "Alpha", "--var", "g_key=x")
	if env.Error.Code != "var_env_collision" {
		t.Errorf("pr add collision code = %q, want var_env_collision", env.Error.Code)
	}
	runVarsExpect2(t, dir, "pr", "list-vars", cliBackend7003)
}

// Same-value noop (§9) is unconditional: it precedes the collision
// check, so re-setting the identical value exits 0 even when a
// hand-written neighbour key collides on env name (a-b vs a_b). A
// DIFFERENT value still collision-rejects. Covered at all three
// scopes (pr, feature, config); files stay byte-unchanged.
func TestSetVarSameValueNoopBeforeCollision(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	// Hand-written colliding pairs at feature and PR scope, and in
	// config.yaml (the CLI would never write these itself).
	tracking := "tracking_version: 1\nfeatures:\n  - name: Alpha\n    archived: false\n    vars:\n      a-b: \"1\"\n      a_b: \"2\"\n    prs:\n      - url: " + cliBackend7002 + "\n        stack: 1\n        vars:\n          a-b: \"1\"\n          a_b: \"2\"\n"
	if err := os.WriteFile(filepath.Join(dir, "tracking.yaml"), []byte(tracking), 0o644); err != nil {
		t.Fatalf("write tracking: %v", err)
	}
	config := "config_version: 1\nvars:\n  a-b: \"1\"\n  a_b: \"2\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(config), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	trackingBefore, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	configBefore, _ := os.ReadFile(filepath.Join(dir, "config.yaml"))

	// Identical value at each scope: noop exit 0 despite the
	// colliding neighbour.
	for _, rest := range [][]string{
		{"pr", "set-var", cliBackend7002, "a-b", "1"},
		{"feature", "set-var", "Alpha", "a-b", "1"},
		{"config", "set-var", "a-b", "1"},
	} {
		data := runVarsJSON(t, dir, rest...)
		if data["noop"] != true {
			t.Errorf("args %v noop = %v, want true (same-value precedes collision)", rest, data["noop"])
		}
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml")); string(after) != string(trackingBefore) {
		t.Errorf("tracking.yaml changed on same-value noops:\nbefore:\n%s\nafter:\n%s", trackingBefore, after)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "config.yaml")); string(after) != string(configBefore) {
		t.Errorf("config.yaml changed on same-value noop:\nbefore:\n%s\nafter:\n%s", configBefore, after)
	}

	// A different value still collision-rejects at each scope.
	for _, rest := range [][]string{
		{"pr", "set-var", cliBackend7002, "a-b", "99"},
		{"feature", "set-var", "Alpha", "a-b", "99"},
		{"config", "set-var", "a-b", "99"},
	} {
		env := runVarsExpect2(t, dir, rest...)
		if env.Error.Code != "var_env_collision" {
			t.Errorf("args %v code = %q, want var_env_collision", rest, env.Error.Code)
		}
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml")); string(after) != string(trackingBefore) {
		t.Errorf("tracking.yaml changed on collision rejects")
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "config.yaml")); string(after) != string(configBefore) {
		t.Errorf("config.yaml changed on collision reject")
	}
}

func TestFeatureVarsCommands(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "config", "set-var", "gonly", "go")
	mustRun(t, dir, "feature", "create", "Alpha")

	data := runVarsJSON(t, dir, "feature", "set-var", "Alpha", "tags", "a,,b", "--as-list")
	if got := stringList(t, data["value"], "feature set-var value"); strings.Join(got, "|") != "a||b" {
		t.Errorf("feature --as-list kept-empty-segments = %q, want \"a||b\"", strings.Join(got, "|"))
	}
	mustRun(t, dir, "feature", "set-var", "Alpha", "color", "red")

	vars := runVarsJSON(t, dir, "feature", "list-vars", "Alpha")
	if got := nestedMap(t, vars, "effective_global")["gonly"]; got != "go" {
		t.Errorf("effective_global.gonly = %v, want go", got)
	}
	if got := stringList(t, nestedMap(t, vars, "effective_feature")["tags"], "effective_feature.tags"); len(got) != 3 {
		t.Errorf("effective_feature.tags = %v, want [a \"\" b]", got)
	}
	sources := nestedMap(t, vars, "sources")
	if sources["tags"] != "feature" || sources["gonly"] != "global" {
		t.Errorf("sources = %v, want tags=feature gonly=global", sources)
	}
	if _, present := vars["pr_vars"]; present {
		t.Errorf("feature list-vars must omit pr columns: %v", vars)
	}

	// Noops.
	if data := runVarsJSON(t, dir, "feature", "set-var", "Alpha", "color", "red"); data["noop"] != true {
		t.Errorf("same-value feature set-var noop = %v", data["noop"])
	}
	if data := runVarsJSON(t, dir, "feature", "unset-var", "Alpha", "missing"); data["noop"] != true {
		t.Errorf("missing-key feature unset-var noop = %v", data["noop"])
	}

	// Unset both vars: the active vars block disappears entirely.
	mustRun(t, dir, "feature", "unset-var", "Alpha", "tags")
	mustRun(t, dir, "feature", "unset-var", "Alpha", "color")
	content, err := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	if err != nil {
		t.Fatalf("read tracking: %v", err)
	}
	for _, line := range strings.Split(string(content), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "vars:" {
			t.Errorf("active vars: block left after last unset:\n%s", content)
		}
	}

	// Unknown feature still exit 2.
	runVarsExpect2(t, dir, "feature", "set-var", "Nope", "k", "v")
}

func TestConfigVarsCommands(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)

	data := runVarsJSON(t, dir, "config", "set-var", "color", "red")
	if data["scope"] != "global" || data["value"] != "red" {
		t.Errorf("config set-var data = %v", data)
	}
	data = runVarsJSON(t, dir, "config", "set-var", "ids", "1,2", "--as-list")
	if got := stringList(t, data["value"], "config set-var value"); strings.Join(got, ",") != "1,2" {
		t.Errorf("config --as-list value = %v, want [1 2]", got)
	}
	// Stock config comments survive the node edits.
	content, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if !strings.Contains(string(content), "# pr-manager configuration") {
		t.Errorf("config comments lost after set-var:\n%s", content)
	}

	vars := runVarsJSON(t, dir, "config", "list-vars")
	global := nestedMap(t, vars, "global")
	if global["color"] != "red" || len(stringList(t, global["ids"], "global.ids")) != 2 {
		t.Errorf("config list-vars global = %v", global)
	}
	stdout, _ := mustRun(t, dir, "config", "list-vars")
	if !strings.Contains(stdout, "color=red") || !strings.Contains(stdout, "ids=1,2") {
		t.Errorf("text config list-vars = %q", stdout)
	}

	if data := runVarsJSON(t, dir, "config", "set-var", "color", "red"); data["noop"] != true {
		t.Errorf("same-value config set-var noop = %v", data["noop"])
	}
	if data := runVarsJSON(t, dir, "config", "unset-var", "missing"); data["noop"] != true {
		t.Errorf("missing-key config unset-var noop = %v", data["noop"])
	}

	// Last-var removal deletes the vars: key entirely.
	mustRun(t, dir, "config", "unset-var", "color")
	mustRun(t, dir, "config", "unset-var", "ids")
	content, _ = os.ReadFile(filepath.Join(dir, "config.yaml"))
	for _, line := range strings.Split(string(content), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "vars:") && !strings.HasPrefix(trimmed, "#") {
			t.Errorf("active vars: key left after last unset:\n%s", content)
		}
	}

	// Missing config.yaml: set creates minimal; unset/list are empty noops.
	dir2 := t.TempDir()
	if data := runVarsJSON(t, dir2, "config", "unset-var", "k"); data["noop"] != true {
		t.Errorf("unset on missing config noop = %v", data["noop"])
	}
	if _, err := os.Stat(filepath.Join(dir2, "config.yaml")); !os.IsNotExist(err) {
		t.Errorf("unset on missing config created a file (stat err=%v)", err)
	}
	mustRun(t, dir2, "config", "set-var", "k", "v")
	content2, _ := os.ReadFile(filepath.Join(dir2, "config.yaml"))
	if !strings.Contains(string(content2), "config_version: 1") || !strings.Contains(string(content2), "k: v") {
		t.Errorf("minimal config after set-var:\n%s", content2)
	}
}

func TestVarFlagDuplicatesAndFeatureCreateVars(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)

	// Repeated --var same key in one invocation = error exit 2, and
	// the feature is not created.
	env := runVarsExpect2(t, dir, "feature", "create", "Alpha", "--var", "k=1", "--var", "k=2")
	if env.Error.Code != "invalid_var" {
		t.Errorf("duplicate --var code = %q, want invalid_var", env.Error.Code)
	}
	runVarsExpect2(t, dir, "feature", "show", "Alpha")

	// Cross-flag duplicate (scalar vs list) also errors; pr add
	// then tracks nothing.
	mustRun(t, dir, "feature", "create", "Beta")
	runVarsExpect2(t, dir, "pr", "add", cliBackend7002, "--feature", "Beta", "--var", "k=1", "--as-list", "k=a,b")
	runVarsExpect2(t, dir, "pr", "list-vars", cliBackend7002)

	// Missing "=" in a --var flag is exit 2.
	runVarsExpect2(t, dir, "pr", "add", cliBackend7002, "--feature", "Beta", "--var", "novalue")

	// feature create --var/--as-list land on the FEATURE, and --
	// add URLs come along atomically.
	data := runVarsJSON(t, dir, "feature", "create", "Gamma", "--add", cliBackend7002, "--var", "a=1", "--as-list", "tags=x,y,")
	if got := stringList(t, data["vars_applied"], "feature create vars_applied"); strings.Join(got, ",") != "a,tags" {
		t.Errorf("feature create vars_applied = %v, want [a tags]", got)
	}
	fv := runVarsJSON(t, dir, "feature", "list-vars", "Gamma")
	// Trailing comma keeps its empty segment (documented choice).
	if got := stringList(t, nestedMap(t, fv, "feature_vars")["tags"], "tags"); strings.Join(got, "|") != "x|y|" {
		t.Errorf("trailing-comma --as-list = %q, want \"x|y|\"", strings.Join(got, "|"))
	}
	pv := runVarsJSON(t, dir, "pr", "list-vars", cliBackend7002)
	if len(nestedMap(t, pv, "pr_vars")) != 0 {
		t.Errorf("feature vars leaked onto the PR scope: %v", pv)
	}
	if nestedMap(t, pv, "effective_feature")["a"] != "1" {
		t.Errorf("effective_feature.a = %v, want 1", pv)
	}

	// Help surfaces exist for the new commands.
	for _, rest := range [][]string{
		{"pr", "set-var", "--help"}, {"pr", "unset-var", "--help"}, {"pr", "list-vars", "--help"},
		{"feature", "set-var", "--help"}, {"config", "list-vars", "--help"},
	} {
		code, stdout, _ := runCapture(argsFor(dir, rest...)...)
		if code != 0 || !strings.Contains(stdout, "Usage:") {
			t.Errorf("args %v exit=%d stdout=%q, want help", rest, code, stdout)
		}
	}
}

func TestVarsSurviveCompleterSave(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	// Hand-written tracking with a comment inside the vars block.
	tracking := "tracking_version: 1\nfeatures:\n  - name: Alpha\n    archived: false\n    prs:\n      - url: " + cliBackend7002 + "\n        stack: 1\n        vars:\n          # keep me\n          color: red\n          ids: [1, 2]\n"
	if err := os.WriteFile(filepath.Join(dir, "tracking.yaml"), []byte(tracking), 0o644); err != nil {
		t.Fatalf("write tracking: %v", err)
	}

	// An unrelated mutation runs the completer save; the vars block,
	// its comment, and the key order survive.
	mustRun(t, dir, "pr", "mark", "self-reviewed", cliBackend7002)
	content, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	s := string(content)
	if !strings.Contains(s, "# keep me") {
		t.Errorf("vars comment lost on completer save:\n%s", s)
	}
	if strings.Index(s, "color: red") > strings.Index(s, "ids:") {
		t.Errorf("vars key order changed on completer save:\n%s", s)
	}

	// set-var replaces in place: comment and order still survive.
	mustRun(t, dir, "pr", "set-var", cliBackend7002, "color", "blue")
	content, _ = os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	s = string(content)
	if !strings.Contains(s, "# keep me") || !strings.Contains(s, "color: blue") {
		t.Errorf("vars comment/value lost on set-var:\n%s", s)
	}
	if strings.Index(s, "color: blue") > strings.Index(s, "ids:") {
		t.Errorf("vars key order changed on set-var:\n%s", s)
	}
	vars := runVarsJSON(t, dir, "pr", "list-vars", cliBackend7002)
	if got := stringList(t, nestedMap(t, vars, "pr_vars")["ids"], "hand-written ids"); strings.Join(got, ",") != "1,2" {
		t.Errorf("hand-written int list vars = %v, want [1 2] verbatim strings", got)
	}

	// Unsetting every var deletes the active block (the completer
	// template comment returns instead).
	mustRun(t, dir, "pr", "unset-var", cliBackend7002, "color")
	mustRun(t, dir, "pr", "unset-var", cliBackend7002, "ids")
	content, _ = os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	s = string(content)
	for _, line := range strings.Split(s, "\n") {
		if strings.TrimSpace(line) == "vars:" {
			t.Errorf("active PR vars: block left after unsetting all vars:\n%s", s)
		}
	}
}

// A10: `feature show` carries the additive vars view at feature depth
// (global/feature columns + sources, no PR columns) only when global
// or feature vars exist; var-free output is byte-identical (no `vars`
// key in JSON, no vars lines in text).
func TestFeatureShowVarsView(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")

	// Absent: no vars key, no text lines.
	code, stdout, stderr := runCapture(argsFor(dir, "--json", "feature", "show", "Alpha")...)
	if code != 0 {
		t.Fatalf("feature show (no vars) exit=%d stderr=%q", code, stderr)
	}
	if strings.Contains(stdout, `"vars"`) {
		t.Errorf("var-free feature show JSON gained a vars key:\n%s", stdout)
	}
	stdout, _ = mustRun(t, dir, "feature", "show", "Alpha")
	if strings.Contains(stdout, "vars (effective") {
		t.Errorf("var-free feature show text gained vars lines:\n%s", stdout)
	}

	// Present: global + feature vars (feature wins on overlap); a PR
	// var must not leak into the feature-depth view.
	mustRun(t, dir, "config", "set-var", "team", "G")
	mustRun(t, dir, "config", "set-var", "only_g", "g1")
	mustRun(t, dir, "feature", "set-var", "Alpha", "team", "F")
	mustRun(t, dir, "pr", "set-var", cliBackend7002, "pr_only", "p1")

	data := runVarsJSON(t, dir, "feature", "show", "Alpha")
	vars := nestedMap(t, data, "vars")
	if got := nestedMap(t, vars, "global")["team"]; got != "G" {
		t.Errorf("show vars.global.team = %v, want G", got)
	}
	if got := nestedMap(t, vars, "feature_vars")["team"]; got != "F" {
		t.Errorf("show vars.feature_vars.team = %v, want F", got)
	}
	eff := nestedMap(t, vars, "effective_feature")
	if eff["team"] != "F" || eff["only_g"] != "g1" {
		t.Errorf("show vars.effective_feature = %v, want team=F only_g=g1", eff)
	}
	if _, ok := eff["pr_only"]; ok {
		t.Errorf("PR var leaked into feature-depth effective_feature: %v", eff)
	}
	if _, ok := vars["effective_pr"]; ok {
		t.Errorf("feature-depth view gained PR columns: %v", vars)
	}
	if _, ok := vars["pr_vars"]; ok {
		t.Errorf("feature-depth view gained pr_vars: %v", vars)
	}
	sources := nestedMap(t, vars, "sources")
	if sources["team"] != "feature" || sources["only_g"] != "global" {
		t.Errorf("show vars.sources = %v, want team=feature only_g=global", sources)
	}

	// Text: effective G+F lines with winning-scope annotations.
	stdout, _ = mustRun(t, dir, "feature", "show", "Alpha")
	if !strings.Contains(stdout, "vars (effective G+F):") ||
		!strings.Contains(stdout, "team=F [feature]") ||
		!strings.Contains(stdout, "only_g=g1 [global]") {
		t.Errorf("text feature show missing effective vars lines:\n%s", stdout)
	}
	if strings.Contains(stdout, "pr_only") {
		t.Errorf("text feature show leaked a PR var:\n%s", stdout)
	}
}
