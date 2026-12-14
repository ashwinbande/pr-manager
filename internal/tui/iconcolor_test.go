package tui

// Issue #17: feature icon render, preset row colour, and J/K
// feature-move keys (persisted, edge no-op, j/k unchanged).

import (
	"fmt"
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
	// Selected marker: rose ▌ (fg 211 on dark) instead of ›,
	// and plain segments bold on the selection background.
	if !strings.Contains(tabSel, "▌") || !strings.Contains(tabSel, "38;5;211") {
		t.Fatalf("selected table group line missing rose marker: %q", tabSel)
	}
	if !strings.Contains(tabSel, "1;48;5;236m") {
		t.Fatalf("selected table group line plain segments not bold: %q", tabSel)
	}
	if strings.Contains(tab, "▌") {
		t.Fatalf("unselected table group line leaked marker: %q", tab)
	}
}

// Feature colour tints the whole block: repo rows, PR rows
// (cells and separators), plain-tree PR rows, and the table
// rule lines under them. Rows come from rebuildRows (the real
// plumbing), plus a full-table render for rule ownership.
// Selection still wins on the row itself; undecorated features
// keep the old defaults.
func TestFeatureColorTintsWholeBlock(t *testing.T) {
	forceRenderer(t, true) // dark: red preset bg = 52, selection bg = 236, group bg = 238
	m, _ := featureRowModel(t, "🚀", "red")
	for k := range m.collapsed {
		delete(m.collapsed, k)
	}
	m.rebuildRows()
	// Child rows must carry the decorated feature's entry via
	// rebuildRows plumbing; hand-built rows would not catch a
	// regression that drops featureEntry there.
	var repoRow, prRow row
	haveRepo, havePR := false, false
	for _, r := range m.rows {
		if r.featureEntry == nil || r.featureEntry.Color != "red" {
			continue
		}
		if r.kind == rowRepo && !haveRepo {
			repoRow, haveRepo = r, true
		}
		if r.kind == rowPR && !havePR {
			prRow, havePR = r, true
		}
	}
	if !haveRepo || !havePR {
		t.Fatalf("rebuildRows child rows missing for decorated feature: repo=%v pr=%v rows=%d", haveRepo, havePR, len(m.rows))
	}
	now := m.now()
	cols := tableCols(160)

	repo := m.groupTableLine(repoRow, 90, false)
	if !strings.Contains(repo, "48;5;52") {
		t.Fatalf("repo table line missing red bg 52: %q", repo)
	}
	repoSel := m.groupTableLine(repoRow, 90, true)
	if !strings.Contains(repoSel, "48;5;236") || strings.Contains(repoSel, "48;5;52") {
		t.Fatalf("selected repo line = %q, want sel bg 236 only", repoSel)
	}

	tbl := m.prTableLine(prRow, cols, now, false)
	if strings.Count(tbl, "48;5;52") < 2 {
		t.Fatalf("pr table line missing tinted cells/separators (want >=2 x 48;5;52): %q", tbl)
	}
	tblSel := m.prTableLine(prRow, cols, now, true)
	if !strings.Contains(tblSel, "48;5;236") || strings.Contains(tblSel, "48;5;52") {
		t.Fatalf("selected pr table line = %q, want sel bg 236 only", tblSel)
	}
	// Selected PR row: rose ▌ marker in the num cell and bold
	// plain segments (bold+selBg sequence); neither leaks into
	// the unselected row.
	if !strings.Contains(tblSel, "▌") || !strings.Contains(tblSel, "38;5;211") || strings.Count(tblSel, "▌") != 1 {
		t.Fatalf("selected pr table line missing rose marker: %q", tblSel)
	}
	if !strings.Contains(tblSel, "1;48;5;236m") {
		t.Fatalf("selected pr table line plain segments not bold: %q", tblSel)
	}
	if strings.Contains(tbl, "▌") || strings.Contains(tbl, "38;5;211") {
		t.Fatalf("unselected pr table line leaked marker: %q", tbl)
	}

	plain := m.prLine(prRow, 140, now, false)
	if !strings.Contains(plain, "48;5;52") {
		t.Fatalf("plain pr line missing red bg 52: %q", plain)
	}

	bg, active := featurePresetBg(prRow.featureEntry)
	rule := tableRuleLineBg(cols, true, bg, active)
	if !active || !strings.Contains(rule, "48;5;52") {
		t.Fatalf("rule line missing red bg 52 (active=%v): %q", active, rule)
	}

	// Undecorated: clear the colour, rebuild, pull real rows.
	// PR row carries no preset bg; repo row keeps groupBg.
	m.view.Features[0].Color = ""
	m.rebuildRows()
	haveRepo, havePR = false, false
	for _, r := range m.rows {
		if r.kind == rowRepo && !haveRepo {
			repoRow, haveRepo = r, true
		}
		if r.kind == rowPR && !havePR {
			prRow, havePR = r, true
		}
	}
	if !haveRepo || !havePR {
		t.Fatalf("undecorated rebuildRows rows missing: repo=%v pr=%v", haveRepo, havePR)
	}
	if plain2 := m.prTableLine(prRow, cols, now, false); strings.Contains(plain2, "48;5;52") {
		t.Fatalf("undecorated pr table line leaked preset bg: %q", plain2)
	}
	if repo2 := m.groupTableLine(repoRow, 90, false); !strings.Contains(repo2, "48;5;238") {
		t.Fatalf("undecorated repo line = %q, want group bg 238 fallback", repo2)
	}

	// Full-table render: rule ownership end-to-end. Decorated
	// feature 0 (red) followed by undecorated feature 1.
	m.view.Features[0].Color = "red"
	m.rebuildRows()
	canonIdx, firstPRIdx := -1, -1
	for i, r := range m.rows {
		if r.kind == rowPR && firstPRIdx < 0 {
			firstPRIdx = i
		}
		if r.kind == rowFeature && canonIdx < 0 && r.feature != m.view.Features[0].Name {
			canonIdx = i
		}
	}
	if canonIdx < 0 || firstPRIdx < 0 {
		t.Fatalf("fixture rows missing second feature/pr: canon=%d pr=%d", canonIdx, firstPRIdx)
	}
	findIn := func(ls []string, substr string) int {
		for i, l := range ls {
			if strings.Contains(stripANSI([]byte(l)), substr) {
				return i
			}
		}
		return -1
	}
	isRuleLine := func(ls []string, i int) bool {
		return i >= 0 && i < len(ls) && strings.HasPrefix(strings.TrimSpace(stripANSI([]byte(ls[i]))), "─")
	}
	isPRLine := func(ls []string, i int) bool {
		return i >= 0 && i < len(ls) && strings.HasPrefix(strings.TrimSpace(stripANSI([]byte(ls[i]))), "#")
	}

	m.cursor = canonIdx // keep the decorated block unselected
	lines := strings.Split(m.renderTreeTableContent(180, 40), "\n")
	if len(lines) < 3 || !isRuleLine(lines, 1) {
		t.Fatalf("heading rule missing at lines[1] (lines=%d)", len(lines))
	}
	if strings.Contains(lines[1], "48;5;52") {
		t.Fatalf("heading rule must stay default, got preset bg: %q", lines[1])
	}
	entLn := findIn(lines, m.view.Features[0].Name)
	repoLn := findIn(lines, repoRow.repo)
	prLn := findIn(lines, fmt.Sprintf("#%d", prRow.pr.Number))
	canonLn := findIn(lines, m.rows[canonIdx].feature)
	if entLn < 0 || repoLn < 0 || prLn < 0 || canonLn < 0 {
		t.Fatalf("rendered lines missing: header=%d repo=%d pr=%d canon=%d", entLn, repoLn, prLn, canonLn)
	}
	for _, tc := range []struct {
		name string
		idx  int
	}{{"feature header", entLn}, {"repo row", repoLn}, {"pr row", prLn}} {
		if !strings.Contains(lines[tc.idx], "48;5;52") {
			t.Fatalf("%s line missing red bg 52: %q", tc.name, lines[tc.idx])
		}
	}
	if strings.Contains(lines[canonLn], "48;5;52") {
		t.Fatalf("undecorated feature header leaked red bg: %q", lines[canonLn])
	}
	// Junction rule between consecutive PR rows: ┼ + preset bg.
	junction := false
	for i := 0; i+2 < len(lines); i++ {
		if isPRLine(lines, i) && isPRLine(lines, i+2) {
			if !isRuleLine(lines, i+1) || !strings.Contains(lines[i+1], "┼") || !strings.Contains(lines[i+1], "48;5;52") {
				t.Fatalf("junction rule wrong: %q", lines[i+1])
			}
			junction = true
			break
		}
	}
	if !junction {
		t.Fatal("no consecutive PR rows in full-table render")
	}
	// Feature-boundary rule above the second feature: ▁ hairline
	// (no ┼, no ─), preset of the row above (decorated block).
	// Intra-block rules stay ─ (rule under the feature header).
	if canonLn == 0 || !strings.HasPrefix(strings.TrimSpace(stripANSI([]byte(lines[canonLn-1]))), "▁") {
		t.Fatal("no ▁ boundary hairline above second feature header")
	}
	boundary := stripANSI([]byte(lines[canonLn-1]))
	if strings.Contains(boundary, "┼") || strings.Contains(boundary, "─") || !strings.Contains(lines[canonLn-1], "48;5;52") {
		t.Fatalf("boundary hairline = %q, want ▁ only with red bg", lines[canonLn-1])
	}
	if entLn+1 >= len(lines) || !isRuleLine(lines, entLn+1) {
		t.Fatal("intra-block rule under feature header must stay ─")
	}
	// Exact-fill filler, when the window fills: last line is a
	// rule carrying the last rendered row's feature preset.
	rowsVis := tableContentRowsVisible(40)
	start := m.treeWindowStart(rowsVis)
	if len(lines) == 40 && start+rowsVis <= len(m.rows) {
		last := m.rows[start+rowsVis-1]
		lastLn := lines[len(lines)-1]
		if !isRuleLine(lines, len(lines)-1) {
			t.Fatalf("expected filler rule as last line: %q", lastLn)
		}
		if got, want := strings.Contains(lastLn, "48;5;52"), last.feature == m.view.Features[0].Name; got != want {
			t.Fatalf("filler rule bg wrong for last row feature %q: %q", last.feature, lastLn)
		}
		if last.kind != rowPR && strings.Contains(lastLn, "┼") {
			t.Fatalf("filler rule touching group row must be plain: %q", lastLn)
		}
	}
	// Rule under a selected row keeps the preset (selection
	// stays on the row itself only).
	m.cursor = firstPRIdx
	lines2 := strings.Split(m.renderTreeTableContent(180, 40), "\n")
	selLn := findIn(lines2, fmt.Sprintf("#%d", prRow.pr.Number))
	if selLn < 0 || !strings.Contains(lines2[selLn], "48;5;236") || strings.Contains(lines2[selLn], "48;5;52") {
		t.Fatalf("selected pr line wrong (idx=%d)", selLn)
	}
	if !isRuleLine(lines2, selLn+1) || !strings.Contains(lines2[selLn+1], "48;5;52") || strings.Contains(lines2[selLn+1], "48;5;236") {
		t.Fatalf("rule under selected row must keep preset bg, no sel bg: %q", lines2[selLn+1])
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
