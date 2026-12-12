package config

import (
	"strings"
	"testing"
)

func TestScanCommandValid(t *testing.T) {
	valid := []string{
		`terminal-notifier -open {{pr_url}}`,
		`echo --flag={{title}}`,
		`{{config_dir}}/notify.sh {{event}} {{pr_number}}`,
		`echo {{ title }}`, // surrounding spaces in the token are tolerated
		`echo "$PR_MANAGER_TITLE"`,
		`echo $PR_MANAGER_TITLE`,
		`echo "$PR_MANAGER_PR_URL waiting on $PR_MANAGER_REVIEWERS"`,
		`echo ${PR_MANAGER_TITLE}`,
		`echo "$HOME and $$ and $1"`,      // non-PR_MANAGER_ shell constructs are not policed
		`echo "a\"b" {{title}}`,           // escaped quote does not open a quoted span
		`echo 'it'\''s' {{title}}`,        // escaped single quote in unquoted state, then a bare token
		`echo '$PR_MANAGER_NOT_EXPANDED'`, // single-quoted env text is a literal, not an expansion
		`echo {{vars.repo_path}}/build`,   // vars placeholder, bare
		`echo {{ vars.repo-path }}`,       // vars key with dash, spaces tolerated
		`echo {{vars.anything_at_all}}`,   // known-key check is NOT a scan-time rejection (A5)
		`echo "$PR_MANAGER_VAR_REPO_PATH"`,
		`echo $PR_MANAGER_VAR_X`,
		`echo ${PR_MANAGER_VAR_X}`,
		`echo "${PR_MANAGER_VAR_ANYTHING}"`, // any valid var env key accepted at scan time
		`echo '$PR_MANAGER_VAR_X'`,          // single-quoted env ref: literal, ignored not rejected
		`echo plain text with no tokens`,
	}
	for _, cmd := range valid {
		if problems := ScanCommand(cmd); len(problems) != 0 {
			t.Errorf("ScanCommand(%q) = %v, want no problems", cmd, problems)
		}
	}
}

func TestScanCommandRejectsQuotedPlaceholders(t *testing.T) {
	invalid := []string{
		`echo '{{title}}'`,
		`echo "{{title}}"`,
		`echo "Hello {{title}}"`,
		`echo 'branch: {{title}}'`,
		`echo "PR {{pr_url}} opened"`,
		`echo --title="{{title}}"`,
		`echo 'a'\''{{title}}'`,       // placeholder lands inside a reopened single-quoted span
		`echo "a\" {{title}}"`,        // escaped quote does not close the double-quoted span
		`echo x' $(echo {{title}}) '`, // inside quotes even within $()
		`echo '{{vars.x}}'`,           // quoted vars placeholder rejected like fixed ones
		`echo "{{vars.x}}"`,
		`echo "path: {{vars.repo_path}}/build"`,
	}
	for _, cmd := range invalid {
		problems := ScanCommand(cmd)
		if len(problems) == 0 {
			t.Errorf("ScanCommand(%q) accepted, want quoted-placeholder rejection", cmd)
			continue
		}
		found := false
		for _, p := range problems {
			if strings.Contains(p.Message, "must not be quoted") {
				found = true
			}
			// The problem names the offending command (Go-quoted, so
			// embedded double quotes appear escaped).
			if !strings.Contains(p.Message, "in command") || !strings.Contains(p.Message, "{{") {
				t.Errorf("problem %q does not name the offending command %q", p.Message, cmd)
			}
		}
		if !found {
			t.Errorf("ScanCommand(%q) = %v, want a must-not-be-quoted problem", cmd, problems)
		}
	}
}

func TestScanCommandRejectsUnknownAndUnterminated(t *testing.T) {
	cases := []struct {
		cmd     string
		wantSub string
	}{
		{`echo {{bogus}}`, "unknown placeholder {{bogus}}"},
		{`echo {{PR_MANAGER_TITLE}}`, "unknown placeholder"},
		{`echo {{}}`, "empty placeholder"},
		{`echo {{title}`, "unterminated placeholder"},
		{`echo {{title`, "unterminated placeholder"},
		{`echo $PR_MANAGER_TITEL`, "unknown environment variable $PR_MANAGER_TITEL"},
		{`echo "$PR_MANAGER_TITEL"`, "unknown environment variable $PR_MANAGER_TITEL"},
		{`echo ${PR_MANAGER_NOPE}`, "unknown environment variable $PR_MANAGER_NOPE"},
		{`echo "unterminated`, "unterminated double quote"},
		{`echo 'unterminated`, "unterminated single quote"},
		{`echo {{vars.}}`, "invalid vars placeholder {{vars.}}"},
		{`echo {{vars.a b}}`, "invalid vars placeholder"},
		{`echo {{vars.a.b}}`, "invalid vars placeholder"},
		{`echo {{vars}}`, "unknown placeholder {{vars}}"},
		{`echo $PR_MANAGER_VAR_`, "invalid environment variable $PR_MANAGER_VAR_"},
		{`echo ${PR_MANAGER_VAR_}`, "invalid environment variable $PR_MANAGER_VAR_"},
		{`echo ${PR_MANAGER_VAR_x}`, "invalid environment variable $PR_MANAGER_VAR_x"},
		{`echo $PR_MANAGER_VAR`, "unknown environment variable $PR_MANAGER_VAR"},
	}
	for _, tc := range cases {
		problems := ScanCommand(tc.cmd)
		if len(problems) == 0 {
			t.Errorf("ScanCommand(%q) accepted, want problem containing %q", tc.cmd, tc.wantSub)
			continue
		}
		joined := ""
		for _, p := range problems {
			joined += p.Message + "\n"
		}
		if !strings.Contains(joined, tc.wantSub) {
			t.Errorf("ScanCommand(%q) problems = %q, want substring %q", tc.cmd, joined, tc.wantSub)
		}
	}
}

func TestReferencedVarsExtractionQuoteRules(t *testing.T) {
	// Placeholder refs count bare only; env refs count in expandable
	// context (unquoted/double-quoted) only — single-quoted and
	// backslash-escaped env refs are literal shell text.
	cases := []struct {
		cmd  string
		want []VarReference
	}{
		{`touch {{vars.repo_path}}/marker`, []VarReference{{Key: "repo_path", Token: "{{vars.repo_path}}"}}},
		{`echo {{title}} {{vars.x}}`, []VarReference{{Key: "x", Token: "{{vars.x}}"}}},
		{`echo "$PR_MANAGER_VAR_MISSING"`, []VarReference{{Key: "MISSING", Env: true, Token: "$PR_MANAGER_VAR_MISSING"}}},
		{`echo ${PR_MANAGER_VAR_X}`, []VarReference{{Key: "X", Env: true, Token: "${PR_MANAGER_VAR_X}"}}},
		{`echo '$PR_MANAGER_VAR_X'`, nil},
		{"echo '$PR_MANAGER_VAR_X' \"$PR_MANAGER_VAR_Y\"", []VarReference{{Key: "Y", Env: true, Token: "$PR_MANAGER_VAR_Y"}}},
		{`echo "{{vars.x}}"`, nil}, // quoted placeholder: not a bare reference
		{`echo \$PR_MANAGER_VAR_X`, nil},
		{`echo {{vars.a}} "$PR_MANAGER_VAR_B"`, []VarReference{
			{Key: "a", Token: "{{vars.a}}"},
			{Key: "B", Env: true, Token: "$PR_MANAGER_VAR_B"},
		}},
	}
	for _, tc := range cases {
		got := ReferencedVars(tc.cmd)
		for i := range got {
			got[i].Offset = 0
		}
		want := make([]VarReference, len(tc.want))
		copy(want, tc.want)
		for i := range want {
			want[i].Offset = 0
		}
		if len(got) != len(want) {
			t.Errorf("ReferencedVars(%q) = %+v, want %+v", tc.cmd, got, want)
			continue
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("ReferencedVars(%q)[%d] = %+v, want %+v", tc.cmd, i, got[i], want[i])
			}
		}
	}
}
