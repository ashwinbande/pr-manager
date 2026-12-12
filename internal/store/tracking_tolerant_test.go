package store

import (
	"strings"
	"testing"
)

// A3 (SPEC-HOOKS-V2 section 4a): a bad decode unit (one var pair, one
// hook command entry, one schedule entry) is skipped and reported;
// siblings on the same entry and the strict fields decode normally.
// Structural errors outside vars/hooks/schedules still abort.

func decodeTolerantForTest(t *testing.T, text string) (Tracking, []SkippedUnit) {
	t.Helper()
	f := &NodeFile{doc: mustParseDocForComplete(t, text)}
	tr, skipped, err := DecodeTrackingTolerant(f)
	if err != nil {
		t.Fatalf("DecodeTrackingTolerant: %v", err)
	}
	return tr, skipped
}

func findSkip(t *testing.T, skipped []SkippedUnit, block, item string) SkippedUnit {
	t.Helper()
	for _, s := range skipped {
		if s.Block == block && s.Item == item {
			return s
		}
	}
	t.Fatalf("no skip for block=%q item=%q in %v", block, item, skipped)
	return SkippedUnit{}
}

func TestTolerantBadScheduleFieldTypeSkipsOnlyThatSchedule(t *testing.T) {
	text := `tracking_version: 1
features:
  - name: F
    schedules:
      bad_cron_type: {cron: ["0", "9"], actions: [{command: "echo bad"}]}
      good: {cron: "0 9 * * *", actions: [{command: "echo good"}]}
      bad_timeout: {cron: "0 9 * * *", actions: [{command: "echo x", timeout_seconds: soon}]}
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 3
        schedules:
          daily: {cron: "0 9 * * *", actions: [{command: "echo daily"}]}
`
	tr, skipped := decodeTolerantForTest(t, text)
	feat := tr.Features[0]
	if _, ok := feat.Schedules["bad_cron_type"]; ok {
		t.Errorf("bad_cron_type present, want skipped: %+v", feat.Schedules)
	}
	if _, ok := feat.Schedules["bad_timeout"]; ok {
		t.Errorf("bad_timeout present, want skipped: %+v", feat.Schedules)
	}
	if got := feat.Schedules["good"]; len(got.Actions) != 1 || got.Actions[0].Command != "echo good" || got.Cron != "0 9 * * *" {
		t.Errorf("good schedule = %+v, want decoded sibling", got)
	}
	if len(skipped) != 2 {
		t.Fatalf("skipped = %+v, want exactly the 2 bad schedules", skipped)
	}
	for _, name := range []string{"bad_cron_type", "bad_timeout"} {
		s := findSkip(t, skipped, "schedules", name)
		if s.Feature != "F" || s.PRURL != "" || s.Reason == "" {
			t.Errorf("skip %s = %+v, want feature-scope unit with reason", name, s)
		}
	}
	// Sibling PR entry and its strict fields decode normally.
	pr := feat.PRs[0]
	if pr.URL != "https://github.com/a/b/pull/1" || pr.Stack != 3 {
		t.Errorf("pr = %+v, want url+stack decoded", pr)
	}
	if got := pr.Schedules["daily"]; len(got.Actions) != 1 || got.Actions[0].Command != "echo daily" {
		t.Errorf("pr schedule = %+v, want decoded", got)
	}
}

func TestTolerantBadCronStringStillDecodes(t *testing.T) {
	// A3 tolerates shape only: a well-shaped schedule with a bad cron
	// *string* passes decode; cron validation is stage (d).
	tr, skipped := decodeTolerantForTest(t, `tracking_version: 1
features:
  - name: F
    schedules:
      weird: {cron: "not-a-cron", actions: [{command: "echo x"}]}
    prs: []
`)
	if len(skipped) != 0 {
		t.Fatalf("skipped = %+v, want none (bad cron string is stage d)", skipped)
	}
	if got := tr.Features[0].Schedules["weird"]; got.Cron != "not-a-cron" {
		t.Errorf("schedule = %+v, want decoded verbatim", got)
	}
}

func TestTolerantMalformedHooksBlockSkipsOnlyHooks(t *testing.T) {
	cases := map[string]string{
		"block is a string": `tracking_version: 1
features:
  - name: F
    hooks: "just-a-string"
    vars: {team: "#alerts"}
    prs: []
`,
		"event value is not a list": `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1
        hooks:
          ci_failed: {command: "echo not-a-list"}
          ci_passed:
            - command: "echo ok"
`,
		"one command has bad field type": `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
        hooks:
          ci_failed:
            - command: ["echo", "bad"]
            - command: "echo second"
              timeout_seconds: 60
`,
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			tr, skipped := decodeTolerantForTest(t, text)
			feat := tr.Features[0]
			switch name {
			case "block is a string":
				s := findSkip(t, skipped, "hooks", "")
				if s.Feature != "F" || !strings.Contains(s.Reason, "cannot unmarshal") {
					t.Errorf("block skip = %+v", s)
				}
				if feat.Hooks != nil {
					t.Errorf("hooks = %+v, want nil (whole block skipped)", feat.Hooks)
				}
				// Sibling vars block on the same entry still decodes.
				if n := feat.Vars["team"]; n == nil || n.Value != "#alerts" {
					t.Errorf("vars = %+v, want sibling vars decoded", feat.Vars)
				}
			case "event value is not a list":
				findSkip(t, skipped, "hooks", "ci_failed")
				pr := feat.PRs[0]
				if _, ok := pr.Hooks["ci_failed"]; ok {
					t.Errorf("ci_failed present, want skipped: %+v", pr.Hooks)
				}
				if hk := pr.Hooks["ci_passed"]; len(hk) != 1 || hk[0].Command != "echo ok" {
					t.Errorf("ci_passed hooks = %+v, want sibling event decoded", hk)
				}
				s := findSkip(t, skipped, "hooks", "ci_failed")
				if s.PRURL != "https://github.com/a/b/pull/1" {
					t.Errorf("skip PRURL = %q, want owning PR", s.PRURL)
				}
			case "one command has bad field type":
				findSkip(t, skipped, "hooks", "ci_failed")
				pr := feat.PRs[0]
				hk := pr.Hooks["ci_failed"]
				if len(hk) != 1 || hk[0].Command != "echo second" || hk[0].TimeoutSeconds == nil || *hk[0].TimeoutSeconds != 60 {
					t.Errorf("ci_failed hooks = %+v, want only the good sibling command", hk)
				}
			}
		})
	}
}

func TestTolerantBadVarBlockSkipsOnlyVars(t *testing.T) {
	tr, skipped := decodeTolerantForTest(t, `tracking_version: 1
features:
  - name: F
    vars: "not-a-mapping"
    hooks:
      ci_passed:
        - command: "echo ok"
    prs:
      - url: https://github.com/a/b/pull/1
        vars:
          good: 007
          <<: {merged: 1}
          good: dup-loses
`)
	feat := tr.Features[0]
	findSkip(t, skipped, "vars", "")
	if feat.Vars != nil {
		t.Errorf("feature vars = %+v, want nil", feat.Vars)
	}
	if hk := feat.Hooks["ci_passed"]; len(hk) != 1 || hk[0].Command != "echo ok" {
		t.Errorf("hooks = %+v, want sibling hooks decoded", feat.Hooks)
	}
	pr := feat.PRs[0]
	if n := pr.Vars["good"]; n == nil || n.Value != "007" {
		t.Errorf("pr vars[good] = %+v, want first value kept verbatim", n)
	}
	findSkip(t, skipped, "vars", "<<")
	findSkip(t, skipped, "vars", "good") // duplicate literal key
	if _, ok := pr.Vars["<<"]; ok {
		t.Errorf("merge key present as var, want skipped: %+v", pr.Vars)
	}
}

func TestTolerantStructuralErrorsStillAbort(t *testing.T) {
	cases := map[string]string{
		"missing url": `tracking_version: 1
features:
  - name: F
    prs:
      - stack: 1
`,
		"null url": `tracking_version: 1
features:
  - name: F
    prs:
      - url: null
`,
		"features not a list": `tracking_version: 1
features: {name: F}
`,
		"PR entry not a mapping": `tracking_version: 1
features:
  - name: F
    prs: ["https://github.com/a/b/pull/1"]
`,
		"feature entry not a mapping": `tracking_version: 1
features: ["F"]
`,
		"strict field wrong type": `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
        stack: soon
`,
		"archived wrong type": `tracking_version: 1
features:
  - name: F
    archived: maybe
    prs: []
`,
		"root not a mapping": `- just
- a
- list
`,
		"unsupported version": `tracking_version: 99
features: []
`,
		"prs not a list": `tracking_version: 1
features:
  - name: F
    prs: {url: https://github.com/a/b/pull/1}
`,
		"bad reminder field type": `tracking_version: 1
features:
  - name: F
    reminder: {timeout_hours: soon}
    prs: []
`,
		"bad flag timestamp type": `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
        self_reviewed_at: [2026, 1, 1]
`,
		"duplicate root features key": `tracking_version: 1
features: []
features:
  - name: F
    prs: []
`,
		"duplicate root tracking_version key": `tracking_version: 1
tracking_version: 1
features: []
`,
		"merge key at root": `tracking_version: 1
<<: {features: []}
features: []
`,
		"merge key at feature entry": `tracking_version: 1
features:
  - name: F
    <<: {archived: true}
    prs: []
`,
		"merge key at PR entry": `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
        <<: {stack: 9}
`,
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			f := &NodeFile{doc: mustParseDocForComplete(t, text)}
			if _, _, err := DecodeTrackingTolerant(f); err == nil {
				t.Fatalf("DecodeTrackingTolerant succeeded, want structural abort")
			}
		})
	}
}

func TestSkippedUnitStringIsOneLine(t *testing.T) {
	s := SkippedUnit{
		Feature: "F", PRURL: "https://github.com/a/b/pull/1",
		Block: "schedules", Item: "daily_nudge",
		Reason: "line 4: cannot unmarshal\ndetail",
	}
	got := s.String()
	if strings.Contains(got, "\n") {
		t.Fatalf("String() has newline: %q", got)
	}
	for _, want := range []string{"schedules", `feature "F"`, "https://github.com/a/b/pull/1", `"daily_nudge"`, "cannot unmarshal detail"} {
		if !strings.Contains(got, want) {
			t.Errorf("String() = %q, want substring %q", got, want)
		}
	}
	whole := SkippedUnit{Feature: "F", Block: "hooks", Reason: "bad block"}
	if got := whole.String(); !strings.Contains(got, "hooks") || strings.Contains(got, "item") {
		t.Errorf("whole-block String() = %q, want block named, no item", got)
	}
}

func TestTolerantCleanFileHasNoSkips(t *testing.T) {
	tr, skipped := decodeTolerantForTest(t, `tracking_version: 1
features:
  - name: F
    archived: true
    vars: {a: 1}
    hooks:
      ci_failed:
        - command: "echo x"
    schedules:
      s: {cron: "0 9 * * *", actions: [{command: "echo y"}]}
    reminder: {timeout_hours: 5}
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 2
        self_reviewed_at: 2026-01-01T00:00:00Z
`)
	if len(skipped) != 0 {
		t.Fatalf("skipped = %+v, want none", skipped)
	}
	feat := tr.Features[0]
	if !feat.Archived || feat.Reminder == nil || feat.Reminder.TimeoutHours != 5 {
		t.Errorf("strict feature fields = %+v reminder=%+v", feat, feat.Reminder)
	}
	pr := feat.PRs[0]
	if pr.Stack != 2 || pr.SelfReviewedAt == nil {
		t.Errorf("strict pr fields = %+v", pr)
	}
}

// M4: null = absent, silently, at every entry level. A null var
// *value* is the exception: it is a set var (D13) and stays.
func TestTolerantNullEntriesAreAbsentSilent(t *testing.T) {
	tr, skipped := decodeTolerantForTest(t, `tracking_version: 1
features:
  - name: F
    vars: {nothing: null, set: 1}
    schedules:
      gone: null
      good: {cron: "0 9 * * *", actions: [{command: "echo good"}]}
    hooks:
      ci_failed:
        - null
        - command: "echo hi"
      ci_passed: null
    prs: []
`)
	if len(skipped) != 0 {
		t.Fatalf("skipped = %+v, want none for null entries", skipped)
	}
	feat := tr.Features[0]
	if _, ok := feat.Schedules["gone"]; ok {
		t.Errorf("null schedule present, want absent: %+v", feat.Schedules)
	}
	if got := feat.Schedules["good"]; len(got.Actions) != 1 || got.Actions[0].Command != "echo good" {
		t.Errorf("good schedule = %+v, want decoded", got)
	}
	if hk := feat.Hooks["ci_failed"]; len(hk) != 1 || hk[0].Command != "echo hi" {
		t.Errorf("ci_failed hooks = %+v, want null command dropped silently, sibling kept", hk)
	}
	if _, ok := feat.Hooks["ci_passed"]; ok {
		t.Errorf("null hook event present, want absent: %+v", feat.Hooks)
	}
	if n, ok := feat.Vars["nothing"]; !ok || n == nil || n.Tag != "!!null" {
		t.Errorf("vars[nothing] = %+v (present=%v), want set null var kept (D13)", n, ok)
	}
}

// M1: skips accumulated before a structural abort are returned
// alongside the error, not discarded.
func TestTolerantSkipsReturnedWithStructuralError(t *testing.T) {
	f := &NodeFile{doc: mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F1
    schedules:
      bad: {cron: "0 9 * * *", actions: [{command: "echo bad", timeout_seconds: soon}]}
    prs: []
  - name: F2
    prs:
      - stack: 1
`)}
	_, skipped, err := DecodeTrackingTolerant(f)
	if err == nil || !strings.Contains(err.Error(), "missing url") {
		t.Fatalf("err = %v, want missing-url structural abort", err)
	}
	if len(skipped) != 1 || skipped[0].Block != "schedules" || skipped[0].Item != "bad" || skipped[0].Feature != "F1" {
		t.Fatalf("skipped = %+v, want the F1 bad schedule returned with the error", skipped)
	}
}
