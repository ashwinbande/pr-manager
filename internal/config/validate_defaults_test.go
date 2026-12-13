package config

import (
	"strings"
	"testing"
)

// Issue #11: the defaults template bar is the strict live-global
// bar (SPEC section 8.6): PR-shape only, errors refuse the daemon.

func TestValidateDefaultsValid(t *testing.T) {
	content := `config_version: 1
repos:
  - name: delightiq/diq-backend
defaults:
  hooks:
    pr_merged:
      - notify: {body: "Merged {{pr_url}}"}
    review_approved:
      - command: "echo ok {{vars.repo_path}}"
  schedules:
    daily:
      cron: "0 9 * * 1-5"
      actions:
        - command: "echo nudge"
  vars:
    repo_path: /work/backend
`
	_, f, _ := writeAndLoad(t, content)
	res := Validate(f, false)
	if res.HasErrors() {
		t.Fatalf("valid defaults produced errors: %v", res.Errors)
	}
	// The defaults hook references a defaults var: no unknown-var error/warning.
	if w := warningText(res); strings.Contains(w, "repo_path") {
		t.Errorf("warnings mention repo_path (defaults var must satisfy the > reference): %q", w)
	}
	// defaults keys are known schema keys (no unknown-key warnings).
	if len(res.UnknownKeys) != 0 {
		t.Errorf("UnknownKeys = %v, want none for a well-shaped defaults block", res.UnknownKeys)
	}
}

func TestValidateDefaultsRejectsFeatureEventModeAndScheduleDue(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{
			name: "feature event",
			content: `config_version: 1
defaults:
  hooks:
    all_ci_passed:
      - command: "echo x"
`,
			want: "defaults.hooks.all_ci_passed",
		},
		{
			name: "schedule_due",
			content: `config_version: 1
defaults:
  hooks:
    schedule_due:
      - command: "echo x"
`,
			want: "schedule_due is not a hook-bindable",
		},
		{
			name: "unknown event",
			content: `config_version: 1
defaults:
  hooks:
    bogus_event:
      - command: "echo x"
`,
			want: "unknown hook event",
		},
		{
			name: "mode on hook",
			content: `config_version: 1
defaults:
  hooks:
    pr_merged:
      - command: "echo x"
        mode: feature
`,
			want: "mode is not allowed in defaults hooks",
		},
		{
			name: "mode on schedule",
			content: `config_version: 1
defaults:
  schedules:
    daily:
      cron: "0 9 * * *"
      mode: per_pr
      actions:
        - command: "echo x"
`,
			want: "mode is not allowed on defaults schedules",
		},
		{
			name: "mode in schedule action",
			content: `config_version: 1
defaults:
  schedules:
    daily:
      cron: "0 9 * * *"
      actions:
        - command: "echo x"
          mode: feature
`,
			want: "mode is not allowed inside defaults schedule actions",
		},
		{
			name: "bad cron",
			content: `config_version: 1
defaults:
  schedules:
    daily:
      cron: "not a cron"
      actions:
        - command: "echo x"
`,
			want: "invalid defaults schedule cron/timezone",
		},
		{
			name: "no actions",
			content: `config_version: 1
defaults:
  schedules:
    daily:
      cron: "0 9 * * *"
`,
			want: "needs an actions list",
		},
		{
			name: "timeout on notify",
			content: `config_version: 1
defaults:
  hooks:
    pr_merged:
      - notify: {body: "hi"}
        timeout_seconds: 5
`,
			want: "timeout_seconds is not allowed on notify actions",
		},
		{
			name: "env-colliding defaults vars",
			content: `config_version: 1
defaults:
  vars:
    a-b: "1"
    a_b: "2"
`,
			want: "collides",
		},
		{
			name: "absolute stamp snooze",
			content: `config_version: 1
defaults:
  stamps:
    snooze: 2026-12-13T09:00:00Z
`,
			want: "must be a relative duration",
		},
		{
			name: "bad stamp snooze",
			content: `config_version: 1
defaults:
  stamps:
    snooze: soon
`,
			want: "invalid defaults.stamps.snooze",
		},
		{
			name: "non-bool self_reviewed",
			content: `config_version: 1
defaults:
  stamps:
    self_reviewed: yes-please
`,
			want: "self_reviewed must be true or false",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, f, _ := writeAndLoad(t, tc.content)
			res := Validate(f, false)
			if !res.HasErrors() {
				t.Fatalf("validate passed, want error containing %q", tc.want)
			}
			if !strings.Contains(errorText(res), tc.want) {
				t.Errorf("errors = %q, want substring %q", errorText(res), tc.want)
			}
		})
	}
}

func TestValidateDefaultsStampWarnings(t *testing.T) {
	content := `config_version: 1
defaults:
  stamps:
    self_reviewed: true
    snooze: 24h
`
	_, f, _ := writeAndLoad(t, content)
	res := Validate(f, false)
	if res.HasErrors() {
		t.Fatalf("stamp warnings must not be errors: %v", res.Errors)
	}
	w := warningText(res)
	if !strings.Contains(w, "self_reviewed") || !strings.Contains(w, "reminder-eligible") {
		t.Errorf("self_reviewed stamp warning missing reminder effect: %q", w)
	}
	if !strings.Contains(w, "snooze") || !strings.Contains(w, "reminder_due") {
		t.Errorf("snooze stamp warning missing reminder effect: %q", w)
	}
}

func TestValidateDefaultsUnknownVarInTrackingAwareMode(t *testing.T) {
	content := `config_version: 1
defaults:
  hooks:
    pr_merged:
      - command: "echo {{vars.nowhere_var}}"
`
	_, f, _ := writeAndLoad(t, content)
	// Tracking-aware (config validate): a var defined nowhere is an error.
	res := ValidateAll(f, nil, false)
	if !res.HasErrors() || !strings.Contains(errorText(res), "nowhere_var") {
		t.Errorf("tracking-aware errors = %q, want nowhere_var named", errorText(res))
	}
}

func TestValidateDefaultsDuplicateScheduleActions(t *testing.T) {
	content := `config_version: 1
defaults:
  schedules:
    daily:
      cron: "0 9 * * *"
      actions:
        - command: "echo x"
        - command: "echo x"
`
	_, f, _ := writeAndLoad(t, content)
	res := Validate(f, false)
	if !res.HasErrors() || !strings.Contains(errorText(res), "duplicate action") {
		t.Errorf("errors = %q, want duplicate action named (bar parity with copy)", errorText(res))
	}
}
