package tui

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func tickNotice(t *testing.T, m Model, n int) Model {
	t.Helper()
	for i := 0; i < n; i++ {
		next, _ := m.Update(tickMsg(time.Now()))
		m = next.(Model)
	}
	return m
}

func TestStickyErrorNoticeSurvivesTicksUntilKeypress(t *testing.T) {
	m := tableTestModel(2)
	m.setErrorNotice("approve failed: boom")
	if !m.noticeError {
		t.Fatal("noticeError not set by setErrorNotice")
	}
	m = tickNotice(t, m, 25)
	if m.notice != "approve failed: boom" {
		t.Fatalf("sticky notice after 25 ticks = %q, want unchanged", m.notice)
	}
	// Any keypress dismisses it.
	next, _ := m.updateKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m = next.(Model)
	if m.notice != "" || m.noticeError {
		t.Fatalf("notice after keypress = %q err=%v, want cleared", m.notice, m.noticeError)
	}
}

func TestTransientNoticeStillExpiresOnTicks(t *testing.T) {
	m := tableTestModel(2)
	m.setNotice("merged o/r#6005 (squash)")
	if m.noticeError {
		t.Fatal("plain setNotice must not mark noticeError")
	}
	m = tickNotice(t, m, 9)
	if m.notice == "" {
		t.Fatal("transient notice expired before 10 ticks")
	}
	m = tickNotice(t, m, 1)
	if m.notice != "" {
		t.Fatalf("transient notice after 10 ticks = %q, want expired", m.notice)
	}
}

func TestStickyErrorNotClobberedByReloadNotice(t *testing.T) {
	m := tableTestModel(2)
	m.setErrorNotice("merge failed: boom")
	next, _ := m.Update(listLoadedMsg{view: m.view, trackingChanged: true})
	m = next.(Model)
	if m.notice != "merge failed: boom" || !m.noticeError {
		t.Fatalf("notice after reload = %q err=%v, want sticky error kept", m.notice, m.noticeError)
	}
	// Transient reload notice still shows when no sticky error.
	m2 := tableTestModel(2)
	next, _ = m2.Update(listLoadedMsg{view: m2.view, trackingChanged: true})
	if got := next.(Model).notice; got != "tracking.yaml reloaded" {
		t.Fatalf("reload notice = %q, want tracking.yaml reloaded", got)
	}
}

func TestActionDoneFailureIsStickySuccessIsTransient(t *testing.T) {
	m := tableTestModel(2)
	next, _ := m.Update(actionDoneMsg{kind: "approve", err: errors.New("gh review boom")})
	m = next.(Model)
	if !m.noticeError || !strings.Contains(m.notice, "approve failed: gh review boom") {
		t.Fatalf("failed action notice = %q err=%v, want sticky approve failure", m.notice, m.noticeError)
	}
	m = tickNotice(t, m, 25)
	if m.notice == "" {
		t.Fatal("failed approve notice expired on ticks")
	}

	next, _ = m.Update(actionDoneMsg{kind: "approve", summary: "approved o/r#6005"})
	m = next.(Model)
	if m.noticeError {
		t.Fatal("successful action notice must stay transient")
	}
	m = tickNotice(t, m, 10)
	if m.notice != "" {
		t.Fatalf("success notice after 10 ticks = %q, want expired", m.notice)
	}
}

func TestNoticeLineAboveFooter(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(m *Model)
		notice string
	}{
		{"no notice", func(m *Model) {}, ""},
		{"transient", func(m *Model) { m.setNotice("merged o/r#6005 (squash)") }, "merged o/r#6005 (squash)"},
		{"sticky error", func(m *Model) { m.setErrorNotice("merge blocked: already_merged") }, "merge blocked: already_merged"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := tableTestModel(2)
			m.width, m.height = 140, 30
			// Stale banner present: stays at top, height still exact.
			m.view.Freshness.Stale = true
			tc.setup(&m)
			lines := strings.Split(m.View(), "\n")
			if len(lines) != 30 {
				t.Fatalf("view lines = %d, want 30:\n%s", len(lines), m.View())
			}
			plain := func(i int) string { return stripANSI([]byte(lines[i])) }
			if !strings.Contains(plain(0), "daemon stale") {
				t.Fatalf("first line = %q, want stale banner at top", plain(0))
			}
			if !strings.Contains(plain(len(lines)-1), "j/k move") {
				t.Fatalf("last line = %q, want footer keys", plain(len(lines)-1))
			}
			if tc.notice != "" {
				if got := plain(len(lines) - 2); !strings.HasPrefix(got, "/ ") {
					t.Fatalf("second-to-last line = %q, want search line above footer", got)
				}
				if got := plain(len(lines) - 3); !strings.Contains(got, tc.notice) {
					t.Fatalf("third-to-last line = %q, want notice %q (above search line)", got, tc.notice)
				}
			}
		})
	}
}

func TestStickyErrorNoticeWarnStyled(t *testing.T) {
	forceRenderer(t, true)
	m := tableTestModel(2)
	m.width, m.height = 140, 30
	m.setErrorNotice("approve failed: boom")
	lines := strings.Split(m.View(), "\n")
	raw := lines[len(lines)-3]
	if !strings.Contains(raw, "\x1b[") {
		t.Fatalf("sticky notice line not styled: %q", raw)
	}
	if got := stripANSI([]byte(raw)); got != "approve failed: boom" {
		t.Fatalf("styled notice plain = %q, want exact text", got)
	}
	// Transient success notice stays plain.
	m.setNotice("approved o/r#6005")
	lines = strings.Split(m.View(), "\n")
	if raw := lines[len(lines)-3]; raw != "approved o/r#6005" {
		t.Fatalf("transient notice line = %q, want plain text", raw)
	}
}

func TestViewSmallHeightWithNoticeNoOverflow(t *testing.T) {
	for h := 1; h <= 8; h++ {
		m := tableTestModel(2)
		m.width, m.height = 140, h
		m.view.Freshness.Stale = true
		m.loadErr = "boom"
		m.setErrorNotice("merge blocked: already_merged")
		lines := strings.Split(m.View(), "\n")
		if len(lines) > h {
			t.Fatalf("h=%d: view lines = %d, want <= %d:\n%s", h, len(lines), h, m.View())
		}
		plain := stripANSI([]byte(m.View()))
		if h >= 3 && !strings.Contains(plain, "already_merged") {
			t.Fatalf("h=%d: sticky notice truncated away:\n%s", h, plain)
		}
		if h == 2 && !strings.Contains(plain, "/ search") {
			t.Fatalf("h=%d: search line truncated away (priority footer>search>notice):\n%s", h, plain)
		}
		if h >= 1 && !strings.Contains(plain, "j/k move") {
			t.Fatalf("h=%d: footer truncated away:\n%s", h, plain)
		}
		if h >= 2 {
			last := stripANSI([]byte(lines[len(lines)-1]))
			if !strings.Contains(last, "j/k move") {
				t.Fatalf("h=%d: last line = %q, want footer", h, last)
			}
			second := stripANSI([]byte(lines[len(lines)-2]))
			if !strings.HasPrefix(second, "/ ") {
				t.Fatalf("h=%d: second-to-last line = %q, want search line", h, second)
			}
			if h >= 3 {
				third := stripANSI([]byte(lines[len(lines)-3]))
				if !strings.Contains(third, "already_merged") {
					t.Fatalf("h=%d: third-to-last line = %q, want sticky notice", h, third)
				}
			}
		}
	}
}

func TestStickyConfigNoticeClearedWhenConfigFixed(t *testing.T) {
	badConfig := strings.Replace(keybindingConfig, "  G:", "  q:", 1)
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, badConfig)
	m := New(svc, st, Options{PollInterval: time.Second, Now: func() time.Time { return baseTime }})
	if !m.noticeError || !strings.HasPrefix(m.notice, "config keybindings invalid:") {
		t.Fatalf("startup notice = %q err=%v, want sticky config error", m.notice, m.noticeError)
	}
	// Fix the config; the next tick reloads it successfully.
	writeFixtureFile(t, st.ConfigPath(), keybindingConfig)
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(st.ConfigPath(), future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	next, _ := m.Update(tickMsg(time.Now()))
	m = next.(Model)
	if m.keybindingsErr != "" {
		t.Fatalf("keybindingsErr = %q after fix, want cleared", m.keybindingsErr)
	}
	if m.notice != "" || m.noticeError {
		t.Fatalf("notice after config fix = %q err=%v, want cleared", m.notice, m.noticeError)
	}
}
