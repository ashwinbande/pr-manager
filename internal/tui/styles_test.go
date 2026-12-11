package tui

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"pr-manager/internal/core"
)

func forceRenderer(t *testing.T, dark bool) {
	t.Helper()
	prev := lipgloss.DefaultRenderer()
	r := lipgloss.NewRenderer(io.Discard)
	r.SetColorProfile(termenv.ANSI256)
	r.SetHasDarkBackground(dark)
	lipgloss.SetDefaultRenderer(r)
	t.Cleanup(func() { lipgloss.SetDefaultRenderer(prev) })
}

func TestAdaptiveBadgeColourLightDark(t *testing.T) {
	forceRenderer(t, false)
	if got := badgeStyle("ci_pending").Render("x"); !strings.Contains(got, "38;5;130") {
		t.Fatalf("light ci_pending = %q, want ANSI256 130", got)
	}
	forceRenderer(t, true)
	if got := badgeStyle("ci_pending").Render("x"); !strings.Contains(got, "38;5;228") {
		t.Fatalf("dark ci_pending = %q, want ANSI256 228", got)
	}
}

func TestSelectedSegmentUsesBackgroundNotReverse(t *testing.T) {
	forceRenderer(t, true)
	got := badgeStyleFor("ready_to_merge", true).Render("[READY]")
	if strings.Contains(got, "\x1b[7") || strings.Contains(got, ";7m") {
		t.Fatalf("selected badge uses reverse video: %q", got)
	}
	if !strings.Contains(got, "48;5;236") {
		t.Fatalf("selected badge missing selection bg 236: %q", got)
	}
	if !strings.Contains(got, "38;5;42") {
		t.Fatalf("selected badge lost fg colour 42: %q", got)
	}
	if got := renderPlain(true, "x"); !strings.Contains(got, "48;5;236") {
		t.Fatalf("selected plain missing bg: %q", got)
	}
}

func TestCIColourByCategory(t *testing.T) {
	forceRenderer(t, true)
	if got := ciStyleFor("green", false).Render("ci=green"); !strings.Contains(got, "38;5;42") {
		t.Fatalf("ci green = %q, want 42", got)
	}
	if got := ciStyleFor("failed", false).Render("ci=failed"); !strings.Contains(got, "38;5;203") {
		t.Fatalf("ci failed = %q, want 203", got)
	}
	if got := ciStyleFor("ci_pending", false).Render("ci=ci_pending"); !strings.Contains(got, "38;5;228") {
		t.Fatalf("ci pending = %q, want 228", got)
	}
}

func TestPRLineWideColumnsAlignCI(t *testing.T) {
	mk := func(title, status, ci string) string {
		pr := &core.PRListEntry{
			Number: 7002, Title: title, Status: status, CICategory: ci,
			SnapshotPresent: true, Stack: 1, StackTotal: 3,
		}
		return Model{}.prLine(row{kind: rowPR, pr: pr}, 140, baseTime, false)
	}
	a := mk("short", "ready_to_merge", "green")
	b := mk("a much longer title than the other row", "ci_failed", "failed")
	ia, ib := strings.Index(a, "ci="), strings.Index(b, "ci=")
	if ia < 0 || ib < 0 {
		t.Fatalf("ci= missing: a=%q b=%q", a, b)
	}
	if ia != ib {
		t.Fatalf("ci column misaligned: a@%d %q, b@%d %q", ia, a, ib, b)
	}
	if !strings.Contains(a, "[READY]") || !strings.Contains(b, "[CI FAIL]") {
		t.Fatalf("badge text lost: a=%q b=%q", a, b)
	}
}

func TestHeaderBarSummaryRightAligned(t *testing.T) {
	ts := baseTime
	m := Model{
		nowFn: func() time.Time { return baseTime },
		view: core.PRListView{
			Features: []core.FeatureListEntry{{
				Name:         "f",
				StatusCounts: map[string]int{"ready_to_merge": 2},
				Repos: []core.RepoListEntry{{
					Repo: "o/r",
					PRs:  []core.PRListEntry{{StackBlocked: true}},
				}},
			}},
			Freshness: core.Freshness{GeneratedAt: &ts},
		},
	}
	bar := m.headerBar(80)
	if w := textWidth(bar); w != 80 {
		t.Fatalf("header width = %d, want 80: %q", w, bar)
	}
	plain := stripANSI([]byte(bar))
	for _, want := range []string{"pr-manager", "2 ready", "1 blocked", "polled 0s ago"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("header missing %q: %q", want, plain)
		}
	}
	if !strings.HasSuffix(plain, "polled 0s ago") {
		t.Fatalf("summary not right-aligned: %q", plain)
	}
}

func TestFooterStyledPlainTextUnchanged(t *testing.T) {
	m := Model{}
	if got := stripANSI([]byte(m.footerStyled(200))); got != m.footerText() {
		t.Fatalf("styled footer plain = %q, want %q", got, m.footerText())
	}
}

func TestBorderedPaneDimsAndTitle(t *testing.T) {
	out := borderedPane("tree", "one\ntwo", 20, 5)
	lines := strings.Split(out, "\n")
	if len(lines) != 5 {
		t.Fatalf("pane lines = %d, want 5:\n%s", len(lines), out)
	}
	for i, l := range lines {
		if w := textWidth(l); w != 20 {
			t.Fatalf("pane line %d width = %d, want 20: %q", i, w, l)
		}
	}
	plain := stripANSI([]byte(out))
	if !strings.Contains(plain, "╭─ tree ") || !strings.HasSuffix(plain, "╯") {
		t.Fatalf("pane title/border wrong:\n%s", plain)
	}
	if !strings.Contains(plain, "│ one") {
		t.Fatalf("pane content misplaced:\n%s", plain)
	}
	joined := joinSideBySide(borderedPane("tree", "a", 10, 3), borderedPane("detail", "b", 12, 3))
	for i, l := range strings.Split(joined, "\n") {
		if w := textWidth(l); w != 23 {
			t.Fatalf("joined line %d width = %d, want 23: %q", i, w, l)
		}
	}
}

func TestOverlayBoxedAndTinyFallback(t *testing.T) {
	m := Model{overlay: overlayConfirm, confirmKind: "untrack", confirmURL: "https://github.com/o/r/pull/1"}
	out := m.renderOverlay(80, 20)
	if !strings.Contains(out, "╭") {
		t.Fatalf("boxed overlay missing rounded border:\n%s", out)
	}
	lines := strings.Split(out, "\n")
	if len(lines) != 20 {
		t.Fatalf("boxed overlay lines = %d, want 20", len(lines))
	}
	for i, l := range lines {
		if w := textWidth(l); w > 80 {
			t.Fatalf("boxed overlay line %d width %d > 80", i, w)
		}
	}
	if !strings.Contains(stripANSI([]byte(out)), "untrack") {
		t.Fatalf("boxed overlay lost content:\n%s", out)
	}
	tiny := m.renderOverlay(30, 10)
	if strings.Contains(tiny, "╭") {
		t.Fatalf("tiny overlay should fall back to plain:\n%s", tiny)
	}
	if n := len(strings.Split(tiny, "\n")); n != 10 {
		t.Fatalf("tiny overlay lines = %d, want 10", n)
	}
}
