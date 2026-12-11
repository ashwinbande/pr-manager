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
