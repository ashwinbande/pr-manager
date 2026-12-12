package store

import (
	"errors"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func parseDoc(t *testing.T, content string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(content), &doc); err != nil {
		t.Fatalf("parse test doc: %v", err)
	}
	return &doc
}

func unknownPaths(keys []UnknownKey) map[string]UnknownKey {
	m := make(map[string]UnknownKey, len(keys))
	for _, k := range keys {
		m[k.Path] = k
	}
	return m
}

func TestUnknownConfigKeys(t *testing.T) {
	doc := parseDoc(t, `config_version: 1
poll_interval_second: 90
repos:
  - name: delightiq/diq-backend
    require_cj: true
reminder:
  timeout_hours: 48
  bogus_repeat: 24
merge:
  method: merge
hooks:
  review_aproved:
    - commannd: "echo hi"
  ci_failed:
    - command: "echo ok"
      timeout_seconds: 10
keybindings:
  G: "open -a Slack"
environment:
  PATH: "/opt/homebrew/bin:/usr/bin:/bin"
`)
	got := unknownPaths(UnknownConfigKeys(doc))
	for _, want := range []string{
		"poll_interval_second",
		"repos[0].require_cj",
		"reminder.bogus_repeat",
		"hooks.review_aproved[0].commannd",
	} {
		uk, ok := got[want]
		if !ok {
			t.Errorf("unknown keys %v missing %q", got, want)
			continue
		}
		if uk.Line <= 0 {
			t.Errorf("%q has no line number: %+v", want, uk)
		}
	}
	// Dynamic maps must not be flagged: event names under hooks (event
	// validation is Task 2, not unknown-key detection), keybinding keys,
	// environment variable names.
	for _, unwanted := range []string{"hooks.review_aproved", "keybindings.G", "environment.PATH", "hooks.ci_failed[0].command"} {
		if _, ok := got[unwanted]; ok {
			t.Errorf("dynamic key %q wrongly reported unknown", unwanted)
		}
	}
}

func TestUnknownTrackingKeys(t *testing.T) {
	doc := parseDoc(t, `tracking_version: 1
features:
  - name: Entity resolution
    archived: false
    bogus_feature_key: true
    reminder:
      timeout_hours: 72
      repeat_hour: 24
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
        self_reviewd_at: 2026-12-11T10:00:00Z
      - url: https://github.com/delightiq/diq-backend/pull/7003
        stack: 2
        reminder:
          timeouts_hours: 12
`)
	got := unknownPaths(UnknownTrackingKeys(doc))
	for _, want := range []string{
		"features[0].bogus_feature_key",
		"features[0].reminder.repeat_hour",
		"features[0].prs[0].self_reviewd_at",
		"features[0].prs[1].reminder.timeouts_hours",
	} {
		if _, ok := got[want]; !ok {
			t.Errorf("unknown keys %v missing %q", got, want)
		}
	}
}

func TestNoUnknownKeysInCleanDocs(t *testing.T) {
	configDoc := parseDoc(t, `config_version: 1
poll_interval_seconds: 90
repos:
  - name: delightiq/diq-backend
    require_ci: true
  - name: delightiq/diq-frontend
reminder:
  timeout_hours: 48
  repeat_hours: 24
merge:
  method: squash
  delete_branch: true
hook_defaults:
  timeout_seconds: 30
hooks:
  review_approved:
    - command: "echo ok"
      timeout_seconds: 60
keybindings:
  G: "open -a Slack"
environment:
  PATH: "/usr/bin:/bin"
`)
	if got := UnknownConfigKeys(configDoc); len(got) != 0 {
		t.Errorf("clean config reported unknown keys: %v", got)
	}

	if got := UnknownTrackingKeys(parseDoc(t, trackingSample)); len(got) != 0 {
		t.Errorf("clean tracking reported unknown keys: %v", got)
	}

	stateDoc := parseDoc(t, `state_version: 1
generated_at: 2026-12-11T12:00:00Z
poll_error: ""
prs:
  "https://github.com/delightiq/diq-backend/pull/7002":
    snapshot:
      number: 7002
      anything: goes
    waiting_since: 2026-12-10T09:00:00Z
    unresolved_epoch: 0
    fired:
      review_approved: "ankushchavan1:2026-12-11T10:22Z"
`)
	if got := FindUnknownKeys(stateDoc, StateSchema); len(got) != 0 {
		t.Errorf("clean state reported unknown keys: %v", got)
	}

	uiDoc := parseDoc(t, "collapsed:\n  - feature: Entity resolution\n    repo: null\n")
	if got := FindUnknownKeys(uiDoc, UISchema); len(got) != 0 {
		t.Errorf("clean ui reported unknown keys: %v", got)
	}
}

// A1: vars/hooks/schedules are dynamic maps — any var/schedule/event
// key is known, entry keys are per-scope (mode only at feature
// scope), and unknown entry keys inside them are still reported.
func TestUnknownTrackingKeysDynamicMaps(t *testing.T) {
	doc := parseDoc(t, `tracking_version: 1
features:
  - name: F
    vars:
      any_key: {nested: [1, 2]}
      other-key: 007
    hooks:
      some_event:
        - command: "echo ok"
          mode: feature
          bogus_hook_key: 1
    schedules:
      morning:
        cron: "0 9 * * *"
        mode: per_pr
        bogus_sched_key: 2
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1
        vars: {free: form}
        hooks:
          ci_failed:
            - command: "echo ok"
              mode: per_pr
        schedules:
          daily:
            cron: "0 9 * * *"
            mode: feature
`)
	got := unknownPaths(UnknownTrackingKeys(doc))
	for _, want := range []string{
		"features[0].hooks.some_event[0].bogus_hook_key",
		"features[0].schedules.morning.bogus_sched_key",
		"features[0].prs[0].hooks.ci_failed[0].mode",
		"features[0].prs[0].schedules.daily.mode",
	} {
		if _, ok := got[want]; !ok {
			t.Errorf("unknown keys %v missing %q", got, want)
		}
	}
	for _, unwanted := range []string{
		"features[0].vars", "features[0].vars.any_key",
		"features[0].hooks.some_event", "features[0].hooks.some_event[0].mode",
		"features[0].schedules.morning", "features[0].schedules.morning.mode",
		"features[0].prs[0].vars.free",
	} {
		if _, ok := got[unwanted]; ok {
			t.Errorf("dynamic key %q wrongly reported unknown (%v)", unwanted, got)
		}
	}
	if len(got) != 4 {
		t.Errorf("unknown keys = %v want exactly the 4 per-scope/typo keys", got)
	}
}

// The walker is generic: later validation can drive it with its own schema.
func TestFindUnknownKeysWithCustomSchema(t *testing.T) {
	schema := &Schema{Fields: map[string]*Schema{
		"outer": {Fields: map[string]*Schema{"known": leafSchema()}},
	}}
	doc := parseDoc(t, "outer:\n  known: 1\n  mystery: 2\ntop_bogus: 3\n")
	got := unknownPaths(FindUnknownKeys(doc, schema))
	if _, ok := got["outer.mystery"]; !ok {
		t.Errorf("missing outer.mystery in %v", got)
	}
	if _, ok := got["top_bogus"]; !ok {
		t.Errorf("missing top_bogus in %v", got)
	}
	if _, ok := got["outer.known"]; ok {
		t.Errorf("known key wrongly reported: %v", got)
	}
}

// A2: config vars decode verbatim through DecodeConfig (doc.Decode
// into Config), scalars/list/nested map kept as nodes, 007 preserved,
// and a config without vars decodes Vars as nil.
func TestDecodeConfigVars(t *testing.T) {
	s := newTestStore(t)
	writeTestFile(t, s.ConfigPath(), `config_version: 1
poll_interval_seconds: 90
vars:
  team_slack_channel: "#team-alerts"
  leading_zero: 007
  ratio: 1.0
  emails: [abc@x.com, pqr@x.com]
  nested: {b: 2, a: 1}
`)
	cfgFile, err := s.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	cfg, err := DecodeConfig(cfgFile)
	if err != nil {
		t.Fatalf("DecodeConfig: %v", err)
	}
	for key, want := range map[string]string{
		"team_slack_channel": "#team-alerts",
		"leading_zero":       "007",
		"ratio":              "1.0",
	} {
		n := cfg.Vars[key]
		if n == nil || n.Value != want {
			t.Errorf("vars[%q] = %+v want verbatim %q", key, n, want)
		}
	}
	if n := cfg.Vars["emails"]; n == nil || n.Kind != yaml.SequenceNode || len(n.Content) != 2 || n.Content[1].Value != "pqr@x.com" {
		t.Errorf("vars[emails] = %+v", n)
	}
	if n := cfg.Vars["nested"]; n == nil || n.Kind != yaml.MappingNode || len(n.Content) != 4 {
		t.Errorf("vars[nested] = %+v", n)
	}
	// Round-trip: marshaling the decoded map keeps the verbatim scalar.
	out, err := yaml.Marshal(cfg.Vars)
	if err != nil {
		t.Fatalf("marshal vars: %v", err)
	}
	if !strings.Contains(string(out), "007") {
		t.Errorf("marshaled vars lost 007\n%s", out)
	}

	writeTestFile(t, s.ConfigPath(), "config_version: 1\npoll_interval_seconds: 90\n")
	cfgFile, err = s.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig (no vars): %v", err)
	}
	cfg, err = DecodeConfig(cfgFile)
	if err != nil {
		t.Fatalf("DecodeConfig (no vars): %v", err)
	}
	if cfg.Vars != nil {
		t.Errorf("vars without vars block = %+v want nil", cfg.Vars)
	}
}

// A2: `vars` is a known config key and its values are opaque — nested
// keys of any shape are not reported unknown, while a genuinely
// unknown top-level key still is.
func TestUnknownConfigKeysVarsOpaque(t *testing.T) {
	doc := parseDoc(t, `config_version: 1
vars:
  team_slack_channel: "#team-alerts"
  leading_zero: 007
  emails: [abc@x.com, pqr@x.com]
  nested:
    any_key: {deep: [1, 2]}
    other-key: true
bogus_top: 1
`)
	got := unknownPaths(UnknownConfigKeys(doc))
	for _, unwanted := range []string{
		"vars", "vars.team_slack_channel", "vars.leading_zero",
		"vars.emails", "vars.nested", "vars.nested.any_key",
		"vars.nested.any_key.deep", "vars.nested.other-key",
	} {
		if _, ok := got[unwanted]; ok {
			t.Errorf("vars key %q wrongly reported unknown (%v)", unwanted, got)
		}
	}
	if len(got) != 1 {
		t.Errorf("unknown keys = %v want only bogus_top", got)
	} else if _, ok := got["bogus_top"]; !ok {
		t.Errorf("unknown keys = %v want bogus_top", got)
	}
}

// A2 LOW-1: a Config with no Vars marshals without a `vars:` key
// (omitempty pinned).
func TestMarshalConfigWithoutVarsOmitsVarsKey(t *testing.T) {
	out, err := yaml.Marshal(Config{ConfigVersion: 1})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if strings.Contains(string(out), "vars:") {
		t.Errorf("config without vars marshaled a vars key\n%s", out)
	}
}

// A2 LOW-3: a wrong-shaped global vars block fails DecodeConfig. This
// pins the config bar (SPEC-HOOKS-V2 section 7: bad global var =
// refuse start); A6 owns the full validation rows.
func TestDecodeConfigVarsWrongShapeFails(t *testing.T) {
	cases := map[string]struct {
		text string
		want string
	}{
		"scalar vars": {
			text: "config_version: 1\nvars: hello\n",
			want: "cannot unmarshal scalar into VarMap",
		},
		"duplicate key": {
			text: "config_version: 1\nvars:\n  a: 1\n  a: 2\n",
			want: `duplicate key "a"`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := newTestStore(t)
			writeTestFile(t, s.ConfigPath(), tc.text)
			cfgFile, err := s.LoadConfig()
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if _, err := DecodeConfig(cfgFile); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q error, got %v", tc.want, err)
			}
		})
	}
}

func TestDecodeRejectsNewerVersions(t *testing.T) {
	s := newTestStore(t)

	writeTestFile(t, s.ConfigPath(), "config_version: 2\npoll_interval_seconds: 90\n")
	cfgFile, err := s.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if _, err := DecodeConfig(cfgFile); !errors.Is(err, ErrUnsupportedVersion) {
		t.Errorf("DecodeConfig v2: err = %v, want ErrUnsupportedVersion", err)
	}

	writeTestFile(t, s.TrackingPath(), "tracking_version: 99\nfeatures: []\n")
	trFile, err := s.LoadTracking()
	if err != nil {
		t.Fatalf("LoadTracking: %v", err)
	}
	if _, err := DecodeTracking(trFile); !errors.Is(err, ErrUnsupportedVersion) {
		t.Errorf("DecodeTracking v99: err = %v, want ErrUnsupportedVersion", err)
	}

	writeTestFile(t, s.StatePath(), "state_version: 2\nprs: {}\n")
	if _, err := s.LoadState(); !errors.Is(err, ErrUnsupportedVersion) {
		t.Errorf("LoadState v2: err = %v, want ErrUnsupportedVersion", err)
	}
}
