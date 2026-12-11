package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"pr-manager/internal/core"
)

// View renders the whole screen: header band (title, stale
// banner, transient notices), body (tree plus optional detail /
// diff panes) and a one-line footer. Width/height guard every
// pane so tiny terminals truncate instead of panicking.
func (m Model) View() string {
	width := m.effectiveWidth()
	height := m.effectiveHeight()

	var b strings.Builder
	b.WriteString(m.headerBar(width))
	if m.effectiveStale() && m.loaded {
		b.WriteString("\n")
		b.WriteString(warnStyle.Render(m.staleBanner()))
	}
	if m.notice != "" {
		b.WriteString("\n")
		b.WriteString(m.notice)
	}
	if m.loadErr != "" {
		b.WriteString("\n")
		b.WriteString(warnStyle.Render("error: " + m.loadErr))
	}

	b.WriteString("\n")
	b.WriteString(m.renderBody(width, m.bodyHeight()))

	b.WriteString("\n")
	b.WriteString(m.footerStyled(width))

	out := b.String()
	// Final guard: never emit more lines than the terminal has.
	lines := strings.Split(out, "\n")
	if len(lines) > height {
		lines = lines[:height]
	}
	return strings.Join(lines, "\n")
}

// headerBar is the one-line full-width header: title left,
// live summary right (ready count, stack-blocked count, poll
// age). Summary drops first at narrow widths; the bar stays
// one line so headerLineCount/bodyHeight math is unchanged.
func (m Model) headerBar(width int) string {
	bg := func(s string) string {
		return lipgloss.NewStyle().Background(headerBg).Render(s)
	}
	leftPlain := "pr-manager — tracked PRs"
	left := titleStyle.Background(headerBg).Render("pr-manager") +
		dimStyle.Background(headerBg).Render(" — tracked PRs")
	rightPlain := m.headerSummary()
	if width > textWidth(leftPlain) && rightPlain != "" &&
		textWidth(leftPlain)+2+textWidth(rightPlain) <= width {
		pad := width - textWidth(leftPlain) - textWidth(rightPlain)
		right := dimStyle.Background(headerBg).Render(rightPlain)
		return left + bg(strings.Repeat(" ", pad)) + right
	}
	if width > textWidth(leftPlain) {
		return left + bg(strings.Repeat(" ", width-textWidth(leftPlain)))
	}
	return fitWidth(left, width)
}

// headerSummary: "<ready> ready · <blocked> blocked · polled <age> ago".
// ready = ready_to_merge count; blocked = stack-blocked PR count.
func (m Model) headerSummary() string {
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
// descriptions. Plain text is identical to footerText.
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
	return fitWidth(b.String(), width)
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
	case overlayPicker:
		return "j/k choose · enter select · esc cancel"
	case overlayPrompt, overlayMulti:
		return "enter continue · ctrl+s submit · esc cancel"
	case overlayHelp:
		return "j/k scroll · esc close"
	case overlayDaemon:
		return "esc close"
	case overlayLog:
		return "j/k scroll · esc close"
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
	return "j/k move · h/l collapse · v detail · d diff · o open · r re-request · a approve · c comments · m merge · ? help · q quit"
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
	var lines []string
	pr := m.selectedPR()
	if pr == nil {
		lines = []string{sectionStyle.Render("detail:"), "select a PR row (j/k) to see its detail"}
	} else if m.detailErr != "" {
		lines = []string{sectionStyle.Render("detail:"), warnStyle.Render("error: " + m.detailErr)}
	} else if m.detail == nil || m.detail.URL != pr.URL {
		lines = []string{sectionStyle.Render("detail:"), "loading detail…"}
	} else {
		lines = m.detailLines(width)
	}
	wrapped := make([]string, 0, len(lines))
	for _, l := range lines {
		wrapped = append(wrapped, wrapLine(l, width)...)
	}
	if len(wrapped) > height {
		wrapped = wrapped[:height]
	}
	// Pad to the pane height for stable lipgloss joins.
	for len(wrapped) < height {
		wrapped = append(wrapped, "")
	}
	return strings.Join(wrapped, "\n")
}

// Detail styling helpers. Keys stay snake_case (CLI parity);
// only presentation changes: dim keys, coloured booleans/checks.
func dimKey(k string) string { return dimStyleFor(false).Render(k + ":") }

func kvLine(key, val string) string { return "  " + dimKey(key) + " " + val }

// boolTok: shape carries true/false (✓/✗), not good/bad —
// derivation booleans have mixed polarity (approved vs
// conflicting), so colour must not imply verdict.
func boolTok(b bool) string {
	if b {
		return okStyleFor(false).Render("✓ true")
	}
	return dimStyleFor(false).Render("✗ false")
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
	lines = append(lines, "  "+dimKey("url")+" "+v.URL)
	lines = append(lines, "  "+dimKey("repo")+" "+v.Repo+"  "+dimKey("feature")+" "+v.Feature)
	lines = append(lines, kvLine("status", v.Status))
	if v.SnapshotPresent {
		lines = append(lines, kvLine("snapshot", okStyle.Render("present")))
	} else {
		lines = append(lines, kvLine("snapshot", warnStyle.Render("none (no snapshot — never polled)")))
	}
	lines = append(lines, kvLine("stack", fmt.Sprintf("%d/%d", v.Stack, v.StackTotal)))

	// Derivation: status plus the inputs the engine consumed
	// (SPEC 7.1 / ShowPR derivation view).
	d := v.Derivation
	lines = append(lines, "", sectionStyle.Render("derivation:"))
	lines = append(lines, kvLine("status", d.Status))
	lines = append(lines, "  "+dimKey("ci_category")+" "+ciStyleFor(d.CICategory, false).Render(d.CICategory)+"  "+dimKey("require_ci")+" "+boolTok(d.RequireCI))
	lines = append(lines, kvLine("review_decision", dashIfEmpty(d.ReviewDecision)))
	lines = append(lines, "  "+dimKey("approved")+" "+boolTok(d.Approved)+" "+dimKey("ready")+" "+boolTok(d.Ready)+" "+dimKey("conflicting")+" "+boolTok(d.Conflicting))
	lines = append(lines, "  "+dimKey("effective_changes_requested")+" "+boolTok(d.EffectiveChangesRequested)+" "+dimKey("changes_requested_bypassed")+" "+boolTok(d.ChangesRequestedBypassed))
	lines = append(lines, kvLine("cr_reviewers", joinOrDash(d.CRReviewers)))
	lines = append(lines, kvLine("persisted_cr_reviewers", joinOrDash(d.PersistedCRReviewers)))
	lines = append(lines, kvLine("review_request_count", fmt.Sprintf("%d", d.ReviewRequestCount)))
	lines = append(lines, "  "+dimKey("stack_blocked")+" "+boolTok(d.StackBlocked)+" "+dimKey("blocked_by")+" "+intOrDash(d.BlockedBy))
	lines = append(lines, kvLine("blocking_prs", joinIntsOrDash(d.BlockingPRs)))
	if len(d.FailingChecks) > 0 {
		lines = append(lines, kvLine("failing_checks", warnStyle.Render(joinOrDash(d.FailingChecks))))
	} else {
		lines = append(lines, kvLine("failing_checks", "-"))
	}
	if v.Snapshot == nil {
		lines = append(lines, kvLine("unresolved_count", "0"))
	}

	if v.Snapshot != nil {
		s := v.Snapshot
		lines = append(lines, "", sectionStyle.Render("snapshot:"))
		lines = append(lines, "  "+dimKey("state")+" "+dashIfEmpty(s.State)+" "+dimKey("draft")+" "+boolTok(s.IsDraft)+" "+dimKey("mergeable")+" "+dashIfEmpty(s.Mergeable))
		lines = append(lines, fmt.Sprintf("  +%d -%d (%d files) ", s.Additions, s.Deletions, s.ChangedFiles)+dimStyle.Render("updated:")+" "+dimStyle.Render(formatTS(s.UpdatedAt)))
		if len(s.Checks) == 0 {
			lines = append(lines, kvLine("checks", dimStyle.Render("(none)")))
		} else {
			lines = append(lines, "  "+dimKey("checks"))
			for _, ch := range s.Checks {
				lines = append(lines, "    - "+ch.Name+": "+checkCatStyle(ch.Category).Render(ch.Category))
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
		lines = append(lines, kvLine("unresolved_count", fmt.Sprintf("%d", s.UnresolvedCount)))
	}

	lines = append(lines, "", sectionStyle.Render("flags:"))
	lines = append(lines, kvLine("self_reviewed_at", formatTS(v.SelfReviewedAt)))
	lines = append(lines, kvLine("team_asked_at", formatTS(v.TeamAskedAt)))
	if v.TeamAskedAt != nil {
		lines = append(lines, kvLine("team-asked age", formatAge(now, *v.TeamAskedAt)))
	}
	lines = append(lines, kvLine("snoozed_until", formatTS(v.SnoozedUntil)))
	lines = append(lines, kvLine("snoozed", boolTok(v.Snoozed)))
	lines = append(lines, kvLine("waiting_since", formatTS(v.WaitingSince)))
	if v.WaitingSince != nil {
		lines = append(lines, kvLine("waiting age", formatAge(now, *v.WaitingSince)))
	}

	lines = append(lines, "", sectionStyle.Render("stack_neighbors:"))
	lines = append(lines, kvLine("lower", neighborLabel(v.StackNeighbors.Lower)))
	lines = append(lines, kvLine("higher", neighborLabel(v.StackNeighbors.Higher)))

	f := v.Freshness
	gen := "never"
	if f.GeneratedAt != nil {
		gen = f.GeneratedAt.UTC().Format(time.RFC3339)
	}
	pollErr := fmt.Sprintf("%q", f.PollError)
	if f.PollError != "" {
		pollErr = warnStyle.Render(pollErr)
	}
	lines = append(lines, "", sectionStyle.Render("freshness:")+" "+dimStyle.Render("generated_at=")+gen+" "+dimStyle.Render("stale=")+boolTok(f.Stale)+" "+dimStyle.Render("poll_error=")+pollErr)
	return lines
}

func neighborLabel(n *core.StackNeighbor) string {
	if n == nil {
		return "-"
	}
	return fmt.Sprintf("#%d %s (stack %d) [%s]", n.Number, displayTitle(n.Title, n.Status != core.StatusUnknown), n.Stack, statusBadge(n.Status))
}

func reviewRequestLabel(req core.ReviewRequestView) string {
	kind := strings.ToLower(req.Kind)
	name := req.Login
	if req.Slug != "" {
		name = req.Slug
	}
	if name == "" {
		return kind
	}
	return kind + " " + name
}

func formatTS(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.UTC().Format(time.RFC3339)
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
