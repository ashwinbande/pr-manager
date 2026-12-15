package core

// Issue #17: icon/color at create time (validation + storage),
// and MoveFeature persisted relative ordering.

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"pr-manager/internal/store"
)

func TestIconColorCreate(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)

	res, err := svc.CreateFeatureWithOptions("F", nil, CreateFeatureOptions{Icon: "🚀", Color: "red"})
	if err != nil {
		t.Fatalf("create with icon/color: %v", err)
	}
	if res.Feature.Icon != "🚀" || res.Feature.Color != "red" {
		t.Fatalf("view icon/color = %q/%q, want 🚀/red", res.Feature.Icon, res.Feature.Color)
	}
	got := readFile(t, s.TrackingPath())
	// yaml.v3 escapes the emoji on write (\U0001F680); it decodes
	// back to 🚀 (view check above), and hand-written literal
	// emoji decode the same way.
	if !strings.Contains(got, "icon: \"\\U0001F680\"") || !strings.Contains(got, "color: red") {
		t.Fatalf("tracking.yaml missing icon/color:\n%s", got)
	}

	// Same values via create upsert = noop.
	res, err = svc.CreateFeatureWithOptions("F", nil, CreateFeatureOptions{Icon: "🚀", Color: "red"})
	if err != nil || !res.Noop {
		t.Fatalf("create upsert same icon/color = %+v err=%v, want noop", res, err)
	}
	// Creation-time only (issue #17): a different icon/color on an
	// existing feature is rejected — change by hand edit only.
	beforeChange := readFile(t, s.TrackingPath())
	if _, err := svc.CreateFeatureWithOptions("F", nil, CreateFeatureOptions{Icon: "🐢"}); err == nil || errExit(t, err) != 2 {
		t.Fatalf("create upsert changed icon err = %v, want exit 2", err)
	}
	if _, err := svc.CreateFeatureWithOptions("F", nil, CreateFeatureOptions{Color: "blue"}); err == nil || errExit(t, err) != 2 {
		t.Fatalf("create upsert changed color err = %v, want exit 2", err)
	}
	if got := readFile(t, s.TrackingPath()); got != beforeChange {
		t.Fatalf("tracking.yaml changed on rejected icon/color change:\n%s", got)
	}
	// List view carries them too.
	feats, err := svc.ListFeatures(false)
	if err != nil || len(feats) != 1 || feats[0].Icon != "🚀" || feats[0].Color != "red" {
		t.Fatalf("ListFeatures = %+v err=%v, want 🚀/red", feats, err)
	}
	// PR list entries (TUI source) carry them.
	view, err := svc.ListPRs(PRListFilter{})
	if err != nil {
		t.Fatalf("ListPRs: %v", err)
	}
	if len(view.Features) != 1 || view.Features[0].Icon != "🚀" || view.Features[0].Color != "red" {
		t.Fatalf("ListPRs features = %+v, want 🚀/red", view.Features)
	}

	// Invalid values rejected exit 2, nothing written. The color
	// error must name the valid presets.
	before := readFile(t, s.TrackingPath())
	if _, err := svc.CreateFeatureWithOptions("G", nil, CreateFeatureOptions{Icon: "not-an-emoji"}); err == nil || errExit(t, err) != 2 {
		t.Fatalf("create bad icon err = %v, want exit 2", err)
	}
	if _, err := svc.CreateFeatureWithOptions("G", nil, CreateFeatureOptions{Icon: "🚀🚀"}); err == nil || errExit(t, err) != 2 {
		t.Fatalf("create two-emoji icon err = %v, want exit 2", err)
	}
	_, err = svc.CreateFeatureWithOptions("G", nil, CreateFeatureOptions{Color: "pink"})
	if err == nil || errExit(t, err) != 2 {
		t.Fatalf("create bad color err = %v, want exit 2", err)
	}
	if !strings.Contains(err.Error(), "red") || !strings.Contains(err.Error(), "gray") {
		t.Fatalf("bad color error %q should list valid presets", err.Error())
	}
	if _, err := svc.CreateFeatureWithOptions("G", nil, CreateFeatureOptions{Color: "#ff0000"}); err == nil || errExit(t, err) != 2 {
		t.Fatalf("create hex color err = %v, want exit 2", err)
	}
	if got := readFile(t, s.TrackingPath()); got != before {
		t.Fatalf("tracking.yaml changed on rejected values:\n%s", got)
	}
}

// Issue #28 changed the create default: a NEW feature created
// with no --icon/--color now gets a random pool icon and a preset
// color. A pre-existing/hand-written feature with no decoration
// keeps it unset (no active keys, empty view) across later saves.
func TestIconColorUnsetOmittedInFile(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	content := "tracking_version: 1\nfeatures:\n  - name: Plain\n    prs: []\n"
	if err := os.WriteFile(s.TrackingPath(), []byte(content), 0o644); err != nil {
		t.Fatalf("write plain tracking: %v", err)
	}
	// A later create rewrites the file (completer included); the
	// hand-written unset entry must stay unset.
	if _, err := svc.CreateFeature("Queued", nil); err != nil {
		t.Fatalf("create Queued: %v", err)
	}
	got := readFile(t, s.TrackingPath())
	plain := got[:strings.Index(got, "name: Queued")]
	// Commented template lines (# icon:) are fine; active keys are not.
	if strings.Contains(plain, "\n    icon:") || strings.Contains(plain, "\n    color:") {
		t.Fatalf("unset icon/color must not appear as active keys:\n%s", plain)
	}
	view, err := svc.ShowFeature("Plain")
	if err != nil {
		t.Fatalf("ShowFeature: %v", err)
	}
	if view.Icon != "" || view.Color != "" {
		t.Fatalf("unset view icon/color = %q/%q, want empty", view.Icon, view.Color)
	}
}

// Issue #28: create with no flags assigns a valid random icon and
// a valid preset color; the color never matches the first two
// non-archived features (seeded deterministically, top two stay
// top two because new features append at the end).
func TestRandomIconColorOnCreate(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	content := "tracking_version: 1\nfeatures:\n" +
		"  - name: Top\n    color: red\n    prs: []\n" +
		"  - name: Second\n    color: blue\n    prs: []\n" +
		"  - name: Third\n    color: green\n    prs: []\n"
	if err := os.WriteFile(s.TrackingPath(), []byte(content), 0o644); err != nil {
		t.Fatalf("write seeded tracking: %v", err)
	}
	inPool := map[string]bool{}
	for _, icon := range store.FeatureIconPool {
		inPool[icon] = true
	}
	for i := 0; i < 20; i++ {
		name := fmt.Sprintf("New%d", i)
		res, err := svc.CreateFeatureWithOptions(name, nil, CreateFeatureOptions{})
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		if res.Feature.Icon == "" || !inPool[res.Feature.Icon] {
			t.Fatalf("create %s icon = %q, want a pool icon", name, res.Feature.Icon)
		}
		if res.Feature.Color == "red" || res.Feature.Color == "blue" {
			t.Fatalf("create %s color = %q, must exclude top-two colors red/blue", name, res.Feature.Color)
		}
		if res.Feature.Color == "" || !store.ValidColor(res.Feature.Color) {
			t.Fatalf("create %s color = %q, want a preset color", name, res.Feature.Color)
		}
	}
	// Upsert without flags changes no icon/color and is a noop.
	before := readFile(t, s.TrackingPath())
	view, err := svc.ShowFeature("New0")
	if err != nil {
		t.Fatalf("ShowFeature New0: %v", err)
	}
	res, err := svc.CreateFeatureWithOptions("New0", nil, CreateFeatureOptions{})
	if err != nil || !res.Noop {
		t.Fatalf("upsert New0 no flags = %+v err=%v, want noop", res, err)
	}
	if res.Feature.Icon != view.Icon || res.Feature.Color != view.Color {
		t.Fatalf("upsert changed decoration: %q/%q -> %q/%q", view.Icon, view.Color, res.Feature.Icon, res.Feature.Color)
	}
	if got := readFile(t, s.TrackingPath()); got != before {
		t.Fatalf("tracking.yaml changed on flagless upsert:\n%s", got)
	}
	// Partial flags: explicit color wins, icon still randomized.
	res, err = svc.CreateFeatureWithOptions("Partial", nil, CreateFeatureOptions{Color: "red"})
	if err != nil {
		t.Fatalf("create Partial: %v", err)
	}
	if res.Feature.Color != "red" {
		t.Fatalf("explicit color = %q, want red (explicit wins over exclusion)", res.Feature.Color)
	}
	if !inPool[res.Feature.Icon] {
		t.Fatalf("Partial icon = %q, want a pool icon", res.Feature.Icon)
	}
}

func TestMoveFeaturePersistsOrder(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	for _, name := range []string{"A", "B", "C"} {
		if _, err := svc.CreateFeature(name, nil); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}

	order := func() string {
		feats, err := svc.ListFeatures(false)
		if err != nil {
			t.Fatalf("ListFeatures: %v", err)
		}
		names := make([]string, len(feats))
		for i, f := range feats {
			names[i] = f.Name
		}
		return strings.Join(names, ",")
	}
	if got := order(); got != "A,B,C" {
		t.Fatalf("initial order = %q, want A,B,C", got)
	}

	// B up: swaps with A, persisted in tracking.yaml file order.
	res, err := svc.MoveFeature("B", -1)
	if err != nil || res.Noop {
		t.Fatalf("MoveFeature B up = %+v err=%v, want moved", res, err)
	}
	if got := order(); got != "B,A,C" {
		t.Fatalf("order after B up = %q, want B,A,C", got)
	}
	content := readFile(t, s.TrackingPath())
	if !(strings.Index(content, "name: B") < strings.Index(content, "name: A")) {
		t.Fatalf("tracking.yaml order not persisted:\n%s", content)
	}
	// CLI list and TUI list view read the same sequence.
	view, err := svc.ListPRs(PRListFilter{})
	if err != nil {
		t.Fatalf("ListPRs: %v", err)
	}
	var tuiNames []string
	for _, f := range view.Features {
		tuiNames = append(tuiNames, f.Name)
	}
	if got := strings.Join(tuiNames, ","); got != "B,A,C" {
		t.Fatalf("ListPRs order = %q, want B,A,C", got)
	}

	// B down twice: back past A, then past C.
	if _, err := svc.MoveFeature("B", 1); err != nil {
		t.Fatalf("MoveFeature B down: %v", err)
	}
	if _, err := svc.MoveFeature("B", 1); err != nil {
		t.Fatalf("MoveFeature B down again: %v", err)
	}
	if got := order(); got != "A,C,B" {
		t.Fatalf("order after B down x2 = %q, want A,C,B", got)
	}

	// Edges are no-ops (exit ok, nothing written).
	before := readFile(t, s.TrackingPath())
	res, err = svc.MoveFeature("A", -1)
	if err != nil || !res.Noop {
		t.Fatalf("MoveFeature A up at top = %+v err=%v, want noop", res, err)
	}
	res, err = svc.MoveFeature("B", 1)
	if err != nil || !res.Noop {
		t.Fatalf("MoveFeature B down at bottom = %+v err=%v, want noop", res, err)
	}
	if got := readFile(t, s.TrackingPath()); got != before {
		t.Fatalf("edge moves wrote the file:\n%s", got)
	}

	// Bad delta and unknown feature reject exit 2.
	if _, err := svc.MoveFeature("A", 2); err == nil || errExit(t, err) != 2 {
		t.Fatalf("MoveFeature delta 2 err = %v, want exit 2", err)
	}
	if _, err := svc.MoveFeature("nope", 1); err == nil || errExit(t, err) != 2 {
		t.Fatalf("MoveFeature unknown err = %v, want exit 2", err)
	}
}

// Review major 1: a move swaps with the nearest VISIBLE (same
// archived-flag) neighbour; archived entries between stay put.
func TestMoveFeatureSkipsArchivedNeighbour(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	for _, name := range []string{"B", "X", "C"} {
		if _, err := svc.CreateFeature(name, nil); err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
	}
	if _, err := svc.ArchiveFeature("X", true); err != nil {
		t.Fatalf("archive X: %v", err)
	}
	// Visible order B,C. J on B must swap B past C in ONE step
	// (not invisibly with archived X): file order becomes C,X,B.
	if _, err := svc.MoveFeature("B", 1); err != nil {
		t.Fatalf("MoveFeature B down: %v", err)
	}
	content := readFile(t, s.TrackingPath())
	ib, ix, ic := strings.Index(content, "name: B"), strings.Index(content, "name: X"), strings.Index(content, "name: C")
	if !(ic < ix && ix < ib) {
		t.Fatalf("file order after B down = C,X,B expected (C@%d X@%d B@%d):\n%s", ic, ix, ib, content)
	}
	feats, err := svc.ListFeatures(false)
	if err != nil {
		t.Fatalf("ListFeatures: %v", err)
	}
	if len(feats) != 2 || feats[0].Name != "C" || feats[1].Name != "B" {
		t.Fatalf("visible order = %+v, want C,B", feats)
	}
	// K on B swaps back past C in one step; X stays in the middle.
	if _, err := svc.MoveFeature("B", -1); err != nil {
		t.Fatalf("MoveFeature B up: %v", err)
	}
	content = readFile(t, s.TrackingPath())
	ib, ix, ic = strings.Index(content, "name: B"), strings.Index(content, "name: X"), strings.Index(content, "name: C")
	if !(ib < ix && ix < ic) {
		t.Fatalf("file order after B up = B,X,C expected (B@%d X@%d C@%d):\n%s", ib, ix, ic, content)
	}
	// B is now at the visible top: K is a noop even though nothing
	// precedes it in the file either way.
	res, err := svc.MoveFeature("B", -1)
	if err != nil || !res.Noop {
		t.Fatalf("MoveFeature B up at visible top = %+v err=%v, want noop", res, err)
	}
}

// Review round 2 M1: MoveFeature swaps by decoded index, not by
// name — duplicate names must swap the two distinct nodes (not
// self-swap), and alias name nodes must move normally.
func TestMoveFeatureDuplicateAndAliasNames(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	// Two features named Dup (hand edit; decode/validate do not
	// reject duplicates). Icons mark the nodes: first 🐢, second 🚀.
	content := "tracking_version: 1\nfeatures:\n" +
		"  - name: Dup\n    icon: \"🐢\"\n    prs: []\n" +
		"  - name: Dup\n    icon: \"🚀\"\n    prs: []\n" +
		"  - name: Bee\n    prs: []\n"
	if err := os.WriteFile(s.TrackingPath(), []byte(content), 0o644); err != nil {
		t.Fatalf("write dup tracking: %v", err)
	}
	res, err := svc.MoveFeature("Dup", 1)
	if err != nil {
		t.Fatalf("MoveFeature first Dup down: %v", err)
	}
	if res.Noop {
		t.Fatalf("duplicate-name move reported noop (self-swap?), want a real swap")
	}
	got := readFile(t, s.TrackingPath())
	// The completer escapes emoji on write: 🚀 = \U0001F680, 🐢 = \U0001F422.
	if !(strings.Index(got, "\\U0001F680") < strings.Index(got, "\\U0001F422")) {
		t.Fatalf("second Dup node did not move above the first:\n%s", got)
	}

	// Alias name: second entry's name is an anchor alias.
	svc2, s2, _ := newTestService(t, baseTime)
	content = "tracking_version: 1\nfeatures:\n" +
		"  - name: &nm Ay\n    prs: []\n" +
		"  - name: *nm\n    prs: []\n" +
		"  - name: Bee\n    prs: []\n"
	if err := os.WriteFile(s2.TrackingPath(), []byte(content), 0o644); err != nil {
		t.Fatalf("write alias tracking: %v", err)
	}
	res, err = svc2.MoveFeature("Ay", 1)
	if err != nil {
		t.Fatalf("MoveFeature alias-named Ay down: %v", err)
	}
	if res.Noop {
		t.Fatalf("alias-name move reported noop, want a real swap")
	}
	got = readFile(t, s2.TrackingPath())
	// The alias name node is materialized to a plain scalar on swap
	// (an alias cannot encode above its anchor): the plain Ay entry
	// must now precede the anchored Ay entry.
	if !(strings.Index(got, "name: Ay") < strings.Index(got, "name: &nm")) {
		t.Fatalf("alias entry did not swap above the anchored entry:\n%s", got)
	}
}

// Issue #17 migration: a hand-written pre-#17 file's list order IS
// the starting sequence; new features append at the end.
func TestMoveFeatureLegacyFileOrderIsSequence(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	content := "tracking_version: 1\nfeatures:\n" +
		"  - name: Cee\n    prs: []\n" +
		"  - name: Ay\n    prs: []\n" +
		"  - name: Bee\n    prs: []\n"
	if err := os.WriteFile(s.TrackingPath(), []byte(content), 0o644); err != nil {
		t.Fatalf("write legacy tracking: %v", err)
	}
	names := func() string {
		feats, err := svc.ListFeatures(false)
		if err != nil {
			t.Fatalf("ListFeatures: %v", err)
		}
		out := make([]string, len(feats))
		for i, f := range feats {
			out[i] = f.Name
		}
		return strings.Join(out, ",")
	}
	if got := names(); got != "Cee,Ay,Bee" {
		t.Fatalf("legacy order = %q, want Cee,Ay,Bee (file order kept)", got)
	}
	if _, err := svc.CreateFeature("Dee", nil); err != nil {
		t.Fatalf("create Dee: %v", err)
	}
	if got := names(); got != "Cee,Ay,Bee,Dee" {
		t.Fatalf("order after append = %q, want Cee,Ay,Bee,Dee", got)
	}
	if _, err := svc.MoveFeature("Ay", 1); err != nil {
		t.Fatalf("MoveFeature Ay down: %v", err)
	}
	if got := names(); got != "Cee,Bee,Ay,Dee" {
		t.Fatalf("order after Ay down = %q, want Cee,Bee,Ay,Dee", got)
	}
}
