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

// Review regression: clicking the bottom border line below
// the last rendered row must not activate that row. At 80x24
// first view the pane is Y0..22 (border, heading, rule, 10
// rows at Y3,5,..,21 — last row bare — bottom border Y22).
func TestMouseClickBottomBorderNoop(t *testing.T) {
	m := loadedMouseModel(t, 80, 24)
	if len(m.rows) < 10 {
		t.Fatalf("setup: rows=%d, want >=10 for a full window", len(m.rows))
	}
	next, cmd := clickRow(m, 10, 22)
	if cmd != nil {
		t.Fatalf("bottom-border click returned cmd %v, want nil no-op", cmd)
	}
	if next.cursor != 0 || len(next.rows) != len(m.rows) {
		t.Fatalf("bottom-border click: cursor %d->%d rows %d->%d, want unchanged",
			m.cursor, next.cursor, len(m.rows), len(next.rows))
	}
	// Inter-row rule lines still land on the row above:
	// Y4 is the rule between row0 (Y3) and row1 (Y5).
	m = select7002(m)
	next, _ = clickRow(m, 10, 4)
	if next.cursor != 0 {
		t.Fatalf("rule-line click: cursor=%d, want 0 (row above rule)", next.cursor)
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

// --- Footer hint clicks + r/q confirm dialogs -------------------

func footerSegStart(t *testing.T, m Model, token string) int {
	t.Helper()
	for _, s := range m.footerSegments() {
		if s.text == token || strings.HasPrefix(s.text, token+" ") {
			return s.start
		}
	}
	t.Fatalf("footer segment %q not found in %v", token, m.footerSegments())
	return 0
}

func clickFooter(m Model, x int) (Model, tea.Cmd) {
	return clickRow(m, x, m.effectiveHeight()-1)
}

func keyPress(m Model, s string) Model {
	if s == "esc" {
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEscape})
		return next.(Model)
	}
	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
	return next.(Model)
}

func updateCmd(m Model, msg tea.Msg) (Model, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(Model), cmd
}

func select7002(m Model) Model {
	m = keyPress(m, "j")
	return keyPress(m, "j")
}

func TestFooterSegmentsMatchRenderedText(t *testing.T) {
	m := loadedMouseModel(t, 80, 24)
	var texts []string
	for _, s := range m.footerSegments() {
		texts = append(texts, s.text)
	}
	want := []string{"j/k move", "/ search", "J/K move feature", "h/l collapse", "v detail", "d diff", "o open",
		"r re-request", "a approve", "c comments", "m merge", "u actions", ". poll", "? help", "q quit"}
	if strings.Join(texts, "|") != strings.Join(want, "|") {
		t.Fatalf("footer segments = %v, want %v", texts, want)
	}
	// Spans must match the rendered footer line, not just the
	// segment model: at 160 cols the whole hint line renders
	// before the summary. Derive positions from View() output
	// and compare to footerSegments() starts.
	wide := loadedMouseModel(t, 220, 24)
	lines := strings.Split(wide.View(), "\n")
	last := stripANSI([]byte(lines[len(lines)-1]))
	pos := 0 // byte offset into last
	for _, s := range wide.footerSegments() {
		i := strings.Index(last[pos:], s.text)
		if i < 0 {
			t.Fatalf("segment %q not found in rendered footer %q", s.text, last)
		}
		// Compare display columns, not byte offsets: the
		// "·" separators are 2-byte runes but 1 column wide.
		if got := textWidth(last[:pos+i]); got != s.start {
			t.Fatalf("segment %q: rendered at col %d, span starts %d (separator drift?)", s.text, got, s.start)
		}
		pos += i + len(s.text)
	}
}

func TestFooterClickJKHLZones(t *testing.T) {
	m := loadedMouseModel(t, 80, 24)
	jk := footerSegStart(t, m, "j/k")
	hl := footerSegStart(t, m, "h/l")
	// j glyph (start) moves down, k glyph (start+2) moves up.
	next, _ := clickFooter(m, jk)
	if next.cursor != 1 {
		t.Fatalf("click j: cursor=%d, want 1", next.cursor)
	}
	next, _ = clickFooter(next, jk+2)
	if next.cursor != 0 {
		t.Fatalf("click k: cursor=%d, want 0", next.cursor)
	}
	// h glyph collapses the selected feature; l glyph expands.
	next, _ = clickFooter(next, hl)
	if !next.collapsed[collapseKey{feature: "Entity resolution"}] {
		t.Fatal("click h did not collapse feature")
	}
	next, _ = clickFooter(next, hl+2)
	if next.collapsed[collapseKey{feature: "Entity resolution"}] {
		t.Fatal("click l did not expand feature")
	}
}

func TestFooterClickActions(t *testing.T) {
	// 160 wide: at 80 cols most hint segments are truncated
	// away (and now unclickable past the width guard).
	// v toggles detail on the selected PR.
	m := select7002(loadedMouseModel(t, 160, 24))
	next, _ := clickFooter(m, footerSegStart(t, m, "v"))
	if !next.detailOpen {
		t.Fatal("footer v did not open detail")
	}
	// d opens diff.
	m = select7002(loadedMouseModel(t, 160, 24))
	next, _ = clickFooter(m, footerSegStart(t, m, "d"))
	if !next.diffOpen {
		t.Fatal("footer d did not open diff")
	}
	// c opens comments, a opens composer, m opens merge modal.
	for _, tc := range []struct {
		token string
		check func(Model) bool
		name  string
	}{
		{"c", func(mm Model) bool { return mm.commentsOpen }, "comments"},
		{"a", func(mm Model) bool { return mm.overlay == overlayComposer }, "composer"},
		{"m", func(mm Model) bool { return mm.overlay == overlayMerge }, "merge modal"},
		{"?", func(mm Model) bool { return mm.overlay == overlayHelp }, "help"},
	} {
		m = select7002(loadedMouseModel(t, 160, 24))
		next, _ = clickFooter(m, footerSegStart(t, m, tc.token))
		if !tc.check(next) {
			t.Fatalf("footer %s did not open %s (overlay=%v comments=%v)", tc.token, tc.name, next.overlay, next.commentsOpen)
		}
	}
	// . poll runs synchronously (notice, no cmd); with no
	// daemon pidfile in the fixture it lands as an error notice.
	m = loadedMouseModel(t, 160, 24)
	next, cmd := clickFooter(m, footerSegStart(t, m, "."))
	if cmd != nil || !strings.Contains(next.notice, "daemon") {
		t.Fatalf("footer .: cmd=%v notice=%q, want nil cmd + daemon notice", cmd, next.notice)
	}
	// o runs OpenPR off-thread; executing it succeeds on the fake.
	m = select7002(loadedMouseModel(t, 160, 24))
	next, cmd = clickFooter(m, footerSegStart(t, m, "o"))
	if cmd == nil {
		t.Fatal("footer o returned no cmd")
	}
	if msg := cmd(); msg == nil {
		t.Fatal("footer o cmd returned nil msg")
	} else if done, ok := msg.(actionDoneMsg); !ok || done.err != nil {
		t.Fatalf("footer o result = %+v, want clean actionDoneMsg", msg)
	}
	_ = next
}

func TestFooterClickDetailPgUpDn(t *testing.T) {
	m := loadedMouseModel(t, 80, 24)
	next, cmd := clickRow(m, 10, 7) // PR#7002: select + open detail
	loaded, _ := next.Update(execMsg(t, cmd))
	m = loaded.(Model)
	if !m.detailOpen {
		t.Fatal("setup: detail not open")
	}
	pg := footerSegStart(t, m, "pgup/pgdn")
	next, _ = clickFooter(m, pg+6) // pgdn side
	if next.detailYOffset <= 0 {
		t.Fatalf("footer pgdn: detailYOffset=%d, want >0", next.detailYOffset)
	}
	afterDn := next.detailYOffset
	next, _ = clickFooter(next, pg) // pgup side
	if next.detailYOffset >= afterDn {
		t.Fatalf("footer pgup did not scroll up: YOffset=%d after pgdn=%d", next.detailYOffset, afterDn)
	}
}

func TestFooterClickRAndQOpenConfirms(t *testing.T) {
	// Footer r: opens rerequest confirm; Esc cancels with no
	// cmd; reopening and pressing y runs the re-request.
	m := select7002(loadedMouseModel(t, 160, 24))
	next, cmd := clickFooter(m, footerSegStart(t, m, "r"))
	if next.overlay != overlayConfirm || next.confirmKind != "rerequest" || cmd != nil {
		t.Fatalf("footer r: overlay=%v kind=%q cmd=%v, want confirm/rerequest/nil", next.overlay, next.confirmKind, cmd)
	}
	next = keyPress(next, "esc")
	if next.overlay != overlayNone {
		t.Fatal("esc did not cancel rerequest confirm")
	}
	next, _ = clickFooter(next, footerSegStart(t, next, "r"))
	next, cmd = updateCmd(next, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if cmd == nil {
		t.Fatal("y on rerequest confirm returned no cmd")
	}
	done, ok := cmd().(actionDoneMsg)
	if !ok || done.err != nil || !strings.Contains(done.summary, "re-requested review on") {
		t.Fatalf("rerequest result = %+v ok=%v, want re-requested summary", cmd, ok)
	}
	_ = m
	// Footer q: opens quit confirm; y quits.
	m = loadedMouseModel(t, 220, 24)
	next, _ = clickFooter(m, footerSegStart(t, m, "q"))
	if next.overlay != overlayConfirm || next.confirmKind != "quit" {
		t.Fatalf("footer q: overlay=%v kind=%q, want confirm/quit", next.overlay, next.confirmKind)
	}
	next, cmd = updateCmd(next, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	if cmd == nil {
		t.Fatal("y on quit confirm returned no cmd")
	}
	_ = next
	if _, isQuit := cmd().(tea.QuitMsg); !isQuit {
		t.Fatalf("y on quit confirm cmd did not produce tea.QuitMsg")
	}
}

func TestKeyRAndQConfirmDialogs(t *testing.T) {
	// r on a feature row: PR guard notice, no dialog.
	m := loadedMouseModel(t, 80, 24)
	next := keyPress(m, "r")
	if next.overlay != overlayNone || !strings.Contains(next.notice, "select a PR first") {
		t.Fatalf("r on feature row: overlay=%v notice=%q, want none/PR-first", next.overlay, next.notice)
	}
	// r on a PR: dialog; Esc cancels; y sends.
	m = select7002(m)
	next = keyPress(m, "r")
	if next.overlay != overlayConfirm || next.confirmKind != "rerequest" {
		t.Fatalf("r on PR: overlay=%v kind=%q, want confirm/rerequest", next.overlay, next.confirmKind)
	}
	next = keyPress(next, "esc")
	if next.overlay != overlayNone || !strings.Contains(next.notice, "rerequest cancelled") {
		t.Fatalf("esc after r: overlay=%v notice=%q", next.overlay, next.notice)
	}
	// q in tree: dialog, Esc stays.
	next = keyPress(next, "q")
	if next.overlay != overlayConfirm || next.confirmKind != "quit" {
		t.Fatalf("q in tree: overlay=%v kind=%q, want confirm/quit", next.overlay, next.confirmKind)
	}
	next = keyPress(next, "esc")
	if next.overlay != overlayNone {
		t.Fatal("esc did not cancel quit confirm")
	}
	// Enter does NOT confirm quit (unlike other confirms): the
	// dialog stays open; only y/Y quits.
	next = keyPress(next, "q")
	next, cmd := updateCmd(next, tea.KeyMsg{Type: tea.KeyEnter})
	if next.overlay != overlayConfirm || next.confirmKind != "quit" || cmd != nil {
		t.Fatalf("enter on quit confirm: overlay=%v kind=%q cmd=%v, want dialog stays/no cmd", next.overlay, next.confirmKind, cmd)
	}
	next = keyPress(next, "esc")
	// q in diff focus: dialog over the diff; Esc returns to diff.
	m = select7002(loadedMouseModel(t, 80, 24))
	m = keyPress(m, "d")
	if !m.diffOpen {
		t.Fatal("setup: diff not open")
	}
	next = keyPress(m, "q")
	if next.overlay != overlayConfirm || next.confirmKind != "quit" {
		t.Fatalf("q in diff: overlay=%v kind=%q, want confirm/quit", next.overlay, next.confirmKind)
	}
	next = keyPress(next, "esc")
	if next.overlay != overlayNone || !next.diffOpen {
		t.Fatalf("esc after diff q: overlay=%v diffOpen=%v, want none/true", next.overlay, next.diffOpen)
	}
	// q in comments scroll mode: dialog; Esc returns to drawer.
	m = select7002(loadedMouseModel(t, 80, 24))
	m = keyPress(m, "c")
	if !m.commentsOpen || m.commentsTyping {
		t.Fatalf("setup: commentsOpen=%v typing=%v, want open/scroll", m.commentsOpen, m.commentsTyping)
	}
	next = keyPress(m, "q")
	if next.overlay != overlayConfirm || next.confirmKind != "quit" {
		t.Fatalf("q in comments: overlay=%v kind=%q, want confirm/quit", next.overlay, next.confirmKind)
	}
	next = keyPress(next, "esc")
	if next.overlay != overlayNone || !next.commentsOpen {
		t.Fatalf("esc after comments q: overlay=%v commentsOpen=%v, want none/true", next.overlay, next.commentsOpen)
	}
}

func TestFooterClickIgnoredZones(t *testing.T) {
	// Summary area at wide width: no segment, no action.
	m := loadedMouseModel(t, 180, 30)
	next, cmd := clickFooter(m, 175)
	if next.cursor != 0 || next.overlay != overlayNone || cmd != nil {
		t.Fatalf("summary click: cursor=%d overlay=%v cmd=%v, want no-op", next.cursor, next.overlay, cmd)
	}
	// Overlay open: footer clicks ignored (help stays open).
	m = loadedMouseModel(t, 80, 24)
	m = keyPress(m, "?")
	next, _ = clickFooter(m, 0)
	if next.overlay != overlayHelp {
		t.Fatalf("footer click under overlay: overlay=%v, want help", next.overlay)
	}
	// Diff focused: footer clicks ignored in phase 1.
	m = select7002(loadedMouseModel(t, 80, 24))
	m = keyPress(m, "d")
	next, cmd = clickFooter(m, footerSegStart(t, m, "q"))
	if next.overlay != overlayNone || cmd != nil {
		t.Fatalf("footer click in diff mode: overlay=%v cmd=%v, want no-op", next.overlay, cmd)
	}
	// Comments open: footer clicks ignored in phase 1.
	m = select7002(loadedMouseModel(t, 160, 24))
	m = keyPress(m, "c")
	next, cmd = clickFooter(m, footerSegStart(t, m, "q"))
	if next.overlay != overlayNone || !next.commentsOpen || cmd != nil {
		t.Fatalf("footer click in comments mode: overlay=%v comments=%v cmd=%v, want no-op", next.overlay, next.commentsOpen, cmd)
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
