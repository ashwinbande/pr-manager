package config

import (
	"strings"
	"testing"
)

// SPEC-ACTIONS T1: shared action validator + plain grammar + bars.

func TestScanPlainTextGrammar(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string // substring of first problem; "" = clean
	}{
		{"quoted double ok", `"{{pr_number}} approved"`, ""},
		{"quoted single ok", `'{{vars.x}}'`, ""},
		{"bare fixed ok", "n={{pr_number}}", ""},
		{"unknown fixed rejected", "{{bogus}}", "unknown placeholder"},
		{"env literal ok", "$PR_MANAGER_BOGUS and $PR_MANAGER_VAR_X", ""},
		{"unterminated", "{{pr_number", "unterminated placeholder"},
		{"empty token", "{{}}", "empty placeholder"},
		{"blank token", "{{ }}", "empty placeholder"},
		{"vars empty key", "{{vars.}}", "invalid vars placeholder"},
		{"vars dotted key", "{{vars.a.b}}", "invalid vars placeholder"},
		{"whitespace inside vars token", "{{ vars.x }}", ""},
		{"whitespace inside fixed token", "{{pr_number }}", ""},
		{"stray close and single brace literal", "a } b { c }} d", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			problems := ScanPlainText(tc.text)
			if tc.want == "" {
				if len(problems) != 0 {
					t.Fatalf("ScanPlainText(%q) = %v, want clean", tc.text, problems)
				}
				return
			}
			if len(problems) == 0 || !strings.Contains(problems[0].Message, tc.want) {
				t.Fatalf("ScanPlainText(%q) = %v, want substring %q", tc.text, problems, tc.want)
			}
		})
	}
	// Backslash is a literal char: a {{ after \ still opens a token.
	refs := PlainReferencedVars(`\{{vars.x}}`)
	if len(refs) != 1 || refs[0].Key != "x" {
		t.Fatalf("PlainReferencedVars(backslash token) = %+v, want one ref x", refs)
	}
	if problems := ScanPlainText(`\{{vars.x}}`); len(problems) != 0 {
		t.Fatalf("ScanPlainText(backslash token) = %v, want clean (token still opens)", problems)
	}
	// $PR_MANAGER_VAR_* is literal in notify: never a var reference.
	if refs := PlainReferencedVars("$PR_MANAGER_VAR_X {{vars.y}}"); len(refs) != 1 || refs[0].Key != "y" {
		t.Fatalf("PlainReferencedVars(env literal) = %+v, want only y", refs)
	}
}

const actionsCleanConfig = "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\nvars:\n  known: G\n"

func TestGlobalHookKindMatrix(t *testing.T) {
	cases := []struct {
		name    string
		item    string
		wantErr string // substring in Errors; "" = clean
	}{
		{"command only", "- command: 'echo ok'\n", ""},
		{"notify only", "- notify: {body: 'hi {{vars.known}}'}\n", ""},
		{"both", "- command: 'echo ok'\n  notify: {body: 'hi'}\n", "not both"},
		{"neither", "- timeout_seconds: 10\n", "must have command or notify"},
		{"timeout on notify", "- notify: {body: 'hi'}\n  timeout_seconds: 5\n", "timeout_seconds is not allowed on notify actions"},
		{"zero timeout on command", "- command: 'echo ok'\n  timeout_seconds: 0\n", "positive integer"},
		{"body blank after trim", "- notify: {body: '   '}\n", "notify body must not be empty"},
		{"body missing", "- notify: {title: 't'}\n", "notify body is required"},
		{"title blank trim = absent", "- notify: {title: '   ', body: 'hi'}\n", ""},
		{"quoted placeholder in notify ok", "- notify: {body: '\"{{pr_number}}\"'}\n", ""},
		{"unknown placeholder in notify", "- notify: {body: '{{bogus}}'}\n", "unknown placeholder"},
		{"unknown placeholder in title", "- notify: {title: '{{bogus}}', body: 'hi'}\n", "unknown placeholder"},
		{"scalar notify", "- notify: 'oops'\n", "notify must be a mapping"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item := "    " + strings.ReplaceAll(strings.TrimRight(tc.item, "\n"), "\n", "\n    ")
			cfgFile, _ := loadPair(t, actionsCleanConfig+"hooks:\n  ci_failed:\n"+item+"\n", "")
			r := Validate(cfgFile, false)
			if tc.wantErr == "" {
				if r.HasErrors() {
					t.Fatalf("errors = %q, want clean", errorText(r))
				}
				return
			}
			if !r.HasErrors() || !strings.Contains(errorText(r), tc.wantErr) {
				t.Fatalf("errors = %q, want substring %q", errorText(r), tc.wantErr)
			}
		})
	}
}

func TestGlobalNotifyVarBars(t *testing.T) {
	cfg := actionsCleanConfig + "hooks:\n  ci_failed:\n    - notify: {body: 'hi {{vars.missing}}'}\n"
	emptyTracking := "tracking_version: 1\nfeatures:\n  - name: F\n"

	// Config-only: warning, never an error (may be defined in tracking).
	cfgFile, _ := loadPair(t, cfg, "")
	r := Validate(cfgFile, false)
	if r.HasErrors() {
		t.Fatalf("config-only errors = %v, want warning only", r.Errors)
	}
	if !strings.Contains(warningText(r), `"missing"`) || !strings.Contains(warningText(r), "not in global vars") {
		t.Fatalf("config-only warnings = %q, want missing-var warning", warningText(r))
	}

	// Tracking-aware, defined nowhere: load-bar error class.
	cfgFile, trFile := loadPair(t, cfg, emptyTracking)
	r = ValidateAll(cfgFile, trFile, false)
	if !r.HasErrors() || !strings.Contains(errorText(r), "hooks.ci_failed[0].notify.body") ||
		!strings.Contains(errorText(r), "defined in neither global vars nor any tracking entry") {
		t.Fatalf("defined-nowhere errors = %q, want notify.body defined-nowhere error", errorText(r))
	}
}

func TestGlobalUnknownKeyInsideNotify(t *testing.T) {
	cfg := actionsCleanConfig + "hooks:\n  ci_failed:\n    - notify: {body: 'hi', bogus: 1}\n"
	cfgFile, _ := loadPair(t, cfg, "")
	// File bar: warning by default, error under --strict.
	r := Validate(cfgFile, false)
	if r.HasErrors() || !strings.Contains(warningText(r), "hooks.ci_failed[0].notify.bogus") {
		t.Fatalf("non-strict warnings = %q errors=%q, want unknown-key warning", warningText(r), errorText(r))
	}
	cfgFile, _ = loadPair(t, cfg, "")
	r = Validate(cfgFile, true)
	if !r.HasErrors() || !strings.Contains(errorText(r), "hooks.ci_failed[0].notify.bogus") {
		t.Fatalf("strict errors = %q, want unknown-key error", errorText(r))
	}
}

// actionsTracking wraps hook/schedule YAML into one feature entry.
func actionsTracking(featureBlock string) string {
	return "tracking_version: 1\nfeatures:\n  - name: F\n" + featureBlock + "    prs:\n      - url: https://github.com/delightiq/diq-backend/pull/7002\n        stack: 1\n"
}

func TestEntryHookKindMatrixAndNotifyVarBar(t *testing.T) {
	cases := []struct {
		name      string
		item      string
		wantIssue string // substring in TrackingIssues; "" = none expected
		wantWarn  string // substring in TrackingWarnings
	}{
		{"notify only clean", "- notify: {body: 'hi'}\n", "", ""},
		{"both", "- command: 'echo ok'\n  notify: {body: 'hi'}\n", "not both", ""},
		{"neither", "- timeout_seconds: 10\n", "must have command or notify", ""},
		{"timeout on notify", "- notify: {body: 'hi'}\n  timeout_seconds: 5\n", "timeout_seconds is not allowed on notify actions", ""},
		{"unknown key inside notify", "- notify: {body: 'hi', bogus: 1}\n", "notify.bogus", ""},
		{"unknown var warns", "- notify: {body: 'hi {{vars.missing}}'}\n", "", `"missing"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			item := "        " + strings.ReplaceAll(strings.TrimRight(tc.item, "\n"), "\n", "\n        ")
			tracking := actionsTracking("    hooks:\n      ci_failed:\n" + item + "\n")
			cfgFile, trFile := loadPair(t, actionsCleanConfig, tracking)
			r := ValidateAll(cfgFile, trFile, false)
			if tc.wantIssue != "" && !strings.Contains(issuesText(r.TrackingIssues), tc.wantIssue) {
				t.Fatalf("tracking issues = %q, want substring %q", issuesText(r.TrackingIssues), tc.wantIssue)
			}
			if tc.wantIssue == "" && len(r.TrackingIssues) != 0 {
				t.Fatalf("tracking issues = %q, want none", issuesText(r.TrackingIssues))
			}
			if tc.wantWarn != "" {
				if !strings.Contains(issuesText(r.TrackingWarnings), tc.wantWarn) ||
					!strings.Contains(issuesText(r.TrackingWarnings), "the action will be skipped") {
					t.Fatalf("tracking warnings = %q, want unknown-var warning", issuesText(r.TrackingWarnings))
				}
			} else if len(r.TrackingWarnings) != 0 {
				t.Fatalf("tracking warnings = %q, want none", issuesText(r.TrackingWarnings))
			}
		})
	}
}

func TestScheduleActionsValidation(t *testing.T) {
	cases := []struct {
		name      string
		schedules string
		wantIssue string
	}{
		{"command action clean", "    schedules:\n      daily:\n        cron: \"0 9 * * *\"\n        actions:\n          - command: 'echo ok'\n", ""},
		{"notify action clean", "    schedules:\n      daily:\n        cron: \"0 9 * * *\"\n        actions:\n          - notify: {body: 'hi'}\n", ""},
		{"missing actions", "    schedules:\n      daily:\n        cron: \"0 9 * * *\"\n", "must have at least one action"},
		{"empty actions", "    schedules:\n      daily:\n        cron: \"0 9 * * *\"\n        actions: []\n", "must have at least one action"},
		{"actions not a list", "    schedules:\n      daily:\n        cron: \"0 9 * * *\"\n        actions: 'echo ok'\n", "must be a list of actions"},
		{"both kinds", "    schedules:\n      daily:\n        cron: \"0 9 * * *\"\n        actions:\n          - command: 'echo ok'\n            notify: {body: 'hi'}\n", "not both"},
		{"neither kind", "    schedules:\n      daily:\n        cron: \"0 9 * * *\"\n        actions:\n          - timeout_seconds: 5\n", "must have command or notify"},
		{"timeout on notify", "    schedules:\n      daily:\n        cron: \"0 9 * * *\"\n        actions:\n          - notify: {body: 'hi'}\n            timeout_seconds: 5\n", "timeout_seconds is not allowed on notify actions"},
		{"old schedule shape", "    schedules:\n      daily:\n        cron: \"0 9 * * *\"\n        command: 'echo old'\n        timeout_seconds: 5\n", "unknown key \"command\""},
		{"mode inside action not re-reported", "    schedules:\n      daily:\n        cron: \"0 9 * * *\"\n        actions:\n          - command: 'echo ok'\n            mode: per_pr\n", "unknown key \"mode\""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgFile, trFile := loadPair(t, actionsCleanConfig, actionsTracking(tc.schedules))
			r := ValidateAll(cfgFile, trFile, false)
			issues := issuesText(r.TrackingIssues)
			if tc.wantIssue == "" {
				if len(r.TrackingIssues) != 0 {
					t.Fatalf("tracking issues = %q, want none", issues)
				}
				return
			}
			if !strings.Contains(issues, tc.wantIssue) {
				t.Fatalf("tracking issues = %q, want substring %q", issues, tc.wantIssue)
			}
			if tc.name == "mode inside action not re-reported" {
				// Schema walk reports it once; the action validator
				// must not add a second mode finding.
				if n := strings.Count(issues, `"mode"`); n != 1 {
					t.Fatalf("mode mentions = %d, want exactly 1 (schema walk only): %q", n, issues)
				}
			}
			if tc.name == "old schedule shape" {
				if !strings.Contains(issues, "unknown key \"timeout_seconds\"") {
					t.Fatalf("old-shape issues = %q, want timeout_seconds unknown too", issues)
				}
				if !strings.Contains(issues, "must have at least one action") {
					t.Fatalf("old-shape issues = %q, want missing-actions issue", issues)
				}
			}
		})
	}
}

func TestScheduleNotifyVarBarsByMode(t *testing.T) {
	// Feature mode:feature effective set is G+F: a PR-only var warns.
	featureSchedule := "    schedules:\n      daily:\n        cron: \"0 9 * * *\"\n        actions:\n          - notify: {body: 'hi {{vars.pronly}}'}\n"
	tracking := "tracking_version: 1\nfeatures:\n  - name: F\n" + featureSchedule +
		"    prs:\n      - url: https://github.com/delightiq/diq-backend/pull/7002\n        stack: 1\n        vars:\n          pronly: P\n"
	cfgFile, trFile := loadPair(t, actionsCleanConfig, tracking)
	r := ValidateAll(cfgFile, trFile, false)
	if !strings.Contains(issuesText(r.TrackingWarnings), `"pronly"`) {
		t.Fatalf("mode:feature warnings = %q, want pronly unknown-var warning", issuesText(r.TrackingWarnings))
	}

	// Feature mode:per_pr effective set adds the feature's PR var keys.
	perPRSchedule := "    schedules:\n      daily:\n        cron: \"0 9 * * *\"\n        mode: per_pr\n        actions:\n          - notify: {body: 'hi {{vars.pronly}}'}\n"
	tracking = "tracking_version: 1\nfeatures:\n  - name: F\n" + perPRSchedule +
		"    prs:\n      - url: https://github.com/delightiq/diq-backend/pull/7002\n        stack: 1\n        vars:\n          pronly: P\n"
	cfgFile, trFile = loadPair(t, actionsCleanConfig, tracking)
	r = ValidateAll(cfgFile, trFile, false)
	if strings.Contains(issuesText(r.TrackingWarnings), `"pronly"`) {
		t.Fatalf("mode:per_pr warnings = %q, want no pronly warning", issuesText(r.TrackingWarnings))
	}
	if len(r.TrackingIssues) != 0 {
		t.Fatalf("mode:per_pr tracking issues = %q, want none", issuesText(r.TrackingIssues))
	}

	// PR schedule effective set is G+F+P: the PR var is known.
	prTracking := "tracking_version: 1\nfeatures:\n  - name: F\n    prs:\n      - url: https://github.com/delightiq/diq-backend/pull/7002\n        stack: 1\n        vars:\n          pronly: P\n        schedules:\n          daily:\n            cron: \"0 9 * * *\"\n            actions:\n              - notify: {body: 'hi {{vars.pronly}}'}\n"
	cfgFile, trFile = loadPair(t, actionsCleanConfig, prTracking)
	r = ValidateAll(cfgFile, trFile, false)
	if len(r.TrackingIssues) != 0 || strings.Contains(issuesText(r.TrackingWarnings), `"pronly"`) {
		t.Fatalf("PR schedule issues=%q warnings=%q, want clean", issuesText(r.TrackingIssues), issuesText(r.TrackingWarnings))
	}
}
