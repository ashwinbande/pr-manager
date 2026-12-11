package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"pr-manager/internal/core"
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
	if id.kind == rowPR || id.feature != "" {
		for i, r := range m.rows {
			if r.identity() == id {
				m.cursor = i
				return
			}
		}
	}
	m.cursor = index
	if m.cursor < 0 {
		m.cursor = 0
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
	for i := range m.view.Features {
		f := m.view.Features[i]
		fe := f
		m.rows = append(m.rows, row{kind: rowFeature, feature: f.Name, featureEntry: &fe})
		if m.collapsed[collapseKey{feature: f.Name}] {
			continue
		}
		for j := range f.Repos {
			re := f.Repos[j]
			rp := re
			m.rows = append(m.rows, row{kind: rowRepo, feature: f.Name, repo: re.Repo, repoEntry: &rp})
			if m.collapsed[collapseKey{feature: f.Name, repo: re.Repo, repoLevel: true}] {
				continue
			}
			for k := range re.PRs {
				pr := re.PRs[k]
				m.rows = append(m.rows, row{kind: rowPR, feature: f.Name, repo: re.Repo, pr: &pr})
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

// ensureVisible scrolls the tree offset so the cursor row is in
// the rendered window for the current body height.
func (m *Model) ensureVisible() {
	treeH, _ := m.layoutHeights()
	if treeH < 1 {
		treeH = 1
	}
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

// layoutHeights returns (treeHeight, diffHeight) for the body
// area below the header band and above the footer. When the diff
// pane is closed diffHeight is 0 and the tree gets the whole body
// (the detail pane shares/splits inside renderBody instead).
func (m Model) layoutHeights() (int, int) {
	body := m.bodyHeight()
	if !m.diffOpen {
		return body, 0
	}
	if body < 4 {
		return 1, body - 1
	}
	diffH := body * 2 / 3
	if diffH < 3 {
		diffH = 3
	}
	treeH := body - diffH
	if treeH < 1 {
		treeH = 1
		diffH = body - 1
	}
	return treeH, diffH
}

func (m Model) headerLineCount() int {
	n := 1 // title
	if m.effectiveStale() {
		n++
	}
	if m.notice != "" {
		n++
	}
	if m.loadErr != "" {
		n++
	}
	return n
}

func (m Model) bodyHeight() int {
	h := m.effectiveHeight() - m.headerLineCount() - 1 // footer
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
		return "CHANGES REQ"
	case "ci_pending":
		return "CI PENDING"
	case "ready_to_merge":
		return "READY"
	case "approved":
		return "APPROVED"
	case "awaiting_review":
		return "AWAITING REVIEW"
	case "self_review":
		return "SELF-REVIEW"
	case core.StatusUnknown:
		return "NO-SNAPSHOT"
	default:
		return strings.ToUpper(status)
	}
}

func badgeStyle(status string) lipgloss.Style {
	color := "240"
	switch status {
	case "conflict", "ci_failed", "changes_requested":
		color = "203"
	case "ci_pending", "awaiting_review", "draft":
		color = "228"
	case "ready_to_merge", "approved", "merged":
		color = "42"
	case "self_review":
		color = "75"
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Bold(true)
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
	selectedStyle = lipgloss.NewStyle().Reverse(true).Bold(true)
	titleStyle    = lipgloss.NewStyle().Bold(true)
	dimStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("245"))
	warnStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("203")).Bold(true)
	okStyle       = lipgloss.NewStyle().Foreground(lipgloss.Color("42")).Bold(true)
)

func (m Model) arrow(indent string, open bool) string {
	if open {
		return indent + "▾ "
	}
	return indent + "▸ "
}

func (m Model) featureLine(r row, width int) string {
	f := r.featureEntry
	open := !m.collapsed[collapseKey{feature: r.feature}]
	var b strings.Builder
	b.WriteString(m.arrow("", open))
	b.WriteString(titleStyle.Render(f.Name))
	switch {
	case f.Done:
		b.WriteString(" " + okStyle.Render(fmt.Sprintf("✓ Done — %d/%d merged", f.MergedCount, f.PRCount)))
	case f.PRCount == 0:
		b.WriteString(dimStyle.Render(" (no PRs)"))
	default:
		if f.WorstStatus != "" {
			b.WriteString(" " + badgeStyle(f.WorstStatus).Render("● "+statusBadge(f.WorstStatus)))
		}
		if summary := statusSummary(f.StatusCounts); summary != "" {
			b.WriteString(" · " + summary)
		}
		b.WriteString(fmt.Sprintf(" · %d/%d merged", f.MergedCount, f.PRCount))
	}
	return fitWidth(b.String(), width)
}

func (m Model) repoLine(r row, width int) string {
	re := r.repoEntry
	open := !m.collapsed[collapseKey{feature: r.feature, repo: r.repo, repoLevel: true}]
	var b strings.Builder
	b.WriteString(m.arrow("  ", open))
	b.WriteString(re.Repo)
	if re.PRCount > 0 {
		if re.WorstStatus != "" {
			b.WriteString(" " + badgeStyle(re.WorstStatus).Render("● "+statusBadge(re.WorstStatus)))
		}
		if summary := statusSummary(re.StatusCounts); summary != "" {
			b.WriteString(" · " + summary)
		}
		b.WriteString(fmt.Sprintf(" · %d/%d merged", re.MergedCount, re.PRCount))
	}
	return fitWidth(b.String(), width)
}

func (m Model) prLine(r row, width int, now time.Time) string {
	pr := r.pr
	prefix := fmt.Sprintf("    #%d ", pr.Number)
	badge := "[" + statusBadge(pr.Status) + "]"

	// Suffix segments in SPEC 9.1 order.
	type seg struct{ plain, styled string }
	segs := []seg{{badge, badgeStyle(pr.Status).Render(badge)}}
	segs = append(segs, seg{fmt.Sprintf("ci=%s", pr.CICategory), dimStyle.Render(fmt.Sprintf("ci=%s", pr.CICategory))})
	if pr.UnresolvedCount > 0 {
		t := fmt.Sprintf("⚠%d threads", pr.UnresolvedCount)
		segs = append(segs, seg{t, warnStyle.Render(t)})
	}
	stack := fmt.Sprintf("stack %d/%d", pr.Stack, pr.StackTotal)
	segs = append(segs, seg{stack, stack})
	if pr.BlockedBy > 0 {
		t := fmt.Sprintf("blocked-by #%d", pr.BlockedBy)
		segs = append(segs, seg{t, warnStyle.Render(t)})
	}
	essential := len(segs)
	if pr.Snoozed && pr.SnoozedUntil != nil {
		// Row shows the indicator; the exact until-timestamp is
		// in the detail pane (rows stay scannable at 80 cols).
		segs = append(segs, seg{"snoozed", "snoozed"})
	}
	if pr.SelfReviewedAt != nil {
		segs = append(segs, seg{"self-reviewed", "self-reviewed"})
	}
	if pr.TeamAskedAt != nil {
		t := "team-asked " + formatAge(now, *pr.TeamAskedAt)
		segs = append(segs, seg{t, t})
	}
	if pr.WaitingSince != nil {
		t := "waiting " + formatAge(now, *pr.WaitingSince)
		segs = append(segs, seg{t, t})
	}
	if !pr.SnapshotPresent {
		segs = append(segs, seg{"no-snapshot", warnStyle.Render("no-snapshot")})
	}

	// The title budget reserves room for the essential segments
	// (badge, CI, threads, stack, blocked-by) so they always
	// survive; optional flag indicators follow and are cut
	// gracefully by fitWidth on narrow panes.
	suffixPlainWidth := 0
	for _, s := range segs[:essential] {
		suffixPlainWidth += 1 + textWidth(s.plain)
	}
	title := displayTitle(pr.Title, pr.SnapshotPresent)
	avail := width - textWidth(prefix) - suffixPlainWidth
	if avail < 4 {
		avail = 4
	}
	title = truncateRunes(title, avail)

	var b strings.Builder
	b.WriteString(prefix)
	b.WriteString(title)
	for _, s := range segs {
		b.WriteString(" ")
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
		var line string
		switch r.kind {
		case rowFeature:
			line = m.featureLine(r, inner)
		case rowRepo:
			line = m.repoLine(r, inner)
		case rowPR:
			line = m.prLine(r, inner, now)
		}
		// Selection gutter: a text marker plus reverse video, so
		// the cursor is visible without relying on colour alone.
		gutter := "  "
		if i == m.cursor {
			gutter = "› "
		}
		line = gutter + line
		if i == m.cursor {
			line = selectedStyle.Render(padTo(line, width))
		} else {
			line = padTo(line, width)
		}
		lines = append(lines, line)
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
