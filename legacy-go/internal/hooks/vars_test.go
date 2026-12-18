package hooks

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/engine"
	"pr-manager/internal/store"
)

// A5 runner vars tests (SPEC-HOOKS-V2 D4/D13, section 7): unset
// referenced vars skip that one command with a skipped_unset_var
// log record and never execute; set-but-empty/null vars render
// empty and run; env refs count only in expandable context; list /
// mapping / scalar values render verbatim; legacy Config.Vars and
// the RunCommand vars seam work for A7.

func mustVars(t *testing.T, snippet string) store.VarMap {
	t.Helper()
	var vars store.VarMap
	if err := yaml.Unmarshal([]byte(snippet), &vars); err != nil {
		t.Fatalf("decode vars %q: %v", snippet, err)
	}
	return vars
}

func snapshotEvent(ectx engine.EventContext, runs ...engine.ResolvedRun) engine.Event {
	return engine.Event{Name: engine.EventCIFailed, Context: ectx, Runs: runs}
}

func TestUnsetVarSkipsExecutionAndLogs(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	// The D13 hazard shape (LOW-2 strengthened guard): cwd-relative
	// touch — if an unset var ever rendered empty again, this would
	// create marker-out in the runner cwd (dir), where the absence
	// assertion below catches it. (The old `/marker` absolute shape
	// could create the file at the filesystem root, outside dir.)
	skipCmd := "touch {{vars.repo_path}}marker-out"
	ev := snapshotEvent(ectx,
		engine.ResolvedRun{
			Scope: engine.ScopePR, Feature: "Entity resolution", Command: skipCmd,
			TimeoutSeconds: 5, Context: ectx,
			Vars: mustVars(t, "other: x\n"),
		},
		engine.ResolvedRun{
			Scope: engine.ScopePR, Feature: "Entity resolution",
			Command: "printf ok > sibling.txt", TimeoutSeconds: 5, Context: ectx,
		},
	)
	r := testRunner(t, dir, store.Config{})
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	if len(results) != 1 || len(results[0].Commands) != 2 {
		t.Fatalf("results = %+v, want 1 event x 2 commands", results)
	}
	skipped, sibling := results[0].Commands[0], results[0].Commands[1]
	if skipped.Outcome != OutcomeSkippedUnsetVar || skipped.Var != "repo_path" {
		t.Errorf("skipped = %+v, want outcome skipped_unset_var var repo_path", skipped)
	}
	if skipped.RenderedCommand != "" {
		t.Errorf("skipped rendered = %q, want empty (nothing rendered)", skipped.RenderedCommand)
	}
	if skipped.Command != skipCmd {
		t.Errorf("skipped command = %q, want unrendered template %q", skipped.Command, skipCmd)
	}
	if skipped.ExitCode != ExitCodeNotRun {
		t.Errorf("skipped exit = %d, want %d", skipped.ExitCode, ExitCodeNotRun)
	}
	if sibling.ExitCode != 0 || sibling.Outcome != "" {
		t.Errorf("sibling = %+v, want ran normally (other commands still run)", sibling)
	}
	if _, err := os.Stat(filepath.Join(dir, "sibling.txt")); err != nil {
		t.Errorf("sibling.txt missing: sibling command did not run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "marker-out")); !os.IsNotExist(err) {
		t.Errorf("marker-out exists in cwd: unset-var command executed (empty-render regression) (err=%v)", err)
	}
	entries := readLogEntries(t, dir)
	if len(entries) != 2 {
		t.Fatalf("log = %+v, want skip record + sibling record", entries)
	}
	e := entries[0]
	if e.Outcome != OutcomeSkippedUnsetVar || e.Var != "repo_path" || e.Command != skipCmd || e.RenderedCommand != "" {
		t.Errorf("skip entry = %+v, want {outcome skipped_unset_var var repo_path command template rendered empty}", e)
	}
	if e.Scope != "pr" || e.Feature != "Entity resolution" || e.Event != "ci_failed" || e.PRURL != ectx.PRURL {
		t.Errorf("skip entry identity = %+v, want scope pr / feature / ci_failed / PR URL", e)
	}
	if entries[1].Outcome != "" || entries[1].RenderedCommand == "" {
		t.Errorf("sibling entry = %+v, want a normal executed record", entries[1])
	}
}

func TestSetButEmptyAndNullVarsRenderAndRun(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	vars := mustVars(t, "empty: \"\"\nnully: null\n")
	ev := snapshotEvent(ectx,
		engine.ResolvedRun{
			Scope: engine.ScopeGlobal, Feature: "Entity resolution",
			Command:        "printf '%s|%s|%s' {{vars.empty}} {{vars.nully}} \"$PR_MANAGER_VAR_EMPTY\" > out.txt",
			TimeoutSeconds: 5, Context: ectx, Vars: vars,
		},
	)
	r := testRunner(t, dir, store.Config{})
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	if len(results) != 1 || len(results[0].Commands) != 1 {
		t.Fatalf("results = %+v, want 1x1", results)
	}
	cmd := results[0].Commands[0]
	if cmd.Outcome != "" || cmd.ExitCode != 0 || cmd.Error != "" {
		t.Fatalf("command = %+v, want set-but-empty/null vars RUN (rendered %q)", cmd, cmd.RenderedCommand)
	}
	got, err := os.ReadFile(filepath.Join(dir, "out.txt"))
	if err != nil {
		t.Fatalf("read out.txt: %v", err)
	}
	if string(got) != "||" {
		t.Errorf("out.txt = %q, want %q (both vars render empty on purpose)", got, "||")
	}
}

func TestEnvVarUnsetSkipsInDoubleQuotesRunsInSingleQuotes(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	empty := mustVars(t, "other: x\n")
	ev := snapshotEvent(ectx,
		engine.ResolvedRun{
			Scope: engine.ScopePR, Feature: "Entity resolution",
			Command:        `printf %s "$PR_MANAGER_VAR_MISSING" > dq.txt`,
			TimeoutSeconds: 5, Context: ectx, Vars: empty,
		},
		engine.ResolvedRun{
			Scope: engine.ScopePR, Feature: "Entity resolution",
			Command:        "printf %s ${PR_MANAGER_VAR_MISSING} > bare.txt",
			TimeoutSeconds: 5, Context: ectx, Vars: empty,
		},
		engine.ResolvedRun{
			Scope: engine.ScopePR, Feature: "Entity resolution",
			Command:        "printf %s '$PR_MANAGER_VAR_MISSING' > sq.txt",
			TimeoutSeconds: 5, Context: ectx, Vars: empty,
		},
	)
	r := testRunner(t, dir, store.Config{})
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	if len(results) != 1 || len(results[0].Commands) != 3 {
		t.Fatalf("results = %+v, want 1x3", results)
	}
	for i, name := range []string{"dq.txt", "bare.txt"} {
		cmd := results[0].Commands[i]
		if cmd.Outcome != OutcomeSkippedUnsetVar || cmd.Var != "MISSING" {
			t.Errorf("command %d (%s) = %+v, want skipped_unset_var MISSING", i, name, cmd)
		}
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s exists: unset env-ref command executed (err=%v)", name, err)
		}
	}
	sq := results[0].Commands[2]
	if sq.Outcome != "" || sq.ExitCode != 0 {
		t.Errorf("single-quoted command = %+v, want it to RUN (shell sees the literal)", sq)
	}
	got, err := os.ReadFile(filepath.Join(dir, "sq.txt"))
	if err != nil {
		t.Fatalf("read sq.txt: %v", err)
	}
	if string(got) != "$PR_MANAGER_VAR_MISSING" {
		t.Errorf("sq.txt = %q, want the literal $PR_MANAGER_VAR_MISSING", got)
	}
	entries := readLogEntries(t, dir)
	if len(entries) != 3 || entries[0].Outcome != OutcomeSkippedUnsetVar || entries[1].Outcome != OutcomeSkippedUnsetVar || entries[2].Outcome != "" {
		t.Errorf("log = %+v, want two skip records then a normal record", entries)
	}
}

func TestVarValueRenderingListMappingScalarVerbatim(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	vars := mustVars(t, "code: 007\nratio: 1.0\nlist: [a, null, b]\nmymap:\n  z: last\n  a: first\n  n: 3\nnested: [{k: v}, x]\n")
	rendered, err := Render("echo {{vars.code}} {{vars.ratio}} {{vars.list}} {{vars.mymap}} {{vars.nested}}", ectx, vars)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	want := `echo '007' '1.0' 'a,,b' '{"z":"last","a":"first","n":"3"}' '{"k":"v"},x'`
	if rendered != want {
		t.Errorf("Render = %q, want %q", rendered, want)
	}
	// Same rendering reaches the env, raw; a stale inherited
	// PR_MANAGER_VAR_CODE must not leak.
	t.Setenv("PR_MANAGER_VAR_CODE", "stale")
	env := EnvFor(ectx, vars)
	byName := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		byName[k] = v
	}
	for name, wantVal := range map[string]string{
		"PR_MANAGER_VAR_CODE":   "007",
		"PR_MANAGER_VAR_RATIO":  "1.0",
		"PR_MANAGER_VAR_LIST":   "a,,b",
		"PR_MANAGER_VAR_MYMAP":  `{"z":"last","a":"first","n":"3"}`,
		"PR_MANAGER_VAR_NESTED": `{"k":"v"},x`,
	} {
		if byName[name] != wantVal {
			t.Errorf("env %s = %q, want %q", name, byName[name], wantVal)
		}
	}
	// Fixed names never collide with var-derived names.
	for _, pair := range placeholderEnvPairs {
		if strings.HasPrefix(pair.env, "PR_MANAGER_VAR_") {
			t.Errorf("fixed env pair %s carries the VAR_ prefix; var names could collide", pair.env)
		}
	}
	// And the env path executes verbatim end-to-end (007, not 7).
	cfg := store.Config{Vars: vars, Hooks: map[string][]store.HookConfig{
		"ci_failed": {{Command: `printf %s "$PR_MANAGER_VAR_CODE" > code.txt`}},
	}}
	r := testRunner(t, dir, cfg)
	result := r.RunEvent(context.Background(), engine.Event{Name: engine.EventCIFailed, Context: ectx}, ViaDaemon)
	if len(result.Commands) != 1 || result.Commands[0].ExitCode != 0 {
		t.Fatalf("legacy env run = %+v, want exit 0", result)
	}
	got, err := os.ReadFile(filepath.Join(dir, "code.txt"))
	if err != nil || string(got) != "007" {
		t.Fatalf("code.txt = %q err=%v, want verbatim 007 through the env", got, err)
	}
}

func TestRenderRefusesAbsentVar(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	vars := mustVars(t, "present: x\n")
	for _, cmd := range []string{
		"echo {{vars.absent}}",
		`echo "$PR_MANAGER_VAR_ABSENT"`,
		"echo {{vars.present}} {{vars.absent}}",
	} {
		_, err := Render(cmd, ectx, vars)
		if err == nil {
			t.Errorf("Render(%q) succeeded, want unset-var refusal (never render empty)", cmd)
			continue
		}
		var unset *UnsetVarError
		if !errors.As(err, &unset) {
			t.Errorf("Render(%q) error = %v, want *UnsetVarError", cmd, err)
		}
	}
	// Omitted vars argument = empty var set: still refuses.
	if _, err := Render("echo {{vars.anything}}", ectx); err == nil {
		t.Errorf("Render without vars succeeded on {{vars.anything}}, want refusal")
	}
	// Env refs match by normalised name: a var stored as
	// "repo-path" satisfies $PR_MANAGER_VAR_REPO_PATH.
	dashVars := mustVars(t, "repo-path: /work\n")
	if _, err := Render(`echo "$PR_MANAGER_VAR_REPO_PATH"`, ectx, dashVars); err != nil {
		t.Errorf("Render dash-key env ref: %v, want satisfied by repo-path", err)
	}
	if missing, found := FirstMissingVar(`echo "$PR_MANAGER_VAR_REPO_PATH"`, dashVars); found {
		t.Errorf("FirstMissingVar dash env = %q, want none (repo-path normalises to REPO_PATH)", missing)
	}
	// Fixed placeholders are unaffected by the vars check.
	got, err := Render("echo {{title}}", ectx)
	if err != nil {
		t.Fatalf("Render fixed-only: %v", err)
	}
	if got != "echo 'email/meeting APIs v2'" {
		t.Errorf("Render fixed = %q, want the fixed render unchanged", got)
	}
}

func TestTwoRunsSameCommandDifferentVarsRenderDifferently(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	cmdTemplate := "printf %s {{vars.label}} > label.txt"
	ev := snapshotEvent(ectx,
		engine.ResolvedRun{Scope: engine.ScopeGlobal, Feature: "Entity resolution", Command: cmdTemplate, TimeoutSeconds: 5, Context: ectx, Vars: mustVars(t, "label: one\n")},
		engine.ResolvedRun{Scope: engine.ScopePR, Feature: "Entity resolution", Command: cmdTemplate, TimeoutSeconds: 5, Context: ectx, Vars: mustVars(t, "label: two\n")},
	)
	r := testRunner(t, dir, store.Config{})
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	if len(results) != 1 || len(results[0].Commands) != 2 {
		t.Fatalf("results = %+v, want 1x2", results)
	}
	first, second := results[0].Commands[0], results[0].Commands[1]
	if !strings.Contains(first.RenderedCommand, "'one'") || !strings.Contains(second.RenderedCommand, "'two'") {
		t.Errorf("rendered = %q / %q, want the two runs to render differently from their own Vars", first.RenderedCommand, second.RenderedCommand)
	}
	if first.Outcome != "" || second.Outcome != "" || first.ExitCode != 0 || second.ExitCode != 0 {
		t.Errorf("commands = %+v / %+v, want both ran", first, second)
	}
	got, err := os.ReadFile(filepath.Join(dir, "label.txt"))
	if err != nil || string(got) != "two" {
		t.Fatalf("label.txt = %q err=%v, want second run's value (ran last)", got, err)
	}
}

func TestLegacyConfigVarsRenderAndUnsetSkipsViaHooksTest(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	cfg := store.Config{
		Vars: mustVars(t, "greeting: hello\n"),
		Hooks: map[string][]store.HookConfig{
			"ci_failed": {
				{Command: "printf %s {{vars.greeting}} > greet.txt"},
				{Command: "touch {{vars.missing}}/marker"},
			},
		},
	}
	r := testRunner(t, dir, cfg)
	result := r.RunEvent(context.Background(), engine.Event{Name: engine.EventCIFailed, Context: ectx}, ViaHooksTest)
	if len(result.Commands) != 2 {
		t.Fatalf("result = %+v, want 2 commands", result)
	}
	set, unset := result.Commands[0], result.Commands[1]
	if set.ExitCode != 0 || set.Outcome != "" {
		t.Fatalf("set command = %+v, want legacy Config.Vars render+run", set)
	}
	got, err := os.ReadFile(filepath.Join(dir, "greet.txt"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("greet.txt = %q err=%v, want hello", got, err)
	}
	if unset.Outcome != OutcomeSkippedUnsetVar || unset.Var != "missing" || unset.RenderedCommand != "" {
		t.Errorf("unset command = %+v, want skipped_unset_var missing", unset)
	}
	if _, err := os.Stat(filepath.Join(dir, "marker")); !os.IsNotExist(err) {
		t.Errorf("marker exists: legacy unset-var command executed (err=%v)", err)
	}
	entries := readLogEntries(t, dir)
	if len(entries) != 2 {
		t.Fatalf("log = %+v, want executed + skip records", entries)
	}
	if entries[0].Via != ViaHooksTest || entries[0].Outcome != "" {
		t.Errorf("first entry = %+v, want normal via=hooks-test record", entries[0])
	}
	if entries[1].Via != ViaHooksTest || entries[1].Outcome != OutcomeSkippedUnsetVar || entries[1].Var != "missing" {
		t.Errorf("skip entry = %+v, want skipped_unset_var via=hooks-test", entries[1])
	}
}

func TestRunCommandVarsSeamDefaultsToConfigVars(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	cfg := store.Config{Vars: mustVars(t, "greeting: hello\n")}
	r := testRunner(t, dir, cfg)

	// Omitted vars: Config.Vars (the existing core.RunKeybinding path).
	res := r.RunCommand(context.Background(), "printf %s {{vars.greeting}} > kb.txt", ectx, ViaKeybinding)
	if res.ExitCode != 0 || res.Outcome != "" {
		t.Fatalf("RunCommand default vars = %+v, want rendered from Config.Vars and ran", res)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "kb.txt")); err != nil || string(got) != "hello" {
		t.Fatalf("kb.txt = %q err=%v, want hello", got, err)
	}

	// Explicit vars (A7's row-vars seam): unset ⇒ skip+log, no execution.
	res = r.RunCommand(context.Background(), "printf %s {{vars.greeting}} > kb2.txt", ectx, ViaKeybinding, store.VarMap{})
	if res.Outcome != OutcomeSkippedUnsetVar || res.Var != "greeting" {
		t.Errorf("RunCommand explicit empty vars = %+v, want skipped_unset_var greeting", res)
	}
	if _, err := os.Stat(filepath.Join(dir, "kb2.txt")); !os.IsNotExist(err) {
		t.Errorf("kb2.txt exists: keybinding with unset var executed (err=%v)", err)
	}

	// Row vars supplied explicitly render instead.
	res = r.RunCommandWithVars(context.Background(), "printf %s {{vars.greeting}} > kb2.txt", ectx, ViaKeybinding, mustVars(t, "greeting: row\n"))
	if res.ExitCode != 0 || res.Outcome != "" {
		t.Fatalf("RunCommandWithVars = %+v, want ran with row vars", res)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "kb2.txt")); err != nil || string(got) != "row" {
		t.Fatalf("kb2.txt = %q err=%v, want row (explicit vars win over Config.Vars)", got, err)
	}

	entries := readLogEntries(t, dir)
	foundSkip := false
	for _, e := range entries {
		if e.Outcome == OutcomeSkippedUnsetVar && e.Via == ViaKeybinding && e.Var == "greeting" {
			foundSkip = true
		}
	}
	if !foundSkip {
		t.Errorf("log = %+v, want the skipped keybinding record via=keybinding", entries)
	}
}

// PR_MANAGER_SCOPE (SPEC-HOOKS-V2 section 7, D26/A7): env-only mirror
// of the run scope — snapshot runs export their scope, keybinding
// runs export scope "keybinding" in env and log (via stays
// keybinding). The public EnvFor forms have no run scope and set no
// PR_MANAGER_SCOPE entry (a stale inherited one is stripped).
func TestScopeEnvAndLogScope(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	r := testRunner(t, dir, store.Config{})

	ev := snapshotEvent(ectx,
		engine.ResolvedRun{
			Scope: engine.ScopePR, Feature: "Entity resolution",
			Command:        `printf %s "$PR_MANAGER_SCOPE" > scope.txt`,
			TimeoutSeconds: 5, Context: ectx,
		},
	)
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	if len(results) != 1 || len(results[0].Commands) != 1 || results[0].Commands[0].ExitCode != 0 {
		t.Fatalf("snapshot run = %+v, want one clean command", results)
	}
	got, err := os.ReadFile(filepath.Join(dir, "scope.txt"))
	if err != nil || string(got) != "pr" {
		t.Fatalf("scope.txt = %q err=%v, want pr (snapshot run scope in env)", got, err)
	}

	res := r.RunCommand(context.Background(), `printf %s "$PR_MANAGER_SCOPE" > kbscope.txt`, ectx, ViaKeybinding)
	if res.ExitCode != 0 || res.Scope != "keybinding" {
		t.Fatalf("keybinding result = %+v, want clean run scope keybinding", res)
	}
	got, err = os.ReadFile(filepath.Join(dir, "kbscope.txt"))
	if err != nil || string(got) != "keybinding" {
		t.Fatalf("kbscope.txt = %q err=%v, want keybinding", got, err)
	}

	entries := readLogEntries(t, dir)
	if len(entries) != 2 {
		t.Fatalf("log = %+v, want snapshot + keybinding records", entries)
	}
	if entries[0].Scope != "pr" || entries[0].Via != ViaDaemon {
		t.Errorf("snapshot entry = %+v, want scope pr via daemon", entries[0])
	}
	if entries[1].Scope != "keybinding" || entries[1].Via != ViaKeybinding {
		t.Errorf("keybinding entry = %+v, want scope keybinding via keybinding", entries[1])
	}

	for _, kv := range EnvFor(ectx) {
		if strings.HasPrefix(kv, "PR_MANAGER_SCOPE=") {
			t.Errorf("EnvFor (no run scope) set %q, want no PR_MANAGER_SCOPE entry", kv)
		}
	}
}

// --- A5 review HIGH-1: cyclic / doubling var values ---------------------

func cyclicVars(t *testing.T) store.VarMap {
	t.Helper()
	return mustVars(t, "self: &x\n  self: *x\ngood: hello\n")
}

func TestCyclicVarViaPlaceholderFailsSafeNoExecution(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	ev := snapshotEvent(ectx,
		engine.ResolvedRun{
			Scope: engine.ScopePR, Feature: "Entity resolution",
			Command: "printf %s {{vars.self}} > out.txt", TimeoutSeconds: 5, Context: ectx, Vars: cyclicVars(t),
		},
		engine.ResolvedRun{
			Scope: engine.ScopePR, Feature: "Entity resolution",
			Command: "printf ok > sibling.txt", TimeoutSeconds: 5, Context: ectx,
		},
	)
	r := testRunner(t, dir, store.Config{})
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	if len(results) != 1 || len(results[0].Commands) != 2 {
		t.Fatalf("results = %+v, want 1x2", results)
	}
	bad, sibling := results[0].Commands[0], results[0].Commands[1]
	if bad.Error == "" || !strings.Contains(bad.Error, "cycle") {
		t.Errorf("cyclic command = %+v, want ordinary render-failure error naming the cycle", bad)
	}
	if bad.Outcome != "" || bad.RenderedCommand != "" || bad.ExitCode != ExitCodeNotRun {
		t.Errorf("cyclic command = %+v, want no outcome/render, exit -1 (ordinary render failure)", bad)
	}
	if _, err := os.Stat(filepath.Join(dir, "out.txt")); !os.IsNotExist(err) {
		t.Errorf("out.txt exists: cyclic-var command executed (err=%v)", err)
	}
	if sibling.ExitCode != 0 {
		t.Errorf("sibling = %+v, want it to run despite the cyclic sibling", sibling)
	}
	if _, err := os.Stat(filepath.Join(dir, "sibling.txt")); err != nil {
		t.Errorf("sibling.txt missing: %v", err)
	}
	// Ordinary render failures write no log record (existing rule);
	// only the sibling's executed record is present.
	if entries := readLogEntries(t, dir); len(entries) != 1 {
		t.Errorf("log = %+v, want only the sibling record", entries)
	}
	// The renderer itself refuses the cycle with the sentinel error.
	if _, err := store.RenderVarValue(cyclicVars(t)["self"]); !errors.Is(err, ErrVarRenderCycle) {
		t.Errorf("RenderVarValue(cyclic) err = %v, want ErrVarRenderCycle", err)
	}
}

func TestCyclicVarViaEnvOnlyRefFailsSafeNoExecution(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	// Env-only reference: Render's substitution loop never touches
	// this text, so the pre-execution referenced-var render check
	// must refuse it (no empty shell expansion, no execution).
	ev := snapshotEvent(ectx,
		engine.ResolvedRun{
			Scope: engine.ScopePR, Feature: "Entity resolution",
			Command: `printf %s "$PR_MANAGER_VAR_SELF" > out.txt`, TimeoutSeconds: 5, Context: ectx, Vars: cyclicVars(t),
		},
	)
	r := testRunner(t, dir, store.Config{})
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	if len(results) != 1 || len(results[0].Commands) != 1 {
		t.Fatalf("results = %+v, want 1x1", results)
	}
	cmd := results[0].Commands[0]
	if cmd.Error == "" || !strings.Contains(cmd.Error, "cycle") {
		t.Errorf("env-only cyclic command = %+v, want render-failure error naming the cycle", cmd)
	}
	if cmd.Outcome != "" || cmd.ExitCode != ExitCodeNotRun {
		t.Errorf("env-only cyclic command = %+v, want ordinary render failure, not a skip", cmd)
	}
	if _, err := os.Stat(filepath.Join(dir, "out.txt")); !os.IsNotExist(err) {
		t.Errorf("out.txt exists: cyclic env-ref command executed with empty expansion (err=%v)", err)
	}
	if _, err := Render(`printf %s "$PR_MANAGER_VAR_SELF"`, ectx, cyclicVars(t)); !errors.Is(err, ErrVarRenderCycle) {
		t.Errorf("Render(env-only cyclic) err = %v, want ErrVarRenderCycle", err)
	}
}

func TestUnreferencedCyclicVarSkippedInEnvOthersExported(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	vars := cyclicVars(t) // self=cyclic, good=hello
	// EnvFor standalone: cyclic entry skipped, good entry present.
	foundGood, foundBad := false, false
	for _, kv := range EnvFor(ectx, vars) {
		if kv == "PR_MANAGER_VAR_GOOD=hello" {
			foundGood = true
		}
		if strings.HasPrefix(kv, "PR_MANAGER_VAR_SELF=") {
			foundBad = true
		}
	}
	if !foundGood || foundBad {
		t.Errorf("EnvFor entries: good present=%v bad present=%v, want good only", foundGood, foundBad)
	}
	// A command referencing only the good var runs normally.
	ev := snapshotEvent(ectx,
		engine.ResolvedRun{
			Scope: engine.ScopePR, Feature: "Entity resolution",
			Command: `printf %s "$PR_MANAGER_VAR_GOOD" > out.txt`, TimeoutSeconds: 5, Context: ectx, Vars: vars,
		},
	)
	r := testRunner(t, dir, store.Config{})
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	if len(results) != 1 || len(results[0].Commands) != 1 || results[0].Commands[0].ExitCode != 0 {
		t.Fatalf("results = %+v, want the good-var command to run", results)
	}
	got, err := os.ReadFile(filepath.Join(dir, "out.txt"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("out.txt = %q err=%v, want hello (good var exported despite unreferenced cycle)", got, err)
	}
}

func TestDoublingAnchorsHitSizeCapFast(t *testing.T) {
	// Billion-laughs shape: each level doubles the previous anchor.
	// Depth here is only ~18, so the 128 KiB output cap is what
	// stops it — during accumulation, in bounded time.
	var sb strings.Builder
	sb.WriteString("a0: &a0 [\"x\", \"x\"]\n")
	for i := 1; i <= 18; i++ {
		fmt.Fprintf(&sb, "a%d: &a%d [*a%d, *a%d]\n", i, i, i-1, i-1)
	}
	sb.WriteString("top: *a18\n")
	vars := mustVars(t, sb.String())
	start := time.Now()
	_, err := store.RenderVarValue(vars["top"])
	elapsed := time.Since(start)
	if !errors.Is(err, ErrVarRenderTooLarge) {
		t.Fatalf("RenderVarValue(doubling) err = %v, want ErrVarRenderTooLarge", err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("doubling render took %s, want bounded by the size cap (fast)", elapsed)
	}
	// Through Render it is an ordinary render refusal, no output.
	if _, err := Render("echo {{vars.top}}", testContext(t.TempDir()), vars); !errors.Is(err, ErrVarRenderTooLarge) {
		t.Errorf("Render(doubling placeholder) err = %v, want ErrVarRenderTooLarge", err)
	}
}

func TestVarDepthCap(t *testing.T) {
	deep := strings.Repeat("[", 120) + "x" + strings.Repeat("]", 120)
	vars := mustVars(t, "deep: "+deep+"\n")
	if _, err := store.RenderVarValue(vars["deep"]); !errors.Is(err, ErrVarRenderTooDeep) {
		t.Fatalf("RenderVarValue(deep) err = %v, want ErrVarRenderTooDeep", err)
	}
}

func TestNormalAnchorReuseStillRenders(t *testing.T) {
	// Same anchor twice in NON-cyclic positions: path-set membership
	// ends when the first subtree returns, so the second renders.
	vars := mustVars(t, "shared: &s hello\npair: [*s, *s]\nm: &m {k: v}\nboth: [*m, *m]\n")
	got, err := store.RenderVarValue(vars["pair"])
	if err != nil || got != "hello,hello" {
		t.Errorf("pair = %q err=%v, want hello,hello", got, err)
	}
	got, err = store.RenderVarValue(vars["both"])
	if err != nil || got != `{"k":"v"},{"k":"v"}` {
		t.Errorf("both = %q err=%v, want the mapping rendered twice", got, err)
	}
}

// --- A5 review HIGH-2: escaped placeholders stay literal -----------------

func TestEscapedPlaceholdersStayLiteral(t *testing.T) {
	dir := t.TempDir()
	ectx := testContext(dir)
	ectx.Title = "$(touch PWNED)"
	vars := mustVars(t, "x: should-not-appear\n")
	ev := snapshotEvent(ectx,
		engine.ResolvedRun{
			Scope: engine.ScopePR, Feature: "Entity resolution",
			Command: `printf %s \{{vars.x}} > bare.txt`, TimeoutSeconds: 5, Context: ectx, Vars: vars,
		},
		engine.ResolvedRun{
			Scope: engine.ScopePR, Feature: "Entity resolution",
			Command: `printf %s "\{{vars.x}}" > dq.txt`, TimeoutSeconds: 5, Context: ectx, Vars: vars,
		},
		engine.ResolvedRun{
			Scope: engine.ScopePR, Feature: "Entity resolution",
			Command: `printf %s \{{title}} > fixed.txt`, TimeoutSeconds: 5, Context: ectx, Vars: vars,
		},
	)
	r := testRunner(t, dir, store.Config{})
	results := r.RunSnapshot(context.Background(), []engine.Event{ev})
	if len(results) != 1 || len(results[0].Commands) != 3 {
		t.Fatalf("results = %+v, want 1x3", results)
	}
	for i, cmd := range results[0].Commands {
		if cmd.ExitCode != 0 || cmd.Error != "" {
			t.Fatalf("escaped command %d = %+v, want ran literally", i, cmd)
		}
	}
	assertFile := func(name, wantSubstr, wantAbsent string) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if !strings.Contains(string(got), wantSubstr) {
			t.Errorf("%s = %q, want literal %q text", name, got, wantSubstr)
		}
		if wantAbsent != "" && strings.Contains(string(got), wantAbsent) {
			t.Errorf("%s = %q, must not contain substituted %q", name, got, wantAbsent)
		}
	}
	assertFile("bare.txt", "{{vars.x}}", "should-not-appear")
	assertFile("dq.txt", "{{vars.x}}", "should-not-appear")
	assertFile("fixed.txt", "{{title}}", "touch PWNED")
	if _, err := os.Stat(filepath.Join(dir, "PWNED")); !os.IsNotExist(err) {
		t.Errorf("PWNED exists: escaped fixed placeholder injected $() execution (err=%v)", err)
	}
	// Render level: escaped placeholder is literal even when the var
	// is absent (no unset refusal, no substitution).
	rendered, err := Render(`printf %s \{{vars.absent}}`, ectx)
	if err != nil {
		t.Fatalf("Render(escaped absent var): %v, want literal pass-through", err)
	}
	if rendered != `printf %s \{{vars.absent}}` {
		t.Errorf("Render escaped = %q, want verbatim", rendered)
	}
}
