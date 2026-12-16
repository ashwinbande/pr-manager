package tui

import (
	tea "github.com/charmbracelet/bubbletea"
	"pr-manager/internal/store"
	"sort"
)

func (m Model) updateDiffKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "q":
		return m.openQuitConfirm()
	case "d", "esc":
		// Close returns focus to the tree.
		m.diffOpen = false
		m.diffLoading = false
		return m, nil
	case "r":
		// Pane-local diff refresh: while the diff pane is
		// open/focused r refreshes the diff; with tree/detail
		// focus r re-requests review (SPEC 9.2 reconciliation).
		if m.diffURL != "" {
			m.diffLoading = true
			m.diffErr = ""
			return m, m.loadDiffCmd(m.diffURL)
		}
		return m, nil
	case "j", "down":
		m.diffVP.LineDown(1)
		return m, nil
	case "k", "up":
		m.diffVP.LineUp(1)
		return m, nil
	default:
		// Let the viewport handle paging/mousewheel; all other
		// keys (incl. Task 13 write keys) are ignored.
		var cmd tea.Cmd
		m.diffVP, cmd = m.diffVP.Update(msg)
		return m, cmd
	}
}

func (m Model) move(delta int) (tea.Model, tea.Cmd) {
	if len(m.rows) == 0 {
		return m, nil
	}
	if m.cursor < 0 {
		for i, r := range m.rows {
			if r.kind == rowPR {
				m.cursor = i
				break
			}
		}
		if m.cursor < 0 {
			m.cursor = 0
		}
		m.ensureVisible()
		return m, nil
	}
	m.cursor += delta
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.cursor >= len(m.rows) {
		m.cursor = len(m.rows) - 1
	}
	m.ensureVisible()
	if m.detailOpen {
		if pr := m.selectedPR(); pr != nil {
			m.detailSeq++
			m.detailURL = pr.URL
			m.detail = nil
			m.detailErr = ""
			m.detailYOffset = 0
			return m, m.loadDetailCmd(pr.URL, m.detailSeq)
		}
		// Selection left the PRs: the pane shows its hint.
		m.detail = nil
		m.detailURL = ""
		m.detailErr = ""
	}
	if m.commentsOpen {
		if pr := m.selectedPR(); pr != nil {
			m.commentsSeq++
			m.commentsURL = pr.URL
			m.commentsView = nil
			m.commentsErr = ""
			m.commentsSel = -1 // latest once loaded
			m.commentsLoading = true
			m.resizeComments()
			return m, m.loadCommentsCmd(pr.URL, m.commentsSeq)
		}
		m.commentsView = nil
		m.commentsURL = ""
		m.commentsErr = ""
	}
	return m, nil
}

// setCollapsed collapses (expand=false, the h key) or expands
// (expand=true, the l key) the selected feature/repo row.
func (m Model) setCollapsed(expand bool) (tea.Model, tea.Cmd) {
	if m.mainFilterActive() {
		return m, nil
	}
	k := m.selectedCollapsible()
	if k == nil {
		return m, nil
	}
	if expand {
		delete(m.collapsed, *k)
	} else {
		m.collapsed[*k] = true
	}
	m.persistUI()
	identity, _ := m.selectedIdentity()
	index := m.cursor
	m.rebuildRows()
	m.restoreSelection(identity, index)
	m.ensureVisible()
	return m, nil
}

func (m Model) toggleCollapse(k collapseKey) (tea.Model, tea.Cmd) {
	if m.mainFilterActive() {
		return m, nil
	}
	if m.collapsed[k] {
		delete(m.collapsed, k)
	} else {
		m.collapsed[k] = true
	}
	m.persistUI()
	identity, _ := m.selectedIdentity()
	index := m.cursor
	m.rebuildRows()
	m.restoreSelection(identity, index)
	m.ensureVisible()
	return m, nil
}

// resizeDiff sizes the diff viewport to the current diff pane
// geometry (see layoutHeights).
func (m *Model) resizeDiff() {
	vpW, vpH := m.diffViewportSize()
	m.diffVP.Width = vpW
	m.diffVP.Height = vpH
}

func (m Model) effectiveWidth() int {
	if m.width <= 0 {
		return 80
	}
	return m.width
}

func (m Model) effectiveHeight() int {
	if m.height <= 0 {
		return 24
	}
	return m.height
}

// persistUI writes the collapsed set (structured entries,
// sorted deterministically) to ui.yaml through the store.
func (m *Model) persistUI() {
	if m.store == nil || m.ui == nil {
		return
	}
	if m.collapsed == nil {
		m.collapsed = map[collapseKey]bool{}
	}
	m.ui.Collapsed = collapsedEntries(m.collapsed)
	_ = m.store.SaveUI(m.ui)
}

func collapsedEntries(c map[collapseKey]bool) []store.CollapsedEntry {
	keys := make([]collapseKey, 0, len(c))
	for k, on := range c {
		if on {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].feature != keys[j].feature {
			return keys[i].feature < keys[j].feature
		}
		if keys[i].repoLevel != keys[j].repoLevel {
			return !keys[i].repoLevel // feature-level first
		}
		return keys[i].repo < keys[j].repo
	})
	out := make([]store.CollapsedEntry, 0, len(keys))
	for _, k := range keys {
		if k.repoLevel {
			repo := k.repo
			out = append(out, store.CollapsedEntry{Feature: k.feature, Repo: &repo})
		} else {
			out = append(out, store.CollapsedEntry{Feature: k.feature, Repo: nil})
		}
	}
	return out
}

// applyDoneAutoCollapse implements SPEC 9.1's "Done features
// auto-collapse on becoming Done (once)": a Done feature not yet
// in ui.DoneAutoCollapsed gains a persisted feature-level
// collapsed entry and is recorded; a feature that is not Done is
// removed from the record (re-armed for its next Done transition).
// A user re-expanding a Done feature therefore stays expanded
// across restarts until it leaves and re-enters Done.
func (m *Model) applyDoneAutoCollapse() {
	if m.ui == nil {
		m.ui = &store.UI{}
	}
	if m.collapsed == nil {
		m.collapsed = map[collapseKey]bool{}
	}
	seen := map[string]bool{}
	for _, name := range m.ui.DoneAutoCollapsed {
		seen[name] = true
	}
	present := map[string]bool{}
	changed := false
	for _, f := range m.view.Features {
		present[f.Name] = true
		switch {
		case f.Done && !seen[f.Name]:
			m.collapsed[collapseKey{feature: f.Name}] = true
			seen[f.Name] = true
			changed = true
		case !f.Done && seen[f.Name]:
			delete(seen, f.Name)
			changed = true
		}
	}
	// Prune records for features no longer in the (non-archived)
	// tree so a recreated feature starts fresh.
	for name := range seen {
		if !present[name] {
			delete(seen, name)
			changed = true
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	if !equalStrings(names, m.ui.DoneAutoCollapsed) {
		changed = true
	}
	m.ui.DoneAutoCollapsed = names
	if changed {
		m.persistUI()
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
