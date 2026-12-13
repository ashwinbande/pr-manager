package tui

// Issue #17: feature icon render, preset row colour, and J/K
// feature-move keys (persisted, edge no-op, j/k unchanged).

import (
	"os"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func keyMsg(r rune) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
}

func featureRowModel(t *testing.T, icon, color string) (Model, row) {
	t.Helper()
	m := loadedMouseModel(t, 100, 24)
	if len(m.view.Features) == 0 {
		t.Fatal("fixture has no features")
	}
	m.view.Features[0].Icon = icon
	m.view.Features[0].Color = color
	m.rebuildRows()
	for _, r := range m.rows {
		if r.kind == rowFeature {
			return m, r
		}
	}
	t.Fatal("no feature row")
	return m, row{}
}

func TestFeatureLineShowsIconAndRowColor(t *testing.T) {
	forceRenderer(t, true) // dark: red preset bg = 52, selection bg = 236
	m, r := featureRowModel(t, "🚀", "red")

	line := m.featureLine(r, 90, false)
	if !strings.Contains(line, "🚀") {
		t.Fatalf("feature line missing icon: %q", line)
	}
	if !strings.Contains(line, "48;5;52") {
		t.Fatalf("feature line missing red row bg 52: %q", line)
	}

	// Selected: selection background wins so the row stays
	// distinguishable; icon still shows.
	sel := m.featureLine(r, 90, true)
	if !strings.Contains(sel, "🚀") || !strings.Contains(sel, "48;5;236") {
		t.Fatalf("selected feature line = %q, want icon + sel bg 236", sel)
	}
	if strings.Contains(sel, "48;5;52") {
		t.Fatalf("selected feature line lost selection to preset bg: %q", sel)
	}

	// Unset icon/color render as before: no icon text, no preset bg.
	m2, r2 := featureRowModel(t, "", "")
	plain := m2.featureLine(r2, 90, false)
	if strings.Contains(plain, "🚀") || strings.Contains(plain, "48;5;52") {
		t.Fatalf("undecorated feature line = %q, want plain", plain)
	}

	// Invalid hand-edited values fall back: no icon, default bg.
	m3, r3 := featureRowModel(t, "not-an-emoji", "pink")
	fb := m3.featureLine(r3, 90, false)
	if strings.Contains(fb, "not-an-emoji") || strings.Contains(fb, "48;5;52") {
		t.Fatalf("invalid decoration leaked into render: %q", fb)
	}

	// Table mode (the default first view): the merged group line
	// carries the preset bg across its trailing pad, and selection
	// still wins over the preset.
	tab := m.groupTableLine(r, 90, false)
	if !strings.Contains(tab, "🚀") || !strings.Contains(tab, "48;5;52") {
		t.Fatalf("table group line = %q, want icon + red bg 52", tab)
	}
	tabSel := m.groupTableLine(r, 90, true)
	if !strings.Contains(tabSel, "48;5;236") || strings.Contains(tabSel, "48;5;52") {
		t.Fatalf("selected table group line = %q, want sel bg 236 only", tabSel)
	}
}

func TestFooterJKSegmentClicks(t *testing.T) {
	m := loadedMouseModel(t, 160, 24)
	start := -1
	for _, s := range m.footerSegments() {
		if strings.HasPrefix(s.text, "J/K") {
			start = s.start
			break
		}
	}
	if start < 0 {
		t.Fatalf("no J/K footer segment in %v", m.footerSegments())
	}
	left, ok := m.footerKeyAt(start)
	if !ok || left.String() != "J" {
		t.Fatalf("footer J/K left click = %q ok=%v, want J", left.String(), ok)
	}
	right, ok := m.footerKeyAt(start + 3)
	if !ok || right.String() != "K" {
		t.Fatalf("footer J/K right click = %q ok=%v, want K", right.String(), ok)
	}
}

func TestMoveFeatureFromChildRowAndBottomEdge(t *testing.T) {
	m := loadedMouseModel(t, 100, 24)
	// The fixture's Canon feature may start Done-auto-collapsed;
	// expand it so its PR rows exist.
	if m.collapsed != nil {
		delete(m.collapsed, collapseKey{feature: "Canon timezone"})
	}
	m.rebuildRows()
	// Cursor on a PR row inside "Canon timezone" (second feature):
	// K must move that feature, not the cursor's feature row owner
	// by accident — row.feature carries it.
	found := false
	for i, r := range m.rows {
		if r.kind == rowPR && r.feature == "Canon timezone" {
			m.cursor = i
			found = true
			break
		}
	}
	if !found {
		t.Fatal("no PR row in Canon timezone fixture")
	}
	next, cmd := m.Update(keyMsg('K'))
	m = next.(Model)
	if cmd == nil {
		t.Fatal("K from PR row returned no cmd")
	}
	loaded, _ := m.Update(execMsg(t, cmd))
	m = loaded.(Model)
	if got := featureNames(m); got[0] != "Canon timezone" {
		t.Fatalf("features after child-row K = %v, want Canon first", got)
	}
	// J at the visible bottom edge: select the last feature, J = noop.
	for i, r := range m.rows {
		if r.kind == rowFeature && r.feature == "Never polled" {
			m.cursor = i
			break
		}
	}
	next, cmd = m.Update(keyMsg('J'))
	m = next.(Model)
	if cmd != nil {
		t.Fatalf("J at bottom returned cmd, want no-op")
	}
	if !strings.Contains(m.notice, "already at bottom") {
		t.Fatalf("J at bottom notice = %q, want 'already at bottom'", m.notice)
	}
}

func featureNames(m Model) []string {
	var out []string
	for _, f := range m.view.Features {
		out = append(out, f.Name)
	}
	return out
}

func TestMoveFeatureKeysPersistAndFollow(t *testing.T) {
	m := loadedMouseModel(t, 100, 24)
	names := featureNames(m)
	if len(names) < 3 || names[0] != "Entity resolution" || names[1] != "Canon timezone" {
		t.Fatalf("fixture features = %v", names)
	}
	// Select the second feature's feature row.
	for i, r := range m.rows {
		if r.kind == rowFeature && r.feature == "Canon timezone" {
			m.cursor = i
			break
		}
	}
	if got := m.selectedRow(); got == nil || got.feature != "Canon timezone" {
		t.Fatalf("selection = %+v, want Canon timezone", got)
	}

	// K moves the feature up one step and persists immediately.
	next, cmd := m.Update(keyMsg('K'))
	m = next.(Model)
	if cmd == nil {
		t.Fatal("K returned no cmd (reload expected)")
	}
	loaded, _ := m.Update(execMsg(t, cmd))
	m = loaded.(Model)
	if got, want := featureNames(m), []string{"Canon timezone", "Entity resolution", "Never polled"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("features after K = %v, want %v", got, want)
	}
	if sel := m.selectedRow(); sel == nil || sel.feature != "Canon timezone" {
		t.Fatalf("cursor did not follow moved feature: %+v", sel)
	}
	// Persisted in tracking.yaml (survives restart = fresh load).
	if st := m.store; st != nil {
		content, err := os.ReadFile(st.TrackingPath())
		if err != nil {
			t.Fatalf("read tracking: %v", err)
		}
		if !(strings.Index(string(content), "name: Canon timezone") < strings.Index(string(content), "name: Entity resolution")) {
			t.Fatalf("tracking.yaml order not persisted:\n%s", content)
		}
	}

	// K at the top edge: no-op notice, order unchanged.
	next, cmd = m.Update(keyMsg('K'))
	m = next.(Model)
	if cmd != nil {
		t.Fatalf("K at top returned cmd %v, want no-op", cmd)
	}
	if !strings.Contains(m.notice, "already at top") {
		t.Fatalf("K at top notice = %q, want 'already at top'", m.notice)
	}
	if got := featureNames(m); got[0] != "Canon timezone" {
		t.Fatalf("features after edge K = %v, want Canon first", got)
	}

	// J moves it back down.
	next, cmd = m.Update(keyMsg('J'))
	m = next.(Model)
	loaded, _ = m.Update(execMsg(t, cmd))
	m = loaded.(Model)
	if got := featureNames(m); got[0] != "Entity resolution" || got[1] != "Canon timezone" {
		t.Fatalf("features after J = %v, want original order", got)
	}

	// Plain j/k still only move the cursor (order untouched):
	// cursor is on Canon timezone's feature row; k goes to the row
	// above, j returns — order must not change.
	before := strings.Join(featureNames(m), ",")
	next, _ = m.Update(keyMsg('k'))
	m = next.(Model)
	next, _ = m.Update(keyMsg('j'))
	m = next.(Model)
	if got := strings.Join(featureNames(m), ","); got != before {
		t.Fatalf("j/k changed feature order: %q -> %q", before, got)
	}
}
