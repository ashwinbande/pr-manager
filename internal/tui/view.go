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
	b.WriteString(titleStyle.Render("pr-manager"))
	b.WriteString(dimStyle.Render(" — tracked PRs"))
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
	footer := m.footerText()
	b.WriteString(dimStyle.Render(truncateLine(footer, width)))

	out := b.String()
	// Final guard: never emit more lines than the terminal has.
	lines := strings.Split(out, "\n")
	if len(lines) > height {
		lines = lines[:height]
	}
	return strings.Join(lines, "\n")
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
	if m.diffOpen {
		return "j/k scroll · r refresh diff · d/esc back to tree · q quit"
	}
	return "j/k move · h/l collapse · v detail · d diff · o open · r re-request · a approve · c comment · m merge · ? help · q quit"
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
	if m.diffOpen {
		treeH, diffH := m.layoutHeights()
		tree := m.renderTree(width, treeH)
		return tree + "\n" + m.renderDiff(width, diffH)
	}
	if m.detailOpen {
		if width >= 90 {
			treeW := width * 55 / 100
			detailW := width - treeW - 1
			if detailW < 10 {
				detailW = 10
			}
			tree := m.renderTree(treeW, bodyH)
			detail := m.renderDetail(detailW, bodyH)
			return lipgloss.JoinHorizontal(lipgloss.Top, tree, "│", detail)
		}
		// Narrow terminal: stack the detail pane below the tree.
		treeH := bodyH / 2
		if treeH < 1 {
			treeH = 1
		}
		detailH := bodyH - treeH
		if detailH < 1 {
			detailH = 1
			treeH = bodyH - 1
			if treeH < 1 {
				treeH = 1
			}
		}
		return m.renderTree(width, treeH) + "\n" + m.renderDetail(width, detailH)
	}
	return m.renderTree(width, bodyH)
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
		lines = []string{"detail:", "select a PR row (j/k) to see its detail"}
	} else if m.detailErr != "" {
		lines = []string{"detail:", "error: " + m.detailErr}
	} else if m.detail == nil || m.detail.URL != pr.URL {
		lines = []string{"detail:", "loading detail…"}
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

func (m Model) detailLines(width int) []string {
	v := m.detail
	now := m.now()
	lines := []string{}
	head := fmt.Sprintf("#%d %s [%s]", v.Number, displayTitle(v.Title, v.SnapshotPresent), statusBadge(v.Status))
	lines = append(lines, head)
	lines = append(lines, "url: "+v.URL)
	lines = append(lines, fmt.Sprintf("repo: %s feature: %s", v.Repo, v.Feature))
	lines = append(lines, fmt.Sprintf("status: %s", v.Status))
	if v.SnapshotPresent {
		lines = append(lines, "snapshot: present")
	} else {
		lines = append(lines, "snapshot: none (no snapshot — never polled)")
	}
	lines = append(lines, fmt.Sprintf("stack: %d/%d", v.Stack, v.StackTotal))

	// Derivation: status plus the inputs the engine consumed
	// (SPEC 7.1 / ShowPR derivation view).
	d := v.Derivation
	lines = append(lines, "derivation:")
	lines = append(lines, fmt.Sprintf("  status: %s", d.Status))
	lines = append(lines, fmt.Sprintf("  ci_category: %s require_ci: %v", d.CICategory, d.RequireCI))
	lines = append(lines, "  review_decision: "+dashIfEmpty(d.ReviewDecision))
	lines = append(lines, fmt.Sprintf("  approved: %v ready: %v conflicting: %v", d.Approved, d.Ready, d.Conflicting))
	lines = append(lines, fmt.Sprintf("  effective_changes_requested: %v changes_requested_bypassed: %v", d.EffectiveChangesRequested, d.ChangesRequestedBypassed))
	lines = append(lines, "  cr_reviewers: "+joinOrDash(d.CRReviewers))
	lines = append(lines, "  persisted_cr_reviewers: "+joinOrDash(d.PersistedCRReviewers))
	lines = append(lines, fmt.Sprintf("  review_request_count: %d", d.ReviewRequestCount))
	lines = append(lines, fmt.Sprintf("  stack_blocked: %v blocked_by: %s", d.StackBlocked, intOrDash(d.BlockedBy)))
	lines = append(lines, "  blocking_prs: "+joinIntsOrDash(d.BlockingPRs))
	lines = append(lines, "  failing_checks: "+joinOrDash(d.FailingChecks))
	if v.Snapshot != nil {
		lines = append(lines, fmt.Sprintf("  unresolved_count: %d", v.Snapshot.UnresolvedCount))
	} else {
		lines = append(lines, "  unresolved_count: 0")
	}

	if v.Snapshot != nil {
		s := v.Snapshot
		lines = append(lines, "snapshot:")
		lines = append(lines, fmt.Sprintf("  state: %s draft: %v mergeable: %s", dashIfEmpty(s.State), s.IsDraft, dashIfEmpty(s.Mergeable)))
		lines = append(lines, fmt.Sprintf("  +%d -%d (%d files) updated: %s", s.Additions, s.Deletions, s.ChangedFiles, formatTS(s.UpdatedAt)))
		if len(s.Checks) == 0 {
			lines = append(lines, "  checks: (none)")
		} else {
			lines = append(lines, "  checks:")
			for _, ch := range s.Checks {
				lines = append(lines, fmt.Sprintf("    - %s: %s", ch.Name, ch.Category))
			}
		}
		if len(s.LatestReviews) == 0 {
			lines = append(lines, "  latest_reviews: (none)")
		} else {
			lines = append(lines, "  latest_reviews:")
			for _, r := range s.LatestReviews {
				author := r.AuthorLogin
				if author == "" {
					author = "(deleted user)"
				}
				line := fmt.Sprintf("    - %s %s", author, r.State)
				if r.SubmittedAt != nil {
					line += " " + formatTS(r.SubmittedAt)
				}
				if r.ChangesRequested {
					line += " [changes requested]"
				}
				lines = append(lines, line)
			}
		}
		if len(s.ReviewRequests) == 0 {
			lines = append(lines, "  review_requests: (none)")
		} else {
			lines = append(lines, "  review_requests:")
			for _, req := range s.ReviewRequests {
				lines = append(lines, "    - "+reviewRequestLabel(req))
			}
		}
		lines = append(lines, fmt.Sprintf("  unresolved_count: %d", s.UnresolvedCount))
	}

	lines = append(lines, "flags:")
	lines = append(lines, "  self_reviewed_at: "+formatTS(v.SelfReviewedAt))
	lines = append(lines, "  team_asked_at: "+formatTS(v.TeamAskedAt))
	if v.TeamAskedAt != nil {
		lines = append(lines, "  team-asked age: "+formatAge(now, *v.TeamAskedAt))
	}
	lines = append(lines, "  snoozed_until: "+formatTS(v.SnoozedUntil))
	lines = append(lines, fmt.Sprintf("  snoozed: %v", v.Snoozed))
	lines = append(lines, "  waiting_since: "+formatTS(v.WaitingSince))
	if v.WaitingSince != nil {
		lines = append(lines, "  waiting age: "+formatAge(now, *v.WaitingSince))
	}

	lines = append(lines, "stack_neighbors:")
	lines = append(lines, "  lower: "+neighborLabel(v.StackNeighbors.Lower))
	lines = append(lines, "  higher: "+neighborLabel(v.StackNeighbors.Higher))

	f := v.Freshness
	gen := "never"
	if f.GeneratedAt != nil {
		gen = f.GeneratedAt.UTC().Format(time.RFC3339)
	}
	lines = append(lines, fmt.Sprintf("freshness: generated_at=%s stale=%v poll_error=%q", gen, f.Stale, f.PollError))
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
