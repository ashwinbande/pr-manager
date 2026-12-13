package tui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"pr-manager/internal/core"
)

// Phase-1 mouse tests: direct MouseMsg driving (no pty needed).
// Fixture rows at any size: 0 Entity feature, 1 backend repo,
// 2 PR#7002, 3 PR#7003, 4 PR#7004, 5 frontend repo, 6 PR#8001,
// 7 Canon feature, ... Table rows are 2 terminal lines each
// (content + rule) below border(1) + heading/rule(2), so row i
// sits at Y = 3 + 2i in the bordered layouts used below.

func loadedMouseModel(t *testing.T, width, height int) Model {
	t.Helper()
	svc, st, _ := newFixture(t, baseTime.Add(-time.Minute), "")
	m := newTestModel(svc, st)
	m.width, m.height = width, height
	view, err := svc.ListPRs(core.PRListFilter{})
	if err != nil {
		t.Fatalf("ListPRs: %v", err)
	}
	updated, _ := m.Update(listLoadedMsg{view: view})
	return updated.(Model)
}

func sendMouse(m Model, x, y int, button tea.MouseButton, action tea.MouseAction) (Model, tea.Cmd) {
	next, cmd := m.Update(tea.MouseMsg{X: x, Y: y, Button: button, Action: action})
	return next.(Model), cmd
}

func clickRow(m Model, x, y int) (Model, tea.Cmd) {
	return sendMouse(m, x, y, tea.MouseButtonLeft, tea.MouseActionPress)
}

func execMsg(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	if cmd == nil {
		t.Fatal("expected a non-nil cmd")
	}
	return cmd()
}

func TestMouseClickPRSelectsOpensAndClosesDetail(t *testing.T) {
	m := loadedMouseModel(t, 80, 24)
	// Row 2 (PR#7002) at Y=7, unselected: select + open detail.
	next, cmd := clickRow(m, 10, 7)
	if pr := next.selectedPR(); pr == nil || pr.Number != 7002 {
		t.Fatalf("after click selection = %+v, want PR#7002", next.selectedRow())
	}
	if !next.detailOpen || !strings.HasSuffix(next.detailURL, "/pull/7002") {
		t.Fatalf("detailOpen=%v detailURL=%q, want open on #7002", next.detailOpen, next.detailURL)
	}
	loaded, _ := next.Update(execMsg(t, cmd))
	m = loaded.(Model)
	if m.detail == nil {
		t.Fatal("detail not loaded after executing load cmd")
	}
	// Click the selected PR again (detail stacked narrow at
	// 80 cols; row Y unchanged): closes detail, selection stays.
	next, _ = clickRow(m, 10, 7)
	if next.detailOpen {
		t.Fatal("second click on selected PR should close detail")
	}
	if pr := next.selectedPR(); pr == nil || pr.Number != 7002 {
		t.Fatalf("selection moved to %+v, want PR#7002", next.selectedRow())
	}
}

func TestMouseClickGroupingRowTogglesOnFirstClick(t *testing.T) {
	m := loadedMouseModel(t, 80, 24)
	rowsBefore := len(m.rows)
	// Row 1 (backend repo) unselected: ONE click selects it and
	// collapses it (its PRs disappear) — no second click needed.
	next, _ := clickRow(m, 10, 5)
	for _, r := range next.rows {
		if r.pr != nil && r.pr.Number == 7002 {
			t.Fatal("PR#7002 still visible after first click on its repo")
		}
	}
	if next.cursor != 1 {
		t.Fatalf("cursor=%d after collapse, want repo row 1", next.cursor)
	}
	// Click again: expands back.
	next, _ = clickRow(next, 10, 5)
	if len(next.rows) != rowsBefore {
		t.Fatalf("rows=%d after re-expand, want %d", len(next.rows), rowsBefore)
	}

	// Feature row 0 also toggles on the click that selects it:
	// move selection away first, then click it unselected.
	m = loadedMouseModel(t, 80, 24)
	next, _ = sendMouse(m, 10, 5, tea.MouseButtonWheelDown, tea.MouseActionPress)
	next, _ = clickRow(next, 10, 3)
	if !next.collapsed[collapseKey{feature: "Entity resolution"}] {
		t.Fatal("first click on unselected feature row did not collapse it")
	}
}

func TestMouseClickDetailWideZones(t *testing.T) {
	m := loadedMouseModel(t, 120, 30)
	// Open detail on #7002 (wide side-by-side: tree left 55%).
	next, cmd := clickRow(m, 10, 7)
	m = next
	loaded, _ := m.Update(execMsg(t, cmd))
	m = loaded.(Model)
	// Click in the detail pane at a tree-row Y: no selection change.
	next, _ = clickRow(m, 100, 9)
	if pr := next.selectedPR(); pr == nil || pr.Number != 7002 {
		t.Fatalf("detail-pane click moved selection to %+v", next.selectedRow())
	}
	// Click tree row 3 (#7003) in the tree pane: selects it and
	// switches the open detail to it.
	next, _ = clickRow(m, 10, 9)
	if pr := next.selectedPR(); pr == nil || pr.Number != 7003 {
		t.Fatalf("tree click selection = %+v, want PR#7003", next.selectedRow())
	}
	if !strings.HasSuffix(next.detailURL, "/pull/7003") {
		t.Fatalf("detailURL=%q, want #7003", next.detailURL)
	}
}

func TestMouseWheelTreeAndDetail(t *testing.T) {
	m := loadedMouseModel(t, 80, 24)
	next, _ := sendMouse(m, 10, 5, tea.MouseButtonWheelDown, tea.MouseActionPress)
	if next.cursor != 1 {
		t.Fatalf("wheel down over tree: cursor=%d, want 1", next.cursor)
	}
	next, _ = sendMouse(next, 10, 5, tea.MouseButtonWheelUp, tea.MouseActionPress)
	if next.cursor != 0 {
		t.Fatalf("wheel up over tree: cursor=%d, want 0", next.cursor)
	}

	// Detail wheel (narrow stacked: detail pane below treeH=11).
	next, cmd := clickRow(m, 10, 7)
	loaded, _ := next.Update(execMsg(t, cmd))
	m = loaded.(Model)
	next, _ = sendMouse(m, 10, 15, tea.MouseButtonWheelDown, tea.MouseActionPress)
	if next.detailVP.YOffset <= 0 || next.detailYOffset != next.detailVP.YOffset {
		t.Fatalf("detail wheel: YOffset=%d detailYOffset=%d, want >0 synced",
			next.detailVP.YOffset, next.detailYOffset)
	}
	// Wheel over the tree still moves selection in stacked
	// detail mode: row 2 (#7002) -> row 3 (#7003).
	next, _ = sendMouse(next, 10, 5, tea.MouseButtonWheelDown, tea.MouseActionPress)
	if pr := next.selectedPR(); pr == nil || pr.Number != 7003 {
		t.Fatalf("wheel in stacked detail mode: selection=%+v, want PR#7003", next.selectedRow())
	}
}

func TestMouseWheelDiffPaneAndTreeGuard(t *testing.T) {
	m := loadedMouseModel(t, 120, 30)
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j', 'j'}})
	m = next.(Model)
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	m = next.(Model)
	if !m.diffOpen {
		t.Fatal("setup: diff did not open")
	}
	loaded, _ := m.Update(execMsg(t, cmd))
	m = loaded.(Model)
	cursor := m.cursor
	// Wheel over the diff pane (right, wide mode) scrolls it.
	nextM, _ := sendMouse(m, 100, 10, tea.MouseButtonWheelDown, tea.MouseActionPress)
	if nextM.diffVP.YOffset <= 0 {
		t.Fatalf("diff wheel: YOffset=%d, want >0", nextM.diffVP.YOffset)
	}
	// Wheel/click over the tree while diff is focused: no-op.
	nextM, _ = sendMouse(nextM, 10, 5, tea.MouseButtonWheelDown, tea.MouseActionPress)
	if nextM.cursor != cursor {
		t.Fatalf("tree wheel in diff mode moved cursor %d -> %d", cursor, nextM.cursor)
	}
	nextM, _ = clickRow(nextM, 10, 7)
	if nextM.cursor != cursor || !nextM.diffOpen {
		t.Fatalf("tree click in diff mode: cursor=%d diffOpen=%v, want unchanged/open", nextM.cursor, nextM.diffOpen)
	}
}

func TestMouseWheelCommentsPane(t *testing.T) {
	m := loadedMouseModel(t, 120, 30)
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j', 'j'}})
	m = next.(Model)
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'c'}})
	m = next.(Model)
	if !m.commentsOpen {
		t.Fatal("setup: comments drawer did not open")
	}
	loaded, _ := m.Update(execMsg(t, cmd))
	m = loaded.(Model)
	// Seed scrollable content (fake comments are empty).
	m.commentsVP.SetContent(strings.Repeat("comment line\n", 40))
	nextM, _ := sendMouse(m, 100, 10, tea.MouseButtonWheelDown, tea.MouseActionPress)
	if nextM.commentsVP.YOffset <= 0 {
		t.Fatalf("comments wheel: YOffset=%d, want >0", nextM.commentsVP.YOffset)
	}
}

func TestMouseIgnoredInputs(t *testing.T) {
	m := loadedMouseModel(t, 80, 24)
	cases := []struct {
		name   string
		x, y   int
		button tea.MouseButton
		action tea.MouseAction
	}{
		{"release on PR row", 10, 7, tea.MouseButtonLeft, tea.MouseActionRelease},
		{"right press on PR row", 10, 7, tea.MouseButtonRight, tea.MouseActionPress},
		{"motion on PR row", 10, 7, tea.MouseButtonLeft, tea.MouseActionMotion},
		{"top border", 10, 0, tea.MouseButtonLeft, tea.MouseActionPress},
		{"heading", 10, 1, tea.MouseButtonLeft, tea.MouseActionPress},
		{"heading rule", 10, 2, tea.MouseButtonLeft, tea.MouseActionPress},
		{"footer", 10, 23, tea.MouseButtonLeft, tea.MouseActionPress},
	}
	for _, tc := range cases {
		next, _ := sendMouse(m, tc.x, tc.y, tc.button, tc.action)
		if next.cursor != 0 || next.detailOpen {
			t.Errorf("%s: cursor=%d detailOpen=%v, want 0/false", tc.name, next.cursor, next.detailOpen)
		}
	}
	// Overlay open: clicks and wheel are ignored (phase 1).
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'?'}})
	m = next.(Model)
	if m.overlay != overlayHelp {
		t.Fatal("setup: help overlay did not open")
	}
	nextM, _ := clickRow(m, 10, 7)
	if nextM.cursor != 0 {
		t.Fatalf("click under overlay moved cursor to %d", nextM.cursor)
	}
	nextM, _ = sendMouse(nextM, 10, 5, tea.MouseButtonWheelDown, tea.MouseActionPress)
	if nextM.cursor != 0 {
		t.Fatalf("wheel under overlay moved cursor to %d", nextM.cursor)
	}
}

func TestMouseClickBelowRowsNoop(t *testing.T) {
	m := loadedMouseModel(t, 80, 24)
	// Collapse first feature (selected row 0): 5 rows remain
	// (Canon timezone is Done and auto-collapsed on load).
	next, _ := clickRow(m, 10, 3)
	m = next
	if len(m.rows) != 5 {
		t.Fatalf("setup: rows=%d after collapse, want 5", len(m.rows))
	}
	// Y=21 would be row 9 in window coords: past the last row.
	next, _ = clickRow(m, 10, 21)
	if next.cursor != 0 {
		t.Fatalf("below-rows click moved cursor to %d, want 0", next.cursor)
	}
}

func TestMouseTinyTerminalNoPanic(t *testing.T) {
	m := loadedMouseModel(t, 80, 24)
	for _, size := range [][2]int{{0, 0}, {1, 1}, {3, 2}, {10, 4}, {1, 40}} {
		m.width, m.height = size[0], size[1]
		_ = m.View()
		next, _ := clickRow(m, 2, 2)
		next, _ = sendMouse(next, 2, 2, tea.MouseButtonWheelDown, tea.MouseActionPress)
		_ = next.View()
	}
}
