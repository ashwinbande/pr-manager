package config

import (
	"os"
	"strings"
	"testing"

	"pr-manager/internal/store"
)

// Custom-action validation bars (issue #26, SPEC 8.8): global hard
// errors, tracking warn-first.

func TestValidateGlobalActionsHardErrors(t *testing.T) {
	cases := []struct {
		name    string
		content string
		wantErr string // substring; "" = clean
	}{
		{"valid", "config_version: 1\nactions:\n  - name: ping\n    on: pr\n    command: echo hi\n", ""},
		{"duplicate name", "config_version: 1\nactions:\n  - name: ping\n    on: pr\n    command: echo hi\n  - name: ping\n    on: pr\n    command: echo yo\n", "duplicate action name"},
		{"missing on", "config_version: 1\nactions:\n  - name: ping\n    command: echo hi\n", "on: is required"},
		{"bad on", "config_version: 1\nactions:\n  - name: ping\n    on: repo\n    command: echo hi\n", "invalid action on:"},
		{"bad name", "config_version: 1\nactions:\n  - name: 'bad name!'\n    on: pr\n    command: echo hi\n", "invalid action name"},
		{"both kinds", "config_version: 1\nactions:\n  - name: ping\n    on: pr\n    command: echo hi\n    notify:\n      body: hi\n", "either command or notify, not both"},
		{"notify timeout", "config_version: 1\nactions:\n  - name: ping\n    on: pr\n    timeout_seconds: 5\n    notify:\n      body: hi\n", "timeout_seconds is not allowed on notify"},
		{"bad confirm", "config_version: 1\nactions:\n  - name: ping\n    on: pr\n    confirm: maybe\n    command: echo hi\n", "confirm must be true or false"},
		{"quoted placeholder", "config_version: 1\nactions:\n  - name: ping\n    on: pr\n    command: echo '{{pr_url}}'\n", "quoted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, f, _ := writeAndLoad(t, tc.content)
			r := Validate(f, false)
			errs := errorText(r)
			if tc.wantErr == "" {
				if r.HasErrors() {
					t.Fatalf("errors = %s, want clean", errs)
				}
				return
			}
			if !r.HasErrors() || !strings.Contains(errs, tc.wantErr) {
				t.Fatalf("errors = %q, want substring %q", errs, tc.wantErr)
			}
		})
	}
}

func TestValidateTrackingActionsWarnFirst(t *testing.T) {
	tr := `tracking_version: 1
features:
  - name: Feat
    actions:
      - name: dup
        on: feature
        command: echo one
      - name: dup
        on: feature
        command: echo two
      - name: unreachable
        on: bogus
        command: echo three
    prs:
      - url: https://github.com/owner/my-app/pull/7002
        actions:
          - name: wronglevel
            on: feature
            command: echo nope
`
	s := newTestStore(t)
	if err := os.WriteFile(s.ConfigPath(), []byte("config_version: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgF, err := s.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.TrackingPath(), []byte(tr), 0o644); err != nil {
		t.Fatal(err)
	}
	trF, err := s.LoadTracking()
	if err != nil {
		t.Fatal(err)
	}
	r := ValidateAll(cfgF, trF, false)
	if r.HasErrors() {
		t.Fatalf("tracking action problems escaped warn-first into Errors: %s", errorText(r))
	}
	var b strings.Builder
	for _, i := range r.TrackingIssues {
		b.WriteString(i.String() + "\n")
	}
	for _, sub := range []string{"duplicate action name", "invalid action on:", "unreachable"} {
		if !strings.Contains(b.String(), sub) {
			t.Errorf("TrackingIssues missing %q:\n%s", sub, b.String())
		}
	}
}

var _ = store.ErrUnsupportedVersion
