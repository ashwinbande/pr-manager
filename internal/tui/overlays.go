package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// Overlay rendering (SPEC sections 9.2, 9.4, 9.5, 12; Task 13). Each
// renderer returns at most height lines, each fitted to width, so a
// modal can never overflow a tiny terminal. Long lines wrap (detail
// pane style) rather than truncating mid-word where it matters
// (merge blocks, log commands).

func (m Model) renderOverlay(width, height int) string {
	if height < 1 {
		height = 1
	}
	// Inset rounded box when there is room: margin 1 + border 1
	// + padding 1 each side horizontally (inner = width-6) and
	// padding 1 + border 1 top/bottom (inner = height-4). Small
	// terminals fall back to the plain full-body form. Generators
	// get inner dimensions so help/log scroll math stays inside.
	boxed := width >= 40 && height >= 6
	innerW, innerH := width, height
	if boxed {
		innerW, innerH = width-6, height-4
		if m.overlay == overlayNotifications {
			// No top padding: the header sits directly under the
			// top border (one line up), so inner height gains it back.
			innerH = height - 3
		}
		if innerH < 1 || innerW < 1 {
			boxed = false
			innerW, innerH = width, height
		}
	}
	var lines []string
	switch m.overlay {
	case overlayComposer:
		lines = m.composerLines(innerW)
	case overlayMerge:
		lines = m.mergeLines(innerW)
	case overlayConfirm:
		lines = m.confirmLines(innerW)
	case overlaySnooze:
		if m.snoozeCustom {
			lines = m.snoozeCustomLines(innerW)
		} else {
			lines = m.snoozeLines(innerW)
		}
	case overlayCustomActions:
		lines = m.customActionLines(innerW)
	case overlayPicker:
		lines = m.pickerLines(innerW)
	case overlayPrompt:
		lines = m.promptLines(innerW)
	case overlayMulti:
		lines = m.multiLines(innerW)
	case overlayHelp:
		lines = m.helpLines(innerW, innerH)
	case overlayDaemon:
		lines = m.daemonLines(innerW)
	case overlayLog:
		lines = m.logLines(innerW, innerH)
	case overlayNotifications:
		lines = m.notificationsLines(innerW, innerH)
	default:
		lines = []string{""}
	}
	// Wrap then cap to the inner height.
	var out []string
	for _, l := range lines {
		out = append(out, wrapLine(l, innerW)...)
	}
	if len(out) > innerH {
		out = out[:innerH]
	}
	if len(out) > 0 && strings.TrimSpace(out[0]) != "" {
		out[0] = titleStyle.Render(out[0])
	}
	if boxed {
		box := lipgloss.NewStyle().
			Border(lipgloss.RoundedBorder()).
			BorderForeground(accentColor).
			Padding(1, 2)
		if m.overlay == overlayNotifications {
			box = box.PaddingTop(0)
		}
		rendered := box.Render(strings.Join(out, "\n"))
		return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, rendered)
	}
	for len(out) < height {
		out = append(out, "")
	}
	return strings.Join(out, "\n")
}

// --- Composer ---------------------------------------------------------------

func (m Model) composerLines(width int) []string {
	verb := "comment"
	hint := "body required"
	if m.composerKind == "approve" {
		verb = "approve"
		hint = "empty body = approve with no body"
	}
	lines := []string{
		fmt.Sprintf("%s %s — Ctrl+S submit · Esc cancel (%s)", verb, prLabel(m.composerURL), hint),
		m.composerURL,
	}
	lines = append(lines, m.composerText.renderLines()...)
	if m.composerErr != "" {
		lines = append(lines, warnStyle.Render(m.composerErr))
	}
	return lines
}

// --- Merge modal --------------------------------------------------------------

func (m Model) mergeLines(width int) []string {
	label := prLabel(m.mergeURL)
	lines := []string{fmt.Sprintf("merge %s", label), m.mergeURL}
	if m.mergeLoading {
		lines = append(lines, "loading live preflight…")
		return lines
	}
	if m.mergeErr != "" {
		lines = append(lines, warnStyle.Render("preflight error: "+m.mergeErr))
		lines = append(lines, "merge disabled — esc to close")
		return lines
	}
	pf := m.mergePF
	if pf == nil {
		lines = append(lines, "loading live preflight…")
		return lines
	}
	lines = append(lines,
		fmt.Sprintf("review_decision: %s draft: %v mergeable: %s", dashIfEmpty(pf.ReviewDecision), pf.IsDraft, dashIfEmpty(pf.Mergeable)),
		fmt.Sprintf("ci: %s (%d checks)", pf.CICategory, pf.CheckCount),
	)
	if len(pf.FailingChecks) > 0 {
		lines = append(lines, "failing checks: "+strings.Join(pf.FailingChecks, ", "))
	}
	lines = append(lines, fmt.Sprintf("conflicting: %v unresolved_threads: %d", pf.Conflicting, pf.UnresolvedCount))
	if pf.StackBlocked {
		lines = append(lines, fmt.Sprintf("stack_blocked: blocked by #%d in feature %q / %s", pf.BlockedBy, pf.Feature, pf.PR.Repo))
	} else {
		lines = append(lines, "stack: clear")
	}
	lines = append(lines, fmt.Sprintf("method: %s delete_branch: %v", pf.Method, pf.DeleteBranch))

	if pf.HardBlocked() {
		for _, b := range pf.HardBlocks {
			lines = append(lines, warnStyle.Render("BLOCKED "+b.Message))
		}
		lines = append(lines, "merge refused — confirm disabled. esc to close")
		return lines
	}
	if pf.StackBlocked && m.mergeStage == 1 {
		lines = append(lines, warnStyle.Render(fmt.Sprintf("stack-blocked by #%d — merge anyway?", pf.BlockedBy)))
		lines = append(lines, "press y again to merge anyway · esc cancel")
		return lines
	}
	if pf.StackBlocked {
		lines = append(lines, warnStyle.Render(fmt.Sprintf("warning: stack-blocked by #%d — press y for the override confirm", pf.BlockedBy)))
		lines = append(lines, "y continue · esc cancel")
		return lines
	}
	lines = append(lines, "press y to merge · esc cancel")
	return lines
}

// --- Confirms -------------------------------------------------------------------

func (m Model) confirmLines(width int) []string {
	switch m.confirmKind {
	case "untrack":
		return []string{
			fmt.Sprintf("untrack %s?", prLabel(m.confirmURL)),
			m.confirmURL,
			"GitHub is untouched. y confirm · esc cancel",
		}
	case "archive":
		return []string{
			fmt.Sprintf("archive feature %q? y confirm · esc cancel", m.confirmFeature),
			"archived features are hidden from the tree (CLI can unarchive)",
		}
	case "unarchive":
		return []string{
			fmt.Sprintf("unarchive feature %q? y confirm · esc cancel", m.confirmFeature),
		}
	case "rerequest":
		return []string{
			fmt.Sprintf("re-request review on %s?", prLabel(m.confirmURL)),
			m.confirmURL,
			"y confirm · esc cancel",
		}
	case "quit":
		return []string{
			"quit pr-manager? y confirm · esc cancel",
		}
	case "custom-action":
		return m.customActionConfirmLines()
	}
	return []string{"y confirm · esc cancel"}
}

// --- Snooze menu ------------------------------------------------------------------

func (m Model) snoozeLines(width int) []string {
	lines := []string{fmt.Sprintf("snooze %s — j/k choose · Enter select · Esc cancel", prLabel(m.snoozeURL))}
	if m.snoozed {
		lines = append(lines, "currently snoozed (Unsnooze available below)")
	}
	items := m.snoozeItems()
	for i, item := range items {
		prefix := "  "
		if i == m.snoozeCursor {
			prefix = "› "
		}
		lines = append(lines, prefix+item.label)
	}
	return lines
}

func (m Model) snoozeCustomLines(width int) []string {
	lines := []string{
		fmt.Sprintf("snooze %s — custom days", prLabel(m.snoozeURL)),
		"days (positive number): " + m.promptText.renderLines()[0],
		"Enter snooze · Esc back to menu",
	}
	if m.promptErr != "" {
		lines = append(lines, warnStyle.Render(m.promptErr))
	}
	return lines
}

// --- Picker -------------------------------------------------------------------------

func (m Model) pickerLines(width int) []string {
	lines := []string{fmt.Sprintf("move %s to feature — j/k choose · Enter select · Esc cancel", prLabel(m.pickerURL))}
	if len(m.pickerItems) == 0 {
		lines = append(lines, "(no features)")
		return lines
	}
	// Current feature (the PR's feature) for the "(current)" mark.
	// The picker opened from a PR row and selection cannot move while
	// it is open, so selectedPR still names that PR.
	current := ""
	if pr := m.selectedPR(); pr != nil {
		current = pr.Feature
	}
	for i, name := range m.pickerItems {
		prefix := "  "
		if i == m.pickerCursor {
			prefix = "› "
		}
		suffix := ""
		if name == current {
			suffix = " (current)"
		}
		lines = append(lines, prefix+name+suffix)
	}
	return lines
}

// --- Prompts --------------------------------------------------------------------------

func (m Model) promptLines(width int) []string {
	lines := []string{"new feature — name the feature", "name: " + m.promptText.renderLines()[0], "Enter continue (then paste PR URLs) · Esc cancel"}
	if m.promptErr != "" {
		lines = append(lines, warnStyle.Render(m.promptErr))
	}
	return lines
}

func (m Model) multiLines(width int) []string {
	var head string
	if m.multiKind == "new-feature-urls" {
		head = fmt.Sprintf("new feature %q — paste PR URLs, blank line (or Ctrl+S) finishes · Esc cancel", m.pendingFeatureName)
	} else {
		head = fmt.Sprintf("add PRs to feature %q — paste PR URLs, blank line (or Ctrl+S) finishes · Esc cancel", m.targetFeature)
	}
	lines := []string{head}
	lines = append(lines, m.multiText.renderLines()...)
	if m.multiErr != "" {
		lines = append(lines, warnStyle.Render(m.multiErr))
	}
	return lines
}

// --- Help --------------------------------------------------------------------------------

func helpStaticLines() []string {
	return []string{
		"keymap (SPEC 9.2) — Esc always cancels an overlay",
		"j/k ↑/↓        move selection",
		"mouse            click row select; click PR toggles detail,",
		"               feature/repo toggles collapse; wheel moves/scrolls; footer clickable",
		"h/l Enter Space collapse / expand feature & repo rows",
		"/              search/filter the PR tree (also in notifications pane): type to",
		"               filter live; Enter/Esc stop editing, query stays until (x) clears it.",
		"               Key '/' is reserved now: a custom keybinding on '/' will fail",
		"               validation after upgrade — remove it from config.yaml.",
		"o              open PR in browser (pr open)",
		"v              toggle detail pane (pr show)",
		"d              toggle diff pane, read-only (pr diff)",
		"r              re-request review (confirm dialog; pr re-request) — EXCEPT with the",
		"               diff pane open/focused, where r refreshes the diff",
		"               (pane-local). Tree/detail focus: r re-requests.",
		"a              approve — composer; Ctrl+S submits (empty = no body), Esc cancels",
		"c              comments drawer — chat timeline, composer pinned at bottom; Ctrl+S sends, Esc scrolls, Enter on a thread replies",
		"m              merge — confirm modal with live preflight; hard blocks",
		"               refuse, stack-blocked needs a second confirm",
		"S              toggle self-reviewed (set/unset)",
		"Shift+S        unset self-reviewed. Terminals send Shift+S as the",
		"               same 'S' rune BubbleTea reports (no letter-shift",
		"               modifier), so S's toggle doubles as unset; the literal",
		"               'shift+s' spelling is also accepted where reported.",
		"T              mark team-asked now (resets the reminder clock)",
		"z              snooze menu (1h/1d/1w/custom days; Unsnooze when snoozed)",
		"n              new feature: name prompt, then multi-line URL paste",
		"               (blank line or Ctrl+S finishes)",
		"p              add PR URL(s) to the selected feature (same prompt)",
		"f              move selected PR to another feature (picker)",
		"x              untrack PR (confirm; GitHub untouched)",
		"A              archive/unarchive the selected feature (confirm)",
		"[/]            move stack position up/down (renumbers)",
		"J/K            move feature down/up (saved at once) · icon/colour: emoji + row tint",
		"D              daemon menu: status display + CLI install/restart hints",
		"               (the TUI never installs/restarts launchd in v1)",
		".              queue an immediate daemon poll (SIGUSR1; async) —",
		"               or press p inside the D menu for the same",
		"L              action-log pane: tail of actions.log for the selected PR",
		"N              notification history pane: fired notifications (all PRs),",
		"               Enter opens the entry's PR; read-only",
		"u              custom actions menu for the selected row: pick a named",
		"               action (pr run-action / feature run-action); confirm:true",
		"               actions show the rendered command first. Daemon runs them.",
		"?              this help",
		"q              quit — confirm dialog (in an overlay: close)",
		"ctrl+c         quit anywhere",
		"ctrl+s         submit composer / URL prompts",
		"custom keys    config.yaml keybindings run like hook commands",
		"               ({{placeholders}}, PR_MANAGER_* env, via=keybinding in",
		"               actions.log); built-in keys cannot be rebound.",
		"table STATE icons — age first (5m/8H/3D/1M, green→red),",
		"  then ● CI state: green pass · red failed ·",
		"  amber pending · grey none/unknown",
		"  ☾ snoozed · ✓ self-reviewed · → team-asked ·",
		"  ◷ waiting on review · ? no snapshot (never polled)",
		"table REVIEWERS column — requested reviewers first, then",
		"  people who submitted a review (team shows its slug);",
		"  [NONE] when there are no reviewers",
		"PR-scoped keys (o v d r a c m S T z x f [ ] L) on a feature/repo",
		"row do nothing but show 'select a PR first'.",
	}
}

func (m Model) helpLines(width, height int) []string {
	lines := append([]string{}, helpStaticLines()...)
	if m.keybindingsErr != "" {
		lines = append(lines, warnStyle.Render("config keybindings invalid: "+m.keybindingsErr))
	}
	// Wrap first (renderOverlay wraps again — idempotent on wrapped
	// lines at the same width), then apply the scroll offset.
	var wrapped []string
	for _, l := range lines {
		wrapped = append(wrapped, wrapLine(l, width)...)
	}
	maxOff := len(wrapped) - height
	if maxOff < 0 {
		maxOff = 0
	}
	if m.helpOffset > maxOff {
		m.helpOffset = maxOff
	}
	if m.helpOffset < 0 {
		m.helpOffset = 0
	}
	return wrapped[m.helpOffset:]
}

// --- Daemon menu (D) -----------------------------------------------------------------------

func (m Model) daemonLines(width int) []string {
	lines := []string{"daemon — status (the TUI never installs/restarts launchd in v1) · p poll now", "esc close"}
	if m.daemonErr != "" {
		lines = append(lines, warnStyle.Render("error: "+m.daemonErr))
	}
	st := m.daemonStatus
	if st != nil {
		lines = append(lines, "config_dir: "+st.ConfigDir)
		switch {
		case st.PIDFileError != "":
			lines = append(lines, "pidfile: "+st.PIDFileError)
		case st.Running && st.PIDFilePID != nil:
			lines = append(lines, fmt.Sprintf("running: yes (pid %d)", *st.PIDFilePID))
		case st.PIDFilePID != nil:
			lines = append(lines, fmt.Sprintf("running: no (pidfile pid %d not alive)", *st.PIDFilePID))
		default:
			lines = append(lines, "running: no (no pidfile)")
		}
		if st.Installed {
			lines = append(lines, "launchd plist: present "+st.PlistPath)
		} else if st.PlistPath != "" {
			lines = append(lines, "launchd plist: absent "+st.PlistPath)
		}
		lines = append(lines, "loaded: see `pr-manager daemon status` (menu shows pidfile + plist only)")
		if st.PlistError != "" {
			lines = append(lines, "plist: "+st.PlistError)
		}
		lastPoll := "never"
		if st.LastPollAt != nil {
			lastPoll = st.LastPollAt.UTC().Format(time.RFC3339)
		}
		lines = append(lines, "last poll: "+lastPoll)
		if st.PollError != "" {
			lines = append(lines, warnStyle.Render("poll_error: "+st.PollError))
		} else {
			lines = append(lines, "poll_error: -")
		}
		lines = append(lines,
			fmt.Sprintf("poll_interval: %ds consecutive_failures: %d", st.PollIntervalSeconds, st.ConsecutivePollFailures),
		)
	}
	lines = append(lines,
		"hint: pr-manager daemon install   # install + load under launchd",
		"hint: pr-manager daemon restart   # restart the loaded daemon",
		"hint: pr-manager daemon poll      # queue an immediate poll (same as p here, . in the tree)",
		"hint: pr-manager daemon status    # full loaded/PATH/next-poll status",
	)
	return lines
}

// --- Log pane (L) -----------------------------------------------------------------------------

func (m Model) logLines(width, height int) []string {
	lines := []string{
		fmt.Sprintf("actions.log — %s (read-only) · j/k scroll · esc close", prLabel(m.logURL)),
	}
	if m.logErr != "" {
		lines = append(lines, warnStyle.Render("error: "+m.logErr))
	}
	if len(m.logEntries) == 0 && m.logErr == "" {
		lines = append(lines, "(no log entries for this PR)")
	}
	for _, e := range m.logEntries {
		display := e.RenderedCommand
		if e.Kind == "notify" {
			display = fmt.Sprintf("notify: %s — %s", e.RenderedNotifyTitle, e.RenderedCommand)
		}
		lines = append(lines, fmt.Sprintf("%s %s via=%s exit=%d %s",
			e.Ts.UTC().Format(time.RFC3339), e.Event, e.Via, e.ExitCode, display))
		if e.StdoutTail != "" {
			lines = append(lines, "  stdout: "+strings.TrimSpace(e.StdoutTail))
		}
		if e.StderrTail != "" {
			lines = append(lines, "  stderr: "+strings.TrimSpace(e.StderrTail))
		}
	}
	// Apply scroll offset, keeping the header line visible.
	maxOff := len(lines) - height
	if maxOff < 0 {
		maxOff = 0
	}
	if m.logOffset > maxOff {
		m.logOffset = maxOff
	}
	if m.logOffset < 0 {
		m.logOffset = 0
	}
	if m.logOffset == 0 {
		return lines
	}
	scrolled := []string{lines[0]}
	if m.logOffset+1 < len(lines) {
		scrolled = append(scrolled, lines[m.logOffset+1:]...)
	}
	return scrolled
}

// featureArchived reports the archived flag for a feature in the
// loaded view (archived features are hidden by core's default list,
// so this is normally false; the lookup keeps `A` honest if one ever
// appears).
func (m Model) featureArchived(name string) bool {
	for _, f := range m.view.Features {
		if f.Name == name {
			return f.Archived
		}
	}
	return false
}
