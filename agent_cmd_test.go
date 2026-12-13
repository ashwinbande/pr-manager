package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Task 16 tests: the `commands` catalog (drift-locked to
// completionSpec), `skills list|search|read|add` against the embedded
// skills, `agent setup` marker surgery, and the error-hint audit
// (confirmation_required / unknown command / unknown skill; the stale
// exit-5 hint is locked in pr_read_cmd_test.go). No GitHub writes are
// exercised here — untrack without --yes fails before any mutation and
// never calls gh.

type catalogEnvelope struct {
	SchemaVersion int  `json:"schema_version"`
	OK            bool `json:"ok"`
	Data          struct {
		Commands []struct {
			Path        string `json:"path"`
			Description string `json:"description"`
			Arguments   string `json:"arguments"`
			Flags       []struct {
				Name       string `json:"name"`
				TakesValue bool   `json:"takes_value"`
			} `json:"flags"`
			Effect      string `json:"effect"`
			RequiresYes bool   `json:"requires_yes"`
		} `json:"commands"`
		GlobalFlags []struct {
			Name       string `json:"name"`
			TakesValue bool   `json:"takes_value"`
		} `json:"global_flags"`
		ExitCodes []struct {
			Code    int    `json:"code"`
			Meaning string `json:"meaning"`
		} `json:"exit_codes"`
	} `json:"data"`
}

func decodeCatalog(t *testing.T, stdout string) catalogEnvelope {
	t.Helper()
	var env catalogEnvelope
	if err := json.Unmarshal([]byte(stdout), &env); err != nil {
		t.Fatalf("decode catalog %q: %v", stdout, err)
	}
	if env.SchemaVersion != 1 || !env.OK {
		t.Fatalf("catalog envelope = %+v, want schema_version 1 ok", env)
	}
	return env
}

func TestCommandsCatalogJSON(t *testing.T) {
	code, stdout, stderr := runCapture("commands", "--json")
	if code != 0 {
		t.Fatalf("commands --json exit=%d stderr=%q", code, stderr)
	}
	env := decodeCatalog(t, stdout)
	if len(env.Data.Commands) == 0 {
		t.Fatalf("catalog commands empty")
	}
	var merge *struct {
		Path        string `json:"path"`
		Description string `json:"description"`
		Arguments   string `json:"arguments"`
		Flags       []struct {
			Name       string `json:"name"`
			TakesValue bool   `json:"takes_value"`
		} `json:"flags"`
		Effect      string `json:"effect"`
		RequiresYes bool   `json:"requires_yes"`
	}
	foundRoot := false
	for i := range env.Data.Commands {
		cmd := &env.Data.Commands[i]
		if cmd.Path == "" {
			foundRoot = true
			if cmd.Effect != "local-action" {
				t.Errorf("root effect = %q, want local-action (TUI launch)", cmd.Effect)
			}
		}
		if cmd.Path == "pr merge" {
			merge = cmd
		}
	}
	if !foundRoot {
		t.Errorf("catalog missing root (\"\") entry")
	}
	if merge == nil {
		t.Fatalf("catalog missing 'pr merge' entry")
	}
	if merge.Effect != "github-write" || !merge.RequiresYes {
		t.Errorf("pr merge effect=%q requires_yes=%v, want github-write/true", merge.Effect, merge.RequiresYes)
	}
	if merge.Arguments != "<PRREF>" {
		t.Errorf("pr merge arguments = %q, want <PRREF>", merge.Arguments)
	}
	flagVals := map[string]bool{}
	for _, f := range merge.Flags {
		flagVals[f.Name] = f.TakesValue
	}
	if !flagVals["--method"] || flagVals["--yes"] || flagVals["--override-stack"] {
		t.Errorf("pr merge flag takes_value map = %v, want --method=true --yes=false --override-stack=false", flagVals)
	}
	seenCodes := map[int]bool{}
	for _, ec := range env.Data.ExitCodes {
		seenCodes[ec.Code] = true
		if ec.Meaning == "" {
			t.Errorf("exit code %d has empty meaning", ec.Code)
		}
	}
	for _, want := range []int{0, 2, 3, 4, 5} {
		if !seenCodes[want] {
			t.Errorf("catalog exit_codes missing %d (%v)", want, seenCodes)
		}
	}
	seenGlobal := map[string]bool{}
	for _, f := range env.Data.GlobalFlags {
		seenGlobal[f.Name] = f.TakesValue
	}
	if !seenGlobal["--config-dir"] {
		t.Errorf("global_flags: --config-dir must take a value (%v)", seenGlobal)
	}
	if _, ok := seenGlobal["--json"]; !ok {
		t.Errorf("global_flags missing --json (%v)", seenGlobal)
	}
}

func TestCommandsCatalogTextAndHelp(t *testing.T) {
	code, stdout, _ := runCapture("commands")
	if code != 0 {
		t.Fatalf("commands exit=%d, want 0", code)
	}
	for _, want := range []string{"pr merge", "github-write", "(root)", "requires --yes", "global flags:", "exit codes:"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("commands text missing %q:\n%s", want, stdout)
		}
	}
	if code, stdout, _ := runCapture("commands", "--help"); code != 0 || !strings.Contains(stdout, "Usage: pr-manager commands") {
		t.Errorf("commands --help exit=%d stdout=%q", code, stdout)
	}
	if code, _, stderr := runCapture("commands", "bogus"); code != 2 || !strings.Contains(stderr, "--help") {
		t.Errorf("commands bogus exit=%d stderr=%q, want 2 hinting --help", code, stderr)
	}
}

// The drift lock: the catalog is derived from completionSpec, so the
// two can never diverge — this test fails if a node is added to one
// table without the other, if a leaf loses its description, or if a
// flag's takes_value is wrong.
func TestCommandsCatalogDrift(t *testing.T) {
	data := buildCommandsCatalog()
	if len(data.Commands) != len(completionSpec) {
		t.Fatalf("catalog has %d commands, completionSpec has %d nodes", len(data.Commands), len(completionSpec))
	}
	allowedEffects := map[string]bool{
		"group": true, "read": true, "local-write": true,
		"github-write": true, "local-action": true,
	}
	// Every flag offered anywhere must be in the takes_value table.
	for _, n := range completionSpec {
		if n.desc == "" {
			t.Errorf("node %q has empty description", n.path)
		}
		if len(n.words) == 0 && n.desc == "" {
			t.Errorf("leaf node %q has empty description", n.path)
		}
		if !allowedEffects[n.effect] {
			t.Errorf("node %q effect %q not in allowed set", n.path, n.effect)
		}
		for _, f := range n.flags {
			if _, ok := flagTakesValue[f]; !ok {
				t.Errorf("flag %s (node %q) missing from flagTakesValue table", f, n.path)
			}
		}
	}
	for i, n := range completionSpec {
		cmd := data.Commands[i]
		if cmd.Path != n.path {
			t.Fatalf("catalog[%d].path = %q, completionSpec = %q (order drift)", i, cmd.Path, n.path)
		}
		if len(cmd.Flags) != len(n.flags) {
			t.Fatalf("catalog %q flags = %v, completionSpec flags = %v", n.path, cmd.Flags, n.flags)
		}
		for j, f := range n.flags {
			if cmd.Flags[j].Name != f || cmd.Flags[j].TakesValue != catalogTakesValue(n.path, f) {
				t.Errorf("catalog %q flag[%d] = %+v, want %s takes_value=%v", n.path, j, cmd.Flags[j], f, catalogTakesValue(n.path, f))
			}
		}
	}
	// Spot-check takes_value against the real parsers.
	for _, f := range []string{"--config-dir", "--body-file", "--for", "--until", "--method", "--file", "--dir",
		"--var", "--command", "--timeout", "--mode", "--index", "--scope", "--as-list"} {
		if !flagTakesValueFor(f) {
			t.Errorf("flag %s must take a value", f)
		}
	}
	// A10 audit: --as-list is a bool toggle on set-var commands but takes
	// k=a,b on pr add / feature create; the catalog must say so per command.
	for _, p := range []string{"pr set-var", "feature set-var", "config set-var"} {
		if catalogTakesValue(p, "--as-list") {
			t.Errorf("%s --as-list must NOT take a value", p)
		}
	}
	for _, p := range []string{"pr add", "feature create"} {
		if !catalogTakesValue(p, "--as-list") {
			t.Errorf("%s --as-list must take a value", p)
		}
	}
	// A10 audit: every value-taking flag must be skipped correctly by the
	// bash completion cursor logic (completionValueFlags).
	for f, takes := range flagTakesValue {
		if !takes {
			continue
		}
		found := false
		for _, vf := range completionValueFlags {
			if vf == f {
				found = true
			}
		}
		if !found {
			t.Errorf("flag %s takes a value but is missing from completionValueFlags", f)
		}
	}
	for _, f := range []string{"--json", "--yes", "--force", "--dry-run", "--execute", "--help", "--override-stack"} {
		if flagTakesValueFor(f) {
			t.Errorf("flag %s must NOT take a value", f)
		}
	}
	// Spot-check confirm-gating: exactly the SPEC 10.6 set.
	for _, n := range completionSpec {
		want := n.path == "pr merge" || n.path == "pr untrack" || n.path == "feature archive"
		if n.requiresYes != want {
			t.Errorf("node %q requiresYes=%v, want %v", n.path, n.requiresYes, want)
		}
	}
	// And the new surface is in the spec. A10: every stage-(a) command too.
	for _, path := range []string{"commands", "skills", "skills list", "skills search", "skills read", "skills add", "agent", "agent setup",
		"pr set-var", "pr unset-var", "pr list-vars", "pr add-hook", "pr remove-hook", "pr list-hooks",
		"pr add-schedule", "pr add-schedule-action", "pr remove-schedule-action", "pr remove-schedule", "pr list-schedules",
		"feature add-schedule", "feature add-schedule-action", "feature remove-schedule-action", "feature remove-schedule", "feature list-schedules",
		"feature set-var", "feature unset-var", "feature list-vars", "feature add-hook", "feature remove-hook", "feature list-hooks",
		"config set-var", "config unset-var", "config list-vars", "daemon poll"} {
		if completionNodeFor(path) == nil {
			t.Errorf("completionSpec missing new node %q", path)
		}
	}
	if n := completionNodeFor(""); n == nil {
		t.Fatal("completionSpec missing root node")
	}
}

func decodeSkillsList(t *testing.T, stdout string) []builtinSkillSummary {
	t.Helper()
	env := decodeJSONEnvelope(t, stdout)
	var data skillsListData
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode skills data: %v", err)
	}
	return data.Skills
}

func TestSkillsListNoContent(t *testing.T) {
	code, stdout, stderr := runCapture("skills", "list", "--json")
	if code != 0 {
		t.Fatalf("skills list --json exit=%d stderr=%q", code, stderr)
	}
	skills := decodeSkillsList(t, stdout)
	if len(skills) != 2 {
		t.Fatalf("skills = %v, want the 2 built-ins", skills)
	}
	if skills[0].Name != "pr-manager" || skills[1].Name != "stacked-pr-review" {
		t.Errorf("skill names = %q, %q", skills[0].Name, skills[1].Name)
	}
	for _, s := range skills {
		if s.Description == "" {
			t.Errorf("skill %q has empty description", s.Name)
		}
	}
	// Token-efficient: list/search carry no content.
	if strings.Contains(stdout, `"content"`) || strings.Contains(stdout, "# Using pr-manager safely") || strings.Contains(stdout, "Hard safety rules") {
		t.Errorf("skills list leaked content:\n%s", stdout)
	}
	code, stdout, _ = runCapture("skills", "list")
	if code != 0 || !strings.Contains(stdout, "pr-manager") || !strings.Contains(stdout, "stacked-pr-review") {
		t.Errorf("skills list text exit=%d stdout=%q", code, stdout)
	}
}

func TestSkillsSearch(t *testing.T) {
	// No keywords: usage error exit 2.
	if code, _, stderr := runCapture("skills", "search"); code != 2 || !strings.Contains(stderr, "--help") {
		t.Errorf("search no-keywords exit=%d stderr=%q, want 2", code, stderr)
	}
	// Zero hits: empty list, exit 0.
	code, stdout, _ := runCapture("skills", "search", "zzqqx-nothing", "--json")
	if code != 0 {
		t.Fatalf("search zero-hits exit=%d, want 0", code)
	}
	if skills := decodeSkillsList(t, stdout); len(skills) != 0 {
		t.Errorf("search zero-hits skills = %v, want empty", skills)
	}
	// Case-insensitive, ALL keywords must match.
	code, stdout, _ = runCapture("skills", "search", "CODEOWNERS", "--json")
	if code != 0 {
		t.Fatalf("search CODEOWNERS exit=%d", code)
	}
	skills := decodeSkillsList(t, stdout)
	if len(skills) != 1 || skills[0].Name != "stacked-pr-review" {
		t.Errorf("search CODEOWNERS = %v, want [stacked-pr-review]", skills)
	}
	code, stdout, _ = runCapture("skills", "search", "lowest", "first", "--json")
	skills = decodeSkillsList(t, stdout)
	if len(skills) != 1 || skills[0].Name != "stacked-pr-review" {
		t.Errorf("search lowest first = %v, want [stacked-pr-review]", skills)
	}
	// One non-matching keyword kills the hit (ALL semantics).
	code, stdout, _ = runCapture("skills", "search", "lowest", "zzqqx", "--json")
	if code != 0 {
		t.Fatalf("search lowest zzqqx exit=%d, want 0 (empty)", code)
	}
	if skills := decodeSkillsList(t, stdout); len(skills) != 0 {
		t.Errorf("search lowest zzqqx = %v, want empty", skills)
	}
	// --help documents the zero-hits behaviour.
	if code, stdout, _ := runCapture("skills", "search", "--help"); code != 0 || !strings.Contains(stdout, "exits 0") {
		t.Errorf("search --help exit=%d stdout=%q, want zero-hits documented", code, stdout)
	}
}

func TestSkillsRead(t *testing.T) {
	skill, ok := findBuiltinSkill("pr-manager")
	if !ok {
		t.Fatal("built-in pr-manager skill missing")
	}
	if skill.Title == "" || skill.Description == "" || skill.Content == "" {
		t.Fatalf("pr-manager skill metadata incomplete: %+v", skill)
	}
	// Both skills state the hard safety rules in substance.
	for _, name := range []string{"pr-manager", "stacked-pr-review"} {
		s, found := findBuiltinSkill(name)
		if !found {
			t.Fatalf("built-in skill %q missing", name)
		}
		for _, phrase := range []string{
			"Never run github-write commands",
			"`hooks test --execute`",
			"unless the owner explicitly asked",
			"that specific action on that specific PR",
			"in the current conversation",
			"`--yes` and `--override-stack` only on explicit owner confirmation",
			"Explore/read freely, ask before outside changes",
		} {
			if !strings.Contains(s.Content, phrase) {
				t.Errorf("skill %q missing safety phrase %q", name, phrase)
			}
		}
	}
	// Text read is the markdown body exactly.
	code, stdout, stderr := runCapture("skills", "read", "pr-manager")
	if code != 0 {
		t.Fatalf("skills read exit=%d stderr=%q", code, stderr)
	}
	if stdout != skill.Content {
		t.Errorf("skills read text != embedded content (%d bytes vs %d)", len(stdout), len(skill.Content))
	}
	// JSON read carries name/title/description/content.
	code, stdout, _ = runCapture("skills", "read", "stacked-pr-review", "--json")
	if code != 0 {
		t.Fatalf("skills read --json exit=%d, want 0", code)
	}
	env := decodeJSONEnvelope(t, stdout)
	var data skillReadData
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode read data: %v", err)
	}
	want, _ := findBuiltinSkill("stacked-pr-review")
	if data.Name != want.Name || data.Title != want.Title || data.Description != want.Description || data.Content != want.Content {
		t.Errorf("read --json = %+v, want embedded skill", data)
	}
	// Unknown skill: usage_error exit 2, hint naming `skills list`.
	code, _, stderr = runCapture("skills", "read", "nosuch")
	if code != 2 || !strings.Contains(stderr, "skills list") {
		t.Errorf("unknown skill exit=%d stderr=%q, want 2 hinting skills list", code, stderr)
	}
	code, stdout, stderr = runCapture("skills", "read", "nosuch", "--json")
	if code != 2 {
		t.Fatalf("unknown skill --json exit=%d, want 2", code)
	}
	env = decodeJSONEnvelope(t, stderr)
	if env.Error.Code != "usage_error" || !strings.Contains(env.Error.Hint, "skills list") {
		t.Errorf("unknown skill error = %+v, want usage_error hinting skills list", env.Error)
	}
	_ = stdout
}

func TestSkillsAdd(t *testing.T) {
	root := filepath.Join(t.TempDir(), "skillsroot")
	skill, _ := findBuiltinSkill("pr-manager")
	code, stdout, stderr := runCapture("skills", "add", "pr-manager", "--dir", root, "--json")
	if code != 0 {
		t.Fatalf("skills add exit=%d stderr=%q", code, stderr)
	}
	env := decodeJSONEnvelope(t, stdout)
	var data skillAddData
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode add data: %v", err)
	}
	wantPath := filepath.Join(root, "pr-manager", "SKILL.md")
	if data.Name != "pr-manager" || data.Path != wantPath || data.Overwritten {
		t.Errorf("add data = %+v, want name=pr-manager path=%s overwritten=false", data, wantPath)
	}
	info, err := os.Stat(wantPath)
	if err != nil {
		t.Fatalf("skill file stat: %v", err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Errorf("skill file mode = %v, want 0644", info.Mode().Perm())
	}
	body, _ := os.ReadFile(wantPath)
	if string(body) != skill.Content {
		t.Errorf("skill file != embedded content")
	}
	// Re-add without --force: already_exists exit 1, file untouched.
	if err := os.WriteFile(wantPath, []byte("sentinel\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = runCapture("skills", "add", "pr-manager", "--dir", root, "--json")
	if code != 1 {
		t.Fatalf("re-add exit=%d, want 1; stderr=%q", code, stderr)
	}
	env = decodeJSONEnvelope(t, stderr)
	if env.Error.Code != "already_exists" || !strings.Contains(env.Error.Hint, "--force") {
		t.Errorf("re-add error = %+v, want already_exists hinting --force", env.Error)
	}
	body, _ = os.ReadFile(wantPath)
	if string(body) != "sentinel\n" {
		t.Errorf("rejected re-add modified the file: %q", body)
	}
	// With --force: overwritten=true, embedded content restored.
	code, stdout, stderr = runCapture("skills", "add", "pr-manager", "--dir", root, "--force", "--json")
	if code != 0 {
		t.Fatalf("add --force exit=%d stderr=%q", code, stderr)
	}
	env = decodeJSONEnvelope(t, stdout)
	data = skillAddData{}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("decode add --force data: %v", err)
	}
	if !data.Overwritten {
		t.Errorf("add --force overwritten=false, want true (%+v)", data)
	}
	body, _ = os.ReadFile(wantPath)
	if string(body) != skill.Content {
		t.Errorf("add --force file != embedded content")
	}
	// Unknown skill add hints `skills list`.
	if code, _, stderr := runCapture("skills", "add", "nosuch", "--dir", root); code != 2 || !strings.Contains(stderr, "skills list") {
		t.Errorf("add unknown exit=%d stderr=%q, want 2 hinting skills list", code, stderr)
	}
}

func TestSkillsAddDefaultRootClaude(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	code, stdout, stderr := runCapture("skills", "add", "stacked-pr-review", "--json")
	if code != 0 {
		t.Fatalf("add default (.claude) exit=%d stderr=%q", code, stderr)
	}
	env := decodeJSONEnvelope(t, stdout)
	var data skillAddData
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, ".claude", "skills", "stacked-pr-review", "SKILL.md")
	if data.Path != want {
		t.Errorf("default root path = %s, want %s", data.Path, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Errorf("expected skill at %s: %v", want, err)
	}
}

func TestSkillsAddDefaultRootAgents(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	code, stdout, stderr := runCapture("skills", "add", "pr-manager", "--json")
	if code != 0 {
		t.Fatalf("add default (.agents) exit=%d stderr=%q", code, stderr)
	}
	env := decodeJSONEnvelope(t, stdout)
	var data skillAddData
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, ".agents", "skills", "pr-manager", "SKILL.md")
	if data.Path != want {
		t.Errorf("default root path = %s, want %s", data.Path, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Errorf("expected skill at %s: %v", want, err)
	}
}

func TestAgentSetupCreateAppendUpdateUnchanged(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "AGENTS.md")

	// Dry-run on a missing file writes nothing.
	code, stdout, stderr := runCapture("agent", "setup", "--file", file, "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("dry-run exit=%d stderr=%q", code, stderr)
	}
	env := decodeJSONEnvelope(t, stdout)
	var data agentSetupData
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.Action != "create" || !data.DryRun || data.File != file {
		t.Errorf("dry-run data = %+v, want action=create dry_run=true file=%s", data, file)
	}
	if !strings.Contains(data.Block, agentSetupStartMarker) || !strings.Contains(data.Block, "## PR Manager (pr-manager CLI)") {
		t.Errorf("dry-run block missing markers/heading:\n%s", data.Block)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote the file (stat err=%v)", err)
	}
	// Text dry-run prints path + action + block, still writes nothing.
	code, stdout, _ = runCapture("agent", "setup", "--file", file, "--dry-run")
	if code != 0 || !strings.Contains(stdout, "create: "+file) || !strings.Contains(stdout, agentSetupStartMarker) {
		t.Errorf("text dry-run exit=%d stdout=%q", code, stdout)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("text dry-run wrote the file")
	}

	// Real create.
	code, stdout, stderr = runCapture("agent", "setup", "--file", file, "--json")
	if code != 0 {
		t.Fatalf("setup create exit=%d stderr=%q", code, stderr)
	}
	env = decodeJSONEnvelope(t, stdout)
	data = agentSetupData{}
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data.Action != "created" || data.DryRun || data.File != file {
		t.Errorf("create data = %+v, want created/false/%s", data, file)
	}
	body, _ := os.ReadFile(file)
	if string(body) != agentSetupBlockCore+"\n" {
		t.Errorf("created file != block:\n%s", body)
	}
	// Second run: unchanged, bytes identical.
	code, stdout, _ = runCapture("agent", "setup", "--file", file, "--json")
	if code != 0 {
		t.Fatalf("setup again exit=%d, want 0", code)
	}
	env = decodeJSONEnvelope(t, stdout)
	data = agentSetupData{}
	_ = json.Unmarshal(env.Data, &data)
	if data.Action != "unchanged" {
		t.Errorf("second setup action = %q, want unchanged", data.Action)
	}
	body2, _ := os.ReadFile(file)
	if string(body2) != string(body) {
		t.Errorf("unchanged run rewrote the file")
	}

	// Append to a file without a block: one blank line separator,
	// existing bytes preserved as prefix.
	appendFile := filepath.Join(dir, "NOTES.md")
	original := "# notes\n\nhello\n"
	if err := os.WriteFile(appendFile, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ = runCapture("agent", "setup", "--file", appendFile, "--json")
	if code != 0 {
		t.Fatalf("setup append exit=%d, want 0", code)
	}
	env = decodeJSONEnvelope(t, stdout)
	data = agentSetupData{}
	_ = json.Unmarshal(env.Data, &data)
	if data.Action != "appended" {
		t.Errorf("append action = %q, want appended", data.Action)
	}
	body, _ = os.ReadFile(appendFile)
	want := original + "\n" + agentSetupBlockCore + "\n"
	if string(body) != want {
		t.Errorf("appended file mismatch:\n--- got ---\n%s\n--- want ---\n%s", body, want)
	}
	// Append when the file has no trailing newline at all.
	bareFile := filepath.Join(dir, "BARE.md")
	if err := os.WriteFile(bareFile, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runCapture("agent", "setup", "--file", bareFile); code != 0 {
		t.Fatalf("setup bare append exit=%d, want 0", code)
	}
	body, _ = os.ReadFile(bareFile)
	if string(body) != "hello\n\n"+agentSetupBlockCore+"\n" {
		t.Errorf("bare append mismatch:\n%s", body)
	}

	// Update: replace an existing (stale) block in place, rest preserved.
	updateFile := filepath.Join(dir, "CLAUDE.md")
	stale := "before\n\n" + agentSetupStartMarker + "\n\nOLD BLOCK\n\n" + agentSetupEndMarker + "\n\nafter\n"
	if err := os.WriteFile(updateFile, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	// Dry-run reports update and changes nothing.
	code, stdout, _ = runCapture("agent", "setup", "--file", updateFile, "--dry-run", "--json")
	env = decodeJSONEnvelope(t, stdout)
	data = agentSetupData{}
	_ = json.Unmarshal(env.Data, &data)
	if data.Action != "update" {
		t.Errorf("dry-run update action = %q, want update", data.Action)
	}
	body, _ = os.ReadFile(updateFile)
	if string(body) != stale {
		t.Errorf("dry-run update modified the file")
	}
	code, stdout, _ = runCapture("agent", "setup", "--file", updateFile, "--json")
	env = decodeJSONEnvelope(t, stdout)
	data = agentSetupData{}
	_ = json.Unmarshal(env.Data, &data)
	if data.Action != "updated" {
		t.Errorf("update action = %q, want updated", data.Action)
	}
	body, _ = os.ReadFile(updateFile)
	want = "before\n\n" + agentSetupBlockCore + "\n\nafter\n"
	if string(body) != want {
		t.Errorf("updated file mismatch:\n--- got ---\n%s\n--- want ---\n%s", body, want)
	}
}

func TestAgentSetupMalformedMarkers(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"start without end": "x\n" + agentSetupStartMarker + "\nfoo\n",
		"end before start":  "x\n" + agentSetupEndMarker + "\nfoo\n" + agentSetupStartMarker + "\n",
		"end alone":         "x\n" + agentSetupEndMarker + "\n",
	}
	for name, content := range cases {
		file := filepath.Join(dir, strings.ReplaceAll(name, " ", "_")+".md")
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runCapture("agent", "setup", "--file", file, "--json")
		if code == 0 {
			t.Errorf("%s: exit=0, want error", name)
		}
		if !strings.Contains(stderr, "pr-manager:agent-setup") {
			t.Errorf("%s: stderr=%q, want a marker hint", name, stderr)
		}
		body, _ := os.ReadFile(file)
		if string(body) != content {
			t.Errorf("%s: malformed run modified the file", name)
		}
		// Dry-run must also refuse and write nothing.
		if code, _, _ := runCapture("agent", "setup", "--file", file, "--dry-run"); code == 0 {
			t.Errorf("%s: dry-run exit=0, want error", name)
		}
	}
}

func TestAgentSetupDefaultsAndRelativeFile(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	// Default target is ./AGENTS.md in the cwd.
	code, stdout, stderr := runCapture("agent", "setup", "--json")
	if code != 0 {
		t.Fatalf("default setup exit=%d stderr=%q", code, stderr)
	}
	env := decodeJSONEnvelope(t, stdout)
	var data agentSetupData
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "AGENTS.md")
	if data.File != want || data.Action != "created" {
		t.Errorf("default setup data = %+v, want file=%s created", data, want)
	}
	// --file may be relative (cwd-relative): CLAUDE.md via --file.
	code, stdout, _ = runCapture("agent", "setup", "--file", "CLAUDE.md", "--json")
	if code != 0 {
		t.Fatalf("relative --file setup exit=%d, want 0", code)
	}
	env = decodeJSONEnvelope(t, stdout)
	data = agentSetupData{}
	_ = json.Unmarshal(env.Data, &data)
	if data.File != filepath.Join(dir, "CLAUDE.md") {
		t.Errorf("relative --file resolved to %s, want %s", data.File, filepath.Join(dir, "CLAUDE.md"))
	}
	if _, err := os.Stat(filepath.Join(dir, "CLAUDE.md")); err != nil {
		t.Errorf("CLAUDE.md not created via --file: %v", err)
	}
	// Block is short (hog-style, under ~20 lines).
	if n := strings.Count(agentSetupBlockCore, "\n") + 1; n > 20 {
		t.Errorf("agent-setup block is %d lines, want <= 20", n)
	}
	for _, want := range []string{
		"## PR Manager (pr-manager CLI)",
		"pr-manager commands --json",
		"pr-manager skills read pr-manager",
		"--require-fresh",
		"exit 5 as stale",
		"NEVER run `pr-manager pr approve`",
		"`hooks test --execute`",
		"without the owner explicitly asking for that action on that PR",
		"`add-hook`/`add-schedule`/`add-schedule-action`",
		"(including `--notify-*` forms) plant daemon-executed actions",
		"notify-only adds are NOT exempt",
		"`set-var`/`unset-var`",
	} {
		if !strings.Contains(agentSetupBlockCore, want) {
			t.Errorf("agent-setup block missing %q", want)
		}
	}
}

func TestErrorHintsConfirmationAndUnknown(t *testing.T) {
	// Unknown top-level command hints --help (exit 2 unchanged).
	code, _, stderr := runCapture("frobnicate")
	if code != 2 || !strings.Contains(stderr, "pr-manager --help") {
		t.Errorf("unknown command exit=%d stderr=%q, want 2 hinting --help", code, stderr)
	}
	// confirmation_required (exit 4) hints the concrete --yes flag.
	// pr untrack without --yes fails in core before any mutation and
	// never calls gh; JSON mode carries the hint in the envelope.
	dir := t.TempDir()
	writeCLIFixture(t, dir, freshGeneratedAt, "")
	code, _, stderr = runCapture(argsFor(dir, "--json", "pr", "untrack", "delightiq/diq-backend#7002")...)
	if code != 4 {
		t.Fatalf("untrack unconfirmed exit=%d, want 4; stderr=%q", code, stderr)
	}
	env := decodeJSONEnvelope(t, stderr)
	if env.Error.Code != "confirmation_required" {
		t.Fatalf("untrack error code=%q, want confirmation_required (%+v)", env.Error.Code, env.Error)
	}
	if !strings.Contains(env.Error.Hint, "--yes") {
		t.Errorf("confirmation_required hint=%q, want it to name --yes", env.Error.Hint)
	}
	// Text mode mirrors the hint.
	_, _, stderr = runCapture(argsFor(dir, "pr", "untrack", "delightiq/diq-backend#7002")...)
	if !strings.Contains(stderr, "hint:") || !strings.Contains(stderr, "--yes") {
		t.Errorf("confirmation_required text stderr=%q, want a --yes hint", stderr)
	}
}
