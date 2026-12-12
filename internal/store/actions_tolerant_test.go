package store

import (
	"strings"
	"testing"
)

// SPEC-ACTIONS T1: tolerant schedule decode manual walk (section 5).

func TestTolerantOldScheduleShapeDropped(t *testing.T) {
	text := `tracking_version: 1
features:
  - name: F
    schedules:
      old: {cron: "0 9 * * *", command: "echo old", timeout_seconds: 5}
      good: {cron: "0 9 * * *", actions: [{command: "echo good"}]}
    prs: []
`
	tr, skipped := decodeTolerantForTest(t, text)
	feat := tr.Features[0]
	if _, ok := feat.Schedules["old"]; ok {
		t.Errorf("old-shape schedule present, want dropped: %+v", feat.Schedules)
	}
	got := feat.Schedules["good"]
	if len(got.Actions) != 1 || got.Actions[0].Command != "echo good" {
		t.Errorf("good schedule = %+v, want sibling surviving", got)
	}
	s := findSkip(t, skipped, "schedules", "old")
	if !strings.Contains(s.Reason, "actions") {
		t.Errorf("old skip reason = %q, want one line naming missing actions", s.Reason)
	}
}

func TestTolerantBothPresentRunsActionsOnly(t *testing.T) {
	text := `tracking_version: 1
features:
  - name: F
    schedules:
      both:
        cron: "0 9 * * *"
        command: "echo old"
        timeout_seconds: 9
        actions:
          - notify: {body: "hi there"}
    prs: []
`
	tr, _ := decodeTolerantForTest(t, text)
	got := tr.Features[0].Schedules["both"]
	if len(got.Actions) != 1 {
		t.Fatalf("both schedule = %+v, want 1 action", got)
	}
	act := got.Actions[0]
	if act.Command != "" || act.TimeoutSeconds != nil || act.Notify == nil || act.Notify.Body != "hi there" {
		t.Errorf("action = %+v, want notify only (orphan command:/timeout_seconds: ignored)", act)
	}
}

func TestTolerantBadActionItemSkipsOneSiblingsSurvive(t *testing.T) {
	text := `tracking_version: 1
features:
  - name: F
    schedules:
      mixed:
        cron: "0 9 * * *"
        actions:
          - notify: "scalar"
          - command: "echo ok"
          - "not-a-mapping"
          - command: ["echo", "bad"]
          - notify: ["list"]
      notseq: {cron: "0 9 * * *", actions: "echo x"}
      emptyactions: {cron: "0 9 * * *", actions: []}
    prs: []
`
	tr, skipped := decodeTolerantForTest(t, text)
	feat := tr.Features[0]
	got, ok := feat.Schedules["mixed"]
	if !ok || len(got.Actions) != 1 || got.Actions[0].Command != "echo ok" {
		t.Fatalf("mixed schedule = %+v (present=%v), want only the echo ok action", got, ok)
	}
	if _, ok := feat.Schedules["notseq"]; ok {
		t.Errorf("notseq schedule present, want skipped whole")
	}
	if _, ok := feat.Schedules["emptyactions"]; ok {
		t.Errorf("emptyactions schedule present, want dropped")
	}
	// 4 bad items in mixed + notseq + emptyactions skips.
	if len(skipped) != 6 {
		t.Fatalf("skipped = %+v, want 6 skips (4 bad items + notseq + empty)", skipped)
	}
}

func TestTolerantDuplicateKeysFirstWins(t *testing.T) {
	text := `tracking_version: 1
features:
  - name: F
    schedules:
      dup:
        cron: "0 9 * * *"
        actions:
          - command: "first"
            command: "second"
          - notify:
              title: "t1"
              title: "t2"
              body: "first body"
              body: "second body"
    prs: []
`
	tr, _ := decodeTolerantForTest(t, text)
	got := tr.Features[0].Schedules["dup"]
	if len(got.Actions) != 2 {
		t.Fatalf("dup schedule actions = %+v, want 2", got.Actions)
	}
	if got.Actions[0].Command != "first" {
		t.Errorf("duplicate command keys: got %q, want first wins", got.Actions[0].Command)
	}
	n := got.Actions[1].Notify
	if n == nil || n.Title != "t1" || n.Body != "first body" {
		t.Errorf("duplicate notify keys: notify = %+v, want first wins", n)
	}
}

func TestTolerantEntryHookNotifyAndBadItemSkip(t *testing.T) {
	text := `tracking_version: 1
features:
  - name: F
    hooks:
      ci_failed:
        - notify: "scalar"
        - notify: {title: "t", body: "hi"}
        - command: "echo ok"
    prs: []
`
	tr, skipped := decodeTolerantForTest(t, text)
	hk := tr.Features[0].Hooks["ci_failed"]
	if len(hk) != 2 || hk[0].Notify == nil || hk[0].Notify.Body != "hi" || hk[1].Command != "echo ok" {
		t.Fatalf("entry hooks = %+v, want notify + command siblings surviving", hk)
	}
	findSkip(t, skipped, "hooks", "ci_failed")
}

func TestStrictGlobalMalformedNotifyFailsLoad(t *testing.T) {
	for name, hook := range map[string]string{
		"scalar notify": "- notify: \"oops\"\n",
		"list notify":   "- notify: [\"x\"]\n",
	} {
		t.Run(name, func(t *testing.T) {
			f := &NodeFile{doc: mustParseDocForComplete(t, "config_version: 1\nhooks:\n  ci_failed:\n    "+strings.ReplaceAll(hook, "\n", "\n    "))}
			if _, err := DecodeConfig(f); err == nil {
				t.Fatal("DecodeConfig malformed notify: want load error, got nil")
			}
		})
	}
	// Duplicate keys on the strict path: unchanged pre-T1 behaviour
	// (yaml.v3 struct decode rejects duplicates) — differs from the
	// tolerant first-wins manual walk above. Pinned here so a future
	// change is deliberate.
	f := &NodeFile{doc: mustParseDocForComplete(t, "config_version: 1\nhooks:\n  ci_failed:\n    - command: \"first\"\n      command: \"second\"\n")}
	if _, err := DecodeConfig(f); err == nil {
		t.Fatal("DecodeConfig duplicate keys: want unchanged strict error, got nil")
	}
}
