package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// Mouse support (phase 1): navigation only. Left clicks select tree
// rows and activate the clicked row; the wheel moves the tree
// selection over the tree pane and scrolls the detail/diff/comments
// viewports over their panes. Footer hint clicks act like their
// keys (see footerKeyAt); tree clicks never run writes. Mouse
// never submits or confirms one: composer Ctrl+S, merge y and
// the rerequest/quit confirm y stay keyboard presses. Tree
// clicks/wheel are disabled while the diff or comments
// pane is focused and while any overlay is open: a selection change
// there would desync the pane's loaded URL (see updateMouse).

type mouseZone int

const (
	zoneNone mouseZone = iota
	zoneTree
	zoneDetail
	zoneDiff
	zoneComments
)

// updateMouse routes one tea.MouseMsg. Motion, releases and
// non-left buttons are ignored (WithMouseCellMotion, not
// all-motion: no hover events).
func (m Model) updateMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if msg.Action == tea.MouseActionMotion {
		return m, nil
	}
	// Search line (issue #32): click box focuses, click (x)
	// clears + unfocuses. Any other left click unfocuses first,
	// then the existing action below runs. Wheel never unfocuses.
	if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
		if m.searchLineVisible() && msg.Y == m.searchLineY() && msg.X >= 0 && msg.X < m.effectiveWidth() {
			if cs, ce := m.searchClearSpanAt(m.effectiveWidth()); cs >= 0 && msg.X >= cs && msg.X < ce {
				if m.searchKind() == searchNotifKind {
					m.clearNotifSearch()
				} else {
					m.clearMainSearch()
				}
				return m, nil
			}
			if m.searchKind() == searchNotifKind {
				m.searchNotifFocus = true
				m.searchMainFocus = false
			} else {
				m.searchMainFocus = true
				m.searchNotifFocus = false
			}
			return m, nil
		}
		if m.searchFocusedAny() {
			m.searchMainFocus = false
			m.searchNotifFocus = false
		}
	}
	// Footer hints are the last terminal line. Phase 1 covers
	// the tree/detail footers only (overlay/diff/comments got
	// no footer clicks): a hint click routes through updateKey
	// exactly like its keypress, guards and confirms included.
	if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft &&
		msg.Y == m.effectiveHeight()-1 && msg.X >= 0 && msg.X < m.effectiveWidth() &&
		m.overlay == overlayNone && !m.diffOpen && !m.commentsOpen {
		if key, ok := m.footerKeyAt(msg.X); ok {
			return m.updateKey(key)
		}
		return m, nil
	}
	// Footer '/ search' click focuses the notifications search
	// (issue #32); other overlay footers stay keyboard-only.
	if m.overlay == overlayNotifications && msg.Action == tea.MouseActionPress &&
		msg.Button == tea.MouseButtonLeft && msg.Y == m.effectiveHeight()-1 &&
		msg.X >= 0 && msg.X < m.effectiveWidth() {
		if key, ok := m.footerKeyAt(msg.X); ok && key.String() == "/" {
			m.searchNotifFocus = true
			return m, nil
		}
		return m, nil
	}
	// Wheel scrolls the notification-history pane (issue #29
	// follow-up): other overlays stay keyboard-only.
	if m.overlay == overlayNotifications {
		switch msg.Button {
		case tea.MouseButtonWheelDown:
			m.moveNotifCursor(1)
		case tea.MouseButtonWheelUp:
			m.moveNotifCursor(-1)
		}
		return m, nil
	}
	zone := m.mouseZoneAt(msg.X, msg.Y)
	if zone == zoneNone {
		return m, nil
	}
	switch msg.Button {
	case tea.MouseButtonWheelUp, tea.MouseButtonWheelDown,
		tea.MouseButtonWheelLeft, tea.MouseButtonWheelRight:
		return m.mouseWheel(msg, zone)
	}
	if msg.Action != tea.MouseActionPress || msg.Button != tea.MouseButtonLeft {
		return m, nil
	}
	return m.mouseClick(msg, zone)
}

// footerSegment is one "key desc" hint in the footer line:
// display columns [start, end) in the rendered line. Spans are
// derived from footerText() — the same parts footerStyled
// renders — so hit-testing cannot drift from the visible text.
// Clicks right of the last segment (the right-aligned summary)
// or on a " · " gap match no segment.
type footerSegment struct {
	start, end int
	text       string
}

func (m Model) footerSegments() []footerSegment {
	parts := strings.Split(m.footerText(), " · ")
	segs := make([]footerSegment, 0, len(parts))
	x := 0
	for i, p := range parts {
		w := textWidth(p)
		segs = append(segs, footerSegment{start: x, end: x + w, text: p})
		x += w
		if i < len(parts)-1 {
			x += 3 // " · " separator
		}
	}
	return segs
}

// footerKeyAt maps a footer X column to the synthetic keypress
// for that hint. Multi-key hints split at the slash: the first
// key's glyph (and the slash) act as the first key, the second
// key's glyph and the label act as the second — e.g. on
// "j/k move", columns left of `k` move down, `k` or the label
// move up. Single-key hints act on the whole segment.
func (m Model) footerKeyAt(x int) (tea.KeyMsg, bool) {
	for _, seg := range m.footerSegments() {
		if x < seg.start || x >= seg.end {
			continue
		}
		token, _, _ := strings.Cut(seg.text, " ")
		rel := x - seg.start
		switch token {
		case "j/k":
			if rel <= 1 {
				return runeKeyMsg('j'), true
			}
			return runeKeyMsg('k'), true
		case "J/K": // issue #17: move selected feature down/up
			if rel <= 1 {
				return runeKeyMsg('J'), true
			}
			return runeKeyMsg('K'), true
		case "h/l":
			if rel <= 1 {
				return runeKeyMsg('h'), true
			}
			return runeKeyMsg('l'), true
		case "pgup/pgdn":
			if rel <= 4 {
				return tea.KeyMsg{Type: tea.KeyPgUp}, true
			}
			return tea.KeyMsg{Type: tea.KeyPgDown}, true
		default:
			if len(token) == 1 {
				return runeKeyMsg(rune(token[0])), true
			}
			return tea.KeyMsg{}, false
		}
	}
	return tea.KeyMsg{}, false
}

func runeKeyMsg(r rune) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
}

func (m Model) mouseWheel(msg tea.MouseMsg, zone mouseZone) (tea.Model, tea.Cmd) {
	delta := 0
	switch msg.Button {
	case tea.MouseButtonWheelDown:
		delta = 1
	case tea.MouseButtonWheelUp:
		delta = -1
	default:
		return m, nil
	}
	switch zone {
	case zoneTree:
		// Diff/comments panes own the selection while focused
		// (guard in updateMouse's phase-1 scope): wheel there is
		// for their viewports only.
		if m.diffOpen || m.commentsOpen {
			return m, nil
		}
		m.clearNotice()
		return m.move(delta)
	case zoneDetail:
		m.clearNotice()
		m.resizeDetail()
		var cmd tea.Cmd
		m.detailVP, cmd = m.detailVP.Update(msg)
		m.detailYOffset = m.detailVP.YOffset
		return m, cmd
	case zoneDiff:
		m.clearNotice()
		var cmd tea.Cmd
		m.diffVP, cmd = m.diffVP.Update(msg)
		return m, cmd
	case zoneComments:
		m.clearNotice()
		var cmd tea.Cmd
		m.commentsVP, cmd = m.commentsVP.Update(msg)
		return m, cmd
	}
	return m, nil
}

// mouseClick handles a left press. Only the tree zone acts, and
// only in first view / detail-open (tree focus retained there).
// PR row: select + open detail; clicking the selected PR while
// its detail is open closes it (the `v` toggle). Feature/repo
// row: select + toggle collapse on every click (the
// Enter/Space toggle, no second click needed).
func (m Model) mouseClick(msg tea.MouseMsg, zone mouseZone) (tea.Model, tea.Cmd) {
	if zone != zoneTree || m.diffOpen || m.commentsOpen {
		return m, nil
	}
	idx, ok := m.rowAtY(msg.Y)
	if !ok {
		return m, nil
	}
	// Under an active filter, ancestor clicks are ignored
	// entirely: no toggle, no cursor move (issue #32 review m1).
	if m.mainFilterActive() && m.rows[idx].kind != rowPR {
		return m, nil
	}
	m.clearNotice()
	wasSelected := idx == m.cursor
	m.cursor = idx
	m.ensureVisible()
	row := m.rows[idx]
	switch row.kind {
	case rowPR:
		pr := row.pr
		if pr == nil {
			return m, nil
		}
		if wasSelected && m.detailOpen && m.detailURL == pr.URL {
			m.detailOpen = false
			return m, nil
		}
		m.detailOpen = true
		m.detailYOffset = 0
		m.detailSeq++
		m.detailURL = pr.URL
		m.detail = nil
		m.detailErr = ""
		m.resizeDetail()
		return m, m.loadDetailCmd(pr.URL, m.detailSeq)
	default:
		if k := m.selectedCollapsible(); k != nil {
			return m.toggleCollapse(*k)
		}
		return m, nil
	}
}

// mouseZoneAt classifies a terminal cell (0-based X/Y from
// tea.MouseMsg) into a pane, mirroring renderBody's layout
// branches. Overlay open = no zone (phase 1: overlays are
// keyboard-only, including wheel).
func (m Model) mouseZoneAt(x, y int) mouseZone {
	if m.overlay != overlayNone {
		return zoneNone
	}
	width := m.effectiveWidth()
	header := m.headerLineCount()
	body := m.bodyHeight()
	if x < 0 || x >= width || y < header || y >= header+body {
		return zoneNone
	}
	split := func(other mouseZone) mouseZone {
		// Wide side-by-side: tree pane is the left 55%, one
		// gap column (joinSideBySide), other pane right.
		at := width * 55 / 100
		switch {
		case x < at:
			return zoneTree
		case x > at:
			return other
		}
		return zoneNone
	}
	stacked := func(treeH int, other mouseZone) mouseZone {
		if y < header+treeH {
			return zoneTree
		}
		return other
	}
	// Plain stacked fallback: the tree pane is not padded to
	// treeH, so the pane below starts at the rendered lines.
	plainStacked := func(treeH int, other mouseZone) mouseZone {
		if y < header+m.plainTreeRenderedLines(treeH) {
			return zoneTree
		}
		return other
	}
	switch {
	case m.commentsOpen:
		treeH, _, wide, isStacked := m.commentsLayout()
		if wide {
			return split(zoneComments)
		}
		if isStacked {
			return stacked(treeH, zoneComments)
		}
		return plainStacked(treeH, zoneComments)
	case m.diffOpen:
		treeH, _, wide, isStacked := m.diffLayout()
		if wide {
			return split(zoneDiff)
		}
		if isStacked {
			return stacked(treeH, zoneDiff)
		}
		return plainStacked(treeH, zoneDiff)
	case m.detailOpen:
		if width >= 90 {
			if body >= 8 {
				treeOuterW := width * 55 / 100
				detailOuterW := width - treeOuterW - 1
				if treeOuterW-4 >= 10 && detailOuterW-4 >= 10 {
					return split(zoneDetail)
				}
			}
			// Plain " │ " divider fallback (renderBody):
			// tree width shrinks so the detail gets 10 cols.
			treeW := width * 55 / 100
			if detailW := width - treeW - 3; detailW < 10 {
				treeW = width - 10 - 3
			}
			if treeW < 0 {
				treeW = 0
			}
			if x < treeW {
				return zoneTree
			}
			return zoneDetail
		}
		treeH, detailH := detailStackHeights(body)
		if body >= 10 && width >= 10 && treeH-2 >= 3 && detailH-2 >= 3 {
			return stacked(treeH, zoneDetail)
		}
		return plainStacked(treeH, zoneDetail)
	default:
		return zoneTree
	}
}

// treePaneBordered mirrors renderBody/renderTreeTable: is the
// tree pane drawn inside borderedPane in the click-enabled modes
// (first view, detail open)? borderedPane falls back to plain
// content when outerW < 6 or outerH < 3.
func (m Model) treePaneBordered() bool {
	width := m.effectiveWidth()
	body := m.bodyHeight()
	if m.detailOpen {
		if width >= 90 {
			if body < 8 {
				return false
			}
			treeOuterW := width * 55 / 100
			detailOuterW := width - treeOuterW - 1
			return treeOuterW-4 >= 10 && detailOuterW-4 >= 10
		}
		treeH, detailH := detailStackHeights(body)
		return body >= 10 && width >= 10 && treeH-2 >= 3 && detailH-2 >= 3
	}
	return width >= 6 && body >= 3
}

// plainTreeRenderedLines is how many lines the plain (no
// border, no padding) stacked tree pane actually renders for
// the given content height: heading + rule, then content with
// inter-row rules (last row bare), plus the exact-fill filler
// rule renderTreeTableContent may add. Zones below the tree in
// plain stacked modes start here, not at the assumed pane
// height — a short tree renders fewer lines than its height.
func (m Model) plainTreeRenderedLines(contentH int) int {
	rowsVis := tableContentRowsVisible(contentH)
	if rowsVis < 1 {
		rowsVis = 1
	}
	start := m.treeWindowStart(rowsVis)
	rendered := 0
	if len(m.rows) > start {
		rendered = rowsVis
		if left := len(m.rows) - start; left < rendered {
			rendered = left
		}
	}
	lines := 2 // heading + rule
	if rendered > 0 {
		lines += 2*rendered - 1
	}
	if rendered == rowsVis && rendered > 0 && lines == contentH-1 {
		lines++ // exact-fill filler rule (renderTreeTableContent)
	}
	return lines
}

// rowAtY maps a terminal Y to a visible tree row index. Table
// content layout: optional top border (1 line), heading + rule
// (2 lines), then 2 lines per row (content + rule; a click on
// an inter-row rule lands on the row above it). The last
// rendered row is bare — the line below it (bottom border,
// filler, or padding) is NOT a row and never matches. The
// window start is the same computation
// renderTreeTableContent uses.
func (m Model) rowAtY(y int) (int, bool) {
	if len(m.rows) == 0 || m.cursor < 0 {
		return 0, false
	}
	first := m.headerLineCount() + 2 // heading + rule
	if m.treePaneBordered() {
		first++
	}
	rel := y - first
	if rel < 0 {
		return 0, false
	}
	rowsVis := m.treeVisibleRows()
	start := m.treeWindowStart(rowsVis)
	// Rendered rows are bounded by the RAW capacity: at tiny
	// heights the clamped window would name a row the pane
	// truncates away (review finding: bottom-border click at
	// body<5 selected an unrendered row).
	capacity := m.treeVisibleRowsRaw()
	rendered := capacity
	if left := len(m.rows) - start; left < rendered {
		rendered = left
	}
	if rendered <= 0 {
		return 0, false
	}
	half := rel / 2
	if half >= rendered {
		return 0, false
	}
	if rel%2 == 1 && half == rendered-1 {
		return 0, false // rule line below the bare last row
	}
	return start + half, true
}

// treeWindowStart is the first rendered row index, shared by
// renderTreeTableContent and rowAtY so the two cannot drift.
func (m Model) treeWindowStart(rowsVis int) int {
	start := m.offset
	if m.cursor < start {
		start = m.cursor
	}
	if m.cursor >= start+rowsVis {
		start = m.cursor - rowsVis + 1
	}
	if maxStart := len(m.rows) - rowsVis; start > maxStart {
		start = maxStart
	}
	if start < 0 {
		start = 0
	}
	return start
}
