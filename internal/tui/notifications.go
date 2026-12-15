package tui

import (
	"context"
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"pr-manager/internal/core"
)

// notifPrefixWidth is the fixed row prefix: 2-col cursor gutter +
// 12-col date + 2 spaces. The text column gets the rest.
const notifPrefixWidth = 16

// notifSelectedStyle makes the highlighted row thicker (bold).
var notifSelectedStyle = lipgloss.NewStyle().Bold(true)

// notifEntryText is the text-column content: title — body.
func notifEntryText(n core.Notification) string {
	switch {
	case n.Title == "":
		return n.Body
	case n.Body == "":
		return n.Title
	default:
		return n.Title + " — " + n.Body
	}
}

// notifInnerWidth mirrors renderOverlay's boxed inset.
func (m Model) notifInnerWidth() int {
	w := m.effectiveWidth()
	if w >= 40 && m.bodyHeight() >= 6 {
		w -= 6
	}
	return w
}

// notifTextAvail is the text-column width at the current pane width.
func (m Model) notifTextAvail() int {
	avail := m.notifInnerWidth() - notifPrefixWidth
	if avail < 1 {
		return 0
	}
	return avail
}

// notifMarqueeOverflow is how far the cursor row's text overflows
// the text column (0 = fits, no scrolling needed).
func (m Model) notifMarqueeOverflow() int {
	if m.notifCursor < 0 || m.notifCursor >= len(m.notifEntries) {
		return 0
	}
	avail := m.notifTextAvail()
	if avail <= 0 {
		return 0
	}
	over := textWidth(notifEntryText(m.notifEntries[m.notifCursor])) - avail
	if over < 0 {
		return 0
	}
	return over
}

// stepNotifMarquee advances the pane marquee one tick (same cycle
// as the tree marquee: dwell, scroll, dwell, jump back) and reports
// whether the chain should continue.
func (m *Model) stepNotifMarquee() bool {
	reset := func() bool {
		m.notifMarqueeOffset, m.notifMarqueeHold, m.notifMarqueeFor = 0, 0, 0
		return false
	}
	over := m.notifMarqueeOverflow()
	if over <= 0 {
		return reset()
	}
	id := m.notifCursor + 1
	if id != m.notifMarqueeFor {
		m.notifMarqueeFor = id
		m.notifMarqueeOffset, m.notifMarqueeHold = 0, 0
	}
	switch {
	case m.notifMarqueeOffset == 0 && m.notifMarqueeHold < marqueeDwellTicks:
		m.notifMarqueeHold++
	case m.notifMarqueeOffset < over:
		m.notifMarqueeOffset++
		m.notifMarqueeHold = 0
	case m.notifMarqueeHold < marqueeDwellTicks:
		m.notifMarqueeHold++
	default:
		m.notifMarqueeOffset, m.notifMarqueeHold = 0, 0
	}
	return true
}

// notificationTimeLayout is the human-readable row time (issue #29
// follow-up): e.g. "12 Dec 12:44", local time, zero-padded day so
// the time column stays aligned.
const notificationTimeLayout = "02 Jan 15:04"

// Notification history pane (issue #29, key N): global, read-only
// list of successfully fired notifications in the retention window.
// Enter opens the entry's PR by URL (even if since untracked).

func (m Model) openNotifications() (tea.Model, tea.Cmd) {
	m.overlay = overlayNotifications
	m.notifEntries = nil
	m.notifDays = 0
	m.notifErr = ""
	m.notifCursor = 0
	if m.svc == nil {
		m.notifErr = "no core service"
		return m, nil
	}
	view, err := m.svc.NotificationHistory()
	if err != nil {
		m.notifErr = err.Error()
		return m, nil
	}
	m.notifEntries = view.Notifications
	m.notifDays = view.HistoryDays
	m.notifMarqueeOffset, m.notifMarqueeHold, m.notifMarqueeFor = 0, 0, 0
	if m.notifMarqueeOverflow() > 0 {
		m.marqueeRunning = true
		return m, m.marqueeCmd()
	}
	return m, nil
}

// moveNotifCursor moves the pane cursor by delta, clamped. A real
// cursor change resets the marquee (new row starts at its beginning).
func (m *Model) moveNotifCursor(delta int) {
	before := m.notifCursor
	m.notifCursor += delta
	if m.notifCursor < 0 {
		m.notifCursor = 0
	}
	if max := len(m.notifEntries) - 1; m.notifCursor > max {
		m.notifCursor = max
	}
	if m.notifCursor < 0 {
		m.notifCursor = 0
	}
	if m.notifCursor != before {
		m.notifMarqueeOffset, m.notifMarqueeHold, m.notifMarqueeFor = 0, 0, 0
	}
}

func (m Model) notificationsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q":
		m.closeOverlay()
		return m, nil
	case "j", "down":
		m.moveNotifCursor(1)
		return m, nil
	case "k", "up":
		m.moveNotifCursor(-1)
		return m, nil
	case "enter":
		if len(m.notifEntries) == 0 {
			return m, nil
		}
		entry := m.notifEntries[m.notifCursor]
		if entry.PRURL == "" {
			m.setNotice("no PR to open for this notification")
			return m, nil
		}
		if m.svc == nil {
			m.setErrorNotice("open failed: no core service")
			return m, nil
		}
		svc := m.svc
		url := entry.PRURL
		label := prLabel(url)
		m.closeOverlay()
		return m, actionCmd("open", false, func() (string, error) {
			if _, err := svc.OpenPRByURL(context.Background(), url); err != nil {
				return "", err
			}
			return "opened " + label + " in browser", nil
		})
	}
	return m, nil
}

func (m Model) notificationsLines(width, height int) []string {
	days := m.notifDays
	if days <= 0 {
		days = 3
	}
	lines := []string{
		fmt.Sprintf("notifications — last %d days (read-only) · j/k choose · enter open PR · esc close", days),
		"  " + fmt.Sprintf("%-12s  %s", "DATE", "TITLE"),
	}
	// Header lines must not wrap: a wrapped header line shifts every
	// row down one line and the cursor row falls off the render cap
	// (cursor invisible past the fold). Truncate to the pane width.
	if width > 0 {
		for i := range lines {
			lines[i] = truncateLine(lines[i], width)
		}
	}
	if m.notifErr != "" {
		lines = append(lines, warnStyle.Render("error: "+m.notifErr))
		return lines
	}
	if len(m.notifEntries) == 0 {
		lines = append(lines, fmt.Sprintf("(no notifications in the last %d days)", days))
		return lines
	}
	// One physical line per entry: DATE column, then TITLE — BODY in
	// the text column, truncated to the pane width (URL stays out;
	// Enter opens it). Truncation keeps logical lines == screen
	// lines, so the scroll window and the renderOverlay height cap
	// agree.
	rows := make([]string, len(m.notifEntries))
	for i, n := range m.notifEntries {
		cursor := "  "
		if i == m.notifCursor {
			cursor = "› "
		}
		prefix := fmt.Sprintf("%s%-12s  ", cursor, n.Timestamp.Local().Format(notificationTimeLayout))
		text := notifEntryText(n)
		var row string
		if i == m.notifCursor && width > notifPrefixWidth {
			// Highlighted row: bold, and its text marquee-scrolls
			// left through the text column (no ellipsis).
			row = prefix + marqueeWindow(text, width-notifPrefixWidth, m.notifMarqueeOffset)
			row = notifSelectedStyle.Render(row)
		} else {
			row = prefix + text
			if width > 0 {
				row = truncateLine(row, width)
			}
		}
		rows[i] = row
	}
	// Each entry takes a row plus a separator row (except the last
	// visible one): size the window in entries, not lines. Count
	// header lines as rendered (post-wrap) so the window can never
	// overestimate the entries that fit.
	headerLines := len(lines)
	if width > 0 {
		headerLines = 0
		for _, l := range lines {
			headerLines += len(wrapLine(l, width))
		}
	}
	visible := (height - headerLines + 1) / 2
	if visible < 1 {
		visible = 1
	}
	start := m.notifCursor - visible + 1
	if start < 0 {
		start = 0
	}
	if maxStart := len(rows) - visible; start > maxStart && maxStart > 0 {
		start = maxStart
	}
	end := start + visible
	if end > len(rows) {
		end = len(rows)
	}
	sepWidth := width
	if sepWidth <= 0 {
		sepWidth = 80
	}
	sep := strings.Repeat("─", sepWidth)
	doubleSep := strings.Repeat("=", sepWidth)
	for i := start; i < end; i++ {
		if i > start {
			// Double rule (=) frames the highlighted row: the
			// separator below it and above it.
			if i == m.notifCursor || i-1 == m.notifCursor {
				lines = append(lines, doubleSep)
			} else {
				lines = append(lines, sep)
			}
		}
		lines = append(lines, rows[i])
	}
	return lines
}
