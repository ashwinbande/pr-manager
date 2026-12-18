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

func TestRenderTreeTableFullWindowFillsPaneNoBlanks(t *testing.T) {
	forceRenderer(t, true)
	m := tableTestModel(2)
	// Height 12 => inner 10 (even): 4 rows fill 9 lines + filler rule.
	out := m.renderTreeTable(140, 12)
	lines := strings.Split(out, "\n")
	if len(lines) != 12 {
		t.Fatalf("table lines = %d, want 12:\n%s", len(lines), out)
	}
	for i, l := range lines[1 : len(lines)-1] {
		if strings.TrimSpace(strings.Trim(stripANSI([]byte(l)), "│")) == "" {
			t.Fatalf("interior line %d blank:\n%s", i+1, out)
		}
	}
}

func TestFooterSummaryRightAligned(t *testing.T) {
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
	bar := m.footerStyled(220)
	if w := textWidth(bar); w != 220 {
		t.Fatalf("footer width = %d, want 220: %q", w, bar)
	}
	plain := stripANSI([]byte(bar))
	for _, want := range []string{"2 ready", "1 blocked", "polled 0s ago"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("footer missing %q: %q", want, plain)
		}
	}
	if strings.Contains(plain, "pr-manager — tracked PRs") {
		t.Fatalf("title bar text leaked into footer: %q", plain)
	}
	if !strings.HasSuffix(plain, "polled 0s ago") {
		t.Fatalf("summary not right-aligned: %q", plain)
	}
}

func TestViewFooterPinnedToBottom(t *testing.T) {
	m := tableTestModel(2)
	m.width, m.height = 140, 30
	m.loaded = true
	out := m.View()
	lines := strings.Split(out, "\n")
	if len(lines) != 30 {
		t.Fatalf("view lines = %d, want 30 (footer pinned):\n%s", len(lines), out)
	}
	last := stripANSI([]byte(lines[len(lines)-1]))
	if !strings.Contains(last, "j/k move") {
		t.Fatalf("last line = %q, want footer keys", last)
	}
}

func TestFooterStyledPlainTextUnchanged(t *testing.T) {
	m := Model{}
	got := stripANSI([]byte(m.footerStyled(200)))
	if !strings.HasPrefix(got, m.footerText()) {
		t.Fatalf("styled footer plain = %q, want prefix %q", got, m.footerText())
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

func tableTestModel(cursor int) Model {
	ts := baseTime
	feat := &core.FeatureListEntry{
		Name: "Feat", WorstStatus: "conflict", PRCount: 2,
		StatusCounts: map[string]int{"conflict": 1, "ci_failed": 1},
	}
	repo := &core.RepoListEntry{
		Repo: "o/r", WorstStatus: "conflict", PRCount: 2,
		StatusCounts: map[string]int{"conflict": 1, "ci_failed": 1},
	}
	pr1 := &core.PRListEntry{
		Number: 6004, Title: "A long title for the first PR", Status: "ci_failed",
		CICategory: "failed", SnapshotPresent: true, Stack: 1, StackTotal: 3,
		BlockedBy: 6001, UnresolvedCount: 2, Snoozed: true, SnoozedUntil: &ts,
		SelfReviewedAt: &ts, Reviewers: []string{"carol", "backend-reviewers", "alice"},
	}
	pr2 := &core.PRListEntry{
		Number: 6005, Title: "Second PR", Status: "ready_to_merge",
		CICategory: "green", SnapshotPresent: true, Stack: 2, StackTotal: 3,
	}
	return Model{
		nowFn:     func() time.Time { return baseTime },
		loaded:    true,
		cursor:    cursor,
		collapsed: map[collapseKey]bool{},
		rows: []row{
			{kind: rowFeature, feature: "Feat", featureEntry: feat},
			{kind: rowRepo, feature: "Feat", repo: "o/r", repoEntry: repo},
			{kind: rowPR, feature: "Feat", repo: "o/r", pr: pr1},
			{kind: rowPR, feature: "Feat", repo: "o/r", pr: pr2},
		},
	}
}

func colKeys(cols []tableCol) map[string]bool {
	out := map[string]bool{}
	for _, c := range cols {
		out[c.key] = true
	}
	return out
}

func colTotal(cols []tableCol) int {
	t := 0
	for _, c := range cols {
		t += c.width
	}
	if len(cols) > 1 {
		t += len(cols) - 1
	}
	return t
}

func TestTableColsShrinkTitleHideOrder(t *testing.T) {
	cols := tableCols(136)
	if len(cols) != 8 || colTotal(cols) != 136 {
		t.Fatalf("wide cols = %v total %d, want 8 cols totalling 136", colKeys(cols), colTotal(cols))
	}
	k136 := colKeys(cols)
	if !k136["state"] || !k136["reviewers"] || k136["ci"] || k136["flags"] {
		t.Fatalf("wide cols want state+reviewers, no ci/flags: %v", k136)
	}
	cols = tableCols(76)
	k := colKeys(cols)
	if k["reviewers"] {
		t.Fatalf("76 wide should hide reviewers first, got %v", k)
	}
	if !k["blocked"] || !k["threads"] || !k["stack"] || !k["state"] {
		t.Fatalf("76 wide lost narrow cols: %v", k)
	}
	if colTotal(cols) != 76 {
		t.Fatalf("76 total = %d, want 76 (%v)", colTotal(cols), cols)
	}
	cols = tableCols(62)
	k = colKeys(cols)
	if k["reviewers"] || k["blocked"] || !k["threads"] || !k["stack"] || !k["state"] {
		t.Fatalf("62 wide should hide reviewers+blocked, keep threads, got %v", k)
	}
	if colTotal(cols) != 62 {
		t.Fatalf("62 total = %d, want 62 (%v)", colTotal(cols), cols)
	}
	cols = tableCols(36)
	k = colKeys(cols)
	if len(cols) != 3 || !k["num"] || !k["title"] || !k["status"] {
		t.Fatalf("36 wide cols = %v, want num/title/status only", k)
	}
	if colTotal(cols) > 36 {
		t.Fatalf("36 total = %d > 36", colTotal(cols))
	}
}

func TestStatusBadgeShortLabelsFitStatusColumn(t *testing.T) {
	want := map[string]string{
		"merged":            "MERGED",
		"closed":            "CLOSED",
		"draft":             "DRAFT",
		"conflict":          "CONFLICT",
		"ci_failed":         "CI FAIL",
		"changes_requested": "CHG REQ",
		"ci_pending":        "CI PEND",
		"ready_to_merge":    "READY",
		"approved":          "APPROVED",
		"awaiting_review":   "AWIT REV",
		"pending_team_ask":  "PEND ASK",
		"self_review":       "SELF REV",
		core.StatusUnknown:  "NO SNAP",
	}
	for status, label := range want {
		got := statusBadge(status)
		if got != label {
			t.Errorf("statusBadge(%q) = %q, want %q", status, got, label)
		}
		if len(got) > 8 {
			t.Errorf("statusBadge(%q) = %q exceeds 8 chars", status, got)
		}
	}
	// Ball is still with the owner: pending_team_ask wears the
	// self_review accent directly, not the awaiting_review amber
	// (direct compare so both falling to default grey still fails).
	if badgeColor("pending_team_ask") != accentColor {
		t.Errorf("pending_team_ask colour = %v, want accentColor", badgeColor("pending_team_ask"))
	}
	if badgeColor("pending_team_ask") == badgeColor("awaiting_review") {
		t.Errorf("pending_team_ask colour equals awaiting_review amber, want self_review accent")
	}
	for _, c := range tableCols(160) {
		if c.key == "status" && c.width != 10 {
			t.Errorf("status column width = %d, want 10", c.width)
		}
	}
}

func TestRenderTreeTableFullGridMergedGroup(t *testing.T) {
	forceRenderer(t, true)
	m := tableTestModel(2)
	out := m.renderTreeTable(140, 20)
	lines := strings.Split(out, "\n")
	if len(lines) != 20 {
		t.Fatalf("table lines = %d, want 20:\n%s", len(lines), out)
	}
	for i, l := range lines {
		if w := textWidth(l); w != 140 {
			t.Fatalf("table line %d width = %d, want 140: %q", i, w, stripANSI([]byte(l)))
		}
	}
	plain := stripANSI([]byte(out))
	for _, want := range []string{"╭─ PRs", "TITLE", "STATUS", "STATE", "REVIEWERS", "BLOCKED", "┼", "CI FAIL", "1/3", "#6001", "⚠2", "☾", "✓", "carol"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("table missing %q:\n%s", want, plain)
		}
	}
	var groupLine, prLine string
	for _, l := range lines {
		p := stripANSI([]byte(l))
		if strings.Contains(p, "Feat") {
			groupLine = l
		}
		if strings.Contains(p, "#6004") && strings.Contains(p, "CI FAIL") {
			prLine = l
		}
	}
	if groupLine == "" || prLine == "" {
		t.Fatalf("group or PR line not found:\n%s", plain)
	}
	if n := strings.Count(stripANSI([]byte(groupLine)), "│"); n != 2 {
		t.Fatalf("merged group row │ count = %d, want 2 (edges only): %q", n, stripANSI([]byte(groupLine)))
	}
	if n := strings.Count(stripANSI([]byte(prLine)), "│"); n <= 2 {
		t.Fatalf("PR row │ count = %d, want cell separators too: %q", n, stripANSI([]byte(prLine)))
	}
	if !strings.Contains(groupLine, "48;5;238") {
		t.Fatalf("group row missing grey bg 238: %q", groupLine)
	}
	if !strings.Contains(prLine, "48;5;236") {
		t.Fatalf("selected PR row missing sel bg 236: %q", prLine)
	}
	if !strings.Contains(prLine, "[1;97") {
		t.Fatalf("PR title missing bold bright-white fg (dark): %q", prLine)
	}
	prPlain := stripANSI([]byte(prLine))
	for _, unwanted := range []string{"[", "ci=", "threads", "stack ", "blocked-by", "snoozed", "self-reviewed"} {
		if strings.Contains(prPlain, unwanted) {
			t.Fatalf("PR cell text still contains %q: %q", unwanted, prPlain)
		}
	}
	if !strings.Contains(prLine, "●") {
		t.Fatalf("CI cell missing coloured circle: %q", prPlain)
	}
	if !strings.Contains(prPlain, "backen") || strings.Contains(prPlain, "backend-reviewers") {
		t.Fatalf("reviewer names not capped at 6 letters: %q", prPlain)
	}
	if strings.Contains(prPlain, ",") {
		t.Fatalf("reviewer names still comma-separated: %q", prPlain)
	}
	heading := lines[1]
	if !strings.Contains(heading, "[1;97") {
		t.Fatalf("heading missing bold bright-white fg (dark): %q", heading)
	}
	if !strings.Contains(heading, "38;5;75") {
		t.Fatalf("heading separator missing accent fg 75 (was default white): %q", heading)
	}
	if strings.Contains(stripANSI([]byte(lines[4])), "┼") {
		t.Fatalf("rule under merged group row has ┼ junction (border leak): %q", stripANSI([]byte(lines[4])))
	}
	if !strings.Contains(stripANSI([]byte(lines[8])), "┼") {
		t.Fatalf("rule under PR row missing ┼ junction: %q", stripANSI([]byte(lines[8])))
	}
}

func TestHelpLegendExplainsStateIcons(t *testing.T) {
	joined := strings.Join(helpStaticLines(), "\n")
	for _, want := range []string{"table STATE icons", "☾ snoozed", "✓ self-reviewed", "→ team-asked", "◷ waiting", "? no snapshot", "REVIEWERS column"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("help legend missing %q:\n%s", want, joined)
		}
	}
}

func TestMarqueeWindow(t *testing.T) {
	cases := []struct {
		s             string
		width, offset int
		want          string
	}{
		{"abc", 5, 3, "abc"},
		{"0123456789ABC", 0, 2, ""},
		{"0123456789ABC", 5, 0, "01234"},
		{"0123456789ABC", 5, 4, "45678"},
		{"0123456789ABC", 5, 99, "89ABC"},
	}
	for _, tc := range cases {
		if got := marqueeWindow(tc.s, tc.width, tc.offset); got != tc.want {
			t.Errorf("marqueeWindow(%q,%d,%d) = %q, want %q", tc.s, tc.width, tc.offset, got, tc.want)
		}
	}
}

func TestMarqueeScrollsSelectedRowOnly(t *testing.T) {
	m := tableTestModel(2)
	m.width, m.height = 80, 24
	if over := m.selectedMarqueeOverflow(); over <= 0 {
		t.Fatalf("overflow = %d, want > 0 for long title at 80", over)
	}
	step := func(n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			next, _ := m.Update(marqueeMsg{})
			m = next.(Model)
		}
	}
	step(marqueeDwellTicks)
	if m.marqueeOffset != 0 {
		t.Fatalf("offset after dwell = %d, want 0", m.marqueeOffset)
	}
	step(2)
	if m.marqueeOffset != 2 {
		t.Fatalf("offset after dwell+2 = %d, want 2", m.marqueeOffset)
	}
	plain := stripANSI([]byte(m.renderTreeTable(80, 20)))
	want := marqueeWindow("A long title for the first PR", 12, 2)
	if !strings.Contains(plain, want) {
		t.Fatalf("selected title window %q missing:\n%s", want, plain)
	}
	if strings.Contains(plain, "…") {
		t.Fatalf("selected row still truncated with ellipsis:\n%s", plain)
	}
	// Move to a row with no overflow: chain stops, state resets.
	m.cursor = 3
	next, cmd := m.Update(marqueeMsg{})
	m = next.(Model)
	if cmd != nil {
		t.Fatalf("marquee chain continued on non-overflowing row")
	}
	if m.marqueeOffset != 0 || m.marqueeFor != 0 || m.marqueeRunning {
		t.Fatalf("marquee state not reset: %+v", m)
	}
	// pr1 unselected now: back to ellipsis truncation.
	plain = stripANSI([]byte(m.renderTreeTable(80, 20)))
	if !strings.Contains(plain, "…") {
		t.Fatalf("unselected long title should keep ellipsis:\n%s", plain)
	}
}

func TestMarqueeReviewersOnlyOverflow(t *testing.T) {
	m := tableTestModel(2)
	m.width, m.height = 140, 24
	m.rows[2].pr.Reviewers = []string{"alice1", "bob222", "carol3", "dave44", "erin55"}
	// Joined capped text is 5*6+4 = 34 cols vs 20-wide column.
	if over := m.selectedMarqueeOverflow(); over != 14 {
		t.Fatalf("overflow = %d, want 14 (reviewers only)", over)
	}
}

func TestTableEnsureVisibleUsesHalfRows(t *testing.T) {
	m := tableTestModel(25)
	m.rows = m.rows[:2]
	for i := 0; i < 28; i++ {
		pr := &core.PRListEntry{Number: 7000 + i, Title: "t", Status: "draft", CICategory: "none", SnapshotPresent: true}
		m.rows = append(m.rows, row{kind: rowPR, pr: pr})
	}
	m.height = 22 // body 20 (footer+search reserved) -> table rows (20-3)/2 = 8
	m.ensureVisible()
	if m.offset != 18 {
		t.Fatalf("offset = %d, want 18 (cursor 25 in 8 visible rows)", m.offset)
	}
}

func TestDetailViewKeepsTableInTreePane(t *testing.T) {
	forceRenderer(t, true)
	m := tableTestModel(2)
	m.detailOpen = true
	out := m.renderBody(120, 33)
	plain := stripANSI([]byte(out))
	for _, want := range []string{"╭─ tree", "╭─ detail", "TITLE", "STATUS", "#6004"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("detail view missing %q:\n%s", want, plain)
		}
	}
	for i, l := range strings.Split(out, "\n") {
		if w := textWidth(l); w != 120 {
			t.Fatalf("detail line %d width = %d, want 120", i, w)
		}
	}
}

func TestDiffBodySideBySideBorderedAndColoured(t *testing.T) {
	forceRenderer(t, true)
	m := tableTestModel(2)
	m.width, m.height = 120, 35
	m.diffOpen = true
	m.diffURL = "https://github.com/o/r/pull/6004"
	m.diffResult = core.DiffResult{Patch: "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1,2 +1,2 @@\n-old line\n+new line\n context\n", Additions: 1, Deletions: 1, Files: 1}
	m.resizeDiff()
	m.diffVP.SetContent(m.diffResult.Patch)
	if m.diffVP.Width != 49 || m.diffVP.Height != 31 {
		t.Fatalf("diff viewport = %dx%d, want 49x31 (pane inner)", m.diffVP.Width, m.diffVP.Height)
	}
	out := m.renderBody(120, m.bodyHeight())
	plain := stripANSI([]byte(out))
	for _, want := range []string{"╭─ tree", "╭─ diff", "TITLE", "+new line", "-old line"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("diff view missing %q:\n%s", want, plain)
		}
	}
	for i, l := range strings.Split(out, "\n") {
		if w := textWidth(l); w != 120 {
			t.Fatalf("diff line %d width = %d, want 120", i, w)
		}
	}
	findLine := func(needle string) string {
		for _, l := range strings.Split(out, "\n") {
			if strings.Contains(stripANSI([]byte(l)), needle) {
				return l
			}
		}
		t.Fatalf("line %q not found:\n%s", needle, plain)
		return ""
	}
	addLine, delLine := findLine("+new line"), findLine("-old line")
	bgOf := func(l string) string {
		i := strings.Index(l, "48;5;")
		if i < 0 || i+8 > len(l) {
			return ""
		}
		return l[i : i+8]
	}
	if bgOf(addLine) == "" {
		t.Fatalf("added line missing tint bg: %q", addLine)
	}
	if bgOf(delLine) == "" || bgOf(delLine) == bgOf(addLine) {
		t.Fatalf("deleted line missing distinct tint bg: %q", delLine)
	}
	if l := findLine("@@"); !strings.Contains(l, "48;5;234") {
		t.Fatalf("hunk line missing header tint bg 234: %q", l)
	}
}

func TestDiffBodyStackedNarrow(t *testing.T) {
	forceRenderer(t, true)
	m := tableTestModel(2)
	m.width, m.height = 80, 30
	m.diffOpen = true
	m.diffURL = "https://github.com/o/r/pull/6004"
	m.diffResult = core.DiffResult{Patch: "+new line\n", Additions: 1, Files: 1}
	m.resizeDiff()
	bodyH := m.bodyHeight()
	out := m.renderBody(80, bodyH)
	plain := stripANSI([]byte(out))
	for _, want := range []string{"╭─ tree", "╭─ diff", "TITLE"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("stacked diff missing %q:\n%s", want, plain)
		}
	}
	lines := strings.Split(out, "\n")
	if len(lines) != bodyH {
		t.Fatalf("stacked diff lines = %d, want %d", len(lines), bodyH)
	}
	for i, l := range lines {
		if w := textWidth(l); w != 80 {
			t.Fatalf("stacked diff line %d width = %d, want 80", i, w)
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
