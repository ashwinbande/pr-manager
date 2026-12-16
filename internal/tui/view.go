package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"pr-manager/internal/core"
)

// View renders the whole screen: header band (stale banner,
// load error), body (tree plus optional detail / diff panes),
// the notice line, and a one-line footer. Width/height guard
// every pane so tiny terminals truncate instead of panicking.
func (m Model) View() string {
	width := m.effectiveWidth()
	height := m.effectiveHeight()

	var b strings.Builder
	if m.effectiveStale() && m.loaded {
		b.WriteString(warnStyle.Render(m.staleBanner()))
		b.WriteString("\n")
	}
	if m.loadErr != "" {
		b.WriteString(warnStyle.Render("error: " + m.loadErr))
		b.WriteString("\n")
	}

	body := m.renderBody(width, m.bodyHeight())
	b.WriteString(body)
	// Pin the footer to the last terminal line: a shrink-to-fit pane
	// leaves body slack, which goes between pane and footer (outside
	// the border), not below the footer.
	if pad := m.bodyHeight() - (strings.Count(body, "\n") + 1); pad > 0 {
		b.WriteString(strings.Repeat("\n", pad))
	}

	// Notice line at the bottom, directly above the footer.
	// Sticky errors render in the warn style; transient success
	// notices stay plain.
	if m.notice != "" {
		b.WriteString("\n")
		if m.noticeError {
			b.WriteString(warnStyleFor(false).Render(m.notice))
		} else {
			b.WriteString(m.notice)
		}
	}

	if m.searchLineVisible() {
		b.WriteString("\n")
		b.WriteString(m.searchLineStyled(width))
	}

	b.WriteString("\n")
	b.WriteString(m.footerStyled(width))

	out := b.String()
	// Final guard: never emit more lines than the terminal has.
	// On overflow (tiny heights, where bodyHeight clamps to 1),
	// drop body lines first — the notice and footer survive.
	// Keeping the first `height` lines would cut exactly the
	// bottom lines this layout exists to show.
	lines := strings.Split(out, "\n")
	if len(lines) > height {
		lines = m.truncateLines(lines, height)
	}
	return strings.Join(lines, "\n")
}

// truncateLines fits rendered lines to height lines, preferring
// header lines, then as many body lines as fit, then the notice
// line (when set) and the footer. When height cannot even hold
// notice+footer, the tail (notice/footer) wins.
func (m Model) truncateLines(lines []string, height int) []string {
	if height < 1 {
		return nil
	}
	header := 0
	if m.effectiveStale() && m.loaded {
		header++
	}
	if m.loadErr != "" {
		header++
	}
	reserve := 1 // footer
	searchRes := m.searchLineCount()
	if searchRes > 0 {
		reserve++
	}
	// Tiny-height priority: footer > search > notice. Below
	// height 3 the notice drops first.
	if m.notice != "" && height >= 3 {
		reserve++
	}
	if m.notice != "" && height < 3 {
		// remove the notice line (third from end) from tail math
		noticeIdx := len(lines) - 1 - searchRes - 1
		if noticeIdx >= 0 && noticeIdx < len(lines) {
			lines = append(append([]string{}, lines[:noticeIdx]...), lines[noticeIdx+1:]...)
		}
	}
	tail := lines[len(lines)-reserve:]
	if height <= reserve {
		return tail[len(tail)-height:]
	}
	if header > height-reserve {
		header = height - reserve
	}
	bodyAvail := height - reserve - header
	bodyEnd := len(lines) - reserve
	body := lines[header:min(bodyEnd, header+bodyAvail)]
	out := make([]string, 0, height)
	out = append(out, lines[:header]...)
	out = append(out, body...)
	out = append(out, tail...)
	return out
}

// footerSummary: "<ready> ready · <blocked> blocked · polled <age> ago".
// ready = ready_to_merge count; blocked = stack-blocked PR count.
// Rendered right-aligned on the footer line (summary drops first at
// narrow widths).
func (m Model) footerSummary() string {
	ready, blocked := 0, 0
	for _, f := range m.view.Features {
		ready += f.StatusCounts["ready_to_merge"]
		for _, re := range f.Repos {
			for _, pr := range re.PRs {
				if pr.StackBlocked {
					blocked++
				}
			}
		}
	}
	parts := []string{}
	if ready > 0 {
		parts = append(parts, fmt.Sprintf("%d ready", ready))
	}
	if blocked > 0 {
		parts = append(parts, fmt.Sprintf("%d blocked", blocked))
	}
	f := m.view.Freshness
	if f.GeneratedAt != nil {
		parts = append(parts, "polled "+formatAge(m.now(), *f.GeneratedAt)+" ago")
	} else {
		parts = append(parts, "polled never")
	}
	return strings.Join(parts, " · ")
}

// footerStyled renders footerText with accent keycaps and dim
// descriptions, plus the live summary right-aligned when it fits.
func (m Model) footerStyled(width int) string {
	parts := strings.Split(m.footerText(), " · ")
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteString(dimStyle.Render(" · "))
		}
		key, desc, _ := strings.Cut(p, " ")
		b.WriteString(keycapStyle.Render(key))
		if desc != "" {
			b.WriteString(" " + dimStyle.Render(desc))
		}
	}
	left := b.String()
	summary := m.footerSummary()
	if summary != "" && textWidth(left)+2+textWidth(summary) <= width {
		pad := width - textWidth(left) - textWidth(summary)
		return left + strings.Repeat(" ", pad) + dimStyle.Render(summary)
	}
	return fitWidth(left, width)
}

func (m Model) footerText() string {
	switch m.overlay {
	case overlayComposer:
		return "ctrl+s submit · esc cancel"
	case overlayMerge:
		return "y confirm · esc cancel"
	case overlayConfirm:
		return "y confirm · esc cancel"
	case overlaySnooze:
		if m.snoozeCustom {
			return "enter snooze · esc back"
		}
		return "j/k choose · enter select · esc cancel"
	case overlayCustomActions:
		return "j/k choose · enter run · esc cancel"
	case overlayPicker:
		return "j/k choose · enter select · esc cancel"
	case overlayPrompt, overlayMulti:
		return "enter continue · ctrl+s submit · esc cancel"
	case overlayHelp:
		return "j/k scroll · esc close"
	case overlayDaemon:
		return "p poll now · esc close"
	case overlayLog:
		return "j/k scroll · esc close"
	case overlayNotifications:
		return "j/k choose · / search · enter open · esc close"
	}
	if m.commentsOpen {
		if m.commentsTyping {
			return "ctrl+s send · esc scroll · enter newline"
		}
		return "j/k select · enter reply · c new · r refresh · esc back · q quit"
	}
	if m.diffOpen {
		return "j/k scroll · r refresh diff · d/esc back to tree · q quit"
	}
	if m.detailOpen {
		return "j/k move · pgup/pgdn scroll detail · v close · . poll · ? help · q quit"
	}
	return "j/k move · / search · J/K move feature · h/l collapse · v detail · d diff · o open · r re-request · a approve · c comments · m merge · u actions · . poll · ? help · q quit"
}

// staleBanner is the persistent SPEC 9.3 banner: it carries the
// last-poll age and, when set, the poll error.
func (m Model) staleBanner() string {
	f := m.view.Freshness
	now := m.now()
	switch {
	case f.PollError != "":
		age := "never"
		if f.GeneratedAt != nil {
			age = formatAge(now, *f.GeneratedAt) + " ago"
		}
		return fmt.Sprintf("⚠ daemon stale — last poll %s (gh error: %s)", age, f.PollError)
	case f.GeneratedAt == nil:
		return "⚠ daemon stale — never polled (no successful poll yet)"
	default:
		age := formatAge(now, *f.GeneratedAt)
		return fmt.Sprintf("⚠ daemon stale — last poll %s ago (older than 3x poll interval %ds)", age, f.PollIntervalSeconds)
	}
}

func (m Model) renderBody(width, bodyH int) string {
	if bodyH < 1 {
		bodyH = 1
	}
	if m.overlay != overlayNone {
		return m.renderOverlay(width, bodyH)
	}
	if m.commentsOpen {
		return m.renderCommentsBody(width, bodyH)
	}
	if m.diffOpen {
		return m.renderDiffBody(width, bodyH)
	}
	if m.detailOpen {
		if width >= 90 {
			// Bordered table columns: each pane in a rounded box
			// (title on the top border), 1-col gap between. Falls
			// back to the plain " │ " divider when too small.
			if bodyH >= 8 {
				treeOuterW := width * 55 / 100
				detailOuterW := width - treeOuterW - 1
				treeInnerW, detailInnerW := treeOuterW-4, detailOuterW-4
				if treeInnerW >= 10 && detailInnerW >= 10 {
					innerH := bodyH - 2
					left := borderedPane("tree", m.renderTreeTableContent(treeInnerW, innerH), treeOuterW, bodyH)
					right := borderedPane("detail", m.renderDetail(detailInnerW, innerH), detailOuterW, bodyH)
					return joinSideBySide(left, right)
				}
			}
			treeW := width * 55 / 100
			detailW := width - treeW - 3 // " │ " divider incl. spaces
			if detailW < 10 {
				detailW = 10
				treeW = width - detailW - 3
			}
			tree := m.renderTreeTableContent(treeW, bodyH)
			detail := m.renderDetail(detailW, bodyH)
			return lipgloss.JoinHorizontal(lipgloss.Top, tree, dimStyle.Render(" │ "), detail)
		}
		// Narrow terminal: stack bordered panes below each other
		// when height allows, else plain stacked panes. The tree
		// pane keeps the table content in both cases.
		treeH, detailH := detailStackHeights(bodyH)
		if bodyH >= 10 && width >= 10 {
			innerW := width - 4
			if treeH-2 >= 3 && detailH-2 >= 3 {
				top := borderedPane("tree", m.renderTreeTableContent(innerW, treeH-2), width, treeH)
				bottom := borderedPane("detail", m.renderDetail(innerW, detailH-2), width, detailH)
				return top + "\n" + bottom
			}
		}
		return m.renderTreeTableContent(width, treeH) + "\n" + m.renderDetail(width, detailH)
	}
	// First view: full-grid table (headings, merged grey group
	// rows) in its own bordered pane.
	return m.renderTreeTable(width, bodyH)
}

// borderedPane wraps content in a rounded border with the
// title riding the top border (lipgloss 1.1 has no border-title
// API; building the box manually keeps exact outer dimensions
// and costs no extra row for the title). Outer dims include
// border (2 cols, 2 rows) and padding (1 col each side):
// inner width = outerW-4, inner height = outerH-2.
func borderedPane(title, content string, outerW, outerH int) string {
	if outerW < 6 || outerH < 3 {
		return content
	}
	innerW, innerH := outerW-4, outerH-2
	lines := strings.Split(content, "\n")
	if len(lines) > innerH {
		lines = lines[:innerH]
	}
	for len(lines) < innerH {
		lines = append(lines, "")
	}
	borderSt := lipgloss.NewStyle().Foreground(accentColor)
	title = truncateLine(title, outerW-6)
	dashes := outerW - 5 - textWidth(title)
	if dashes < 0 {
		dashes = 0
	}
	out := make([]string, 0, outerH)
	out = append(out, borderSt.Render("╭─ ")+sectionStyle.Render(title)+
		borderSt.Render(" "+strings.Repeat("─", dashes)+"╮"))
	for _, l := range lines {
		out = append(out, borderSt.Render("│")+" "+padTo(l, innerW)+" "+borderSt.Render("│"))
	}
	out = append(out, borderSt.Render("╰"+strings.Repeat("─", outerW-2)+"╯"))
	return strings.Join(out, "\n")
}

// joinSideBySide puts two equal-height blocks side by side
// with a 1-column gap.
func joinSideBySide(a, b string) string {
	la := strings.Split(a, "\n")
	lb := strings.Split(b, "\n")
	n := len(la)
	if len(lb) > n {
		n = len(lb)
	}
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		l, r := "", ""
		if i < len(la) {
			l = la[i]
		}
		if i < len(lb) {
			r = lb[i]
		}
		out = append(out, l+" "+r)
	}
	return strings.Join(out, "\n")
}

// renderDiffBody lays out the diff view like the detail view:
// side-by-side bordered tree/diff panes on wide terminals,
// stacked bordered panes on narrow ones, plain stacked
// fallback on tiny terminals. Geometry comes from diffLayout.
func (m Model) renderDiffBody(width, bodyH int) string {
	treeH, diffH, wide, stacked := m.diffLayout()
	if wide {
		treeOuterW := width * 55 / 100
		diffOuterW := width - treeOuterW - 1
		innerH := bodyH - 2
		left := borderedPane("tree", m.renderTreeTableContent(treeOuterW-4, innerH), treeOuterW, bodyH)
		right := borderedPane("diff", m.renderDiff(diffOuterW-4, innerH), diffOuterW, bodyH)
		return joinSideBySide(left, right)
	}
	if stacked {
		innerW := width - 4
		top := borderedPane("tree", m.renderTreeTableContent(innerW, treeH-2), width, treeH)
		bottom := borderedPane("diff", m.renderDiff(innerW, diffH-2), width, diffH)
		return top + "\n" + bottom
	}
	return m.renderTreeTableContent(width, treeH) + "\n" + m.renderDiff(width, diffH)
}

// diffViewportSize returns the diff viewport (width, height)
// for the current layout: pane inner width, minus border (2)
// and the diff heading line (1) in bordered modes.
func (m Model) diffViewportSize() (int, int) {
	width := m.effectiveWidth()
	_, diffH, wide, stacked := m.diffLayout()
	atLeast1 := func(n int) int {
		if n < 1 {
			return 1
		}
		return n
	}
	if wide {
		treeOuterW := width * 55 / 100
		diffOuterW := width - treeOuterW - 1
		return atLeast1(diffOuterW - 4), atLeast1(diffH - 3)
	}
	if stacked {
		return atLeast1(width - 4), atLeast1(diffH - 3)
	}
	return width, atLeast1(diffH - 1)
}

// colorDiffLine colours one patch line GitHub-style (dark
// mode shape): + green text on dark-green tint, - red on
// dark-red (pale tints on light terminals), @@ accent, file
// headers bold. Tint spans the full pane width. Text is
// unchanged.
func colorDiffLine(line string, width int) string {
	if width < 1 {
		width = 1
	}
	line = fitWidth(line, width)
	padded := padTo(line, width)
	switch {
	case strings.HasPrefix(line, "@@"):
		st := lipgloss.NewStyle().Foreground(accentColor).Background(headerBg)
		return st.Render(padded)
	case strings.HasPrefix(line, "+++"):
		st := lipgloss.NewStyle().Foreground(diffAddFg).Background(diffAddBg).Bold(true)
		return st.Render(padded)
	case strings.HasPrefix(line, "---"):
		st := lipgloss.NewStyle().Foreground(diffDelFg).Background(diffDelBg).Bold(true)
		return st.Render(padded)
	case strings.HasPrefix(line, "+"):
		st := lipgloss.NewStyle().Foreground(diffAddFg).Background(diffAddBg)
		return st.Render(padded)
	case strings.HasPrefix(line, "-"):
		st := lipgloss.NewStyle().Foreground(diffDelFg).Background(diffDelBg)
		return st.Render(padded)
	case strings.HasPrefix(line, "diff "):
		return lipgloss.NewStyle().Foreground(titleFg).Bold(true).Render(line)
	default:
		return line
	}
}

func (m Model) renderDiff(width, height int) string {
	if height < 1 {
		height = 1
	}
	label := m.diffURL
	if repo, number, _, err := core.ParsePRURL(m.diffURL); err == nil {
		label = fmt.Sprintf("%s#%d", repo, number)
	}
	head := fmt.Sprintf("diff %s +%d -%d (%d files) — r refresh · d/esc back", label, m.diffResult.Additions, m.diffResult.Deletions, m.diffResult.Files)
	if m.diffLoading {
		head += " · loading…"
	}
	if m.diffErr != "" {
		head += " · error: " + m.diffErr
	}
	head = truncateLine(head, width)
	if height == 1 {
		return head
	}
	body := m.diffVP.View()
	// The viewport was sized in resizeDiff; if the pane height
	// changed since, its View still renders its own height —
	// clamp lines here so layout can never overflow.
	vpLines := strings.Split(body, "\n")
	maxLines := height - 1
	if len(vpLines) > maxLines {
		vpLines = vpLines[:maxLines]
	}
	if m.diffErr != "" && m.diffResult.Patch == "" {
		vpLines = []string{"diff error: " + m.diffErr}
	}
	for i := range vpLines {
		vpLines[i] = colorDiffLine(vpLines[i], width)
	}
	return head + "\n" + strings.Join(vpLines, "\n")
}

// --- Detail pane ---------------------------------------------------

func (m Model) renderDetail(width, height int) string {
	if height < 1 {
		height = 1
	}
	if width < 1 {
		width = 1
	}
	pr := m.selectedPR()
	if pr == nil || m.detailErr != "" || m.detail == nil || m.detail.URL != pr.URL {
		var lines []string
		switch {
		case pr == nil:
			lines = []string{sectionHead("detail"), "select a PR row (j/k) to see its detail"}
		case m.detailErr != "":
			lines = []string{sectionHead("detail"), warnStyle.Render("error: " + m.detailErr)}
		default:
			lines = []string{sectionHead("detail"), "loading detail…"}
		}
		wrapped := wrapDetailLines(lines, width)
		if len(wrapped) > height {
			wrapped = wrapped[:height]
		}
		for len(wrapped) < height {
			wrapped = append(wrapped, "")
		}
		// Pad to the pane height for stable lipgloss joins.
		return strings.Join(wrapped, "\n")
	}
	// Scrollable content: viewport copy sized to this pane, offset
	// from the model (PgUp/PgDn update it in updateKey).
	vp := m.detailVP
	vp.Width = width
	vp.Height = height
	vp.SetContent(strings.Join(wrapDetailLines(m.detailLines(width), width), "\n"))
	vp.YOffset = m.detailYOffset
	out := strings.Split(vp.View(), "\n")
	if len(out) > height {
		out = out[:height]
	}
	for len(out) < height {
		out = append(out, "")
	}
	return strings.Join(out, "\n")
}

// wrapDetailLines wraps each line to width, aligning continuation
// lines under the original line's indent.
func wrapDetailLines(lines []string, width int) []string {
	var out []string
	for _, l := range lines {
		indent := 0
		for indent < len(l) && l[indent] == ' ' {
			indent++
		}
		for i, w := range wrapLine(l, width) {
			if i > 0 && indent > 0 {
				out = append(out, strings.Repeat(" ", indent)+w)
			} else {
				out = append(out, w)
			}
		}
	}
	return out
}

// detailViewportSize returns the detail pane inner (width, height)
// for the current layout, mirroring renderBody's detail geometry.
func (m Model) detailViewportSize() (int, int) {
	width := m.effectiveWidth()
	body := m.bodyHeight()
	atLeast1 := func(n int) int {
		if n < 1 {
			return 1
		}
		return n
	}
	if width >= 90 && body >= 8 {
		treeOuterW := width * 55 / 100
		detailOuterW := width - treeOuterW - 1
		if treeOuterW-4 >= 10 && detailOuterW-4 >= 10 {
			return atLeast1(detailOuterW - 4), atLeast1(body - 2)
		}
	}
	_, detailH := detailStackHeights(body)
	if body >= 10 && width >= 10 {
		return atLeast1(width - 4), atLeast1(detailH - 2)
	}
	return atLeast1(width), atLeast1(detailH)
}

// resizeDetail syncs the detail viewport size/content (PgUp/PgDn
// handling and window resize call this; renderDetail rebuilds into a
// copy sized to the actual pane).
func (m *Model) resizeDetail() {
	if !m.detailOpen {
		return
	}
	vpW, vpH := m.detailViewportSize()
	m.detailVP.Width = vpW
	m.detailVP.Height = vpH
	pr := m.selectedPR()
	if pr != nil && m.detail != nil && m.detail.URL == pr.URL && m.detailErr == "" {
		m.detailVP.SetContent(strings.Join(wrapDetailLines(m.detailLines(vpW), vpW), "\n"))
		m.detailVP.YOffset = m.detailYOffset
	}
}

// Detail styling helpers. Display labels are Title Case (CLI/JSON
// keys stay snake_case — this is render-only). Dim keys, coloured
// booleans/checks.
var titleAcronyms = map[string]string{"ci": "CI", "pr": "PR", "url": "URL", "id": "ID", "cr": "CR"}

// titleKey converts a snake_case key to a Title Case label.
func titleKey(k string) string {
	parts := strings.FieldsFunc(k, func(r rune) bool { return r == '_' || r == '-' })
	for i, p := range parts {
		if ac, ok := titleAcronyms[strings.ToLower(p)]; ok {
			parts[i] = ac
		} else if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + strings.ToLower(p[1:])
		}
	}
	return strings.Join(parts, " ")
}

func dimKey(k string) string { return dimStyleFor(false).Render(titleKey(k) + ":") }

func sectionHead(title string) string { return sectionStyle.Render(titleKey(title)) }

func kvLine(key, val string) string { return "  " + dimKey(key) + " " + val }

// boolTok: shape carries ✓/✗ only, not good/bad — derivation
// booleans have mixed polarity (approved vs conflicting), so colour
// must not imply verdict.
func boolTok(b bool) string {
	if b {
		return okStyleFor(false).Render("✓")
	}
	return dimStyleFor(false).Render("✗")
}

// checkIcon is the status glyph for one check row.
func checkIcon(cat string) string {
	switch cat {
	case "green":
		return "✓"
	case "failed":
		return "✗"
	case "ci_pending", "pending":
		return "◷"
	default:
		return "•"
	}
}

func checkCatStyle(cat string) lipgloss.Style {
	switch cat {
	case "green":
		return okStyleFor(false)
	case "failed":
		return warnStyleFor(false)
	case "ci_pending", "pending":
		return badgeStyle("ci_pending")
	default:
		return dimStyleFor(false)
	}
}

func reviewStateStyle(state string) lipgloss.Style {
	switch state {
	case "APPROVED":
		return okStyleFor(false)
	case "CHANGES_REQUESTED":
		return warnStyleFor(false)
	case "PENDING":
		return badgeStyle("ci_pending")
	default:
		return dimStyleFor(false)
	}
}

func (m Model) detailLines(width int) []string {
	v := m.detail
	now := m.now()
	lines := []string{}
	head := titleStyle.Render(fmt.Sprintf("#%d %s", v.Number, displayTitle(v.Title, v.SnapshotPresent))) +
		" " + badgeStyle(v.Status).Render("["+statusBadge(v.Status)+"]")
	lines = append(lines, head)
	lines = append(lines, "  "+dimKey("repo")+" "+v.Repo+"  "+dimKey("feature")+" "+v.Feature)
	lines = append(lines, kvLine("status", titleKey(strings.ReplaceAll(v.Status, "_", "-"))))
	if v.SnapshotPresent {
		lines = append(lines, kvLine("snapshot", okStyle.Render("Available")))
	} else {
		lines = append(lines, kvLine("snapshot", warnStyle.Render("None yet — never polled")))
	}
	stackText := "—"
	if v.Stack > 0 {
		stackText = fmt.Sprintf("%d/%d", v.Stack, v.StackTotal)
	}
	lines = append(lines, kvLine("stack", stackText))

	// Derivation: the inputs the engine consumed (SPEC 7.1 /
	// ShowPR derivation view), empty collections omitted.
	d := v.Derivation
	lines = append(lines, "", sectionHead("derivation"))
	lines = append(lines, "  "+dimKey("ci_category")+" "+ciStyleFor(d.CICategory, false).Render(titleKey(d.CICategory))+"  "+dimKey("require_ci")+" "+boolTok(d.RequireCI))
	lines = append(lines, kvLine("review_decision", dashIfEmpty(d.ReviewDecision)))
	lines = append(lines, "  "+dimKey("approved")+" "+boolTok(d.Approved)+" "+dimKey("ready")+" "+boolTok(d.Ready)+" "+dimKey("conflicting")+" "+boolTok(d.Conflicting))
	lines = append(lines, "  "+dimKey("effective_changes_requested")+" "+boolTok(d.EffectiveChangesRequested)+" "+dimKey("changes_requested_bypassed")+" "+boolTok(d.ChangesRequestedBypassed))
	if len(d.CRReviewers) > 0 {
		lines = append(lines, kvLine("cr_reviewers", joinOrDash(d.CRReviewers)))
	}
	if len(d.PersistedCRReviewers) > 0 && joinOrDash(d.PersistedCRReviewers) != joinOrDash(d.CRReviewers) {
		lines = append(lines, kvLine("persisted_cr_reviewers", joinOrDash(d.PersistedCRReviewers)))
	}
	lines = append(lines, "  "+dimKey("stack_blocked")+" "+boolTok(d.StackBlocked)+" "+dimKey("blocked_by")+" "+intOrDash(d.BlockedBy))
	if len(d.BlockingPRs) > 0 {
		lines = append(lines, kvLine("blocking_prs", joinIntsOrDash(d.BlockingPRs)))
	}
	if len(d.FailingChecks) > 0 {
		lines = append(lines, kvLine("failing_checks", warnStyle.Render(joinOrDash(d.FailingChecks))))
	}

	if v.Snapshot != nil {
		s := v.Snapshot
		lines = append(lines, "", sectionHead("snapshot"))
		lines = append(lines, "  "+dimKey("state")+" "+dashIfEmpty(s.State)+" "+dimKey("draft")+" "+boolTok(s.IsDraft)+" "+dimKey("mergeable")+" "+dashIfEmpty(s.Mergeable))
		updated := formatTS(s.UpdatedAt)
		if s.UpdatedAt != nil {
			updated += " (" + formatAge(now, *s.UpdatedAt) + " ago)"
		}
		lines = append(lines, fmt.Sprintf("  +%d -%d (%d files) ", s.Additions, s.Deletions, s.ChangedFiles)+dimKey("updated")+" "+dimStyle.Render(updated))
		if len(s.Checks) == 0 {
			lines = append(lines, kvLine("checks", dimStyle.Render("(none)")))
		} else {
			lines = append(lines, "  "+dimKey("checks"))
			for _, ch := range s.Checks {
				lines = append(lines, "    "+checkCatStyle(ch.Category).Render(checkIcon(ch.Category))+" "+ch.Name)
			}
		}
		if len(s.LatestReviews) == 0 {
			lines = append(lines, kvLine("latest_reviews", dimStyle.Render("(none)")))
		} else {
			lines = append(lines, "  "+dimKey("latest_reviews"))
			for _, r := range s.LatestReviews {
				author := r.AuthorLogin
				if author == "" {
					author = "(deleted user)"
				}
				line := fmt.Sprintf("    - %s ", author) + reviewStateStyle(r.State).Render(r.State)
				if r.SubmittedAt != nil {
					line += " " + dimStyle.Render(formatTS(r.SubmittedAt))
				}
				if r.ChangesRequested {
					line += " " + warnStyle.Render("[changes requested]")
				}
				lines = append(lines, line)
			}
		}
		if len(s.ReviewRequests) == 0 {
			lines = append(lines, kvLine("review_requests", dimStyle.Render("(none)")))
		} else {
			lines = append(lines, "  "+dimKey("review_requests"))
			for _, req := range s.ReviewRequests {
				lines = append(lines, "    - "+reviewRequestLabel(req))
			}
		}
		lines = append(lines, kvLine("unresolved_threads", fmt.Sprintf("%d", s.UnresolvedCount)))
	}

	lines = append(lines, "", sectionHead("flags"))
	flagLines := []string{}
	if v.SelfReviewedAt != nil {
		flagLines = append(flagLines, kvLine("self_reviewed_at", formatTS(v.SelfReviewedAt)))
	}
	if v.TeamAskedAt != nil {
		flagLines = append(flagLines, kvLine("team_asked_at", formatTS(v.TeamAskedAt)+" ("+formatAge(now, *v.TeamAskedAt)+" ago)"))
	}
	if v.SnoozedUntil != nil {
		flagLines = append(flagLines, kvLine("snoozed_until", formatTS(v.SnoozedUntil)))
	}
	if v.Snoozed {
		flagLines = append(flagLines, kvLine("snoozed", boolTok(v.Snoozed)))
	}
	if v.WaitingSince != nil {
		flagLines = append(flagLines, kvLine("waiting_since", formatTS(v.WaitingSince)+" ("+formatAge(now, *v.WaitingSince)+" ago)"))
	}
	if len(flagLines) == 0 {
		lines = append(lines, "  "+dimStyle.Render("None set"))
	} else {
		lines = append(lines, flagLines...)
	}

	lines = append(lines, "", sectionHead("stack_neighbors"))
	lines = append(lines, kvLine("lower", neighborLabel(v.StackNeighbors.Lower)))
	lines = append(lines, kvLine("higher", neighborLabel(v.StackNeighbors.Higher)))

	f := v.Freshness
	lines = append(lines, "", sectionHead("freshness"))
	gen := "Never"
	if f.GeneratedAt != nil {
		gen = formatTS(f.GeneratedAt) + " (" + formatAge(now, *f.GeneratedAt) + " ago)"
	}
	lines = append(lines, kvLine("generated_at", gen))
	lines = append(lines, "  "+dimKey("stale")+" "+boolTok(f.Stale))
	if f.PollError != "" {
		lines = append(lines, kvLine("poll_error", warnStyle.Render(fmt.Sprintf("%q", f.PollError))))
	}
	return lines
}

func neighborLabel(n *core.StackNeighbor) string {
	if n == nil {
		return "-"
	}
	return fmt.Sprintf("#%d %s (stack %d) [%s]", n.Number, displayTitle(n.Title, n.Status != core.StatusUnknown), n.Stack, statusBadge(n.Status))
}

func reviewRequestLabel(req core.ReviewRequestView) string {
	kind := titleKey(req.Kind)
	name := req.Login
	if req.Slug != "" {
		name = req.Slug
	}
	if name == "" {
		return kind
	}
	if strings.EqualFold(req.Kind, "User") {
		return name
	}
	return kind + " " + name
}

func formatTS(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format("2006-01-02 15:04")
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func joinOrDash(items []string) string {
	if len(items) == 0 {
		return "-"
	}
	return strings.Join(items, ", ")
}

func joinIntsOrDash(items []int) string {
	if len(items) == 0 {
		return "-"
	}
	parts := make([]string, len(items))
	for i, n := range items {
		parts[i] = fmt.Sprintf("#%d", n)
	}
	return strings.Join(parts, ", ")
}

func intOrDash(n int) string {
	if n == 0 {
		return "-"
	}
	return fmt.Sprintf("#%d", n)
}

// wrapLine word-wraps one plain line to width columns (hard
// break for over-long words). Widths are display columns via
// lipgloss.Width on the plain text.
func wrapLine(line string, width int) []string {
	if width < 1 {
		width = 1
	}
	if textWidth(line) <= width {
		return []string{line}
	}
	words := strings.Fields(line)
	if len(words) == 0 {
		return []string{truncateLine(line, width)}
	}
	var out []string
	cur := ""
	for _, w := range words {
		for textWidth(w) > width {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
			out = append(out, truncateRunes(w, width))
			w = string([]rune(w)[width:])
			if len([]rune(w)) == 0 {
				break
			}
		}
		if w == "" {
			continue
		}
		if cur == "" {
			cur = w
		} else if textWidth(cur)+1+textWidth(w) <= width {
			cur += " " + w
		} else {
			out = append(out, cur)
			cur = w
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	if len(out) == 0 {
		return []string{""}
	}
	return out
}
