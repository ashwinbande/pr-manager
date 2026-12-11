package config

import (
	"os"
	"strings"
	"testing"

	"pr-manager/internal/store"
)

func writeAndLoad(t *testing.T, content string) (*store.Store, *store.NodeFile, string) {
	t.Helper()
	s := newTestStore(t)
	if err := os.WriteFile(s.ConfigPath(), []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	f, err := s.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	return s, f, content
}

func errorText(r Result) string {
	var b strings.Builder
	for _, e := range r.Errors {
		b.WriteString(e.String() + "\n")
	}
	return b.String()
}

func warningText(r Result) string {
	var b strings.Builder
	for _, w := range r.Warnings {
		b.WriteString(w.String() + "\n")
	}
	return b.String()
}

// SPEC section 19 / todo Task 2: unknown keys warn by default (exit 0 in
// the CLI), and are hard errors under --strict.
func TestValidateUnknownKeysStrictVsDefault(t *testing.T) {
	content := `config_version: 1
poll_interval_second: 90
repos:
  - name: delightiq/diq-backend
`
	s, f, _ := writeAndLoad(t, content)

	def := Validate(f, false)
	if def.HasErrors() {
		t.Fatalf("default validate has errors: %v", def.Errors)
	}
	if len(def.UnknownKeys) != 1 || def.UnknownKeys[0].Path != "poll_interval_second" {
		t.Fatalf("default UnknownKeys = %+v", def.UnknownKeys)
	}
	if !strings.Contains(warningText(def), "unknown key") || !strings.Contains(warningText(def), "poll_interval_second") {
		t.Errorf("default warnings do not list the typo key: %q", warningText(def))
	}

	strict := Validate(f, true)
	if !strict.HasErrors() {
		t.Fatal("strict validate passed with an unknown key")
	}
	if !strings.Contains(errorText(strict), "poll_interval_second") {
		t.Errorf("strict errors = %q, want the typo key named", errorText(strict))
	}
	if len(strict.Warnings) != 0 {
		t.Errorf("strict warnings = %v, want unknown keys reported as errors only", strict.Warnings)
	}

	// Validation is read-only.
	got, err := os.ReadFile(s.ConfigPath())
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if string(got) != content {
		t.Errorf("validate modified the config file:\n%s", got)
	}
}

func configWithHookCommand(yamlCommandScalar string) string {
	return "config_version: 1\n" +
		"repos:\n" +
		"  - name: delightiq/diq-backend\n" +
		"hooks:\n" +
		"  ci_failed:\n" +
		"    - command: " + yamlCommandScalar + "\n"
}

// SPEC section 8.2 acceptance: quoted placeholders rejected, bare tokens
// and $PR_MANAGER_* env vars accepted.
func TestValidateHookPlaceholders(t *testing.T) {
	_, f, _ := writeAndLoad(t, configWithHookCommand(`'echo "Hello {{title}}"'`))
	r := Validate(f, false)
	if !r.HasErrors() {
		t.Fatal("quoted placeholder config validated clean")
	}
	text := errorText(r)
	if !strings.Contains(text, "hooks.ci_failed[0].command") {
		t.Errorf("errors do not path the command: %q", text)
	}
	if !strings.Contains(text, "must not be quoted") || !strings.Contains(text, "Hello {{title}}") {
		t.Errorf("errors do not name the offending command: %q", text)
	}

	_, f2, _ := writeAndLoad(t, configWithHookCommand(`'echo {{title}} "$PR_MANAGER_TITLE" -open {{pr_url}}'`))
	r2 := Validate(f2, true)
	if r2.HasErrors() || len(r2.Warnings) > 0 {
		t.Fatalf("bare placeholder + env var config should validate clean, got errors=%v warnings=%v", r2.Errors, r2.Warnings)
	}

	_, f3, _ := writeAndLoad(t, configWithHookCommand(`'echo {{bogus}}'`))
	r3 := Validate(f3, false)
	if !r3.HasErrors() || !strings.Contains(errorText(r3), "unknown placeholder {{bogus}}") {
		t.Fatalf("unknown placeholder: errors = %q", errorText(r3))
	}
}

func TestValidateReposGithubOnlyAndRequireCI(t *testing.T) {
	cases := []struct {
		name    string
		repo    string
		wantErr string // substring; "" means valid
	}{
		{"plain owner/repo", "delightiq/diq-backend", ""},
		{"gitlab URL", "https://gitlab.com/delightiq/diq-backend", "not supported"},
		{"github URL", "https://github.com/delightiq/diq-backend", "without scheme or host"},
		{"github.com host prefix", "github.com/delightiq/diq-backend", "without the github.com host"},
		{"three segments", "delightiq/diq-backend/extra", "must be <owner>/<repo>"},
		{"no slash", "diq-backend", "must be <owner>/<repo>"},
		{"empty segment", "/diq-backend", "letters, digits"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			content := "config_version: 1\nrepos:\n  - name: " + tc.repo + "\n"
			_, f, _ := writeAndLoad(t, content)
			r := Validate(f, false)
			if tc.wantErr == "" {
				if r.HasErrors() {
					t.Fatalf("repo %q should be valid, errors=%v", tc.repo, r.Errors)
				}
				return
			}
			if !r.HasErrors() || !strings.Contains(errorText(r), "repos[0].name") || !strings.Contains(errorText(r), tc.wantErr) {
				t.Fatalf("repo %q: errors=%q, want repos[0].name containing %q", tc.repo, errorText(r), tc.wantErr)
			}
		})
	}

	for _, bad := range []string{`"yes"`, "1", "maybe"} {
		content := "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\n    require_ci: " + bad + "\n"
		_, f, _ := writeAndLoad(t, content)
		r := Validate(f, false)
		if !r.HasErrors() || !strings.Contains(errorText(r), "repos[0].require_ci") {
			t.Errorf("require_ci: %s: errors=%q, want a require_ci shape error", bad, errorText(r))
		}
	}

	// Missing name.
	_, f, _ := writeAndLoad(t, "config_version: 1\nrepos:\n  - require_ci: true\n")
	r := Validate(f, false)
	if !r.HasErrors() || !strings.Contains(errorText(r), "missing its required name") {
		t.Errorf("missing repo name: errors=%q", errorText(r))
	}
}

func TestValidateHooksShapeAndEvents(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantErr string
	}{
		{
			"unknown event",
			"config_version: 1\nhooks:\n  bogus_event:\n    - command: 'echo hi'\n",
			"unknown hook event",
		},
		{
			"missing command",
			"config_version: 1\nhooks:\n  ci_failed:\n    - timeout_seconds: 10\n",
			"missing its required command",
		},
		{
			"empty command",
			"config_version: 1\nhooks:\n  ci_failed:\n    - command: ''\n",
			"must not be empty",
		},
		{
			"zero timeout",
			"config_version: 1\nhooks:\n  ci_failed:\n    - command: 'echo hi'\n      timeout_seconds: 0\n",
			"positive integer",
		},
		{
			"negative timeout",
			"config_version: 1\nhooks:\n  ci_failed:\n    - command: 'echo hi'\n      timeout_seconds: -5\n",
			"positive integer",
		},
		{
			"string timeout in defaults",
			"config_version: 1\nhook_defaults:\n  timeout_seconds: '30'\n",
			"positive integer",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, f, _ := writeAndLoad(t, tc.content)
			r := Validate(f, false)
			if !r.HasErrors() || !strings.Contains(errorText(r), tc.wantErr) {
				t.Fatalf("errors=%q, want substring %q", errorText(r), tc.wantErr)
			}
		})
	}
}

func TestValidateKeybindings(t *testing.T) {
	valid := "config_version: 1\nkeybindings:\n  G: 'echo {{pr_url}}'\n  g: 'echo lower'\n  F5: 'echo f5'\n  ctrl+X: 'echo ctrl'\n"
	_, f, _ := writeAndLoad(t, valid)
	if r := Validate(f, true); r.HasErrors() {
		t.Fatalf("valid keybindings rejected: %v", r.Errors)
	}

	cases := []struct {
		name    string
		content string
		wantErr string
	}{
		{
			"reserved j",
			"config_version: 1\nkeybindings:\n  j: 'echo hi'\n",
			"reserved",
		},
		{
			"reserved ctrl+s via capital",
			"config_version: 1\nkeybindings:\n  ctrl+S: 'echo hi'\n",
			"reserved",
		},
		{
			"invalid multi-char",
			"config_version: 1\nkeybindings:\n  ab: 'echo hi'\n",
			"invalid keybinding",
		},
		{
			"normalisation collision",
			"config_version: 1\nkeybindings:\n  F5: 'echo a'\n  f5: 'echo b'\n",
			"collides",
		},
		{
			"quoted placeholder in binding command",
			"config_version: 1\nkeybindings:\n  G: 'echo \"{{title}}\"'\n",
			"must not be quoted",
		},
		{
			"empty binding command",
			"config_version: 1\nkeybindings:\n  G: ''\n",
			"must not be empty",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, f, _ := writeAndLoad(t, tc.content)
			r := Validate(f, false)
			if !r.HasErrors() || !strings.Contains(errorText(r), tc.wantErr) {
				t.Fatalf("errors=%q, want substring %q", errorText(r), tc.wantErr)
			}
		})
	}
}

func TestValidateMergeMethodAndTypes(t *testing.T) {
	_, f, _ := writeAndLoad(t, "config_version: 1\nmerge:\n  method: fastforward\n")
	r := Validate(f, false)
	if !r.HasErrors() || !strings.Contains(errorText(r), "merge.method") {
		t.Fatalf("bad merge method: errors=%q", errorText(r))
	}

	_, f2, _ := writeAndLoad(t, "config_version: 1\npoll_interval_seconds: 'soon'\n")
	r2 := Validate(f2, false)
	if !r2.HasErrors() || !strings.Contains(errorText(r2), "cannot unmarshal") {
		t.Fatalf("wrong scalar type: errors=%q, want a decode error", errorText(r2))
	}
}
