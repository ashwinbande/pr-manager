package tui

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"pr-manager/internal/core"
)

// Live sticky TUI search/filter (issue #32). TUI only: filter
// applies in the TUI over already-loaded data. One query per view
// (main tree, notifications pane); focus + text survive poll
// reloads, focus turns off when leaving scope.

// --- token/match core -------------------------------------------------------

func searchTokens(query string) []string {
	return strings.Fields(query) // splits on Unicode whitespace, drops empties
}

func (m Model) mainSearchTokens() []string  { return searchTokens(m.searchMain) }
func (m Model) notifSearchTokens() []string { return searchTokens(m.searchNotif) }

func (m Model) mainFilterActive() bool  { return len(m.mainSearchTokens()) > 0 }
func (m Model) notifFilterActive() bool { return len(m.notifSearchTokens()) > 0 }

// foldHit reports whether token occurs in s under Unicode simple
// fold (per-rune EqualFold on the original runes).
func foldHit(token, s string) bool {
	if token == "" {
		return false
	}
	tr, sr := []rune(token), []rune(s)
	if len(tr) > len(sr) {
		return false
	}
	for i := 0; i+len(tr) <= len(sr); i++ {
		ok := true
		for j := range tr {
			if !strings.EqualFold(string(tr[j]), string(sr[i+j])) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// foldIntervals returns merged rune-index intervals [start,end)
// where any token hits s.
func foldIntervals(s string, tokens []string) [][2]int {
	sr := []rune(s)
	var ivs [][2]int
	for _, tok := range tokens {
		tr := []rune(tok)
		if len(tr) == 0 || len(tr) > len(sr) {
			continue
		}
		for i := 0; i+len(tr) <= len(sr); i++ {
			ok := true
			for j := range tr {
				if !strings.EqualFold(string(tr[j]), string(sr[i+j])) {
					ok = false
					break
				}
			}
			if ok {
				ivs = append(ivs, [2]int{i, i + len(tr)})
			}
		}
	}
	if len(ivs) == 0 {
		return nil
	}
	// sort by start (insertion via simple sort)
	for i := 1; i < len(ivs); i++ {
		for j := i; j > 0 && (ivs[j][0] < ivs[j-1][0] || (ivs[j][0] == ivs[j-1][0] && ivs[j][1] < ivs[j-1][1])); j-- {
			ivs[j], ivs[j-1] = ivs[j-1], ivs[j]
		}
	}
	merged := ivs[:1]
	for _, iv := range ivs[1:] {
		last := &merged[len(merged)-1]
		if iv[0] <= last[1] {
			if iv[1] > last[1] {
				last[1] = iv[1]
			}
		} else {
			merged = append(merged, iv)
		}
	}
	return merged
}

var searchHighlightFg = lipgloss.AdaptiveColor{Light: "25", Dark: "75"}

// renderHighlighted renders s with base style, highlighted
// intervals in base+underline+accent fg. ANSI-stripped output is
// exactly s.
func renderHighlighted(s string, tokens []string, base lipgloss.Style) string {
	ivs := foldIntervals(s, tokens)
	if len(ivs) == 0 {
		return base.Render(s)
	}
	hl := base.Foreground(searchHighlightFg).Underline(true)
	runes := []rune(s)
	var b strings.Builder
	pos := 0
	for _, iv := range ivs {
		if iv[0] > pos {
			b.WriteString(base.Render(string(runes[pos:iv[0]])))
		}
		b.WriteString(hl.Render(string(runes[iv[0]:iv[1]])))
		pos = iv[1]
	}
	if pos < len(runes) {
		b.WriteString(base.Render(string(runes[pos:])))
	}
	return b.String()
}

func tokenHitsAny(token string, fields []string) bool {
	for _, f := range fields {
		if foldHit(token, f) {
			return true
		}
	}
	return false
}

func prMatchesTokens(pr *core.PRListEntry, tokens []string) bool {
	if pr == nil {
		return false
	}
	fields := []string{strconv.Itoa(pr.Number), pr.URL}
	if pr.SnapshotPresent {
		fields = append(fields, pr.Title)
		fields = append(fields, pr.Reviewers...)
	}
	for _, tok := range tokens {
		if !tokenHitsAny(tok, fields) {
			return false
		}
	}
	return true
}

func notifMatchesTokens(n core.Notification, tokens []string) bool {
	fields := []string{n.Title, n.Body}
	if n.PRURL != "" {
		if _, num, _, err := core.ParsePRURL(n.PRURL); err == nil {
			fields = append(fields, strconv.Itoa(num))
		}
	}
	for _, tok := range tokens {
		if !tokenHitsAny(tok, fields) {
			return false
		}
	}
	return true
}

// --- counts -----------------------------------------------------------------

func (m Model) mainTotalPRs() int {
	n := 0
	for _, f := range m.view.Features {
		for _, re := range f.Repos {
			n += len(re.PRs)
		}
	}
	return n
}

func (m Model) mainMatchCount(tokens []string) int {
	n := 0
	for i := range m.view.Features {
		for j := range m.view.Features[i].Repos {
			for k := range m.view.Features[i].Repos[j].PRs {
				if prMatchesTokens(&m.view.Features[i].Repos[j].PRs[k], tokens) {
					n++
				}
			}
		}
	}
	return n
}

// --- scope / focus -----------------------------------------------------------

type searchKind int

const (
	searchNone searchKind = iota
	searchMainKind
	searchNotifKind
)

func (m Model) searchKind() searchKind {
	if m.overlay == overlayNotifications {
		return searchNotifKind
	}
	if m.overlay == overlayNone && !m.detailOpen && !m.diffOpen && !m.commentsOpen {
		return searchMainKind
	}
	return searchNone
}

func (m Model) searchLineVisible() bool { return m.searchKind() != searchNone }

func (m Model) searchLineCount() int {
	if m.searchLineVisible() {
		return 1
	}
	return 0
}

func (m *Model) sanitizeSearchFocus() {
	if m.searchKind() != searchMainKind {
		m.searchMainFocus = false
	}
	if m.overlay != overlayNotifications {
		m.searchNotifFocus = false
	}
}

func (m Model) searchFocusedAny() bool {
	return (m.searchMainFocus && m.searchKind() == searchMainKind) ||
		(m.searchNotifFocus && m.overlay == overlayNotifications)
}

// --- search line rendering ----------------------------------------------------

const searchCursorGlyph = "▌"

// searchLineParts builds the plain search line and clear span
// [start,end) (display columns; -1 when no clear affordance).
func (m Model) searchLineParts(width int) (string, int, int) {
	kind := m.searchKind()
	if kind == searchNone || width < 1 {
		return "", -1, -1
	}
	var query string
	focused := false
	var tokens []string
	var counts string
	if kind == searchMainKind {
		query, focused, tokens = m.searchMain, m.searchMainFocus, m.mainSearchTokens()
		if len(tokens) > 0 {
			counts = fmt.Sprintf("matches %d of %d PRs", m.mainMatchCount(tokens), m.mainTotalPRs())
		}
	} else {
		query, focused, tokens = m.searchNotif, m.searchNotifFocus, m.notifSearchTokens()
		if len(tokens) > 0 {
			counts = fmt.Sprintf("matches %d of %d", len(m.notifFilteredIndices()), len(m.notifEntries))
		}
	}
	cursor := ""
	if focused {
		cursor = searchCursorGlyph
	}
	display := query
	if !focused && query == "" {
		display = "search…"
	}
	prefix := "/ "
	clearText := ""
	if len(tokens) > 0 {
		clearText = "(x)"
	}
	// Try with counts, then without (counts drop first at narrow width).
	for _, withCounts := range []bool{counts != "", false} {
		suffix := ""
		if withCounts && counts != "" {
			suffix += "  " + counts
		}
		if clearText != "" {
			suffix += " " + clearText
		}
		budget := width - textWidth(prefix) - textWidth(cursor) - textWidth(suffix)
		if budget < 0 {
			continue
		}
		// tail window of display
		disp := tailRunes(display, budget)
		line := prefix + disp + cursor + suffix
		if textWidth(line) > width {
			continue
		}
		clearStart, clearEnd := -1, -1
		if clearText != "" {
			clearEnd = textWidth(line)
			clearStart = clearEnd - len(clearText)
		}
		return line, clearStart, clearEnd
	}
	// Extremely narrow: compose query tail + cursor + full
	// (x) within width when they fit (width>=4 focused, >=3
	// unfocused); below that (x) truncates by necessity.
	if clearText != "" {
		avail := width - textWidth(clearText) - textWidth(cursor)
		if avail < 0 {
			line := tailRunes(clearText, width)
			return line, 0, textWidth(line)
		}
		line := tailRunes(display, avail) + cursor + clearText
		return line, textWidth(line) - len(clearText), textWidth(line)
	}
	line := tailRunes(prefix+display+cursor, width)
	return line, -1, -1
}

func tailRunes(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if textWidth(s) <= maxWidth {
		return s
	}
	runes := []rune(s)
	// keep tail fitting maxWidth columns
	out := runes
	for len(out) > 0 && textWidth(string(out)) > maxWidth {
		out = out[1:]
	}
	return string(out)
}

func (m Model) searchLineStyled(width int) string {
	plain, clearStart, clearEnd := m.searchLineParts(width)
	if plain == "" || clearStart < 0 {
		return plain
	}
	head := sliceByWidth(plain, 0, clearStart)
	mid := sliceByWidth(plain, clearStart, clearEnd)
	return head + keycapStyle.Render(mid)
}

func sliceByWidth(s string, startCol, endCol int) string {
	col := 0
	var b strings.Builder
	for _, r := range s {
		w := textWidth(string(r))
		if w == 0 {
			w = 1
		}
		if col >= startCol && col < endCol {
			b.WriteRune(r)
		}
		col += w
	}
	return b.String()
}

func (m Model) searchClearSpanAt(width int) (int, int) {
	_, cs, ce := m.searchLineParts(width)
	return cs, ce
}

func (m Model) searchLineY() int {
	h := m.effectiveHeight()
	if h < 2 {
		return -1
	}
	return h - 2
}

// --- focused key handling -----------------------------------------------------

func sanitizeSearchRunes(rs []rune) []rune {
	out := make([]rune, 0, len(rs))
	for _, r := range rs {
		switch {
		case r == '\r' || r == '\n':
			out = append(out, ' ')
		case unicode.IsControl(r):
			// drop
		default:
			out = append(out, r)
		}
	}
	return out
}

func appendSearchRune(s string, rs []rune) string {
	return s + string(sanitizeSearchRunes(rs))
}

func dropLastRune(s string) string {
	r := []rune(s)
	if len(r) == 0 {
		return s
	}
	return string(r[:len(r)-1])
}

// handleSearchKey applies one keypress while a search box is
// focused. Returns updated model.
func (m Model) handleSearchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	kind := m.searchKind()
	isNotif := kind == searchNotifKind
	prevID, prevHas := m.mainPrevIdentity()
	prevCursor := m.cursor
	var prevNotifID notifIdentity
	var prevNotifHas bool
	if isNotif {
		prevNotifID, prevNotifHas = m.currentNotifIdentity()
	}
	key := msg.String()
	switch {
	case (key == "enter" || key == "esc") && msg.Type != tea.KeyRunes:
		if isNotif {
			m.searchNotifFocus = false
		} else {
			m.searchMainFocus = false
		}
		return m, nil
	case (key == "backspace" || key == "ctrl+h") && msg.Type != tea.KeyRunes:
		if isNotif {
			m.searchNotif = dropLastRune(m.searchNotif)
			m.applyNotifFilter(prevNotifID, prevNotifHas)
		} else {
			m.searchMain = dropLastRune(m.searchMain)
			m.applyMainFilter(prevID, prevHas, prevCursor)
		}
		return m, nil
	case msg.Alt:
		return m, nil
	case msg.Paste:
		rs := sanitizeSearchRunes(msg.Runes)
		if isNotif {
			m.searchNotif = appendSearchRune(m.searchNotif, rs)
			m.applyNotifFilter(prevNotifID, prevNotifHas)
		} else {
			m.searchMain = appendSearchRune(m.searchMain, rs)
			m.applyMainFilter(prevID, prevHas, prevCursor)
		}
		return m, nil
	case msg.Type == tea.KeyRunes || msg.Type == tea.KeySpace:
		rs := msg.Runes
		if len(rs) == 0 && msg.Type == tea.KeySpace {
			rs = []rune{' '}
		}
		rs = sanitizeSearchRunes(rs)
		if isNotif {
			m.searchNotif += string(rs)
			m.applyNotifFilter(prevNotifID, prevNotifHas)
		} else {
			m.searchMain += string(rs)
			m.applyMainFilter(prevID, prevHas, prevCursor)
		}
		return m, nil
	default:
		// all other non-printable keys ignored while focused
		return m, nil
	}
}

func (m Model) mainPrevIdentity() (rowIdentity, bool) {
	return m.selectedIdentity()
}

func (m *Model) applyMainFilter(prevID rowIdentity, prevHas bool, prevCursor int) {
	m.rebuildRows()
	m.restoreSelectionWithIndex(prevID, prevHas, prevCursor)
	m.ensureVisible()
	m.marqueeOffset, m.marqueeHold, m.marqueeFor = 0, 0, 0
}

// applyMainCursorAfterRebuild is used after clearing via (x).
func (m *Model) clearMainSearch() {
	prevID, prevHas := m.mainPrevIdentity()
	prevCursor := m.cursor
	m.searchMain = ""
	m.searchMainFocus = false
	m.rebuildRows()
	m.restoreSelectionWithIndex(prevID, prevHas, prevCursor)
	m.ensureVisible()
	m.marqueeOffset, m.marqueeHold, m.marqueeFor = 0, 0, 0
}

func (m *Model) clearNotifSearch() {
	prevID, prevHas := m.currentNotifIdentity()
	m.searchNotif = ""
	m.searchNotifFocus = false
	m.applyNotifFilter(prevID, prevHas)
}

// --- notifications identity / filtering ---------------------------------------

type notifIdentity struct {
	ts      time.Time
	title   string
	body    string
	prurl   string
	feature string
	occ     int
}

func notifKeyOf(n core.Notification) notifIdentity {
	return notifIdentity{ts: n.Timestamp, title: n.Title, body: n.Body, prurl: n.PRURL, feature: n.Feature}
}

func computeNotifIdentity(entries []core.Notification, idx int) notifIdentity {
	if idx < 0 || idx >= len(entries) {
		return notifIdentity{}
	}
	key := notifKeyOf(entries[idx])
	occ := 0
	for i := 0; i < idx; i++ {
		if notifKeyOf(entries[i]) == notifKeyOf(entries[idx]) {
			occ++
		}
	}
	key.occ = occ
	return key
}

func (m Model) notifFilteredIndices() []int {
	tokens := m.notifSearchTokens()
	if len(tokens) == 0 {
		idx := make([]int, len(m.notifEntries))
		for i := range idx {
			idx[i] = i
		}
		return idx
	}
	var idx []int
	for i, n := range m.notifEntries {
		if notifMatchesTokens(n, tokens) {
			idx = append(idx, i)
		}
	}
	return idx
}

func (m Model) notifFilteredEntries() []core.Notification {
	idx := m.notifFilteredIndices()
	out := make([]core.Notification, 0, len(idx))
	for _, i := range idx {
		out = append(out, m.notifEntries[i])
	}
	return out
}

func (m Model) currentNotifIdentity() (notifIdentity, bool) {
	idx := m.notifFilteredIndices()
	if m.notifCursor < 0 || m.notifCursor >= len(idx) {
		return notifIdentity{}, false
	}
	return computeNotifIdentity(m.notifEntries, idx[m.notifCursor]), true
}

func (m *Model) saveNotifIdentity() {
	if id, ok := m.currentNotifIdentity(); ok {
		m.notifSavedID = id
		m.notifSavedHas = true
	}
}

func (m *Model) applyNotifFilter(prevID notifIdentity, prevHas bool) {
	idx := m.notifFilteredIndices()
	m.notifMarqueeOffset, m.notifMarqueeHold, m.notifMarqueeFor = 0, 0, 0
	if len(idx) == 0 {
		if m.notifFilterActive() {
			m.notifCursor = -1
		} else {
			m.notifCursor = 0
		}
		return
	}
	if prevHas {
		for fi, oi := range idx {
			if computeNotifIdentity(m.notifEntries, oi) == prevID {
				m.notifCursor = fi
				return
			}
		}
	}
	m.notifCursor = 0
}

func (m *Model) restoreNotifSelectionOnOpen() {
	if m.notifSavedHas {
		m.applyNotifFilter(m.notifSavedID, true)
		return
	}
	m.applyNotifFilter(notifIdentity{}, false)
}
