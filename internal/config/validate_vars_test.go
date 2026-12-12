package config

import (
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

// A6 validation-bar tests (SPEC-HOOKS-V2 section 7): config bar =
// error exit 2 (daemon refuses); tracking bar = TrackingIssues
// (warn-first, exit 0 unless --strict at the CLI) and
// TrackingWarnings for warn-only classes.

func issuesText(issues []Issue) string {
	var b strings.Builder
	for _, i := range issues {
		b.WriteString(i.String() + "\n")
	}
	return b.String()
}

func loadPair(t *testing.T, cfgYAML, trackYAML string) (*store.NodeFile, *store.NodeFile) {
	t.Helper()
	s := newTestStore(t)
	if err := os.WriteFile(s.ConfigPath(), []byte(cfgYAML), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	cfgFile, err := s.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if trackYAML == "" {
		return cfgFile, nil
	}
	if err := os.WriteFile(s.TrackingPath(), []byte(trackYAML), 0o644); err != nil {
		t.Fatalf("write tracking: %v", err)
	}
	trFile, err := s.LoadTracking()
	if err != nil {
		t.Fatalf("LoadTracking: %v", err)
	}
	return cfgFile, trFile
}

const a6CleanConfig = "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\n"

func TestValidateGlobalVarsConfigBar(t *testing.T) {
	big := strings.Repeat("x", 130<<10)
	cases := []struct {
		name     string
		cfg      string
		wantErr  string // substring in Errors; "" = no errors
		wantWarn string // substring in Warnings
	}{
		{"bad var key charset", "config_version: 1\nvars:\n  \"bad key\": x\n", "invalid var key \"bad key\"", ""},
		{"env collision a-b vs a_b", "config_version: 1\nvars:\n  a-b: 1\n  a_b: 2\n", "collides", ""},
		{"oversize single var", "config_version: 1\nvars:\n  big: " + big + "\n", "cannot be rendered within the size cap", ""},
		{"oversize total", "config_version: 1\nvars:\n  a: " + strings.Repeat("x", 100<<10) + "\n  b: " + strings.Repeat("x", 100<<10) + "\n  c: " + strings.Repeat("x", 100<<10) + "\n", "256 KiB cap", ""},
		{"secret-looking key warns only", "config_version: 1\nvars:\n  api_token: abc\n", "", "looks secret-like"},
		{"environment PR_MANAGER_VAR_ warns", "config_version: 1\nenvironment:\n  PR_MANAGER_VAR_FOO: x\n  PATH: /bin\n", "", "PR_MANAGER_VAR_FOO"},
		{"clean vars", "config_version: 1\nvars:\n  repo_path: /work\n", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgFile, _ := loadPair(t, tc.cfg, "")
			r := Validate(cfgFile, false)
			if tc.wantErr != "" {
				if !r.HasErrors() || !strings.Contains(errorText(r), tc.wantErr) {
					t.Fatalf("errors = %q, want substring %q", errorText(r), tc.wantErr)
				}
			} else if r.HasErrors() {
				t.Fatalf("unexpected errors: %v", r.Errors)
			}
			if tc.wantWarn != "" && !strings.Contains(warningText(r), tc.wantWarn) {
				t.Fatalf("warnings = %q, want substring %q", warningText(r), tc.wantWarn)
			}
		})
	}
}

func TestValidateGlobalVarRefsDefinedNowhere(t *testing.T) {
	cfg := "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\nvars:\n  known: G\n" +
		"hooks:\n  ci_failed:\n    - command: 'echo {{vars.known}} {{vars.missing}}'\n"
	trackingDefines := "tracking_version: 1\nfeatures:\n  - name: Feature\n    prs:\n" +
		"      - url: https://github.com/delightiq/diq-backend/pull/7002\n        stack: 1\n" +
		"        vars:\n          missing: P\n"
	trackingEmpty := "tracking_version: 1\nfeatures:\n  - name: Feature\n"

	// Config-only (daemon bar): warning, never an error.
	cfgFile, _ := loadPair(t, cfg, "")
	r := Validate(cfgFile, false)
	if r.HasErrors() {
		t.Fatalf("config-only validate errors = %v, want warning only (tracking may define it)", r.Errors)
	}
	if !strings.Contains(warningText(r), `"missing"`) || !strings.Contains(warningText(r), "not in global vars") {
		t.Fatalf("config-only warnings = %q, want missing-var warning", warningText(r))
	}
	if strings.Contains(warningText(r), `"known"`) {
		t.Fatalf("warnings name the known var: %q", warningText(r))
	}

	// Tracking-aware with the var defined in an entry: clean.
	cfgFile, trFile := loadPair(t, cfg, trackingDefines)
	r = ValidateAll(cfgFile, trFile, false)
	if r.HasErrors() || strings.Contains(errorText(r)+warningText(r)+issuesText(r.TrackingIssues), "missing") {
		t.Fatalf("entry-defined var should validate clean, got errors=%v warnings=%v tracking=%v", r.Errors, r.Warnings, r.TrackingIssues)
	}

	// Defined nowhere: error (config validate with tracking loaded).
	cfgFile, trFile = loadPair(t, cfg, trackingEmpty)
	r = ValidateAll(cfgFile, trFile, false)
	if !r.HasErrors() || !strings.Contains(errorText(r), "defined in neither") {
		t.Fatalf("defined-nowhere errors = %q, want defined-nowhere error", errorText(r))
	}
	// Same with no tracking file at all.
	cfgFile, _ = loadPair(t, cfg, "")
	r = ValidateAll(cfgFile, nil, false)
	if !r.HasErrors() || !strings.Contains(errorText(r), "defined in neither") {
		t.Fatalf("nil-tracking errors = %q, want defined-nowhere error", errorText(r))
	}
}

func trackingWithFeaturePR(featureExtra, prExtra string) string {
	return "tracking_version: 1\nfeatures:\n  - name: Feature\n" + featureExtra +
		"    prs:\n      - url: https://github.com/delightiq/diq-backend/pull/7002\n        stack: 1\n" + prExtra
}

func TestValidateTrackingBar(t *testing.T) {
	big := strings.Repeat("x", 130<<10)
	cases := []struct {
		name     string
		cfg      string
		track    string
		want     string // substring in TrackingIssues; "" = none expected
		wantWarn string // substring in TrackingWarnings
	}{
		{
			"unknown event on PR hook",
			a6CleanConfig,
			trackingWithFeaturePR("", "        hooks:\n          bogus_event:\n            - command: 'echo hi'\n"),
			"unknown hook event \"bogus_event\"", "",
		},
		{
			"quoted placeholder in entry command",
			a6CleanConfig,
			trackingWithFeaturePR("", "        hooks:\n          ci_failed:\n            - command: 'echo \"{{title}}\"'\n"),
			"must not be quoted", "",
		},
		{
			"unknown fixed placeholder in entry command",
			a6CleanConfig,
			trackingWithFeaturePR("", "        hooks:\n          ci_failed:\n            - command: 'echo {{bogus}}'\n"),
			"unknown placeholder {{bogus}}", "",
		},
		{
			"feature event on PR hook (matrix)",
			a6CleanConfig,
			trackingWithFeaturePR("", "        hooks:\n          all_ci_passed:\n            - command: 'echo hi'\n"),
			"feature event \"all_ci_passed\" cannot be bound on a PR hook", "",
		},
		{
			"schedule_due hook on feature (matrix)",
			a6CleanConfig,
			trackingWithFeaturePR("    hooks:\n      schedule_due:\n        - command: 'echo hi'\n", ""),
			"schedule_due is not a hook-bindable event", "",
		},
		{
			"per_pr mode on feature-event hook (matrix)",
			a6CleanConfig,
			trackingWithFeaturePR("    hooks:\n      all_ci_passed:\n        - command: 'echo hi'\n          mode: per_pr\n", "        hooks:\n          ci_failed:\n            - command: 'echo ok'\n"),
			"mode: per_pr on feature-event hook", "",
		},
		{
			"invalid mode value on feature hook",
			a6CleanConfig,
			trackingWithFeaturePR("    hooks:\n      ci_failed:\n        - command: 'echo hi'\n          mode: sometimes\n", ""),
			"invalid hook mode \"sometimes\"", "",
		},
		{
			"bad var key in tracking entry",
			a6CleanConfig,
			trackingWithFeaturePR("", "        vars:\n          \"bad key\": x\n"),
			"invalid var key \"bad key\"", "",
		},
		{
			"env collision across global and feature",
			"config_version: 1\nvars:\n  a-b: G\n",
			trackingWithFeaturePR("    vars:\n      a_b: F\n", ""),
			"collides", "",
		},
		{
			"oversize var in tracking entry",
			a6CleanConfig,
			trackingWithFeaturePR("", "        vars:\n          big: "+big+"\n"),
			"cannot be rendered within the size cap", "",
		},
		{
			"duplicate vars block on one entry",
			a6CleanConfig,
			trackingWithFeaturePR("", "        vars:\n          a: 1\n        vars:\n          b: 2\n"),
			"duplicate block key \"vars\"", "",
		},
		{
			"unknown tracking key",
			a6CleanConfig,
			trackingWithFeaturePR("", "        bogus_key: 1\n"),
			"unknown key \"bogus_key\"", "",
		},
		{
			"secret-looking tracking var warns only",
			a6CleanConfig,
			trackingWithFeaturePR("", "        vars:\n          webhook_secret: x\n"),
			"", "looks secret-like",
		},
		{
			"unknown var ref in PR entry command warns",
			a6CleanConfig,
			trackingWithFeaturePR("    vars:\n      known_f: F\n", "        hooks:\n          ci_failed:\n            - command: 'echo {{vars.nope}} {{vars.known_f}}'\n"),
			"", "unknown var \"nope\"",
		},
		{
			"clean tracking",
			a6CleanConfig,
			trackingWithFeaturePR("    vars:\n      f_var: F\n    hooks:\n      ci_failed:\n        - command: 'echo {{vars.f_var}}'\n", "        vars:\n          p_var: P\n        hooks:\n          ci_failed:\n            - command: 'echo {{vars.p_var}} $PR_MANAGER_VAR_F_VAR'\n"),
			"", "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgFile, trFile := loadPair(t, tc.cfg, tc.track)
			r := ValidateAll(cfgFile, trFile, false)
			if r.HasErrors() {
				t.Fatalf("config errors = %v, want none (tracking findings are warn-first)", r.Errors)
			}
			gotIssues := issuesText(r.TrackingIssues)
			gotWarns := issuesText(r.TrackingWarnings)
			if tc.want != "" {
				if !strings.Contains(gotIssues, tc.want) {
					t.Fatalf("tracking issues = %q, want substring %q", gotIssues, tc.want)
				}
			} else if len(r.TrackingIssues) > 0 {
				t.Fatalf("tracking issues = %q, want none", gotIssues)
			}
			if tc.wantWarn != "" {
				if !strings.Contains(gotWarns, tc.wantWarn) {
					t.Fatalf("tracking warnings = %q, want substring %q", gotWarns, tc.wantWarn)
				}
			}
		})
	}
}

// HIGH-1 regression: a cyclic anchor under vars: must terminate
// (allTrackingVarKeys path-set) and report through ValidateAll,
// while a legitimately shared anchor still collects keys.
func TestValidateAllCyclicVarsAnchor(t *testing.T) {
	tracking := trackingWithFeaturePR("", "        vars: &v {x: *v}\n")
	cfgFile, trFile := loadPair(t, a6CleanConfig, tracking)
	r := ValidateAll(cfgFile, trFile, false) // must complete, not stack-overflow
	if !strings.Contains(issuesText(r.TrackingIssues), "cycle") {
		t.Fatalf("tracking issues = %q, want the cyclic var render error", issuesText(r.TrackingIssues))
	}

	// Sibling reuse of one anchored vars map still collects its keys
	// at both entries (path-set, not a global visited set).
	tracking = "tracking_version: 1\nfeatures:\n  - name: Feature\n" +
		"    vars: &shared\n      sib: 1\n" +
		"    prs:\n      - url: https://github.com/delightiq/diq-backend/pull/7002\n        vars: *shared\n"
	_, trFile = loadPair(t, a6CleanConfig, tracking)
	keys := allTrackingVarKeys(trFile.Doc())
	if !keys["sib"] {
		t.Fatalf("allTrackingVarKeys = %v, want sib collected through the shared anchor", keys)
	}
}

// D26/A7: keybinding commands are exempt from the known-var load
// check — a vars reference defined nowhere (in neither config nor
// tracking) is not a validate error (it skips at runtime instead),
// and $PR_MANAGER_SCOPE is a known env var (env-only, no placeholder).
func TestValidateKeybindingVarsExemptFromKnownVarCheck(t *testing.T) {
	cfg := "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\n" +
		"keybindings:\n  G: 'echo {{vars.nowhere}} \"$PR_MANAGER_VAR_NOWHERE\"'\n  H: 'echo \"$PR_MANAGER_SCOPE\"'\n"
	for _, tracking := range []string{"", "tracking_version: 1\nfeatures: []\n"} {
		cfgFile, trFile := loadPair(t, cfg, tracking)
		r := ValidateAll(cfgFile, trFile, false)
		if r.HasErrors() {
			t.Fatalf("keybinding vars validate (tracking=%q) errors = %v, want exempt (D26)", tracking, r.Errors)
		}
		if strings.Contains(warningText(r)+issuesText(r.TrackingIssues), "nowhere") {
			t.Fatalf("keybinding vars validate (tracking=%q) mentions nowhere in warnings: %q — want silent exemption", tracking, warningText(r)+issuesText(r.TrackingIssues))
		}
	}
}

// SPEC-HOOKS-V2 section 7 (A7 review probe): {{scope}} is NOT a
// placeholder — scope is env-only (PR_MANAGER_SCOPE). The scanner
// rejects {{scope}} as an unknown placeholder (bare or in a
// keybinding), while $PR_MANAGER_SCOPE is accepted.
func TestScopePlaceholderRejectedEnvAccepted(t *testing.T) {
	for _, cmd := range []string{`echo {{scope}}`, `printf %s {{scope}}`} {
		problems := ScanCommand(cmd)
		found := false
		for _, p := range problems {
			if strings.Contains(p.Message, "unknown placeholder {{scope}}") {
				found = true
			}
		}
		if !found {
			t.Errorf("ScanCommand(%q) = %v, want unknown-placeholder problem for {{scope}}", cmd, problems)
		}
	}
	if problems := ScanCommand(`echo "$PR_MANAGER_SCOPE"`); len(problems) != 0 {
		t.Errorf("ScanCommand($PR_MANAGER_SCOPE) = %v, want accepted (known env var)", problems)
	}

	// Validate bar: a keybinding using {{scope}} is an error naming
	// the unknown placeholder; the same keybinding with the env
	// form validates clean.
	badCfg := "config_version: 1\nkeybindings:\n  G: 'echo {{scope}}'\n"
	cfgFile, _ := loadPair(t, badCfg, "")
	r := Validate(cfgFile, false)
	if !r.HasErrors() || !strings.Contains(errorText(r), "unknown placeholder {{scope}}") {
		t.Fatalf("keybinding {{scope}} validate errors = %q, want unknown-placeholder error", errorText(r))
	}
	goodCfg := "config_version: 1\nkeybindings:\n  G: 'echo \"$PR_MANAGER_SCOPE\"'\n"
	cfgFile, _ = loadPair(t, goodCfg, "")
	if r := Validate(cfgFile, false); r.HasErrors() {
		t.Fatalf("keybinding $PR_MANAGER_SCOPE validate errors = %v, want clean", r.Errors)
	}
}

func TestDropInvalidVarsRules(t *testing.T) {
	mustMap := func(snippet string) store.VarMap {
		t.Helper()
		var vars store.VarMap
		if err := yaml.Unmarshal([]byte(snippet), &vars); err != nil {
			t.Fatalf("decode vars: %v", err)
		}
		return vars
	}
	big := strings.Repeat("x", 100<<10)

	// Collision: both keys dropped, others survive.
	vars := mustMap("a-b: 1\na_b: 2\ngood: keep\n")
	kept, dropped := DropInvalidVars(vars)
	if _, ok := kept["good"]; !ok || len(kept) != 1 {
		t.Fatalf("kept = %v, want only good", keysOf(kept))
	}
	if len(dropped) != 2 || dropped[0].Key != "a-b" || dropped[1].Key != "a_b" {
		t.Fatalf("dropped = %+v, want a-b and a_b (drop-all-colliding)", dropped)
	}

	// Bad charset + oversize dropped; good survives.
	vars = mustMap("\"bad key\": x\ngood: keep\n")
	kept, dropped = DropInvalidVars(vars)
	if _, ok := kept["good"]; !ok || len(kept) != 1 || len(dropped) != 1 || dropped[0].Key != "bad key" {
		t.Fatalf("kept=%v dropped=%+v, want good kept, bad key dropped", keysOf(kept), dropped)
	}

	// Total cap: 3 x 100 KiB = 300 KiB > 256 KiB; equal sizes, so the
	// deterministic victim is the first key ascending ("a").
	var sb strings.Builder
	for _, k := range []string{"a", "b", "c"} {
		sb.WriteString(k + ": " + big + "\n")
	}
	vars = mustMap(sb.String())
	kept, dropped = DropInvalidVars(vars)
	if len(kept) != 2 || len(dropped) != 1 || dropped[0].Key != "a" {
		t.Fatalf("kept=%v dropped=%+v, want b,c kept and a dropped (largest-first, key-asc tie-break)", keysOf(kept), dropped)
	}
	if _, ok := kept["b"]; !ok {
		t.Fatalf("kept = %v, want b present", keysOf(kept))
	}
	if _, ok := kept["c"]; !ok {
		t.Fatalf("kept = %v, want c present", keysOf(kept))
	}

	// Clean set passes through untouched.
	vars = mustMap("x: 1\ny: 2\n")
	kept, dropped = DropInvalidVars(vars)
	if len(kept) != 2 || len(dropped) != 0 {
		t.Fatalf("clean: kept=%v dropped=%+v, want both kept, no drops", keysOf(kept), dropped)
	}
}

func keysOf(m store.VarMap) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
