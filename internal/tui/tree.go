package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"pr-manager/internal/core"
	"pr-manager/internal/store"
)

// Row kinds in the flattened, selectable tree (SPEC 9.1). Only
// visible rows exist: children of a collapsed feature/repo are
// not rows and cannot be selected.
type rowKind int

const (
	rowFeature rowKind = iota
	rowRepo
	rowPR
)

type collapseKey struct {
	feature   string
	repo      string
	repoLevel bool // false = feature-level entry (repo ignored)
}

type row struct {
	kind    rowKind
	feature string
	repo    string
	// featureEntry/repoEntry carry the rollups for rendering;
	// pr carries the PR row data.
	featureEntry *core.FeatureListEntry
	repoEntry    *core.RepoListEntry
	pr           *core.PRListEntry
}

// identity is the stable selection key used to restore the
// cursor across reloads/collapse toggles.
type rowIdentity struct {
	kind    rowKind
	feature string
	repo    string
	url     string
}

func (r row) identity() rowIdentity {
	id := rowIdentity{kind: r.kind, feature: r.feature, repo: r.repo}
	if r.pr != nil {
		id.url = r.pr.URL
	}
	return id
}

func (m Model) selectedRow() *row {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return nil
	}
	return &m.rows[m.cursor]
}

func (m Model) selectedPR() *core.PRListEntry {
	if r := m.selectedRow(); r != nil && r.kind == rowPR {
		return r.pr
	}
	return nil
}

func (m Model) selectedCollapsible() *collapseKey {
	r := m.selectedRow()
	if r == nil {
		return nil
	}
	switch r.kind {
	case rowFeature:
		return &collapseKey{feature: r.feature}
	case rowRepo:
		return &collapseKey{feature: r.feature, repo: r.repo, repoLevel: true}
	}
	return nil
}

func (m Model) selectedIdentity() (rowIdentity, bool) {
	if r := m.selectedRow(); r != nil {
		return r.identity(), true
	}
	return rowIdentity{}, false
}

// restoreSelection puts the cursor back on the row with the same
// identity when it still exists (and is visible), else clamps
// the previous index into range.
func (m *Model) restoreSelection(id rowIdentity, index int) {
	m.restoreSelectionWithIndex(id, id.feature != "" || id.kind == rowPR, index)
}

func (m *Model) restoreSelectionWithIndex(id rowIdentity, has bool, index int) {
	if len(m.rows) == 0 {
		if m.mainFilterActive() {
			m.cursor = -1
		} else {
			m.cursor = 0
		}
		return
	}
	if m.mainFilterActive() {
		// Filtered rule (issue #32): stay on same PR if it still
		// matches; else first PR under the old ancestor if kept;
		// else first PR row overall. Never an ancestor row.
		if has && id.kind == rowPR {
			for i, r := range m.rows {
				if r.kind == rowPR && r.pr != nil && r.identity() == id {
					m.cursor = i
					return
				}
			}
		}
		if has && id.kind == rowFeature {
			for i, r := range m.rows {
				if r.kind == rowPR && r.feature == id.feature {
					m.cursor = i
					return
				}
			}
		}
		if has && id.kind == rowRepo {
			for i, r := range m.rows {
				if r.kind == rowPR && r.feature == id.feature && r.repo == id.repo {
					m.cursor = i
					return
				}
			}
		}
		for i, r := range m.rows {
			if r.kind == rowPR {
				m.cursor = i
				return
			}
		}
		m.cursor = 0
		return
	}
	if has && (id.kind == rowPR || id.feature != "") {
		for i, r := range m.rows {
			if r.identity() == id {
				m.cursor = i
				return
			}
		}
	}
	m.cursor = index
	if m.cursor < 0 {
		// No prior selection (e.g. cleared from zero matches):
		// land on the first PR row when one is visible.
		m.cursor = 0
		for i, r := range m.rows {
			if r.kind == rowPR {
				m.cursor = i
				break
			}
		}
	}
	if m.cursor >= len(m.rows) {
		m.cursor = len(m.rows) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
}

// rebuildRows flattens the core list view honouring collapsed
// state. Archived features never reach the view (core ListPRs
// default excludes them), so they are hidden here too.
func (m *Model) rebuildRows() {
	m.rows = nil
	tokens := m.mainSearchTokens()
	filtered := len(tokens) > 0
	for i := range m.view.Features {
		f := m.view.Features[i]
		fe := f
		if filtered {
			// Only ancestors with >=1 matching PR; force-expanded.
			featStart := len(m.rows)
			m.rows = append(m.rows, row{kind: rowFeature, feature: f.Name, featureEntry: &fe})
			for j := range f.Repos {
				re := f.Repos[j]
				rp := re
				repoStart := len(m.rows)
				m.rows = append(m.rows, row{kind: rowRepo, feature: f.Name, repo: re.Repo, featureEntry: &fe, repoEntry: &rp})
				for k := range re.PRs {
					pr := re.PRs[k]
					if !prMatchesTokens(&pr, tokens) {
						continue
					}
					m.rows = append(m.rows, row{kind: rowPR, feature: f.Name, repo: re.Repo, featureEntry: &fe, pr: &pr})
				}
				if len(m.rows) == repoStart+1 {
					m.rows = m.rows[:repoStart]
				}
			}
			if len(m.rows) == featStart+1 {
				m.rows = m.rows[:featStart]
			}
			continue
		}
		m.rows = append(m.rows, row{kind: rowFeature, feature: f.Name, featureEntry: &fe})
		if m.collapsed[collapseKey{feature: f.Name}] {
			continue
		}
		for j := range f.Repos {
			re := f.Repos[j]
			rp := re
			m.rows = append(m.rows, row{kind: rowRepo, feature: f.Name, repo: re.Repo, featureEntry: &fe, repoEntry: &rp})
			if m.collapsed[collapseKey{feature: f.Name, repo: re.Repo, repoLevel: true}] {
				continue
			}
			for k := range re.PRs {
				pr := re.PRs[k]
				m.rows = append(m.rows, row{kind: rowPR, feature: f.Name, repo: re.Repo, featureEntry: &fe, pr: &pr})
			}
		}
	}
	if len(m.rows) == 0 {
		if filtered {
			m.cursor = -1
		} else {
			m.cursor = 0
		}
		return
	}
	if m.cursor >= len(m.rows) {
		m.cursor = len(m.rows) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
}

// ensureVisible scrolls the tree offset so the cursor row is in
// the rendered window for the current body height.
func (m *Model) ensureVisible() {
	if m.cursor < 0 {
		m.offset = 0
		return
	}
	treeH := m.treeVisibleRows()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+treeH {
		m.offset = m.cursor - treeH + 1
	}
	if m.offset < 0 {
		m.offset = 0
	}
	maxOff := len(m.rows) - treeH
	if maxOff < 0 {
		maxOff = 0
	}
	if m.offset > maxOff {
		m.offset = maxOff
	}
}

// treeVisibleRowsRaw is how many tree rows fit the current tree
// pane (may be 0 at tiny heights, where no row actually
// renders): table rows take 2 lines (content + rule) below a
// 2-line heading; bordered panes lose 2 more lines. Mirrors
// the geometry renderBody actually uses in each mode.
func (m Model) treeVisibleRowsRaw() int {
	body := m.bodyHeight()
	width := m.effectiveWidth()
	atLeast0 := func(n int) int {
		if n < 0 {
			return 0
		}
		return n
	}
	if m.diffOpen {
		treeH, _, wide, stacked := m.diffLayout()
		if wide || stacked {
			return atLeast0(tableRowsVisible(treeH))
		}
		return atLeast0(tableContentRowsVisible(treeH))
	}
	if m.commentsOpen {
		treeH, _, wide, stacked := m.commentsLayout()
		if wide || stacked {
			return atLeast0(tableRowsVisible(treeH))
		}
		return atLeast0(tableContentRowsVisible(treeH))
	}
	if m.detailOpen && m.overlay == overlayNone {
		if width >= 90 {
			treeOuterW := width * 55 / 100
			if body >= 8 && treeOuterW-4 >= 10 && width-treeOuterW-1-4 >= 10 {
				return atLeast0(tableRowsVisible(body))
			}
			return atLeast0(tableContentRowsVisible(body))
		}
		treeH, detailH := detailStackHeights(body)
		if body >= 10 && width >= 10 && treeH-2 >= 3 && detailH-2 >= 3 {
			return atLeast0(tableRowsVisible(treeH))
		}
		return atLeast0(tableContentRowsVisible(treeH))
	}
	return atLeast0(tableRowsVisible(body))
}

// treeVisibleRows clamps the raw capacity to at least 1 for
// scrolling math (ensureVisible). Hit-testing uses the raw
// value: a clamped-to-1 window at a pane too small to render
// any row must not accept clicks.
func (m Model) treeVisibleRows() int {
	n := m.treeVisibleRowsRaw()
	if n < 1 {
		return 1
	}
	return n
}

// layoutHeights returns (treeHeight, diffHeight) pane heights
// for the body area. When the diff pane is closed diffHeight
// is 0 and the tree gets the whole body (the detail pane
// shares/splits inside renderBody instead).
func (m Model) layoutHeights() (int, int) {
	treeH, diffH, _, _ := m.diffLayout()
	return treeH, diffH
}

// diffLayout is the single source of diff geometry: wide =
// side-by-side bordered panes (both full body height),
// stacked = narrow bordered stacked panes, otherwise the
// plain stacked fallback with tree on top, diff below (2/3).
// renderBody and resizeDiff both derive from this.
func (m Model) diffLayout() (treeH, diffH int, wide, stacked bool) {
	body := m.bodyHeight()
	width := m.effectiveWidth()
	if !m.diffOpen {
		return body, 0, false, false
	}
	if width >= 90 && body >= 8 {
		treeOuterW := width * 55 / 100
		diffOuterW := width - treeOuterW - 1
		if treeOuterW-4 >= 10 && diffOuterW-4 >= 10 {
			return body, body, true, false
		}
	}
	if body >= 10 && width >= 10 {
		th, dh := detailStackHeights(body)
		if th-2 >= 3 && dh-2 >= 3 {
			return th, dh, false, true
		}
	}
	if body < 4 {
		return 1, body - 1, false, false
	}
	diffH = body * 2 / 3
	if diffH < 3 {
		diffH = 3
	}
	treeH = body - diffH
	if treeH < 1 {
		treeH = 1
		diffH = body - 1
	}
	return treeH, diffH, false, false
}

// detailStackHeights splits body height for narrow stacked
// panes: tree on top, detail/diff below.
func detailStackHeights(bodyH int) (topH, bottomH int) {
	topH = bodyH / 2
	if topH < 1 {
		topH = 1
	}
	bottomH = bodyH - topH
	if bottomH < 1 {
		bottomH = 1
		topH = bodyH - 1
		if topH < 1 {
			topH = 1
		}
	}
	return topH, bottomH
}

// headerLineCount counts lines above the body: the persistent
// stale banner and load error. The transient/sticky notice line
// renders at the bottom (see noticeLineCount), not here.
func (m Model) headerLineCount() int {
	n := 0 // no title bar; only stale/error lines sit above the body
	if m.effectiveStale() {
		n++
	}
	if m.loadErr != "" {
		n++
	}
	return n
}

// noticeLineCount is 1 when a notice (transient or sticky error)
// is showing; it renders directly above the footer.
func (m Model) noticeLineCount() int {
	if m.notice != "" {
		return 1
	}
	return 0
}

func (m Model) bodyHeight() int {
	h := m.effectiveHeight() - m.headerLineCount() - m.noticeLineCount() - m.searchLineCount() - 1 // footer
	if h < 1 {
		return 1
	}
	return h
}

// effectiveStale applies SPEC 9.3's age rule at render time on
// top of the freshness loaded from core: even without a file
// change, the passage of time can make the loaded snapshot
// stale. The loaded Stale flag (poll_error / never polled /
// already old at load) always wins.
func (m Model) effectiveStale() bool {
	f := m.view.Freshness
	if f.Stale {
		return true
	}
	if f.GeneratedAt == nil {
		return f.PollIntervalSeconds > 0 && m.loaded
	}
	return m.now().Sub(*f.GeneratedAt) > 3*time.Duration(f.PollIntervalSeconds)*time.Second
}

// --- Badge / age helpers (text first; colour is redundant) ----

// statusBadge returns the short TUI label (max 8 chars, fits the
// STATUS column). The CLI twin in pr_read_cmd.go keeps long labels
// by design; do not "fix" parity between the two.
func statusBadge(status string) string {
	switch status {
	case "merged":
		return "MERGED"
	case "closed":
		return "CLOSED"
	case "draft":
		return "DRAFT"
	case "conflict":
		return "CONFLICT"
	case "ci_failed":
		return "CI FAIL"
	case "changes_requested":
		return "CHG REQ"
	case "ci_pending":
		return "CI PEND"
	case "ready_to_merge":
		return "READY"
	case "approved":
		return "APPROVED"
	case "awaiting_review":
		return "AWIT REV"
	case "pending_team_ask":
		return "PEND ASK"
	case "self_review":
		return "SELF REV"
	case core.StatusUnknown:
		return "NO SNAP"
	default:
		return strings.ToUpper(status)
	}
}

// Adaptive palette: Light values keep contrast on light terminal
// backgrounds (e.g. "228" pale yellow is unreadable there); Dark
// values keep the original ANSI-256 picks.
var (
	selBg       = lipgloss.AdaptiveColor{Light: "252", Dark: "236"}
	selMarkerFg = lipgloss.AdaptiveColor{Light: "168", Dark: "211"}
	groupBg     = lipgloss.AdaptiveColor{Light: "254", Dark: "238"}
	titleFg     = lipgloss.AdaptiveColor{Light: "16", Dark: "15"}
	diffAddFg   = lipgloss.AdaptiveColor{Light: "#1a7f37", Dark: "#3fb950"}
	diffAddBg   = lipgloss.AdaptiveColor{Light: "#e6ffec", Dark: "#12261e"}
	diffDelFg   = lipgloss.AdaptiveColor{Light: "#d1242f", Dark: "#f85149"}
	diffDelBg   = lipgloss.AdaptiveColor{Light: "#ffebe9", Dark: "#2d1b1e"}
	headerBg    = lipgloss.AdaptiveColor{Light: "255", Dark: "234"}
	accentColor = lipgloss.AdaptiveColor{Light: "25", Dark: "75"}
)

// featureColors maps the store preset color names (issue #17) to
// row backgrounds: pale on light terminals, deep on dark, so the
// (already adaptive) title/dim foregrounds stay readable.
var featureColors = map[string]lipgloss.AdaptiveColor{
	"red":     {Light: "217", Dark: "52"},
	"orange":  {Light: "216", Dark: "94"},
	"yellow":  {Light: "228", Dark: "58"},
	"green":   {Light: "157", Dark: "22"},
	"cyan":    {Light: "159", Dark: "23"},
	"blue":    {Light: "153", Dark: "17"},
	"magenta": {Light: "218", Dark: "53"},
	"gray":    {Light: "251", Dark: "242"},
}

// featureRowBg is the background for one feature row: the preset
// color when set and valid, else the group/select logic. Selection
// always wins (selBg), so a selected colored row stays visibly
// selected; an invalid hand-edited color falls back to default.
func featureRowBg(f *core.FeatureListEntry, selected, group bool) (lipgloss.TerminalColor, bool) {
	if !selected {
		if c, ok := featurePresetBg(f); ok {
			return c, true
		}
	}
	return bgFor(selected, group)
}

// featurePresetBg is a feature's preset background, when set and
// valid (issue #17).
func featurePresetBg(f *core.FeatureListEntry) (lipgloss.TerminalColor, bool) {
	if f == nil {
		return nil, false
	}
	c, ok := featureColors[f.Color]
	return c, ok
}

// rowBg is the background for any tree row: selection always wins
// (selBg), else the parent feature's preset — the preset tints
// the whole feature block (header, repo rows, PR rows, and the
// table rule lines under them), not only the feature row.
func rowBg(r row, selected bool) (lipgloss.TerminalColor, bool) {
	if selected {
		return selBg, true
	}
	return featurePresetBg(r.featureEntry)
}

func badgeColor(status string) lipgloss.TerminalColor {
	switch status {
	case "conflict", "ci_failed", "changes_requested":
		return lipgloss.AdaptiveColor{Light: "160", Dark: "203"}
	case "ci_pending", "awaiting_review", "draft":
		return lipgloss.AdaptiveColor{Light: "130", Dark: "228"}
	case "ready_to_merge", "approved", "merged":
		return lipgloss.AdaptiveColor{Light: "28", Dark: "42"}
	case "self_review", "pending_team_ask":
		return accentColor
	default:
		return lipgloss.AdaptiveColor{Light: "238", Dark: "240"}
	}
}

func badgeStyle(status string) lipgloss.Style {
	return badgeStyleFor(status, false)
}

func badgeStyleFor(status string, selected bool) lipgloss.Style {
	return badgeStyleBg(status, selBg, selected)
}

// ciStyle colours the ci= token by category; text stays ci=<cat>.
func ciStyleFor(cat string, selected bool) lipgloss.Style {
	return ciStyleBg(cat, selBg, selected)
}

func ciStyleBg(cat string, bg lipgloss.TerminalColor, active bool) lipgloss.Style {
	switch cat {
	case "green":
		return okStyleBg(bg, active)
	case "failed":
		return warnStyleBg(bg, active)
	case "ci_pending":
		return badgeStyleBg("ci_pending", bg, active)
	default:
		return dimStyleBg(bg, active)
	}
}

// formatPRAge formats PR age for the STATE cell. Thresholds:
// <60m -> "5m", <48h -> "8H", <60d -> "3D", else months (d/30) -> "1M".
func formatPRAge(now, created time.Time) string {
	d := now.Sub(created)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dH", int(d/time.Hour))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%dD", int(d/(24*time.Hour)))
	default:
		return fmt.Sprintf("%dM", int(d/(30*24*time.Hour)))
	}
}

// ageTier buckets PR age for colour: fresh <7d, aging <30d, old <60d, stale >=60d.
func ageTier(d time.Duration) string {
	switch {
	case d < 7*24*time.Hour:
		return "fresh"
	case d < 30*24*time.Hour:
		return "aging"
	case d < 60*24*time.Hour:
		return "old"
	default:
		return "stale"
	}
}

// ageStyleFor colours PR age green (fresh) -> amber -> orange -> red (stale).
func ageStyleFor(created, now time.Time, selected bool) lipgloss.Style {
	return ageStyleBg(created, now, selBg, selected)
}

func ageStyleBg(created, now time.Time, bg lipgloss.TerminalColor, active bool) lipgloss.Style {
	d := now.Sub(created)
	if d < 0 {
		d = 0
	}
	var c lipgloss.TerminalColor
	switch ageTier(d) {
	case "fresh":
		c = lipgloss.AdaptiveColor{Light: "28", Dark: "42"}
	case "aging":
		c = lipgloss.AdaptiveColor{Light: "130", Dark: "228"}
	case "old":
		c = lipgloss.AdaptiveColor{Light: "166", Dark: "214"}
	default:
		c = lipgloss.AdaptiveColor{Light: "160", Dark: "203"}
	}
	return styleWithBg(lipgloss.NewStyle().Foreground(c).Bold(true), bg, active)
}

func formatAge(now, t time.Time) string {
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d >= 24*time.Hour:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	case d >= time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	case d >= time.Minute:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	default:
		return fmt.Sprintf("%ds", int(d/time.Second))
	}
}

// statusSummary renders "1 ci_failed · 1 changes_requested · ..."
// in SPEC 7.1 precedence order over the counts present
// (unknown last), mirroring the CLI tree text.
func statusSummary(counts map[string]int) string {
	parts := []string{}
	for _, s := range core.ValidDerivedStatuses() {
		if n := counts[s]; n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", n, s))
		}
	}
	return strings.Join(parts, " · ")
}

func displayTitle(title string, snapshotPresent bool) string {
	if !snapshotPresent {
		return "(no snapshot)"
	}
	if title == "" {
		return "(no title)"
	}
	return title
}

func textWidth(s string) int { return lipgloss.Width(s) }

// truncateRunes shortens s to at most max display columns,
// ending with an ellipsis when it had to cut.
func truncateRunes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if textWidth(s) <= max {
		return s
	}
	if max == 1 {
		return "…"
	}
	runes := []rune(s)
	// Walk runes accumulating width (1 per rune is exact enough
	// for truncation decisions; lipgloss.Width re-checks below).
	budget := max - 1
	out := make([]rune, 0, budget+1)
	w := 0
	for _, r := range runes {
		rw := textWidth(string(r))
		if rw == 0 {
			rw = 1
		}
		if w+rw > budget {
			break
		}
		out = append(out, r)
		w += rw
	}
	return string(out) + "…"
}

// truncateLine hard-truncates a rendered/plain line to width
// columns with an ellipsis (used as the final graceful guard at
// tiny terminal sizes). ANSI-aware: lipgloss has already styled
// segments, so cut by display width on the plain equivalent is
// unsafe; instead we rely on lipgloss MaxWidth in renderers and
// only use this on plain lines.
func truncateLine(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if textWidth(s) <= width {
		return s
	}
	return truncateRunes(s, width)
}

// --- Row rendering -------------------------------------------------

var (
	titleStyle   = lipgloss.NewStyle().Bold(true)
	dimStyle     = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "242", Dark: "245"})
	warnStyle    = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "160", Dark: "203"}).Bold(true)
	okStyle      = lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "28", Dark: "42"}).Bold(true)
	sectionStyle = lipgloss.NewStyle().Foreground(accentColor).Bold(true)
	keycapStyle  = lipgloss.NewStyle().Foreground(accentColor).Bold(true)
)

// styleForSelected adds the selection background to a segment.
// Per-segment is required: an outer style resets at the first
// inner styled segment (probe-verified), so Reverse/BG applied
// to the whole line loses selection after any badge.
func styleForSelected(s lipgloss.Style, selected bool) lipgloss.Style {
	if selected {
		return s.Background(selBg)
	}
	return s
}

// *For helpers build fresh styles on the current default
// renderer (package vars above capture the init-time renderer).
func titleStyleFor(selected bool) lipgloss.Style {
	return styleForSelected(lipgloss.NewStyle().Bold(true), selected)
}
func dimStyleFor(selected bool) lipgloss.Style {
	return styleForSelected(lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "242", Dark: "245"}), selected)
}
func warnStyleFor(selected bool) lipgloss.Style {
	return warnStyleBg(selBg, selected)
}
func okStyleFor(selected bool) lipgloss.Style {
	return styleForSelected(lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "28", Dark: "42"}).Bold(true), selected)
}

// renderPlain renders unstyled text, with selection bg if selected.
func renderPlain(selected bool, s string) string {
	if !selected {
		return s
	}
	return lipgloss.NewStyle().Background(selBg).Render(s)
}

// styleWithBg/plainWithBg generalise the per-segment background
// above: table group rows use groupBg when not selected, selBg
// when selected (selection always wins).
func styleWithBg(s lipgloss.Style, bg lipgloss.TerminalColor, active bool) lipgloss.Style {
	if active {
		return s.Background(bg)
	}
	return s
}

func plainStForRow(bg lipgloss.TerminalColor, active, selected bool) lipgloss.Style {
	if selected {
		return lipgloss.NewStyle().Background(bg).Bold(true)
	}
	return styleWithBg(lipgloss.NewStyle(), bg, active)
}

func plainWithBg(active bool, bg lipgloss.TerminalColor, s string) string {
	if !active {
		return s
	}
	return lipgloss.NewStyle().Background(bg).Render(s)
}

// selMarkerStyle is the selected-row marker: a thick rose
// half-block (▌) on the selection background, bold. Replaces
// the thin › marker so the cursor stays visible on tinted rows.
func selMarkerStyle() lipgloss.Style {
	return lipgloss.NewStyle().Foreground(selMarkerFg).Background(selBg).Bold(true)
}

func boldIf(s lipgloss.Style, on bool) lipgloss.Style {
	if on {
		return s.Bold(true)
	}
	return s
}

func bgFor(selected, group bool) (lipgloss.TerminalColor, bool) {
	if selected {
		return selBg, true
	}
	if group {
		return groupBg, true
	}
	return nil, false
}

func titleStyleBg(bg lipgloss.TerminalColor, active bool) lipgloss.Style {
	return styleWithBg(lipgloss.NewStyle().Bold(true), bg, active)
}
func dimStyleBg(bg lipgloss.TerminalColor, active bool) lipgloss.Style {
	return styleWithBg(lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "242", Dark: "245"}), bg, active)
}
func okStyleBg(bg lipgloss.TerminalColor, active bool) lipgloss.Style {
	return styleWithBg(lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "28", Dark: "42"}).Bold(true), bg, active)
}
func badgeStyleBg(status string, bg lipgloss.TerminalColor, active bool) lipgloss.Style {
	return styleWithBg(lipgloss.NewStyle().Foreground(badgeColor(status)).Bold(true), bg, active)
}
func warnStyleBg(bg lipgloss.TerminalColor, active bool) lipgloss.Style {
	return styleWithBg(lipgloss.NewStyle().Foreground(lipgloss.AdaptiveColor{Light: "160", Dark: "203"}).Bold(true), bg, active)
}

func (m Model) arrow(indent string, open bool) string {
	if open {
		return indent + "▾ "
	}
	return indent + "▸ "
}

func (m Model) featureLine(r row, width int, selected bool) string {
	return m.featureLineMode(r, width, selected, false)
}

// featureLineMode is featureLine with an optional group-row
// background (merged table cell); selection overrides it.
func (m Model) featureLineMode(r row, width int, selected, group bool) string {
	f := r.featureEntry
	bg, active := featureRowBg(f, selected, group)
	plain := func(s string) string {
		if selected {
			return lipgloss.NewStyle().Background(bg).Bold(true).Render(s)
		}
		return plainWithBg(active, bg, s)
	}
	open := !m.collapsed[collapseKey{feature: r.feature}] || m.mainFilterActive()
	var b strings.Builder
	b.WriteString(plain(m.arrow("", open)))
	if icon := strings.TrimSpace(f.Icon); icon != "" && store.ValidIcon(icon) {
		b.WriteString(plain(icon + " "))
	}
	b.WriteString(titleStyleBg(bg, active).Render(f.Name))
	switch {
	case f.Done:
		b.WriteString(plain(" ") + okStyleBg(bg, active).Render(fmt.Sprintf("✓ Done — %d/%d merged", f.MergedCount, f.PRCount)))
	case f.PRCount == 0:
		b.WriteString(boldIf(dimStyleBg(bg, active), selected).Render(" (no PRs)"))
	default:
		if f.WorstStatus != "" {
			b.WriteString(plain(" ") + badgeStyleBg(f.WorstStatus, bg, active).Render("● "+statusBadge(f.WorstStatus)))
		}
		if summary := statusSummary(f.StatusCounts); summary != "" {
			b.WriteString(plain(" · " + summary))
		}
		b.WriteString(plain(fmt.Sprintf(" · %d/%d merged", f.MergedCount, f.PRCount)))
	}
	return fitWidth(b.String(), width)
}

func (m Model) repoLine(r row, width int, selected bool) string {
	return m.repoLineMode(r, width, selected, false)
}

func (m Model) repoLineMode(r row, width int, selected, group bool) string {
	bg, active := rowBg(r, selected)
	if !active {
		bg, active = bgFor(selected, group)
	}
	plain := func(s string) string {
		if selected {
			return lipgloss.NewStyle().Background(bg).Bold(true).Render(s)
		}
		return plainWithBg(active, bg, s)
	}
	re := r.repoEntry
	open := !m.collapsed[collapseKey{feature: r.feature, repo: r.repo, repoLevel: true}] || m.mainFilterActive()
	var b strings.Builder
	b.WriteString(plain(m.arrow("  ", open)))
	b.WriteString(plain(re.Repo))
	if re.PRCount > 0 {
		if re.WorstStatus != "" {
			b.WriteString(plain(" ") + badgeStyleBg(re.WorstStatus, bg, active).Render("● "+statusBadge(re.WorstStatus)))
		}
		if summary := statusSummary(re.StatusCounts); summary != "" {
			b.WriteString(plain(" · " + summary))
		}
		b.WriteString(plain(fmt.Sprintf(" · %d/%d merged", re.MergedCount, re.PRCount)))
	}
	return fitWidth(b.String(), width)
}

func (m Model) prLine(r row, width int, now time.Time, selected bool) string {
	bg, active := rowBg(r, selected)
	plain := func(s string) string {
		if selected {
			return lipgloss.NewStyle().Background(bg).Bold(true).Render(s)
		}
		return plainWithBg(active, bg, s)
	}
	pr := r.pr
	prefix := fmt.Sprintf("    #%d ", pr.Number)
	badge := "[" + statusBadge(pr.Status) + "]"
	wide := width >= 120 // fixed columns only where title room survives

	padPlain := func(s string, minW int) string {
		if !wide || minW <= 0 {
			return s
		}
		if w := textWidth(s); w < minW {
			return s + strings.Repeat(" ", minW-w)
		}
		return s
	}

	// Suffix segments in SPEC 9.1 order. Text is unchanged from
	// the plain form; wide rows pad badge/ci/threads/stack to
	// fixed widths so columns line up.
	type seg struct{ plain, styled string }
	mk := func(plain string, st lipgloss.Style, minW int) seg {
		p := padPlain(plain, minW)
		return seg{p, st.Render(p)}
	}
	ciText := fmt.Sprintf("ci=%s", pr.CICategory)
	segs := []seg{mk(badge, badgeStyleBg(pr.Status, bg, active), 11)}
	segs = append(segs, mk(ciText, ciStyleBg(pr.CICategory, bg, active), 13))
	if pr.UnresolvedCount > 0 {
		t := fmt.Sprintf("⚠%d threads", pr.UnresolvedCount)
		segs = append(segs, mk(t, warnStyleBg(bg, active), 12))
	}
	stack := "stack —"
	if pr.Stack > 0 {
		stack = fmt.Sprintf("stack %d/%d", pr.Stack, pr.StackTotal)
	}
	segs = append(segs, mk(stack, boldIf(styleWithBg(lipgloss.NewStyle(), bg, active), selected), 12))
	if pr.BlockedBy > 0 {
		t := fmt.Sprintf("blocked-by #%d", pr.BlockedBy)
		segs = append(segs, mk(t, warnStyleBg(bg, active), 0))
	}
	essential := len(segs)
	plainSeg := func(t string) seg { return seg{t, plain(t)} }
	if pr.Snoozed && pr.SnoozedUntil != nil {
		// Row shows the indicator; the exact until-timestamp is
		// in the detail pane (rows stay scannable at 80 cols).
		segs = append(segs, plainSeg("snoozed"))
	}
	if pr.SelfReviewedAt != nil {
		segs = append(segs, plainSeg("self-reviewed"))
	}
	if pr.TeamAskedAt != nil {
		segs = append(segs, plainSeg("team-asked "+formatAge(now, *pr.TeamAskedAt)))
	}
	if pr.WaitingSince != nil {
		segs = append(segs, plainSeg("waiting "+formatAge(now, *pr.WaitingSince)))
	}
	if !pr.SnapshotPresent {
		segs = append(segs, mk("no-snapshot", warnStyleBg(bg, active), 0))
	}

	// The title budget reserves room for the essential segments
	// (badge, CI, threads, stack, blocked-by) so they always
	// survive; optional flag indicators follow and are cut
	// gracefully by fitWidth on narrow panes. Wide rows fix the
	// title column at 40 so the badge column starts at one x.
	suffixPlainWidth := 0
	for _, s := range segs[:essential] {
		suffixPlainWidth += 1 + textWidth(s.plain)
	}
	title := displayTitle(pr.Title, pr.SnapshotPresent)
	avail := width - textWidth(prefix) - suffixPlainWidth
	if avail < 4 {
		avail = 4
	}
	titleW := avail
	if wide && avail >= 40 {
		titleW = 40
	}
	title = truncateRunes(title, titleW)
	if wide && titleW == 40 {
		title = padPlain(title, 40)
	}

	// Non-wide rows at width>=100 that fit whole: right-align
	// the suffix block by padding after the title.
	gap := ""
	if !wide && width >= 100 {
		total := textWidth(prefix) + textWidth(title)
		for _, s := range segs {
			total += 1 + textWidth(s.plain)
		}
		if total < width {
			gap = strings.Repeat(" ", width-total)
		}
	}

	var b strings.Builder
	hlBase := plainStForRow(bg, active, selected)
	if toks := m.mainSearchTokens(); len(toks) > 0 {
		b.WriteString(renderHighlighted(prefix, toks, hlBase))
		titleToks := toks
		if !pr.SnapshotPresent || pr.Title == "" {
			titleToks = nil
		}
		b.WriteString(renderHighlighted(title, titleToks, hlBase))
	} else {
		b.WriteString(plain(prefix))
		b.WriteString(plain(title))
	}
	b.WriteString(plain(gap))
	for _, s := range segs {
		b.WriteString(plain(" "))
		b.WriteString(s.styled)
	}
	return fitWidth(b.String(), width)
}

// fitWidth truncates a (possibly styled) line to width display
// columns using lipgloss's MaxWidth, which is ANSI-aware.
func fitWidth(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if textWidth(s) <= width {
		return s
	}
	return lipgloss.NewStyle().MaxWidth(width).Render(s)
}

// renderTree renders height rows of the tree pane at the given
// width, scrolling so the selection is visible.
func (m Model) renderTree(width, height int) string {
	if height < 1 {
		height = 1
	}
	if width < 1 {
		width = 1
	}
	if !m.loaded && m.loadErr == "" && len(m.rows) == 0 {
		return "loading…"
	}
	if len(m.rows) == 0 {
		if m.mainFilterActive() {
			cols0 := tableCols(width)
			head0 := fitWidth(m.tableHeadingLine(cols0), width)
			rule0 := fitWidth(tableRuleLine(cols0, false), width)
			msg := truncateLine(fmt.Sprintf("(no PRs match \"%s\")", m.searchMain), width)
			return head0 + "\n" + rule0 + "\n" + dimStyle.Render(msg)
		}
		return dimStyle.Render("(no PRs tracked)")
	}
	now := m.now()
	start := m.offset
	if m.cursor < start {
		start = m.cursor
	}
	if m.cursor >= start+height {
		start = m.cursor - height + 1
	}
	maxStart := len(m.rows) - height
	if maxStart < 0 {
		maxStart = 0
	}
	if start > maxStart {
		start = maxStart
	}
	if start < 0 {
		start = 0
	}
	end := start + height
	if end > len(m.rows) {
		end = len(m.rows)
	}
	lines := make([]string, 0, end-start)
	inner := width - 2 // selection gutter (below)
	if inner < 1 {
		inner = 1
	}
	for i := start; i < end; i++ {
		r := m.rows[i]
		selected := i == m.cursor
		var line string
		switch r.kind {
		case rowFeature:
			line = m.featureLine(r, inner, selected)
		case rowRepo:
			line = m.repoLine(r, inner, selected)
		case rowPR:
			line = m.prLine(r, inner, now, selected)
		}
		// Selection gutter: a text marker plus a per-segment
		// background (see styleForSelected), so the cursor is
		// visible without relying on colour alone and badge
		// colours survive selection.
		gutter := "  "
		// Colored feature block (issue #17): gutter and trailing
		// pad take the parent feature's preset too (any row kind),
		// so the tint spans the whole pane width with no seam.
		var featBg lipgloss.TerminalColor
		featBgActive := false
		if !selected {
			featBg, featBgActive = featurePresetBg(r.featureEntry)
		}
		if featBgActive {
			line = plainWithBg(true, featBg, gutter) + line
		} else if selected {
			line = selMarkerStyle().Render("▌") + plainWithBg(true, selBg, " ") + line
		} else {
			line = gutter + line
		}
		if selected {
			pad := width - textWidth(line)
			if pad > 0 {
				line += renderPlain(true, strings.Repeat(" ", pad))
			}
		} else if featBgActive {
			if pad := width - textWidth(line); pad > 0 {
				line += plainWithBg(true, featBg, strings.Repeat(" ", pad))
			}
		} else {
			line = padTo(line, width)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// --- First-view full-grid table ---------------------------------
// Outer rounded border (borderedPane), sticky heading row,
// │ between cells, ─ under heading and every row. Feature/repo
// rows are merged cells: one grey line, no inner │. Widths:
// Title shrinks first, then columns hide Reviewers → Blocked
// → Threads → Stack → State; #, Title, Status are last kept.

func (m Model) inTableMode() bool {
	return !m.detailOpen && !m.diffOpen && m.overlay == overlayNone
}

// tableRowsVisible: outer pane height minus border (2) and
// heading (2), at 2 lines per row (content + rule).
func tableRowsVisible(height int) int {
	return tableContentRowsVisible(height - 2)
}

// tableContentRowsVisible: content height minus heading (2),
// at 2 lines per row. No trailing rule after the last row, so n
// rows render 2n+1 lines (heading+rule, then row+rule… last row
// bare): max n with 2n+1 <= contentH.
func tableContentRowsVisible(contentH int) int {
	n := (contentH - 1) / 2
	if n < 0 {
		return 0
	}
	return n
}

type tableCol struct {
	key, heading string
	width        int
}

func tableCols(avail int) []tableCol {
	if avail < 1 {
		avail = 1
	}
	cols := []tableCol{
		{"num", "#", 7},
		{"title", "TITLE", 40},
		{"status", "STATUS", 10},
		{"state", "STATE", 12},
		{"threads", "THREADS", 8},
		{"stack", "STACK", 7},
		{"blocked", "BLOCKED", 8},
		{"reviewers", "REVIEWERS", 20},
	}
	total := func() int {
		t := 0
		for _, c := range cols {
			t += c.width
		}
		if len(cols) > 1 {
			t += len(cols) - 1 // │ separators
		}
		return t
	}
	idx := func(key string) int {
		for i, c := range cols {
			if c.key == key {
				return i
			}
		}
		return -1
	}
	if t := total(); t > avail {
		if i := idx("title"); i >= 0 {
			cols[i].width -= t - avail
			if cols[i].width < 10 {
				cols[i].width = 10
			}
		}
	}
	for _, key := range []string{"reviewers", "blocked", "threads", "stack", "state"} {
		if total() <= avail {
			break
		}
		if i := idx(key); i >= 0 {
			cols = append(cols[:i], cols[i+1:]...)
		}
	}
	if t := total(); t < avail {
		if i := idx("title"); i >= 0 {
			cols[i].width += avail - t
		}
	} else if t > avail {
		if i := idx("title"); i >= 0 {
			cols[i].width -= t - avail
			if cols[i].width < 0 {
				cols[i].width = 0
			}
		}
	}
	if i := idx("title"); i >= 0 && cols[i].width == 0 {
		cols = append(cols[:i], cols[i+1:]...)
	}
	return cols
}

func padCell(s string, w int) string {
	if w <= 0 {
		return ""
	}
	s = truncateRunes(s, w)
	if tw := textWidth(s); tw < w {
		s += strings.Repeat(" ", w-tw)
	}
	return s
}

func (m Model) tableHeadingLine(cols []tableCol) string {
	st := lipgloss.NewStyle().Foreground(titleFg).Bold(true)
	sep := styleWithBg(lipgloss.NewStyle().Foreground(accentColor), headerBg, true).Render("│")
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = styleWithBg(st, headerBg, true).Render(padCell(c.heading, c.width))
	}
	return strings.Join(parts, sep)
}

// tableRuleLine draws the ─ separator; plain=true drops the ┼
// junctions so no column ticks touch a merged group cell.
func tableRuleLine(cols []tableCol, plain bool) string {
	return tableRuleLineBg(cols, plain, nil, false)
}

// tableRuleLineBg is tableRuleLine with an optional background:
// a rule under a feature-block row takes that feature's preset
// background, so border lines carry the block colour too.
func tableRuleLineBg(cols []tableCol, plain bool, bg lipgloss.TerminalColor, active bool) string {
	return tableRuleLineGlyph(cols, plain, bg, active, '─')
}

// tableRuleLineGlyph is tableRuleLineBg with a custom rule glyph
// (junctions still ┼ when !plain). Feature-boundary rules use
// '▁' (lower one-eighth block): a hairline hugging the bottom
// of its row — the outgoing block's bottom edge.
func tableRuleLineGlyph(cols []tableCol, plain bool, bg lipgloss.TerminalColor, active bool, glyph rune) string {
	total := 0
	bound := map[int]bool{}
	for i, c := range cols {
		total += c.width
		if i < len(cols)-1 {
			bound[total] = true
			total++
		}
	}
	runes := make([]rune, total)
	for i := range runes {
		if bound[i] && !plain {
			runes[i] = '┼'
		} else {
			runes[i] = glyph
		}
	}
	return styleWithBg(lipgloss.NewStyle().Foreground(accentColor), bg, active).Render(string(runes))
}

func (m Model) groupTableLine(r row, avail int, selected bool) string {
	w := avail
	prefix := ""
	if selected {
		w = avail - 2
		if w < 1 {
			w = 1
		}
		prefix = selMarkerStyle().Render("▌") + plainWithBg(true, selBg, " ")
	}
	var line string
	if r.kind == rowFeature {
		line = prefix + m.featureLineMode(r, w, selected, !selected)
	} else {
		line = prefix + m.repoLineMode(r, w, selected, !selected)
	}
	var bg lipgloss.TerminalColor
	var active bool
	if r.kind == rowFeature {
		bg, active = featureRowBg(r.featureEntry, selected, !selected)
	} else {
		bg, active = rowBg(r, selected)
		if !active {
			bg, active = bgFor(selected, !selected)
		}
	}
	if pad := avail - textWidth(line); pad > 0 {
		line += plainWithBg(active, bg, strings.Repeat(" ", pad))
	}
	return fitWidth(line, avail)
}

// reviewersCellText is the REVIEWERS cell content: names capped
// at 6 letters, space-separated; "[NONE]" when there are none.
func reviewersCellText(pr *core.PRListEntry) string {
	if pr == nil || len(pr.Reviewers) == 0 {
		return "[NONE]"
	}
	capped := make([]string, len(pr.Reviewers))
	for i, name := range pr.Reviewers {
		capped[i] = capReviewerName(name)
	}
	return strings.Join(capped, " ")
}

// marqueeWindow returns the width-rune window of s starting at
// offset (clamped to the last full window). Text that fits is
// returned unchanged. Used only for the selected row's TITLE and
// REVIEWERS cells; other rows keep truncateRunes ellipsis.
func marqueeWindow(s string, width, offset int) string {
	if width <= 0 {
		return ""
	}
	if textWidth(s) <= width {
		return s
	}
	runes := []rune(s)
	maxOff := len(runes) - width
	if maxOff < 0 {
		maxOff = 0
	}
	if offset < 0 {
		offset = 0
	}
	if offset > maxOff {
		offset = maxOff
	}
	end := offset + width
	if end > len(runes) {
		end = len(runes)
	}
	return string(runes[offset:end])
}

// scrollCell renders s through marqueeWindow at offset, padded
// to width (no ellipsis).
func scrollCell(s string, width, offset int, st lipgloss.Style) string {
	win := marqueeWindow(s, width, offset)
	if tw := textWidth(win); tw < width {
		win += strings.Repeat(" ", width-tw)
	}
	return st.Render(win)
}

// treeContentWidth is the width handed to renderTreeTableContent
// for the current layout, mirroring renderBody/renderDiffBody.
// Used to size marquee overflow outside the render path.
func (m Model) treeContentWidth() int {
	width := m.effectiveWidth()
	atLeast1 := func(n int) int {
		if n < 1 {
			return 1
		}
		return n
	}
	if m.diffOpen {
		_, _, wide, stacked := m.diffLayout()
		switch {
		case wide:
			return atLeast1(width*55/100 - 4)
		case stacked:
			return atLeast1(width - 4)
		default:
			return width
		}
	}
	if m.detailOpen {
		if width >= 90 {
			body := m.bodyHeight()
			treeOuterW := width * 55 / 100
			if body >= 8 && treeOuterW-4 >= 10 && width-treeOuterW-1-4 >= 10 {
				return treeOuterW - 4
			}
			treeW := treeOuterW
			if detailW := width - treeW - 3; detailW < 10 {
				treeW = atLeast1(width - 10 - 3)
			}
			return treeW
		}
		if m.bodyHeight() >= 10 && width >= 10 {
			th, dh := detailStackHeights(m.bodyHeight())
			if th-2 >= 3 && dh-2 >= 3 {
				return atLeast1(width - 4)
			}
		}
		return width
	}
	return atLeast1(width - 4)
}

// selectedMarqueeOverflow is the largest overflow (in columns)
// among the selected PR row's TITLE and REVIEWERS cells, or 0
// when the selected row is not a PR or nothing overflows.
func (m Model) selectedMarqueeOverflow() int {
	if !m.loaded || m.cursor < 0 || m.cursor >= len(m.rows) {
		return 0
	}
	r := m.rows[m.cursor]
	if r.kind != rowPR || r.pr == nil {
		return 0
	}
	over := 0
	for _, c := range tableCols(m.treeContentWidth()) {
		var s string
		switch c.key {
		case "title":
			s = displayTitle(r.pr.Title, r.pr.SnapshotPresent)
		case "reviewers":
			s = reviewersCellText(r.pr)
		default:
			continue
		}
		if o := textWidth(s) - c.width; o > over {
			over = o
		}
	}
	return over
}

// stepMarquee advances the marquee state machine one tick and
// reports whether the chain should continue. Cycle: dwell at
// start, scroll 1 col/tick to the longest overflow, dwell at
// end, jump back. Selection change (marqueeFor mismatch) resets.
func (m *Model) stepMarquee() bool {
	reset := func() bool {
		m.marqueeOffset, m.marqueeHold, m.marqueeFor = 0, 0, 0
		return false
	}
	if m.overlay == overlayNotifications {
		return m.stepNotifMarquee()
	}
	if m.overlay != overlayNone {
		return reset()
	}
	over := m.selectedMarqueeOverflow()
	if over <= 0 {
		return reset()
	}
	num := m.rows[m.cursor].pr.Number
	if num != m.marqueeFor {
		m.marqueeFor = num
		m.marqueeOffset, m.marqueeHold = 0, 0
	}
	switch {
	case m.marqueeOffset == 0 && m.marqueeHold < marqueeDwellTicks:
		m.marqueeHold++
	case m.marqueeOffset < over:
		m.marqueeOffset++
		m.marqueeHold = 0
	case m.marqueeHold < marqueeDwellTicks:
		m.marqueeHold++
	default:
		m.marqueeOffset, m.marqueeHold = 0, 0
	}
	return true
}

// capReviewerName caps a reviewer login/slug at 6 letters for
// the REVIEWERS column; full names stay in detail/--json.
func capReviewerName(s string) string {
	r := []rune(s)
	if len(r) > 6 {
		return string(r[:6])
	}
	return s
}

func (m Model) prTableLine(r row, cols []tableCol, now time.Time, selected bool) string {
	bg, active := rowBg(r, selected)
	pr := r.pr
	sep := styleWithBg(lipgloss.NewStyle().Foreground(accentColor), bg, active).Render("│")
	threads := ""
	if pr.UnresolvedCount > 0 {
		threads = fmt.Sprintf("⚠%d", pr.UnresolvedCount)
	}
	blocked := ""
	if pr.BlockedBy > 0 {
		blocked = fmt.Sprintf("#%d", pr.BlockedBy)
	}
	cell := func(key, plain string, st lipgloss.Style) string {
		for _, c := range cols {
			if c.key == key {
				return st.Render(padCell(plain, c.width))
			}
		}
		return ""
	}
	plainSt := boldIf(styleWithBg(lipgloss.NewStyle(), bg, active), selected)
	searchToks := m.mainSearchTokens()
	hlPadCell := func(plain string, st lipgloss.Style, w int, toks []string) string {
		return renderHighlighted(padCell(plain, w), toks, st)
	}
	hlScroll := func(plain string, w int, st lipgloss.Style, toks []string) string {
		win := marqueeWindow(plain, w, m.marqueeOffset)
		if tw := textWidth(win); tw < w {
			win += strings.Repeat(" ", w-tw)
		}
		return renderHighlighted(win, toks, st)
	}
	// STATE cell: PR age first (when known), then CI circle, then
	// flag icons (legend in help): ☾ snoozed · ✓ self-reviewed ·
	// → team-asked · ◷ waiting · ? no-snapshot.
	state := ""
	if pr.CreatedAt != nil && !pr.CreatedAt.IsZero() {
		state = ageStyleBg(*pr.CreatedAt, now, bg, active).Render(formatPRAge(now, *pr.CreatedAt)) + plainSt.Render(" ")
	}
	state += ciStyleBg(pr.CICategory, bg, active).Render("●")
	addIcon := func(s string, st lipgloss.Style) {
		state += plainSt.Render(" ") + st.Render(s)
	}
	if pr.Snoozed && pr.SnoozedUntil != nil {
		addIcon("☾", plainSt)
	}
	if pr.SelfReviewedAt != nil {
		addIcon("✓", plainSt)
	}
	if pr.TeamAskedAt != nil {
		addIcon("→", plainSt)
	}
	if pr.WaitingSince != nil {
		addIcon("◷", plainSt)
	}
	if !pr.SnapshotPresent {
		addIcon("?", warnStyleBg(bg, active))
	}
	parts := make([]string, 0, len(cols))
	for _, c := range cols {
		switch c.key {
		case "num":
			if selected {
				// Rose ▌ marker takes the first cell; number
				// segment fills the rest of the column.
				parts = append(parts, selMarkerStyle().Render("▌")+renderHighlighted(padCell(fmt.Sprintf(" #%d", pr.Number), c.width-1), searchToks, plainSt))
			} else {
				parts = append(parts, hlPadCell(fmt.Sprintf("  #%d", pr.Number), plainSt, c.width, searchToks))
			}
		case "title":
			titleSt := styleWithBg(lipgloss.NewStyle().Foreground(titleFg).Bold(true), bg, active)
			titleToks := searchToks
			if !pr.SnapshotPresent || pr.Title == "" {
				titleToks = nil
			}
			if selected && m.marqueeFor == pr.Number {
				parts = append(parts, hlScroll(displayTitle(pr.Title, pr.SnapshotPresent), c.width, titleSt, titleToks))
			} else {
				parts = append(parts, hlPadCell(displayTitle(pr.Title, pr.SnapshotPresent), titleSt, c.width, titleToks))
			}
		case "status":
			parts = append(parts, cell("status", statusBadge(pr.Status), badgeStyleBg(pr.Status, bg, active)))
		case "state":
			s := state
			if tw := textWidth(s); tw < c.width {
				s += plainSt.Render(strings.Repeat(" ", c.width-tw))
			}
			parts = append(parts, s)
		case "threads":
			parts = append(parts, cell("threads", threads, warnStyleBg(bg, active)))
		case "stack":
			stackText := "—"
			if pr.Stack > 0 {
				stackText = fmt.Sprintf("%d/%d", pr.Stack, pr.StackTotal)
			}
			parts = append(parts, cell("stack", stackText, plainSt))
		case "blocked":
			parts = append(parts, cell("blocked", blocked, warnStyleBg(bg, active)))
		case "reviewers":
			revToks := searchToks
			if len(pr.Reviewers) == 0 {
				revToks = nil
			}
			if selected && m.marqueeFor == pr.Number {
				parts = append(parts, hlScroll(reviewersCellText(pr), c.width, plainSt, revToks))
			} else {
				parts = append(parts, hlPadCell(reviewersCellText(pr), plainSt, c.width, revToks))
			}
		}
	}
	return strings.Join(parts, sep)
}

// renderTreeTable is the first-view table: table content in
// the bordered "PRs" pane. Split panes embed the content
// directly (renderTreeTableContent) in their own border.
func (m Model) renderTreeTable(width, height int) string {
	avail := width - 4 // borderedPane border + padding
	if avail < 1 {
		avail = 1
	}
	innerH := height - 2
	if innerH < 1 {
		innerH = 1
	}
	content := m.renderTreeTableContent(avail, innerH)
	return borderedPane("PRs", content, width, height)
}

// renderTreeTableContent renders heading + rows + rules at the
// given content width/height, without an outer border.
func (m Model) renderTreeTableContent(width, height int) string {
	if height < 1 {
		height = 1
	}
	if width < 1 {
		width = 1
	}
	if !m.loaded && m.loadErr == "" && len(m.rows) == 0 {
		return "loading…"
	}
	if len(m.rows) == 0 && m.mainFilterActive() {
		cols0 := tableCols(width)
		rule0 := fitWidth(tableRuleLine(cols0, false), width)
		head0 := fitWidth(m.tableHeadingLine(cols0), width)
		msg := truncateLine(fmt.Sprintf("(no PRs match \"%s\")", m.searchMain), width)
		return head0 + "\n" + rule0 + "\n" + dimStyle.Render(msg)
	}
	if len(m.rows) == 0 {
		return dimStyle.Render("(no PRs tracked)")
	}
	avail := width
	cols := tableCols(avail)
	rowsVis := tableContentRowsVisible(height)
	if rowsVis < 1 {
		rowsVis = 1
	}
	start := m.treeWindowStart(rowsVis)
	end := start + rowsVis
	if end > len(m.rows) {
		end = len(m.rows)
	}
	now := m.now()
	rule := fitWidth(tableRuleLine(cols, false), avail)
	lines := []string{fitWidth(m.tableHeadingLine(cols), avail), rule}
	for i := start; i < end; i++ {
		r := m.rows[i]
		selected := i == m.cursor
		var line string
		switch r.kind {
		case rowFeature, rowRepo:
			line = m.groupTableLine(r, avail, selected)
		case rowPR:
			line = fitWidth(m.prTableLine(r, cols, now, selected), avail)
		}
		lines = append(lines, line)
		if i+1 < end {
			// No ┼ junctions on rules touching a merged group cell.
			// No trailing rule after the last rendered row. The
			// rule takes the row above's feature-block background
			// (even when that row is selected: the border belongs
			// to the block, selection stays on the row itself).
			// At a feature boundary the glyph is ▁ (bottom
			// hairline) instead of ─, still in the outgoing
			// feature's colour.
			ruleBg, ruleActive := featurePresetBg(r.featureEntry)
			plain := r.kind != rowPR || m.rows[i+1].kind != rowPR
			rowRule := fitWidth(tableRuleLineBg(cols, plain, ruleBg, ruleActive), avail)
			if m.rows[i+1].kind == rowFeature {
				rowRule = fitWidth(tableRuleLineGlyph(cols, true, ruleBg, ruleActive, '▁'), avail)
			}
			lines = append(lines, rowRule)
		}
	}
	// Exact-fill: a full window can leave one slack line (parity).
	// The trailing rule fills it so no blank line sits inside the
	// pane; short windows (few rows) keep the clean bare last row.
	if len(lines) == height-1 && end-start == rowsVis && end > start {
		fillerBg, fillerActive := featurePresetBg(m.rows[end-1].featureEntry)
		filler := fitWidth(tableRuleLineBg(cols, m.rows[end-1].kind != rowPR, fillerBg, fillerActive), avail)
		lines = append(lines, filler)
	}
	return strings.Join(lines, "\n")
}

func padTo(s string, width int) string {
	w := textWidth(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}
