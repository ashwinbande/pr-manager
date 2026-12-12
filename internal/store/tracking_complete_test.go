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
				if len(f.Children) == 0 && f.Example == "" {
					t.Errorf("%s: commented leaf field needs Example", p)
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
