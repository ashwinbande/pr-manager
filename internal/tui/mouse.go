package tui

import (
	tea "github.com/charmbracelet/bubbletea"
)

// Mouse support (phase 1): navigation only. Left clicks select tree
// rows and activate the clicked row; the wheel moves the tree
// selection over the tree pane and scrolls the detail/diff/comments
// viewports over their panes. Mouse never runs a write action
// (approve/merge/marks stay keyboard-only) and never confirms an
// overlay. Tree clicks/wheel are disabled while the diff or comments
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
	switch {
	case m.commentsOpen:
		treeH, _, wide, isStacked := m.commentsLayout()
		if wide {
			return split(zoneComments)
		}
		_ = isStacked
		return stacked(treeH, zoneComments)
	case m.diffOpen:
		treeH, _, wide, _ := m.diffLayout()
		if wide {
			return split(zoneDiff)
		}
		return stacked(treeH, zoneDiff)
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
		treeH, _ := detailStackHeights(body)
		return stacked(treeH, zoneDetail)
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

// rowAtY maps a terminal Y to a visible tree row index. Table
// content layout: optional top border (1 line), heading + rule
// (2 lines), then 2 lines per row (content + rule; a click on a
// rule line lands on the row above it). The window start is the
// same computation renderTreeTableContent uses.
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
	idx := m.treeWindowStart(rowsVis) + rel/2
	if idx < 0 || idx >= len(m.rows) || idx >= m.treeWindowStart(rowsVis)+rowsVis {
		return 0, false
	}
	return idx, true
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
