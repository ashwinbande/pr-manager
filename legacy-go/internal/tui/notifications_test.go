package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"pr-manager/internal/core"
	"pr-manager/internal/hooks"
)

func TestNotificationsLinesTableShape(t *testing.T) {
	m := Model{
		notifDays: 3,
		notifEntries: []core.Notification{
			{Timestamp: time.Date(2026, 12, 12, 12, 44, 0, 0, time.Local), Title: "TitleOne", Body: "BodyOne", PRURL: "https://github.com/o/r/pull/1"},
			{Timestamp: time.Date(2026, 12, 5, 9, 5, 0, 0, time.Local), Title: "TitleTwo", Body: "BodyTwo", Feature: "F"},
			{Timestamp: time.Date(2026, 12, 4, 8, 0, 0, 0, time.Local), Title: "Long", Body: strings.Repeat("longbody ", 20)},
		},
	}
	lines := m.notificationsLines(40, 24)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "notifications — last 3 days (read-only)") {
		t.Fatalf("bold header missing: %q", joined)
	}
	if strings.Contains(joined, "DATE") || strings.Contains(joined, "TITLE") || strings.Contains(joined, "j/k choose") {
		t.Fatalf("column header/hints still present: %q", joined)
	}
	if !strings.Contains(joined, "12 Dec 12:44") || !strings.Contains(joined, "05 Dec 09:05") {
		t.Fatalf("no human times: %q", joined)
	}
	if !strings.Contains(joined, "TitleOne — BodyOne") || strings.Contains(joined, "pull/1") {
		t.Fatalf("row must be date + title — body, no URL: %q", joined)
	}
	if !strings.Contains(joined, strings.Repeat("─", 40)) {
		t.Fatalf("no separator row: %q", joined)
	}
	// Cursor is row 0: the separator below it is the double rule.
	if !strings.Contains(joined, strings.Repeat("=", 40)) {
		t.Fatalf("no double-rule separator under highlighted row: %q", joined)
	}
	// Cursor in the middle: separators above AND below are double.
	m.notifCursor = 1
	joined = strings.Join(m.notificationsLines(40, 24), "\n")
	if n := strings.Count(joined, strings.Repeat("=", 40)); n != 2 {
		t.Fatalf("double separators = %d, want 2 (above+below cursor):\n%s", n, joined)
	}
	if strings.Contains(joined, "2026-12") {
		t.Fatalf("RFC3339 leaked: %q", joined)
	}
	// one header line + 3 rows + 2 separators = 6 lines, no wrapping
	// (the long-body row truncates to the pane width, one line).
	if len(lines) != 6 {
		t.Fatalf("lines = %d (%q), want 6", len(lines), joined)
	}
	for _, l := range lines {
		if textWidth(l) > 40 {
			t.Fatalf("line exceeds pane width (would wrap): %q", l)
		}
	}
}

func TestNotificationsPaneKeyboardAndWheelScroll(t *testing.T) {
	entries := make([]core.Notification, 30)
	for i := range entries {
		entries[i] = core.Notification{Title: "T", Timestamp: time.Unix(int64(i), 0)}
	}
	m := Model{overlay: overlayNotifications, notifEntries: entries, notifDays: 3}
	out, _ := m.updateMouse(tea.MouseMsg{Button: tea.MouseButtonWheelDown})
	mm := out.(Model)
	if mm.notifCursor != 1 {
		t.Fatalf("wheel down cursor = %d, want 1", mm.notifCursor)
	}
	// Window follows the cursor: with height for ~3 entries, the
	// last entry is rendered when the cursor is on it.
	mm.notifCursor = 29
	lines := mm.notificationsLines(40, 8)
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "›") {
		t.Fatalf("cursor row not visible at end: %q", joined)
	}
}

func TestNotificationsPaneGlobalAndEnterUntracked(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "config_version: 1\nrepos:\n  - name: owner/my-app\n")
	now := time.Now().UTC().Truncate(time.Second)
	w := &hooks.LogWriter{Path: st.ActionsLogPath()}
	entries := []hooks.LogEntry{
		{Ts: now.Add(-time.Hour), Kind: "notify", ExitCode: 0, Via: "daemon", Event: "ci_failed", PRURL: "https://github.com/owner/my-app/pull/7002", RenderedNotifyTitle: "TrackedTitle", RenderedCommand: "tracked body"},
		{Ts: now.Add(-time.Minute), Kind: "notify", ExitCode: 0, Via: "daemon", Event: "ci_failed", PRURL: "https://github.com/owner/my-app/pull/9999", RenderedNotifyTitle: "UntrackedTitle", RenderedCommand: "untracked body"},
		{Ts: now.Add(-time.Minute), Kind: "command", ExitCode: 0, Via: "daemon", RenderedCommand: "shell notifier should not show"},
	}
	for _, e := range entries {
		if err := w.Append(e); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "#7002")
	// No row selection needed: N is global.
	sendKey(tm, "N")
	waitForText(t, tm, "notifications", "UntrackedTitle", "TrackedTitle")
	// Cursor starts on newest (untracked PR); Enter opens by URL.
	sendKey(tm, "enter")
	waitForText(t, tm, "opened")
	_, openCalls, _, _, _, _, _ := fake.counts()
	if openCalls != 1 {
		t.Fatalf("openCalls = %d, want 1 for untracked PR by URL", openCalls)
	}
	sendKey(tm, "esc")
	m := finalModel(t, tm)
	if m.overlay != overlayNone {
		t.Fatalf("overlay = %v after enter+esc, want none", m.overlay)
	}
	// Both PRs' titles were visible above (global list); closeOverlay
	// clears entries on close, so no count assertion here.
}

// The cursor row must be on screen at every cursor position and
// terminal size (regression: wrapped header line pushed it off).
func TestNotificationsScrollWindowKeepsCursorVisible(t *testing.T) {
	entries := make([]core.Notification, 60)
	for i := range entries {
		entries[i] = core.Notification{
			Timestamp: time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local),
			Title:     fmt.Sprintf("Entry%02d", i),
		}
	}
	for _, tc := range []struct{ w, h int }{{60, 24}, {80, 24}, {110, 32}, {180, 28}, {200, 50}} {
		for cursor := 0; cursor < len(entries); cursor++ {
			m := Model{overlay: overlayNotifications, notifEntries: entries, notifDays: 3, notifCursor: cursor, width: tc.w, height: tc.h}
			view := stripANSI([]byte(m.View()))
			if !strings.Contains(view, fmt.Sprintf("Entry%02d", cursor)) {
				t.Errorf("w=%d h=%d cursor=%d: cursor row not in view", tc.w, tc.h, cursor)
			}
			if !strings.Contains(view, "›") {
				t.Errorf("w=%d h=%d cursor=%d: no cursor marker in view", tc.w, tc.h, cursor)
			}
		}
	}
}

func TestNotificationsMarqueeAdvancesAndWindowShifts(t *testing.T) {
	text := "Ti — " + strings.Repeat("0123456789", 10)
	m := Model{
		overlay: overlayNotifications, width: 60, height: 24, notifDays: 3,
		notifEntries: []core.Notification{{Title: "Ti", Body: strings.Repeat("0123456789", 10)}},
	}
	if m.notifMarqueeOverflow() <= 0 {
		t.Fatalf("overflow = %d, want > 0", m.notifMarqueeOverflow())
	}
	for i := 0; i < marqueeDwellTicks+5; i++ {
		if !m.stepNotifMarquee() {
			t.Fatalf("step %d: chain stopped early", i)
		}
	}
	if m.notifMarqueeOffset <= 0 {
		t.Fatalf("offset = %d after dwell+steps, want > 0", m.notifMarqueeOffset)
	}
	avail := m.notifInnerWidth() - notifPrefixWidth
	want := marqueeWindow(text, avail, m.notifMarqueeOffset)
	joined := strings.Join(m.notificationsLines(m.notifInnerWidth(), 24), "\n")
	if !strings.Contains(joined, want) {
		t.Fatalf("cursor row window %q not in lines:\n%s", want, joined)
	}
	// Cursor change resets the marquee.
	m.moveNotifCursor(0)
	off := m.notifMarqueeOffset
	m.notifEntries = append(m.notifEntries, core.Notification{Title: "Next", Body: strings.Repeat("x", 100)})
	m.moveNotifCursor(1)
	if m.notifMarqueeOffset != 0 && m.notifMarqueeOffset == off {
		t.Fatal("marquee offset not reset on cursor change")
	}
}

func TestNotificationsHeaderDirectlyUnderTopBorder(t *testing.T) {
	m := Model{
		overlay: overlayNotifications, width: 80, height: 24, notifDays: 3,
		notifEntries: []core.Notification{{Title: "T", Body: "B", Timestamp: time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local)}},
	}
	lines := strings.Split(stripANSI([]byte(m.View())), "\n")
	for i, l := range lines {
		if strings.Contains(l, "╭") {
			if i+1 >= len(lines) || !strings.Contains(lines[i+1], "notifications — last 3 days") {
				t.Fatalf("line after top border = %q, want header (no blank padding line)", lines[i+1])
			}
			return
		}
	}
	t.Fatalf("no top border line in view:\n%s", strings.Join(lines, "\n"))
}

func TestNotificationsPaneEmptyNamesWindow(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "config_version: 1\n")
	tm := startProgram(t, newTestModel(svc, st), 110, 32)
	waitForText(t, tm, "#7002")
	sendKey(tm, "N")
	waitForText(t, tm, "no notifications in the last 3 days")
}
