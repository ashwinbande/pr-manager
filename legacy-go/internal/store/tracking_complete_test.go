package store

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func mustParseDocForComplete(t *testing.T, text string) *yaml.Node {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatalf("parse: %v", err)
	}
	return &doc
}

func encodeDocForComplete(t *testing.T, doc *yaml.Node) string {
	t.Helper()
	out, err := encodeNode(doc)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return string(out)
}

// Hand-added minimal entry: only caller-required keys present. Completion
// must add defaults and commented optional keys for feature and PR.
func TestCompleteTrackingHandMinimalEntry(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
`)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking: %v", err)
	}
	got := encodeDocForComplete(t, doc)
	for _, want := range []string{
		"archived: false",
		"# reminder:",
		"#   timeout_hours: 48",
		"#   repeat_hours: 24",
		"stack: 1",
		"# self_reviewed_at: 2026-01-01T00:00:00Z",
		"# team_asked_at: 2026-01-01T00:00:00Z",
		"# snoozed_until: 2026-01-01T00:00:00Z",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("completed output missing %q\n--- got ---\n%s", want, got)
		}
	}
	// PR commented reminder block appears after snoozed_until line.
	if strings.Count(got, "# reminder:") != 2 {
		t.Errorf("want feature+PR reminder comment blocks, got %d\n%s", strings.Count(got, "# reminder:"), got)
	}
	// Order: url, stack, commented self/team/snoozed/reminder.
	idx := func(s string) int { return strings.Index(got, s) }
	if !(idx("url:") < idx("stack:") && idx("stack:") < idx("# self_reviewed_at:") &&
		idx("# self_reviewed_at:") < idx("# team_asked_at:") && idx("# team_asked_at:") < idx("# snoozed_until:")) {
		t.Errorf("PR keys out of order\n%s", got)
	}
}

// Deleted keys are restored: active optional becomes commented, defaults return.
func TestCompleteTrackingRestoresDeletedKeys(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    archived: true
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 3
        self_reviewed_at: 2026-12-11T10:00:00Z
      - url: https://github.com/a/b/pull/2
`)
	// Simulate deletion of self_reviewed_at (unset path) is covered elsewhere;
	// here first PR keeps it active, second PR gets stack+comments.
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking: %v", err)
	}
	got := encodeDocForComplete(t, doc)
	if !strings.Contains(got, "self_reviewed_at: 2026-12-11T10:00:00Z") {
		t.Errorf("active self_reviewed_at lost\n%s", got)
	}
	// Exactly one commented self_reviewed_at: the second PR's template line.
	if n := strings.Count(got, "# self_reviewed_at:"); n != 1 {
		t.Errorf("commented self_reviewed_at count = %d want 1 (second PR only)\n%s", n, got)
	}
	// Stacks renumbered contiguous, missing stack appended after valid in group.
	root, _ := DocumentRootMapping(doc)
	features := MappingGet(root, "features")
	feat := features.Content[0]
	prSeq := MappingGet(feat, "prs")
	s1 := MappingGet(prSeq.Content[0], "stack").Value
	s2 := MappingGet(prSeq.Content[1], "stack").Value
	if s1 != "1" || s2 != "2" {
		t.Errorf("stacks = %s,%s want 1,2\n%s", s1, s2, got)
	}
}

// Missing stack sorts last, not first: valid stack 1 stays 1.
func TestCompleteTrackingMissingStackSortsLast(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
      - url: https://github.com/a/b/pull/2
        stack: 1
`)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking: %v", err)
	}
	root, _ := DocumentRootMapping(doc)
	prSeq := MappingGet(MappingGet(root, "features").Content[0], "prs")
	if got := MappingGet(prSeq.Content[0], "stack").Value; got != "2" {
		t.Errorf("first PR stack = %s want 2 (missing sorts last)", got)
	}
	if got := MappingGet(prSeq.Content[1], "stack").Value; got != "1" {
		t.Errorf("second PR stack = %s want 1", got)
	}
}

func TestCompleteTrackingMissingURLFails(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    prs:
      - stack: 1
`)
	if err := CompleteTracking(doc); err == nil || !strings.Contains(err.Error(), "url") {
		t.Fatalf("want url error, got %v", err)
	}
}

func TestCompleteTrackingMissingFeatureNameFails(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - archived: false
    prs: []
`)
	if err := CompleteTracking(doc); err == nil || !strings.Contains(err.Error(), "name") {
		t.Fatalf("want name error, got %v", err)
	}
}

// Completion is idempotent through a decode/encode round trip.
func TestCompleteTrackingIdempotent(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
`)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("first: %v", err)
	}
	first := encodeDocForComplete(t, doc)
	doc2 := mustParseDocForComplete(t, first)
	if err := CompleteTracking(doc2); err != nil {
		t.Fatalf("second: %v", err)
	}
	second := encodeDocForComplete(t, doc2)
	if first != second {
		t.Errorf("not idempotent\n--- first ---\n%s\n--- second ---\n%s", first, second)
	}
}

// Flow-style hand entry expands to block style with comments and decodes.
func TestCompleteTrackingFlowStyleEntry(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    prs: [{url: "https://github.com/a/b/pull/1", stack: 1}]
`)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking: %v", err)
	}
	got := encodeDocForComplete(t, doc)
	if !strings.Contains(got, "# self_reviewed_at:") {
		t.Errorf("flow entry missing commented keys\n%s", got)
	}
	tr, err := func() (Tracking, error) {
		f := &NodeFile{doc: mustParseDocForComplete(t, got)}
		return DecodeTracking(f)
	}()
	if err != nil {
		t.Fatalf("decode completed: %v\n%s", err, got)
	}
	if len(tr.Features) != 1 || len(tr.Features[0].PRs) != 1 || tr.Features[0].PRs[0].Stack != 1 {
		t.Fatalf("decoded = %+v", tr)
	}
}

// User's own comments survive; hand-written commented optional line kept once.
func TestCompleteTrackingPreservesUserComments(t *testing.T) {
	doc := mustParseDocForComplete(t, `# my file note
tracking_version: 1 # schema version
features:
  # the big one
  - name: F # feature note
    prs:
      - url: https://github.com/a/b/pull/1 # api work
        stack: 1
        # self_reviewed_at: 2026-06-01T00:00:00Z # my own reminder
`)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking: %v", err)
	}
	got := encodeDocForComplete(t, doc)
	for _, want := range []string{"# my file note", "# the big one", "# my own reminder"} {
		if !strings.Contains(got, want) {
			t.Errorf("user comment %q lost\n%s", want, got)
		}
	}
	if n := strings.Count(got, "self_reviewed_at:"); n != 1 {
		t.Errorf("self_reviewed_at occurrences = %d want 1\n%s", n, got)
	}
}

// Every spec field is complete: Commented fields carry example+comment,
// Active fields carry a working default, a caller value (by dotted
// path), or an Example placeholder. Walks root fields too.
func TestTrackingSpecsComplete(t *testing.T) {
	callerSupplied := map[string]bool{
		"features[].name":        true,
		"features[].prs[].url":   true,
		"features[].prs[].stack": true,
	}
	var walk func(fields []TrackingField, path string)
	walk = func(fields []TrackingField, path string) {
		for _, f := range fields {
			p := f.Key
			if path != "" {
				p = path + "." + f.Key
			}
			switch f.Mode {
			case FieldCommented:
				if len(f.Children) == 0 && !f.Dynamic && f.Example == "" {
					t.Errorf("%s: commented leaf field needs Example", p)
				}
				if f.Dynamic && f.ElemSchema == nil {
					t.Errorf("%s: dynamic field needs ElemSchema", p)
				}
				if f.Comment == "" {
					t.Errorf("%s: commented field needs Comment", p)
				}
			case FieldActive:
				if f.Default != nil {
					if f.Default() == nil {
						t.Errorf("%s: Default() returned nil", p)
					}
				} else if !callerSupplied[p] && f.Example == "" {
					t.Errorf("%s: active field needs Default, caller value, or Example placeholder", p)
				}
			default:
				t.Errorf("%s: unknown mode %d", p, f.Mode)
			}
			if f.Dynamic && f.Mode != FieldCommented {
				t.Errorf("%s: dynamic field must be FieldCommented (Mode=%d)", p, f.Mode)
			}
			childPath := p
			if f.Seq {
				childPath = p + "[]"
			}
			walk(f.Children, childPath)
		}
	}
	walk(TrackingRootFields, "")
	walk(TrackingFeatureFields, "features[]")
	walk(TrackingPRFields, "features[].prs[]")
	walk(TrackingReminderFields, "reminder")
}

// Derived unknown-key schema includes every spec key at every level.
func TestTrackingSchemaDerivedFromSpecs(t *testing.T) {
	text := `tracking_version: 1
features:
  - name: F
    archived: false
    reminder: {timeout_hours: 1, repeat_hours: 2}
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1
        self_reviewed_at: 2026-01-01T00:00:00Z
        team_asked_at: 2026-01-01T00:00:00Z
        snoozed_until: 2026-01-01T00:00:00Z
        reminder: {timeout_hours: 1, repeat_hours: 2}
`
	doc := mustParseDocForComplete(t, text)
	if unknown := UnknownTrackingKeys(doc); len(unknown) != 0 {
		t.Fatalf("unknown keys from derived schema: %v", unknown)
	}
}

// Generic completer path: a synthetic future field appears with no
// completer code change.
func TestCompleteMappingSyntheticFutureField(t *testing.T) {
	m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
		StringNode("url"), StringNode("https://github.com/a/b/pull/1"),
		StringNode("stack"), IntNode(1),
	}}
	fields := []TrackingField{
		{Key: "url", Mode: FieldActive},
		{Key: "stack", Mode: FieldActive},
		{Key: "future_key", Mode: FieldCommented, Example: "x", Comment: "future"},
	}
	completeMapping(m, fields)
	doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{m}}
	got := encodeDocForComplete(t, doc)
	if !strings.Contains(got, "# future_key: x") {
		t.Errorf("synthetic future field missing\n%s", got)
	}
}

// UpdateTracking hook: hand-added minimal entry is completed on disk by
// an unrelated no-op mutation.
func TestUpdateTrackingCompletesHandAddedEntry(t *testing.T) {
	s := newTestStore(t)
	writeTestFile(t, s.TrackingPath(), `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
`)
	loaded, err := s.LoadTracking()
	if err != nil {
		t.Fatalf("LoadTracking: %v", err)
	}
	if err := s.UpdateTracking(loaded, func(doc *yaml.Node) error { return nil }); err != nil {
		t.Fatalf("UpdateTracking: %v", err)
	}
	got := readTestFile(t, s.TrackingPath())
	for _, want := range []string{"archived: false", "# self_reviewed_at:", "# reminder:"} {
		if !strings.Contains(got, want) {
			t.Errorf("saved file missing %q\n%s", want, got)
		}
	}
}

// Hand commented line before the dash is collected once, not duplicated.
func TestCompleteTrackingHandLineBeforeDashNotDuplicated(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    prs:
      # team_asked_at: 2020-01-01T00:00:00Z # hand note
      - url: https://github.com/a/b/pull/1
        stack: 1
`)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking: %v", err)
	}
	got := encodeDocForComplete(t, doc)
	if n := strings.Count(got, "team_asked_at:"); n != 1 {
		t.Errorf("team_asked_at occurrences = %d want 1\n%s", n, got)
	}
	if !strings.Contains(got, "hand note") {
		t.Errorf("hand note lost\n%s", got)
	}
}

// Prose mentioning a non-field key at this level is preserved.
func TestCompleteTrackingPreservesProseMentioningOtherKeys(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  # url: see ticket ABC-1 for background
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1
`)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking: %v", err)
	}
	got := encodeDocForComplete(t, doc)
	if !strings.Contains(got, "# url: see ticket ABC-1") {
		t.Errorf("prose comment lost\n%s", got)
	}
}

// Empty reminder block becomes commented block, not flow braces.
func TestCompleteTrackingEmptyReminderBlock(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1
        reminder: {}
`)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking: %v", err)
	}
	got := encodeDocForComplete(t, doc)
	if strings.Contains(got, "reminder: {") {
		t.Errorf("empty reminder rendered as flow braces\n%s", got)
	}
	if !strings.Contains(got, "# reminder:") {
		t.Errorf("commented reminder block missing\n%s", got)
	}
}

// Whole-document flow style expands to block style.
func TestCompleteTrackingFlowDocumentExpands(t *testing.T) {
	doc := mustParseDocForComplete(t, "tracking_version: 1\nfeatures: [{name: F, prs: [{url: \"https://github.com/a/b/pull/1\", stack: 1}]}]\n")
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking: %v", err)
	}
	got := encodeDocForComplete(t, doc)
	if strings.Contains(got, "[{") {
		t.Errorf("flow style survived\n%s", got)
	}
	if !strings.Contains(got, "- name: F") || !strings.Contains(got, "# self_reviewed_at:") {
		t.Errorf("block completion missing\n%s", got)
	}
}

func TestCompleteTrackingDuplicateKeyFails(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    archived: false
    archived: true
    prs: []
`)
	if err := CompleteTracking(doc); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("want duplicate error, got %v", err)
	}
}

func TestCompleteTrackingWrongTypeReminderFails(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1
        reminder: soon
`)
	if err := CompleteTracking(doc); err == nil || !strings.Contains(err.Error(), "reminder") {
		t.Fatalf("want reminder type error, got %v", err)
	}
}

// Hand-deleted commented template line is restored on next completion.
func TestCompleteTrackingRestoresDeletedCommentLine(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1
`)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("first: %v", err)
	}
	first := encodeDocForComplete(t, doc)
	lines := strings.Split(first, "\n")
	var kept []string
	for _, l := range lines {
		if strings.Contains(l, "# team_asked_at:") {
			continue
		}
		kept = append(kept, l)
	}
	doc2 := mustParseDocForComplete(t, strings.Join(kept, "\n"))
	if err := CompleteTracking(doc2); err != nil {
		t.Fatalf("second: %v", err)
	}
	got := encodeDocForComplete(t, doc2)
	if !strings.Contains(got, "# team_asked_at:") {
		t.Errorf("deleted commented line not restored\n%s", got)
	}
}

// Synthetic Active field with Example but no Default renders a commented
// placeholder instead of vanishing.
func TestCompleteMappingActiveNoDefaultPlaceholder(t *testing.T) {
	m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
		StringNode("url"), StringNode("https://github.com/a/b/pull/1"),
	}}
	fields := []TrackingField{
		{Key: "url", Mode: FieldActive},
		{Key: "future_stack", Mode: FieldActive, Example: "3"},
	}
	completeMapping(m, fields)
	doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{m}}
	got := encodeDocForComplete(t, doc)
	if !strings.Contains(got, "# future_stack: 3") {
		t.Errorf("active placeholder missing\n%s", got)
	}
}

// Hand line trailing after blank lines is collected once, not stranded.
func TestCompleteTrackingTrailingHandLineAfterBlanks(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1


        # team_asked_at: 2020-01-01T00:00:00Z # trailing hand note
`)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking: %v", err)
	}
	got := encodeDocForComplete(t, doc)
	if n := strings.Count(got, "team_asked_at:"); n != 1 {
		t.Errorf("team_asked_at occurrences = %d want 1\n%s", n, got)
	}
	if !strings.Contains(got, "trailing hand note") {
		t.Errorf("trailing hand note lost\n%s", got)
	}
}

// A1: completer is opaque inside vars/hooks/schedules — comments,
// file order, and flow style inside the blocks survive byte-for-byte;
// only entry-level order follows the registry.
func TestCompleteTrackingDynamicOpacity(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    hooks:
      ci_failed: # hook comment kept
        - command: "echo b" # b note
        - command: "echo a"
      all_ci_passed:
        - command: "echo first"
          mode: feature
    vars: &shared
      # zeta comment
      zeta: 007
      alpha: 1.0 # alpha note
    schedules:
      zeta_sched: {cron: "0 9 * * *", actions: [{command: "echo z"}]}
      alpha_sched:
        cron: "0 8 * * *"
        # sched comment inside
        actions:
          - command: "echo a"
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1
        vars: *shared
        hooks:
          ci_failed:
            - command: "echo pr"
        schedules:
          daily: {cron: "0 9 * * 1-5", actions: [{command: "echo daily"}]}
`)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking: %v", err)
	}
	got := encodeDocForComplete(t, doc)
	for _, want := range []string{
		"# hook comment kept", "# b note", "# zeta comment",
		"alpha: 1.0 # alpha note", "# sched comment inside",
		"vars: &shared", "vars: *shared",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("completed output missing %q\n%s", want, got)
		}
	}
	idx := func(s string) int { return strings.Index(got, s) }
	if !(idx("zeta: 007") < idx("alpha: 1.0")) {
		t.Errorf("vars order inside block changed\n%s", got)
	}
	if !(idx("ci_failed:") < idx("all_ci_passed:")) {
		t.Errorf("hook event order inside block changed\n%s", got)
	}
	if !(idx("zeta_sched:") < idx("alpha_sched:")) {
		t.Errorf("schedule order inside block changed\n%s", got)
	}
	// Idempotent through a round trip.
	doc2 := mustParseDocForComplete(t, got)
	if err := CompleteTracking(doc2); err != nil {
		t.Fatalf("second CompleteTracking: %v", err)
	}
	if got2 := encodeDocForComplete(t, doc2); got2 != got {
		t.Errorf("not idempotent\n--- first ---\n%s\n--- second ---\n%s", got, got2)
	}
}

// A1: empty dynamic blocks are deleted and the commented template
// lines return (same rule as empty reminder:).
func TestCompleteTrackingDynamicEmptyBlockDeleted(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    vars: {}
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1
        vars: {}
        hooks: {}
        schedules: {}
`)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking: %v", err)
	}
	got := encodeDocForComplete(t, doc)
	for _, bad := range []string{"vars: {", "hooks: {", "schedules: {"} {
		if strings.Contains(got, bad) {
			t.Errorf("empty block %q survived\n%s", bad, got)
		}
	}
	for _, want := range []string{
		"# vars:  # optional: custom variables passed to hook actions (PR > feature > global)",
		"# hooks:  # optional: per-entry actions (command or notify) per event (run after global+feature scopes)",
		"# schedules:  # optional: cron schedules owned by this entry; actions are command or notify (see SPEC section 8.7)",
	} {
		if n := strings.Count(got, want); n != 2 {
			t.Errorf("template %q count = %d want 2 (feature+PR)\n%s", want, n, got)
		}
	}
}

// A1: hand-added partial dynamic blocks are left exactly as written;
// absent sibling fields still get their commented templates.
func TestCompleteTrackingDynamicPartialBlocksUntouched(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    hooks: {ci_failed: [{command: "echo x"}]}
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1
        vars: {only: 1}
`)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking: %v", err)
	}
	got := encodeDocForComplete(t, doc)
	for _, want := range []string{
		`hooks: {ci_failed: [{command: "echo x"}]}`,
		"vars: {only: 1}",
		"# vars:  # optional: custom variables passed to hook actions (PR > feature > global)",
		"# schedules:  # optional: cron schedules owned by this entry; actions are command or notify (see SPEC section 8.7)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("completed output missing %q\n%s", want, got)
		}
	}
	// Feature has no vars block: its template appears once there; PR
	// has real vars so only the feature template is commented.
	if n := strings.Count(got, "# vars:"); n != 1 {
		t.Errorf("commented vars count = %d want 1 (feature only)\n%s", n, got)
	}
}

// A1: duplicate literal keys inside vars, hook event keys, and
// schedule names each fail the save.
func TestCompleteTrackingDynamicDuplicateFails(t *testing.T) {
	cases := map[string]string{
		"vars": `tracking_version: 1
features:
  - name: F
    vars:
      repo_path: /a
      repo_path: /b
    prs: []
`,
		"hooks": `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1
        hooks:
          ci_failed:
            - command: "echo 1"
          ci_failed:
            - command: "echo 2"
`,
		"schedules": `tracking_version: 1
features:
  - name: F
    schedules:
      daily:
        cron: "0 9 * * *"
        actions:
          - command: "echo 1"
      daily:
        cron: "0 10 * * *"
        actions:
          - command: "echo 2"
    prs: []
`,
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			doc := mustParseDocForComplete(t, text)
			if err := CompleteTracking(doc); err == nil || !strings.Contains(err.Error(), "duplicate") {
				t.Fatalf("want duplicate error, got %v", err)
			}
		})
	}
}

// A1: a duplicate var key fails the save and writes nothing to disk.
func TestUpdateTrackingDynamicDuplicateWritesNothing(t *testing.T) {
	s := newTestStore(t)
	original := `tracking_version: 1
features:
  - name: F
    vars:
      repo_path: /a
      repo_path: /b
    prs:
      - url: https://github.com/a/b/pull/1
`
	writeTestFile(t, s.TrackingPath(), original)
	loaded, err := s.LoadTracking()
	if err != nil {
		t.Fatalf("LoadTracking: %v", err)
	}
	if err := s.UpdateTracking(loaded, func(doc *yaml.Node) error { return nil }); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("want duplicate error, got %v", err)
	}
	if got := readTestFile(t, s.TrackingPath()); got != original {
		t.Errorf("file changed on failed save\n--- got ---\n%s\n--- want ---\n%s", got, original)
	}
}

// A1: struct decode keeps vars verbatim as nodes and fills
// HookConfig.Mode / ScheduleConfig fields.
func TestDecodeTrackingDynamicFields(t *testing.T) {
	text := `tracking_version: 1
features:
  - name: F
    vars:
      leading_zero: 007
      ratio: 1.0
      day: 2026-01-01
      emails: [abc@x.com, pqr@x.com]
      nothing: null
      nested: {b: 2, a: 1}
    hooks:
      all_ci_passed:
        - command: "echo feat"
          timeout_seconds: 60
          mode: feature
    schedules:
      morning:
        cron: "0 9 * * 1-5"
        timezone: Asia/Kolkata
        mode: per_pr
        expiry: 1h
        actions:
          - command: "echo sched"
            timeout_seconds: 30
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1
        vars: {ws: ws-123}
        hooks:
          ci_failed:
            - command: "echo pr"
        schedules:
          daily: {cron: "0 9 * * *", actions: [{command: "echo daily"}]}
`
	f := &NodeFile{doc: mustParseDocForComplete(t, text)}
	tr, err := DecodeTracking(f)
	if err != nil {
		t.Fatalf("DecodeTracking: %v", err)
	}
	feat := tr.Features[0]
	for key, want := range map[string]string{
		"leading_zero": "007", "ratio": "1.0", "day": "2026-01-01",
	} {
		n := feat.Vars[key]
		if n == nil || n.Value != want {
			t.Errorf("vars[%q] = %+v want verbatim %q", key, n, want)
		}
	}
	if n := feat.Vars["emails"]; n == nil || n.Kind != yaml.SequenceNode || len(n.Content) != 2 || n.Content[1].Value != "pqr@x.com" {
		t.Errorf("vars[emails] = %+v", n)
	}
	if n := feat.Vars["nothing"]; n == nil || n.Tag != "!!null" {
		t.Errorf("vars[nothing] = %+v want null node (set, renders empty)", n)
	}
	if n := feat.Vars["nested"]; n == nil || n.Kind != yaml.MappingNode || len(n.Content) != 4 {
		t.Errorf("vars[nested] = %+v", n)
	}
	hk := feat.Hooks["all_ci_passed"]
	if len(hk) != 1 || hk[0].Mode != "feature" || hk[0].TimeoutSeconds == nil || *hk[0].TimeoutSeconds != 60 {
		t.Errorf("feature hooks = %+v", hk)
	}
	sc := feat.Schedules["morning"]
	if sc.Cron != "0 9 * * 1-5" || sc.Timezone != "Asia/Kolkata" || sc.Mode != "per_pr" ||
		len(sc.Actions) != 1 || sc.Actions[0].Command != "echo sched" || sc.Expiry != "1h" ||
		sc.Actions[0].TimeoutSeconds == nil || *sc.Actions[0].TimeoutSeconds != 30 {
		t.Errorf("feature schedule = %+v", sc)
	}
	pr := feat.PRs[0]
	if pr.Vars["ws"] == nil || pr.Vars["ws"].Value != "ws-123" {
		t.Errorf("PR vars = %+v", pr.Vars)
	}
	if hk := pr.Hooks["ci_failed"]; len(hk) != 1 || hk[0].Command != "echo pr" || hk[0].Mode != "" {
		t.Errorf("PR hooks = %+v", hk)
	}
	if sc := pr.Schedules["daily"]; sc.Cron != "0 9 * * *" || len(sc.Actions) != 1 || sc.Actions[0].Command != "echo daily" {
		t.Errorf("PR schedule = %+v", sc)
	}
	// Marshal round-trip keeps the verbatim scalar.
	out, err := yaml.Marshal(feat.Vars)
	if err != nil {
		t.Fatalf("marshal vars: %v", err)
	}
	if !strings.Contains(string(out), "007") {
		t.Errorf("marshaled vars lost 007\n%s", out)
	}
}

// VarMap decode rejects non-scalar keys (they would collapse to "")
// and literal merge keys (<<), instead of silently renaming them.
func TestDecodeTrackingVarMapRejectsBadKeys(t *testing.T) {
	cases := map[string]struct {
		text string
		want string
	}{
		"non-scalar key": {
			text: "tracking_version: 1\nfeatures:\n  - name: F\n    vars:\n      ? [a, b]\n      : 1\n    prs: []\n",
			want: "non-scalar key",
		},
		"merge key": {
			text: "tracking_version: 1\nfeatures:\n  - name: F\n    vars:\n      <<: {a: 1}\n      b: 2\n    prs: []\n",
			want: `merge key "<<"`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := &NodeFile{doc: mustParseDocForComplete(t, tc.text)}
			if _, err := DecodeTracking(f); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q error, got %v", tc.want, err)
			}
		})
	}
}

// Regression: with >=2 PRs and a present schedules block on an early
// PR, generated template lines after the block re-attach inside the
// opaque subtree on reparse. Completion must stay idempotent:
// second encode byte-equals first, each template line once per PR,
// and genuine owner comments inside schedules survive.
func TestCompleteTrackingDynamicIdempotentMultiPR(t *testing.T) {
	doc := mustParseDocForComplete(t, `tracking_version: 1
features:
  - name: F
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1
        schedules:
          daily:
            # self_reviewed_at: see ticket ABC-1
            cron: "0 9 * * *"
            actions:
              - command: "echo daily" # owner sched note
      - url: https://github.com/a/b/pull/2
        stack: 2
`)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("first CompleteTracking: %v", err)
	}
	first := encodeDocForComplete(t, doc)
	doc2 := mustParseDocForComplete(t, first)
	if err := CompleteTracking(doc2); err != nil {
		t.Fatalf("second CompleteTracking: %v", err)
	}
	second := encodeDocForComplete(t, doc2)
	if first != second {
		t.Errorf("not idempotent\n--- first ---\n%s\n--- second ---\n%s", first, second)
	}
	for _, want := range []string{
		"# self_reviewed_at: 2026-01-01T00:00:00Z  # optional: when you finished self-review",
		"# team_asked_at: 2026-01-01T00:00:00Z  # optional: when you asked/re-asked reviewers",
		"# snoozed_until: 2026-01-01T00:00:00Z  # optional: suppress reminder_due until this time",
		"# reminder:  # optional: reminder override for this PR",
	} {
		if n := strings.Count(second, want); n != 2 {
			t.Errorf("template line %q count = %d want 2 (once per PR)\n%s", want, n, second)
		}
	}
	if n := strings.Count(second, "# owner sched note"); n != 1 {
		t.Errorf("owner comment inside schedules count = %d want 1\n%s", n, second)
	}
	if n := strings.Count(second, "# self_reviewed_at: see ticket ABC-1"); n != 1 {
		t.Errorf("lookalike owner comment inside schedules count = %d want 1\n%s", n, second)
	}
}

// Completer error on save writes nothing to disk.
func TestUpdateTrackingCompleterErrorWritesNothing(t *testing.T) {
	s := newTestStore(t)
	original := `tracking_version: 1
features:
  - name: F
    prs:
      - stack: 1
`
	writeTestFile(t, s.TrackingPath(), original)
	loaded, err := s.LoadTracking()
	if err != nil {
		t.Fatalf("LoadTracking: %v", err)
	}
	if err := s.UpdateTracking(loaded, func(doc *yaml.Node) error { return nil }); err == nil {
		t.Fatal("want completer error for missing url")
	}
	if got := readTestFile(t, s.TrackingPath()); got != original {
		t.Errorf("file changed on failed save\n--- got ---\n%s\n--- want ---\n%s", got, original)
	}
}
