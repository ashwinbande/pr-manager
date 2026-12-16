package tui

import (
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"pr-manager/internal/config"
	"pr-manager/internal/core"
	"pr-manager/internal/store"
)

func searchTestModel() Model {
	mkPR := func(num int, title, repo, feat string, snap bool, revs []string) core.PRListEntry {
		return core.PRListEntry{
			Number: num, Title: title, Status: "draft", CICategory: "none",
			SnapshotPresent: snap, Repo: repo, Feature: feat,
			URL:       "https://github.com/" + repo + "/pull/" + itoa(num),
			Reviewers: revs,
		}
	}
	featA := core.FeatureListEntry{Name: "FeatA", PRCount: 2, MergedCount: 0,
		StatusCounts: map[string]int{"draft": 2}, WorstStatus: "draft",
		Repos: []core.RepoListEntry{{Repo: "o/alpha", PRCount: 2, MergedCount: 0,
			StatusCounts: map[string]int{"draft": 2}, WorstStatus: "draft",
			PRs: []core.PRListEntry{
				mkPR(111, "Fix login bug", "o/alpha", "FeatA", true, []string{"alice", "backend-team"}),
				mkPR(222, "Add search box", "o/alpha", "FeatA", true, []string{"bob"}),
			}}}}
	featB := core.FeatureListEntry{Name: "FeatB", PRCount: 2, MergedCount: 1,
		StatusCounts: map[string]int{"draft": 2}, WorstStatus: "draft",
		Repos: []core.RepoListEntry{{Repo: "o/beta", PRCount: 2, MergedCount: 1,
			StatusCounts: map[string]int{"draft": 2}, WorstStatus: "draft",
			PRs: []core.PRListEntry{
				mkPR(333, "ghosttitle", "o/beta", "FeatB", false, nil),
				mkPR(444, "Login page redesign", "o/beta", "FeatB", true, []string{"carol"}),
			}}}}
	m := Model{
		nowFn:     func() time.Time { return baseTime },
		loaded:    true,
		width:     140,
		height:    30,
		collapsed: map[collapseKey]bool{},
		ui:        &store.UI{},
		view:      core.PRListView{Features: []core.FeatureListEntry{featA, featB}},
	}
	m.rebuildRows()
	m.cursor = 2 // PR #111
	return m
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	if neg {
		b = append([]byte{'-'}, b...)
	}
	return string(b)
}

func updKey(m Model, msg tea.KeyMsg) Model {
	next, _ := m.Update(msg)
	return next.(Model)
}

func typeRunes(m Model, s string) Model {
	for _, r := range s {
		m = updKey(m, runeKeyMsg(r))
	}
	return m
}

func plainView(m Model) string { return stripANSI([]byte(m.View())) }

func TestSearchFocusTypingLiveFilter(t *testing.T) {
	m := searchTestModel()
	m = updKey(m, runeKeyMsg('/'))
	if !m.searchMainFocus {
		t.Fatal("/ did not focus main search")
	}
	m = typeRunes(m, "login")
	if m.searchMain != "login" || !m.searchMainFocus {
		t.Fatalf("query=%q focus=%v, want login/true", m.searchMain, m.searchMainFocus)
	}
	// j/k/q type as text while focused (not move / quit-confirm).
	m = typeRunes(m, "jkq")
	if m.searchMain != "loginjkq" {
		t.Fatalf("query=%q, want loginjkq (printable keys type)", m.searchMain)
	}
	// Backspace removes one rune per press.
	m = updKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	m = updKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	m = updKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	if m.searchMain != "login" {
		t.Fatalf("after backspaces query=%q, want login", m.searchMain)
	}
	// Live filter: #111 and #444 (both "login" titles).
	if pr := m.selectedPR(); pr == nil || pr.Number != 111 {
		t.Fatalf("selected=%+v, want #111", m.selectedRow())
	}
	if len(m.rows) != 6 {
		t.Fatalf("filtered rows=%d, want 6 (2 ancestors + 2 PRs)", len(m.rows))
	}
	// Arrows / PgDn ignored while focused.
	before := m.cursor
	m = updKey(m, tea.KeyMsg{Type: tea.KeyDown})
	m = updKey(m, tea.KeyMsg{Type: tea.KeyPgDown})
	m = updKey(m, tea.KeyMsg{Type: tea.KeyLeft})
	if m.cursor != before || m.searchMain != "login" {
		t.Fatalf("arrows while focused moved cursor/query: cursor %d->%d query=%q", before, m.cursor, m.searchMain)
	}
	// Enter unfocuses only, filter stays.
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.searchMainFocus || m.searchMain != "login" || len(m.rows) != 6 {
		t.Fatalf("enter: focus=%v query=%q rows=%d, want off/login/6", m.searchMainFocus, m.searchMain, len(m.rows))
	}
	// Esc path: refocus, esc unfocuses, filter stays.
	m = typeRunes(updKey(m, runeKeyMsg('/')), "x")
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEscape})
	if m.searchMainFocus || m.searchMain != "loginx" {
		t.Fatalf("esc: focus=%v query=%q, want off/loginx", m.searchMainFocus, m.searchMain)
	}
}

func TestSearchCtrlCQuitsWhileFocused(t *testing.T) {
	m := searchTestModel()
	m = typeRunes(updKey(m, runeKeyMsg('/')), "a")
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	if cmd == nil {
		t.Fatal("ctrl+c while focused returned no cmd")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("ctrl+c while focused did not quit")
	}
}

func TestSearchMatchSemantics(t *testing.T) {
	m := searchTestModel()
	pr := func(num int) *core.PRListEntry {
		for i := range m.view.Features {
			for j := range m.view.Features[i].Repos {
				for k := range m.view.Features[i].Repos[j].PRs {
					p := &m.view.Features[i].Repos[j].PRs[k]
					if p.Number == num {
						return p
					}
				}
			}
		}
		return nil
	}
	cases := []struct {
		query string
		num   int
		want  bool
	}{
		{"LOGIN", 111, true},            // case-insensitive title
		{"111", 111, true},              // number
		{"o/alpha/pull/111", 111, true}, // URL
		{"alpha", 222, true},            // repo via URL
		{"alice", 111, true},            // reviewer
		{"backend-team", 111, true},     // full reviewer slug
		{"login alice", 111, true},      // AND across fields
		{"login bob", 111, false},       // AND fails
		{"login bob", 222, false},
		{"snapshot", 333, false},   // placeholder never matches
		{"ghosttitle", 333, false}, // snapshot-less title ignored
		{"333", 333, true},         // snapshot-less by number
		{"beta", 333, true},        // snapshot-less by URL
	}
	for _, tc := range cases {
		if got := prMatchesTokens(pr(tc.num), searchTokens(tc.query)); got != tc.want {
			t.Errorf("match %q on #%d = %v, want %v", tc.query, tc.num, got, tc.want)
		}
	}
	if toks := searchTokens("  \t "); len(toks) != 0 {
		t.Fatalf("whitespace tokens=%v, want none", toks)
	}
}

func TestSearchSnapshotlessAndZeroMatchState(t *testing.T) {
	m := searchTestModel()
	m = typeRunes(updKey(m, runeKeyMsg('/')), "snapshot")
	if len(m.rows) != 0 || m.cursor != -1 {
		t.Fatalf("rows=%d cursor=%d, want 0/-1 (no-selection)", len(m.rows), m.cursor)
	}
	v := plainView(m)
	if !strings.Contains(v, "(no PRs match \"snapshot\")") {
		t.Fatalf("zero-match text missing:\n%s", v)
	}
	if strings.Contains(v, "(no PRs tracked)") {
		t.Fatal("zero-match must not render (no PRs tracked)")
	}
	// PR-scoped key on no-selection: existing notice.
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEscape})
	m = updKey(m, runeKeyMsg('o'))
	if !strings.Contains(m.notice, "select a PR first") {
		t.Fatalf("notice=%q, want select a PR first", m.notice)
	}
}

func TestSearchTreeForceExpandAndCollapseIgnored(t *testing.T) {
	m := searchTestModel()
	m.collapsed[collapseKey{feature: "FeatA"}] = true
	m.collapsed[collapseKey{feature: "FeatA", repo: "o/alpha", repoLevel: true}] = true
	m.rebuildRows()
	m.cursor = 0
	savedCollapsed := map[collapseKey]bool{}
	for k, v := range m.collapsed {
		savedCollapsed[k] = v
	}
	m = typeRunes(updKey(m, runeKeyMsg('/')), "111")
	// Force-expanded despite stored collapse.
	v := plainView(m)
	if !strings.Contains(v, "#111") || !strings.Contains(v, "FeatA") {
		t.Fatalf("filtered tree missing match/ancestor:\n%s", v)
	}
	if !strings.Contains(v, "▾") {
		t.Fatal("ancestor arrow must render expanded under filter")
	}
	// Rollup counts stay full (0/2 merged on FeatA).
	if !strings.Contains(v, "0/2 merged") {
		t.Fatalf("ancestor rollup changed:\n%s", v)
	}
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEscape})
	// Collapse toggles ignored under filter.
	m = updKey(m, runeKeyMsg('k')) // to repo row
	if r := m.selectedRow(); r == nil || r.kind != rowRepo {
		t.Fatalf("setup: selected=%+v, want repo row", r)
	}
	for _, k := range []rune{'h', 'l'} {
		m = updKey(m, runeKeyMsg(k))
	}
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.collapsed) != len(savedCollapsed) {
		t.Fatalf("collapse map mutated under filter: %v vs %v", m.collapsed, savedCollapsed)
	}
	for k, v := range savedCollapsed {
		if m.collapsed[k] != v {
			t.Fatalf("collapse map mutated under filter at %v", k)
		}
	}
	// Clear via (x) path (clearMainSearch): pre-filter collapse restored.
	m.clearMainSearch()
	v = plainView(m)
	if strings.Contains(v, "#111") {
		t.Fatalf("cleared filter still hides collapsed PRs:\n%s", v)
	}
	if r := m.selectedRow(); r == nil || r.kind != rowFeature {
		t.Fatalf("after clear selected=%+v, want feature row restored", r)
	}
}

func TestSearchCursorRules(t *testing.T) {
	m := searchTestModel()
	// Select #444, filter "login" (still matches) -> stays on #444.
	m.cursor = 5 // FeatB repo? rows: F,R,111,222,F,R,333,444 -> 7
	m.cursor = 7
	if pr := m.selectedPR(); pr == nil || pr.Number != 444 {
		t.Fatalf("setup selected=%+v, want #444", m.selectedRow())
	}
	m = typeRunes(updKey(m, runeKeyMsg('/')), "login")
	if pr := m.selectedPR(); pr == nil || pr.Number != 444 {
		t.Fatalf("surviving PR cursor=%+v, want stay on #444", m.selectedRow())
	}
	// Narrow to alice -> cursor moves to first PR match #111.
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEscape})
	// backspace-free path: clear then retype via direct query set + apply
	m.searchMain = ""
	m.applyMainFilter(rowIdentity{}, false, 0)
	m.cursor = 7
	m = typeRunes(updKey(m, runeKeyMsg('/')), "alice")
	if pr := m.selectedPR(); pr == nil || pr.Number != 111 {
		t.Fatalf("non-surviving cursor=%+v, want first match #111", m.selectedRow())
	}
	if kind := m.selectedRow().kind; kind != rowPR {
		t.Fatalf("cursor kind=%v, must never be ancestor under filter", kind)
	}
	// Ancestor cursor: clear, put cursor on FeatB feature row, type "444".
	m.searchMain = ""
	m.applyMainFilter(rowIdentity{}, false, 0)
	m.cursor = 4 // FeatB feature row
	m = typeRunes(updKey(m, runeKeyMsg('/')), "444")
	if pr := m.selectedPR(); pr == nil || pr.Number != 444 {
		t.Fatalf("ancestor-cursor filter=%+v, want first PR under FeatB #444", m.selectedRow())
	}
}

func TestSearchMouseBoxClearAndClickOut(t *testing.T) {
	m := searchTestModel()
	y := m.searchLineY()
	// Click box focuses.
	next, _ := sendMouse(m, 3, y, tea.MouseButtonLeft, tea.MouseActionPress)
	m = next
	if !m.searchMainFocus {
		t.Fatal("click on search box did not focus")
	}
	m = typeRunes(m, "login")
	cs, _ := m.searchClearSpanAt(m.effectiveWidth())
	if cs < 0 {
		t.Fatal("no (x) span with active query")
	}
	// Wheel never unfocuses.
	next, _ = sendMouse(m, 10, 7, tea.MouseButtonWheelDown, tea.MouseActionPress)
	if !next.searchMainFocus {
		t.Fatal("wheel unfocused search")
	}
	m = next
	// Click (x) clears + unfocuses.
	next, _ = sendMouse(m, cs, y, tea.MouseButtonLeft, tea.MouseActionPress)
	m = next
	if m.searchMain != "" || m.searchMainFocus {
		t.Fatalf("(x) click: query=%q focus=%v, want cleared/off", m.searchMain, m.searchMainFocus)
	}
	if len(m.rows) != 8 {
		t.Fatalf("after clear rows=%d, want 8", len(m.rows))
	}
	// Click-out unfocuses then runs normal action (tree row click opens detail).
	m = typeRunes(updKey(m, runeKeyMsg('/')), "login")
	next, _ = sendMouse(m, 10, 7, tea.MouseButtonLeft, tea.MouseActionPress)
	if next.searchMainFocus {
		t.Fatal("click-out did not unfocus")
	}
	if !next.detailOpen {
		t.Fatal("click-out should then run tree click (open detail)")
	}
}

func TestSearchCountsAndLongQuery(t *testing.T) {
	m := searchTestModel()
	m = typeRunes(updKey(m, runeKeyMsg('/')), "login")
	line, cs, ce := m.searchLineParts(140)
	if !strings.Contains(line, "matches 2 of 4 PRs") {
		t.Fatalf("counts=%q, want matches 2 of 4 PRs", line)
	}
	if cs < 0 || !strings.HasSuffix(line, "(x)") || ce != textWidth(line) {
		t.Fatalf("clear span=%d..%d line=%q", cs, ce, line)
	}
	// Whitespace-only: no counts, no (x), no filter.
	m.searchMain = "   "
	m.rebuildRows()
	line, cs, _ = m.searchLineParts(140)
	if cs >= 0 || strings.Contains(line, "matches") || strings.Contains(line, "(x)") {
		t.Fatalf("whitespace line=%q clear=%d, want neither", line, cs)
	}
	if len(m.rows) != 8 {
		t.Fatalf("whitespace rows=%d, want unfiltered 8", len(m.rows))
	}
	// Long query at narrow width: counts drop, tail + cursor + (x) stay.
	m.searchMain = strings.Repeat("x", 60) + "tail"
	m.searchMainFocus = true
	line, _, _ = m.searchLineParts(24)
	if textWidth(line) > 24 {
		t.Fatalf("narrow line width=%d >24: %q", textWidth(line), line)
	}
	if !strings.Contains(line, "tail") || !strings.HasSuffix(line, "(x)") || !strings.Contains(line, "▌") {
		t.Fatalf("narrow line=%q, want tail+cursor+(x)", line)
	}
	if strings.Contains(line, "matches") {
		t.Fatalf("narrow line must drop counts first: %q", line)
	}
}

func TestSearchHighlight(t *testing.T) {
	forceRenderer(t, true)
	s := "Fix LOGIN bug login"
	out := renderHighlighted(s, []string{"login", "log"}, lipgloss.NewStyle())
	if stripANSI([]byte(out)) != s {
		t.Fatalf("stripped highlight=%q, want %q", stripANSI([]byte(out)), s)
	}
	if !strings.Contains(out, "\x1b[4;") && !strings.Contains(out, "\x1b[4m") {
		t.Fatalf("highlight underline missing: %q", out)
	}
	// Placeholder never highlighted: snapshot-less title cell.
	m := searchTestModel()
	// find #333 row via filtered rebuild on number token
	m = typeRunes(updKey(m, runeKeyMsg('/')), "333")
	for _, r := range m.rows {
		if r.kind == rowPR && r.pr.Number == 333 {
			cols := tableCols(m.treeContentWidth())
			line := m.prTableLine(r, cols, m.now(), false)
			// token "snapshot" would hit placeholder; use it directly:
			_ = line
			m2 := searchTestModel()
			m2.searchMain = "snapshot"
			cols2 := tableCols(m2.treeContentWidth())
			line2 := m2.prTableLine(r, cols2, m2.now(), false)
			if strings.Contains(line2, "\x1b[4;") || strings.Contains(line2, "\x1b[4m") {
				t.Fatalf("placeholder (no snapshot) highlighted: %q", line2)
			}
			if stripANSI([]byte(line2)) == "" || !strings.Contains(stripANSI([]byte(line2)), "(no snapshot)") {
				t.Fatalf("placeholder missing: %q", stripANSI([]byte(line2)))
			}
		}
	}
}

func notifSearchModel() Model {
	ts := func(h int) time.Time { return time.Date(2026, 12, 12, h, 0, 0, 0, time.UTC) }
	return Model{
		overlay: overlayNotifications, width: 140, height: 30, notifDays: 3,
		nowFn: func() time.Time { return baseTime },
		notifEntries: []core.Notification{
			{Timestamp: ts(10), Title: "Login failed", Body: "see logs", PRURL: "https://github.com/o/r/pull/111", Feature: "F"},
			{Timestamp: ts(11), Title: "Other", Body: "login body here", PRURL: "https://github.com/o/r/pull/222", Feature: "F"},
			{Timestamp: ts(12), Title: "Third", Body: "zzz", PRURL: "https://github.com/o/r/pull/333", Feature: "G"},
			{Timestamp: ts(13), Title: "Hello", Body: "zzz", PRURL: "bogus/999", Feature: "G"},
		},
	}
}

func TestSearchNotificationsMatchAndFocusKeys(t *testing.T) {
	m := notifSearchModel()
	m = updKey(m, runeKeyMsg('/'))
	if !m.searchNotifFocus {
		t.Fatal("/ did not focus notifications search")
	}
	m = typeRunes(m, "login")
	if got := m.notifFilteredEntries(); len(got) != 2 {
		t.Fatalf("filtered=%d, want 2 (title+body)", len(got))
	}
	// q types while focused (does not close pane).
	m = typeRunes(m, "q")
	if m.searchNotif != "loginq" || m.overlay != overlayNotifications {
		t.Fatalf("focused q: query=%q overlay=%v, want loginq/notif", m.searchNotif, m.overlay)
	}
	m = updKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	// Enter while focused: unfocus only, pane stays, no open.
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m.searchNotifFocus || m.overlay != overlayNotifications {
		t.Fatalf("focused enter: focus=%v overlay=%v, want off/notif", m.searchNotifFocus, m.overlay)
	}
	// Esc while focused: unfocus only.
	m = typeRunes(updKey(m, runeKeyMsg('/')), "x")
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEscape})
	if m.searchNotifFocus || m.overlay != overlayNotifications {
		t.Fatalf("focused esc: focus=%v overlay=%v, want off/notif", m.searchNotifFocus, m.overlay)
	}
	// Number matching + strict parse fallback (direct).
	if !notifMatchesTokens(m.notifEntries[2], searchTokens("333")) {
		t.Fatal("PR number 333 should match via strict parse")
	}
	if notifMatchesTokens(m.notifEntries[3], searchTokens("999")) {
		t.Fatal("999 must not match: PRURL fails strict parse")
	}
	if !notifMatchesTokens(m.notifEntries[3], searchTokens("hello")) {
		t.Fatal("text must still match when PRURL unparseable")
	}
	// Counts have no PRs suffix.
	m.searchNotif = "login"
	line, _, _ := m.searchLineParts(140)
	if !strings.Contains(line, "matches 2 of 4") || strings.Contains(line, "PRs") {
		t.Fatalf("notif counts line=%q, want matches 2 of 4 (no PRs)", line)
	}
}

func TestSearchNotificationsEnterAndZeroStates(t *testing.T) {
	m := notifSearchModel()
	// Zero matches text.
	m.searchNotif = "nomatch"
	m.applyNotifFilter(notifIdentity{}, false)
	if m.notifCursor != -1 {
		t.Fatalf("cursor=%d, want -1 on zero matches", m.notifCursor)
	}
	joined := strings.Join(m.notificationsLines(80, 24), "\n")
	if !strings.Contains(joined, "(no notifications match \"nomatch\")") {
		t.Fatalf("zero-match notif text missing: %q", joined)
	}
	// Enter with no selection: no-op.
	before := m.notice
	m2 := updKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if m2.notice != before || m2.overlay != overlayNotifications {
		t.Fatalf("enter/no-selection: notice=%q overlay=%v, want no-op", m2.notice, m2.overlay)
	}
	// Empty PRURL selection: existing notice.
	m = notifSearchModel()
	m.notifEntries = []core.Notification{{Timestamp: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC), Title: "Solo", Body: "b"}}
	m.notifCursor = 0
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEnter})
	if !strings.Contains(m.notice, "no PR to open for this notification") {
		t.Fatalf("notice=%q, want no PR to open", m.notice)
	}
	// Zero loaded entries: existing text even with a query.
	m = notifSearchModel()
	m.notifEntries = nil
	m.searchNotif = "x"
	joined = strings.Join(m.notificationsLines(80, 24), "\n")
	if !strings.Contains(joined, "(no notifications in the last 3 days)") {
		t.Fatalf("zero-loaded text missing: %q", joined)
	}
}

func TestSearchSeparateStickyQueries(t *testing.T) {
	m := notifSearchModel()
	m.searchMain = "mainq"
	m.searchNotif = "Third"
	m.applyNotifFilter(notifIdentity{}, false)
	if len(m.notifFilteredEntries()) != 1 {
		t.Fatal("setup: Third filter should give 1")
	}
	// Close retains notif query, does not touch main query.
	m.closeOverlay()
	if m.searchNotif != "Third" || m.searchMain != "mainq" {
		t.Fatalf("after close notif=%q main=%q, want Third/mainq", m.searchNotif, m.searchMain)
	}
	if m.searchNotifFocus {
		t.Fatal("close must turn notif focus off")
	}
	// Reopen: query applied, cursor by identity (the Third entry).
	m.overlay = overlayNotifications
	m.notifEntries = notifSearchModel().notifEntries
	m.restoreNotifSelectionOnOpen()
	filtered := m.notifFilteredEntries()
	if m.notifCursor != 0 || filtered[m.notifCursor].Title != "Third" {
		t.Fatalf("reopen cursor=%d entry=%+v, want Third", m.notifCursor, filtered)
	}
	// Duplicate identity occurrence preserved.
	dup := core.Notification{Timestamp: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC), Title: "Dup", Body: "same", PRURL: "https://github.com/o/r/pull/5"}
	m2 := notifSearchModel()
	m2.notifEntries = []core.Notification{dup, dup, {Timestamp: dup.Timestamp, Title: "Other"}}
	m2.notifCursor = 1
	id, ok := m2.currentNotifIdentity()
	if !ok || id.occ != 1 {
		t.Fatalf("identity=%+v ok=%v, want occ 1", id, ok)
	}
	m2.searchNotif = "dup"
	m2.applyNotifFilter(id, true)
	if m2.notifCursor != 1 {
		t.Fatalf("dup cursor=%d, want 1 (second occurrence)", m2.notifCursor)
	}
}

func TestSearchLayoutAndResize(t *testing.T) {
	m := searchTestModel()
	m.setNotice("hello notice")
	lines := strings.Split(plainView(m), "\n")
	last := lines[len(lines)-1]
	second := lines[len(lines)-2]
	third := lines[len(lines)-3]
	if !strings.Contains(last, "j/k move") {
		t.Fatalf("last=%q, want footer", last)
	}
	if !strings.HasPrefix(second, "/ ") {
		t.Fatalf("second=%q, want search line above footer", second)
	}
	if !strings.Contains(third, "hello notice") {
		t.Fatalf("third=%q, want notice above search", third)
	}
	// Tiny height 3: footer + search survive, notice drops.
	m.height = 3
	v := plainView(m)
	lines = strings.Split(v, "\n")
	if len(lines) > 3 {
		t.Fatalf("h=3 lines=%d:\n%s", len(lines), v)
	}
	if !strings.Contains(lines[len(lines)-1], "j/k move") || !strings.HasPrefix(lines[len(lines)-2], "/ ") {
		t.Fatalf("h=3 tail=%q / %q, want search above footer", lines[len(lines)-2], lines[len(lines)-1])
	}
	// Resize while focused keeps query+focus.
	m = searchTestModel()
	m = typeRunes(updKey(m, runeKeyMsg('/')), "login")
	{
		next, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 20})
		m = next.(Model)
	}
	if m.searchMain != "login" || !m.searchMainFocus {
		t.Fatalf("resize: query=%q focus=%v, want kept", m.searchMain, m.searchMainFocus)
	}
	// Notifications pane: search line above footer too.
	nm := notifSearchModel()
	nm.width, nm.height = 140, 30
	nlines := strings.Split(plainView(nm), "\n")
	if !strings.HasPrefix(nlines[len(nlines)-2], "/ ") {
		t.Fatalf("notif second-last=%q, want search line", nlines[len(nlines)-2])
	}
	if !strings.Contains(nlines[len(nlines)-1], "/ search") {
		t.Fatalf("notif footer=%q, want / search hint", nlines[len(nlines)-1])
	}
}

func TestSearchPollReloadPreservesAndReservedSlash(t *testing.T) {
	if !config.IsReservedKeybinding("/") {
		t.Fatal("'/' must be in ReservedKeybindings")
	}
	if _, err := config.NormalizedKeybindings(map[string]string{"/": "echo hi"}); err == nil {
		t.Fatal("custom '/' keybinding must fail validation")
	}
	m := searchTestModel()
	m = typeRunes(updKey(m, runeKeyMsg('/')), "login")
	next, _ := m.Update(listLoadedMsg{view: m.view})
	m = next.(Model)
	if m.searchMain != "login" || !m.searchMainFocus {
		t.Fatalf("poll: query=%q focus=%v, want preserved", m.searchMain, m.searchMainFocus)
	}
	if len(m.rows) != 6 {
		t.Fatalf("poll rows=%d, want filtered 6", len(m.rows))
	}
	// New model/session starts empty.
	if fresh := searchTestModel(); fresh.searchMain != "" || fresh.searchNotif != "" {
		t.Fatal("fresh model must start with empty queries")
	}
}

func TestSearchPasteSanitizesAndFooterSlashClick(t *testing.T) {
	m := searchTestModel()
	m = updKey(m, runeKeyMsg('/'))
	m = updKey(m, tea.KeyMsg{Type: tea.KeyRunes, Paste: true, Runes: []rune("log\nin\rx\x01y")})
	if m.searchMain != "log in xy" {
		t.Fatalf("paste query=%q, want %q", m.searchMain, "log in xy")
	}
	// Multi-rune (non-paste) while focused inserts verbatim, no folding.
	m = updKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("jj")})
	if !strings.HasSuffix(m.searchMain, "jj") {
		t.Fatalf("multi-rune focused query=%q, want jj appended", m.searchMain)
	}
	// Footer '/ search' click focuses.
	m2 := searchTestModel()
	m2.width = 220
	x := -1
	for _, s := range m2.footerSegments() {
		if s.text == "/ search" {
			x = s.start
		}
	}
	if x < 0 {
		t.Fatal("/ search footer segment missing")
	}
	next, _ := sendMouse(m2, x, m2.effectiveHeight()-1, tea.MouseButtonLeft, tea.MouseActionPress)
	if !next.searchMainFocus {
		t.Fatal("footer / search click did not focus")
	}
	// Help lists '/'.
	found := false
	for _, l := range helpStaticLines() {
		if strings.Contains(l, "search/filter") {
			found = true
		}
	}
	if !found {
		t.Fatal("help overlay does not list / search")
	}
}

func TestSearchDetailDetourTurnsFocusOff(t *testing.T) {
	m := searchTestModel()
	m = typeRunes(updKey(m, runeKeyMsg('/')), "login")
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEscape}) // unfocus, filter stays
	m = updKey(m, runeKeyMsg('v'))                 // open detail: scope left
	if !m.detailOpen || m.searchMainFocus {
		t.Fatalf("detail: open=%v focus=%v, want open/off", m.detailOpen, m.searchMainFocus)
	}
	if m.searchMain != "login" {
		t.Fatalf("detail detour lost query=%q", m.searchMain)
	}
	// '/' inside detail does not focus (line hidden there).
	m = updKey(m, runeKeyMsg('/'))
	if m.searchMainFocus {
		t.Fatal("'/' in detail must not focus search")
	}
}

func TestSearchNotificationsFooterSlashClick(t *testing.T) {
	m := notifSearchModel()
	x := -1
	for _, s := range m.footerSegments() {
		if s.text == "/ search" {
			x = s.start
		}
	}
	if x < 0 {
		t.Fatal("/ search segment missing in notifications footer")
	}
	next, _ := sendMouse(m, x, m.effectiveHeight()-1, tea.MouseButtonLeft, tea.MouseActionPress)
	if !next.searchNotifFocus {
		t.Fatal("notifications footer / search click did not focus")
	}
	// Click box on search line focuses too; wheel keeps focus.
	next, _ = sendMouse(next, 3, next.searchLineY(), tea.MouseButtonLeft, tea.MouseActionPress)
	if !next.searchNotifFocus {
		t.Fatal("notifications search box click did not focus")
	}
	next, _ = sendMouse(next, 10, 5, tea.MouseButtonWheelDown, tea.MouseActionPress)
	if !next.searchNotifFocus {
		t.Fatal("wheel in notifications pane unfocused search")
	}
}

func TestSearchDoneAutoCollapseSkippedUnderFilter(t *testing.T) {
	m := searchTestModel()
	m.view.Features[0].Done = true
	m.searchMain = "444" // active filter on another feature
	prev := m
	next, _ := prev.Update(listLoadedMsg{view: m.view})
	m = next.(Model)
	if m.collapsed[collapseKey{feature: "FeatA"}] {
		t.Fatal("auto-collapse mutated collapse map under active filter (M1)")
	}
	if len(m.ui.DoneAutoCollapsed) != 0 {
		t.Fatalf("DoneAutoCollapsed=%v under filter, want empty", m.ui.DoneAutoCollapsed)
	}
	// Unfiltered load: auto-collapse now applies.
	m.searchMain = ""
	next, _ = m.Update(listLoadedMsg{view: m.view})
	m = next.(Model)
	if !m.collapsed[collapseKey{feature: "FeatA"}] {
		t.Fatal("auto-collapse did not apply on unfiltered load")
	}
}

func TestSearchCollapseIgnoredNoUIWriteWithStore(t *testing.T) {
	svc, st, _ := newFixture(t, baseTime.Add(-time.Minute), "")
	m := newTestModel(svc, st)
	m.width, m.height = 160, 30
	view, err := svc.ListPRs(core.PRListFilter{})
	if err != nil {
		t.Fatalf("ListPRs: %v", err)
	}
	next, _ := m.Update(listLoadedMsg{view: view})
	m = next.(Model)
	before, _ := os.ReadFile(st.UIPath())
	collapsedBefore := map[collapseKey]bool{}
	for k, v := range m.collapsed {
		collapsedBefore[k] = v
	}
	m = typeRunes(updKey(m, runeKeyMsg('/')), "7002")
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEscape})
	// Move to feature row, hammer every collapse toggle.
	m = updKey(m, runeKeyMsg('k'))
	m = updKey(m, runeKeyMsg('k'))
	for _, msg := range []tea.KeyMsg{runeKeyMsg('h'), runeKeyMsg('l'), {Type: tea.KeyEnter}, {Type: tea.KeySpace, Runes: []rune{' '}}} {
		m = updKey(m, msg)
	}
	// Mouse click on ancestor (repo) row under filter.
	mouseNext, _ := sendMouse(m, 10, 5, tea.MouseButtonLeft, tea.MouseActionPress)
	m = mouseNext
	for k, v := range collapsedBefore {
		if m.collapsed[k] != v {
			t.Fatalf("collapse mutated under filter at %v", k)
		}
	}
	if len(m.collapsed) != len(collapsedBefore) {
		t.Fatalf("collapse size %d vs %d under filter", len(m.collapsed), len(collapsedBefore))
	}
	after, _ := os.ReadFile(st.UIPath())
	if string(before) != string(after) {
		t.Fatalf("ui.yaml written under filter:\nbefore=%q\nafter=%q", before, after)
	}
}

func TestSearchRepoArrowAndSpaceIgnored(t *testing.T) {
	m := searchTestModel()
	m.collapsed[collapseKey{feature: "FeatA"}] = true
	m.collapsed[collapseKey{feature: "FeatA", repo: "o/alpha", repoLevel: true}] = true
	m.rebuildRows()
	m = typeRunes(updKey(m, runeKeyMsg('/')), "111")
	v := plainView(m)
	if !strings.Contains(v, "▾ FeatA") || !strings.Contains(v, "▾ o/alpha") {
		t.Fatalf("feature+repo arrows must both render expanded under filter:\n%s", v)
	}
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEscape})
	m.cursor = 0 // feature row
	m = updKey(m, tea.KeyMsg{Type: tea.KeySpace, Runes: []rune{' '}})
	if !m.collapsed[collapseKey{feature: "FeatA"}] {
		t.Fatal("space toggle under filter mutated collapse map")
	}
	// Mouse ancestor click (repo row Y=5): toggle ignored.
	collapsedBefore := map[collapseKey]bool{}
	for k, val := range m.collapsed {
		collapsedBefore[k] = val
	}
	next, _ := sendMouse(m, 10, 5, tea.MouseButtonLeft, tea.MouseActionPress)
	for k, val := range collapsedBefore {
		if next.collapsed[k] != val {
			t.Fatalf("mouse ancestor click mutated collapse at %v", k)
		}
	}
}

func TestSearchPollCursorChangeAndClearFromZero(t *testing.T) {
	m := searchTestModel()
	m = typeRunes(updKey(m, runeKeyMsg('/')), "search")
	if pr := m.selectedPR(); pr == nil || pr.Number != 222 {
		t.Fatalf("setup selected=%+v, want #222", m.selectedRow())
	}
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEscape})
	// Poll: #222 stops matching, #111 starts matching "search".
	v2 := m.view
	v2.Features[0].Repos[0].PRs[0].Title = "searchable thing"
	v2.Features[0].Repos[0].PRs[1].Title = "Other"
	next, _ := m.Update(listLoadedMsg{view: v2})
	m = next.(Model)
	if pr := m.selectedPR(); pr == nil || pr.Number != 111 {
		t.Fatalf("poll cursor=%+v, want first new match #111", m.selectedRow())
	}
	// Clear from zero matches via backspace -> first PR, rows restored.
	m.searchMain = ""
	m.applyMainFilter(rowIdentity{}, false, 0)
	m = typeRunes(updKey(m, runeKeyMsg('/')), "zzzz")
	if m.cursor != -1 {
		t.Fatalf("setup cursor=%d, want -1", m.cursor)
	}
	for i := 0; i < 4; i++ {
		m = updKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	}
	if m.searchMain != "" || len(m.rows) != 8 {
		t.Fatalf("clear-from-zero: query=%q rows=%d, want empty/8", m.searchMain, len(m.rows))
	}
	if pr := m.selectedPR(); pr == nil || pr.Number != 111 {
		t.Fatalf("clear-from-zero cursor=%+v, want first PR #111", m.selectedRow())
	}
}

func TestSearchFocusedOtherKeysIgnored(t *testing.T) {
	m := searchTestModel()
	m = typeRunes(updKey(m, runeKeyMsg('/')), "login")
	beforeCursor, beforeQuery := m.cursor, m.searchMain
	for _, msg := range []tea.KeyMsg{
		{Type: tea.KeyPgUp}, {Type: tea.KeyPgDown}, {Type: tea.KeyTab},
		{Type: tea.KeyHome}, {Type: tea.KeyEnd}, {Type: tea.KeyDelete},
		{Type: tea.KeyUp}, {Type: tea.KeyDown}, {Type: tea.KeyLeft}, {Type: tea.KeyRight},
	} {
		m = updKey(m, msg)
		if m.cursor != beforeCursor || m.searchMain != beforeQuery || !m.searchMainFocus {
			t.Fatalf("key %v while focused: cursor %d->%d query=%q focus=%v",
				msg.Type, beforeCursor, m.cursor, m.searchMain, m.searchMainFocus)
		}
	}
}

func TestSearchClickOutFooterAndNotifications(t *testing.T) {
	// Footer hint click-out unfocuses first, then runs hint action.
	m := searchTestModel()
	m.width = 220
	m = typeRunes(updKey(m, runeKeyMsg('/')), "login")
	x := -1
	for _, s := range m.footerSegments() {
		if s.text == "h/l collapse" {
			x = s.start + 2 // 'l' glyph: expand (ignored under filter)
		}
	}
	if x < 0 {
		t.Fatal("h/l segment missing")
	}
	next, _ := sendMouse(m, x, m.effectiveHeight()-1, tea.MouseButtonLeft, tea.MouseActionPress)
	if next.searchMainFocus {
		t.Fatal("footer click-out did not unfocus")
	}
	if next.searchMain != "login" {
		t.Fatalf("footer click-out query=%q, want kept", next.searchMain)
	}
	// Observable leg: footer 'v detail' click-out unfocuses AND
	// runs the hint (detail opens), proving no swallow.
	m = updKey(next, runeKeyMsg('/'))
	vx := -1
	for _, seg := range m.footerSegments() {
		if seg.text == "v detail" {
			vx = seg.start
		}
	}
	if vx < 0 {
		t.Fatal("v detail segment missing")
	}
	next, _ = sendMouse(m, vx, m.effectiveHeight()-1, tea.MouseButtonLeft, tea.MouseActionPress)
	if next.searchMainFocus || !next.detailOpen {
		t.Fatalf("footer v click-out: focus=%v detailOpen=%v, want off/true", next.searchMainFocus, next.detailOpen)
	}
	// Notifications click-out: unfocus, pane stays open.
	nm := notifSearchModel()
	nm.searchNotifFocus = true
	next, _ = sendMouse(nm, 10, 5, tea.MouseButtonLeft, tea.MouseActionPress)
	if next.searchNotifFocus || next.overlay != overlayNotifications {
		t.Fatalf("notif click-out: focus=%v overlay=%v, want off/notifications", next.searchNotifFocus, next.overlay)
	}
}

func TestSearchNotificationsFilteredEnterOpensCorrectEntry(t *testing.T) {
	fake := &fakeGitHub{}
	svc, st := newActionFixture(t, fake, "config_version: 1\nrepos:\n  - name: owner/my-app\n")
	m := newTestModel(svc, st)
	m.width, m.height = 140, 30
	m.overlay = overlayNotifications
	m.notifDays = 3
	ts := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	m.notifEntries = []core.Notification{
		{Timestamp: ts, Title: "AlphaTitle", Body: "a", PRURL: "https://github.com/owner/my-app/pull/7002"},
		{Timestamp: ts, Title: "BetaTitle", Body: "b", PRURL: "https://github.com/owner/my-app/pull/9999"},
	}
	m.searchNotif = "BetaTitle"
	m.applyNotifFilter(notifIdentity{}, false)
	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = next.(Model)
	if m.overlay != overlayNone {
		t.Fatalf("overlay=%v after filtered enter, want closed (opened PR)", m.overlay)
	}
	if cmd == nil {
		t.Fatal("filtered enter returned no cmd")
	}
	if done, ok := cmd().(actionDoneMsg); !ok || done.err != nil {
		t.Fatalf("open result = %+v ok=%v, want clean done", cmd, ok)
	}
	joined := strings.Join(fake.calls, "|")
	if !strings.Contains(joined, "open owner/my-app#9999") {
		t.Fatalf("fake calls=%q, want open ...#9999 (filtered entry, not #7002)", joined)
	}
	_ = st
}

func TestSearchHighlightReviewersMarqueeAndNotif(t *testing.T) {
	forceRenderer(t, true)
	m := searchTestModel()
	var row111 row
	for _, r := range m.rows {
		if r.kind == rowPR && r.pr.Number == 111 {
			row111 = r
		}
	}
	cols := tableCols(m.treeContentWidth())
	findCol := func(key string) int {
		for _, c := range cols {
			if c.key == key {
				return c.width
			}
		}
		return 0
	}
	_ = findCol
	// Reviewer token matching full slug "backend-team": display caps
	// to "backen", so no visible highlight is correct.
	m.searchMain = "backend-team"
	line := m.prTableLine(row111, cols, m.now(), false)
	if strings.Contains(line, "4;38;5;75") {
		t.Fatalf("beyond-cap reviewer produced highlight: %q", stripANSI([]byte(line)))
	}
	if !strings.Contains(stripANSI([]byte(line)), "backen") {
		t.Fatalf("capped reviewer missing: %q", stripANSI([]byte(line)))
	}
	// Visible reviewer "alice" highlights; selected row bg survives.
	m.searchMain = "alice"
	line = m.prTableLine(row111, cols, m.now(), true)
	if !strings.Contains(line, "4;38;5;75") {
		t.Fatalf("visible reviewer not highlighted: %q", line)
	}
	if !strings.Contains(line, "48;5;236") {
		t.Fatalf("selected row background lost under highlight: %q", line)
	}
	// Marquee path: selected + marqueeFor window highlights title token.
	m.searchMain = "login"
	m.marqueeFor = 111
	m.marqueeOffset = 0
	line = m.prTableLine(row111, cols, m.now(), true)
	if !strings.Contains(line, "4;38;5;75") {
		t.Fatalf("marquee title token not highlighted: %q", line)
	}
	plain := searchTestModel()
	plain.marqueeFor = 111
	linePlain := plain.prTableLine(row111, tableCols(plain.treeContentWidth()), plain.now(), true)
	if stripANSI([]byte(line)) != stripANSI([]byte(linePlain)) {
		t.Fatalf("ANSI-stripped marquee line drift:\nhl=%q\nplain=%q", stripANSI([]byte(line)), stripANSI([]byte(linePlain)))
	}
	// Notifications row highlight.
	nm := notifSearchModel()
	nm.searchNotif = "login"
	joined := strings.Join(nm.notificationsLines(80, 24), "\n")
	if !strings.Contains(joined, "\x1b[4;") {
		t.Fatalf("notifications highlight missing: %q", joined)
	}
	if !strings.Contains(stripANSI([]byte(joined)), "Login failed") {
		t.Fatalf("notifications stripped text drift: %q", stripANSI([]byte(joined)))
	}
}

func TestSearchDiffCommentsDetourKeepsQueryFocusOff(t *testing.T) {
	m := searchTestModel()
	m.width = 220
	m = typeRunes(updKey(m, runeKeyMsg('/')), "login")
	// Focused detour via footer clicks: unfocus-first, then the
	// hint runs (d opens diff, c opens comments).
	footerX := func(text string) int {
		for _, seg := range m.footerSegments() {
			if seg.text == text {
				return seg.start
			}
		}
		t.Fatalf("footer segment %q missing", text)
		return -1
	}
	next, _ := sendMouse(m, footerX("d diff"), m.effectiveHeight()-1, tea.MouseButtonLeft, tea.MouseActionPress)
	m = next
	if !m.diffOpen || m.searchMainFocus || m.searchMain != "login" {
		t.Fatalf("focused footer d: diffOpen=%v focus=%v query=%q", m.diffOpen, m.searchMainFocus, m.searchMain)
	}
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEscape})
	m = updKey(m, runeKeyMsg('/')) // refocus
	next, _ = sendMouse(m, footerX("c comments"), m.effectiveHeight()-1, tea.MouseButtonLeft, tea.MouseActionPress)
	m = next
	if !m.commentsOpen || m.searchMainFocus || m.searchMain != "login" {
		t.Fatalf("focused footer c: commentsOpen=%v focus=%v query=%q", m.commentsOpen, m.searchMainFocus, m.searchMain)
	}
	m.closeCommentsDrawer()
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEscape})
	m = updKey(m, runeKeyMsg('d'))
	if !m.diffOpen || m.searchMainFocus || m.searchMain != "login" {
		t.Fatalf("diff detour: open=%v focus=%v query=%q", m.diffOpen, m.searchMainFocus, m.searchMain)
	}
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEscape}) // diff handler closes
	if m.diffOpen || m.searchMainFocus || m.searchMain != "login" {
		t.Fatalf("diff return: open=%v focus=%v query=%q, want kept/off", m.diffOpen, m.searchMainFocus, m.searchMain)
	}
	m = updKey(m, runeKeyMsg('c'))
	if !m.commentsOpen || m.searchMainFocus || m.searchMain != "login" {
		t.Fatalf("comments detour: open=%v focus=%v query=%q", m.commentsOpen, m.searchMainFocus, m.searchMain)
	}
}

func TestSearchReviewFixesM1ToM5(t *testing.T) {
	// m1: ancestor mouse click under filter moves nothing.
	m := searchTestModel()
	m = typeRunes(updKey(m, runeKeyMsg('/')), "111")
	m = updKey(m, tea.KeyMsg{Type: tea.KeyEscape})
	beforeCursor := m.cursor
	beforeCollapsed := map[collapseKey]bool{}
	for k, v := range m.collapsed {
		beforeCollapsed[k] = v
	}
	for _, y := range []int{3, 5} { // feature row, repo row
		next, _ := sendMouse(m, 10, y, tea.MouseButtonLeft, tea.MouseActionPress)
		if next.cursor != beforeCursor {
			t.Fatalf("m1: ancestor click Y=%d moved cursor %d->%d under filter", y, beforeCursor, next.cursor)
		}
		for k, v := range beforeCollapsed {
			if next.collapsed[k] != v {
				t.Fatalf("m1: ancestor click Y=%d mutated collapse %v", y, k)
			}
		}
	}

	// m2: ctrl+h deletes; Alt+rune ignored while focused.
	m = typeRunes(updKey(m, runeKeyMsg('/')), "ab")
	m = updKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'x'}, Alt: true})
	if m.searchMain != "111ab" {
		t.Fatalf("m2: Alt rune inserted, query=%q", m.searchMain)
	}
	m = updKey(m, tea.KeyMsg{Type: tea.KeyCtrlH})
	if m.searchMain != "111a" {
		t.Fatalf("m2: ctrl+h did not delete, query=%q", m.searchMain)
	}
	// Multi-rune batch spelling "esc" is text, not the Esc key.
	m = updKey(m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'e', 's', 'c'}})
	if m.searchMain != "111aesc" || !m.searchMainFocus {
		t.Fatalf("minor3: multi-rune esc batch: query=%q focus=%v, want 111aesc/true", m.searchMain, m.searchMainFocus)
	}
	m = updKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	m = updKey(m, tea.KeyMsg{Type: tea.KeyBackspace})
	m = updKey(m, tea.KeyMsg{Type: tea.KeyBackspace})

	// m3: plain renderTree zero-match keeps heading/rule.
	m3 := searchTestModel()
	m3 = typeRunes(updKey(m3, runeKeyMsg('/')), "zzzz")
	out := stripANSI([]byte(m3.renderTree(80, 10)))
	if !strings.Contains(out, "TITLE") || !strings.Contains(out, "─") ||
		!strings.Contains(out, "(no PRs match \"zzzz\")") {
		t.Fatalf("m3: plain zero-match missing heading/rule/msg:\n%s", out)
	}

	// m4: ultra-narrow keeps full (x) when it fits; span still maps.
	m4 := searchTestModel()
	m4.searchMain = "login"
	line, cs, ce := m4.searchLineParts(5)
	if line != "in(x)" || cs != 2 || ce != 5 {
		t.Fatalf("m4: width5 line=%q span=%d..%d, want in(x) 2..5 (tail+(x))", line, cs, ce)
	}
	line, cs, ce = m4.searchLineParts(2)
	if cs != 0 || ce != 2 {
		t.Fatalf("m4: width2 span=%d..%d line=%q, want clear span 0..2", cs, ce, line)
	}
	// Focused width 5-6: tail + cursor + (x) composed.
	m4.searchMainFocus = true
	line, _, _ = m4.searchLineParts(5)
	if !strings.Contains(line, "▌") || !strings.HasSuffix(line, "(x)") || textWidth(line) > 5 {
		t.Fatalf("m4: focused width5 line=%q, want tail+cursor+(x) within 5", line)
	}
	line, _, _ = m4.searchLineParts(6)
	if !strings.Contains(line, "▌") || !strings.HasSuffix(line, "(x)") || textWidth(line) > 6 {
		t.Fatalf("m4: focused width6 line=%q, want tail+cursor+(x) within 6", line)
	}
	m4.searchMainFocus = false
	forceRenderer(t, true)
	if got := stripANSI([]byte(m4.searchLineStyled(5))); got != "in(x)" {
		t.Fatalf("m4: styled width5 stripped=%q, want in(x)", got)
	}

	// m5: tiny notifications width: selected row still bold,
	// date prefix never highlighted.
	nm := notifSearchModel()
	nm.searchNotif = "1" // matches PR number 111; also appears in that row's date text
	nm.applyNotifFilter(notifIdentity{}, false)
	lines := nm.notificationsLines(16, 24)
	joined := strings.Join(lines, "\n")
	if len(lines) < 2 || !strings.Contains(stripANSI([]byte(lines[1])), "›") ||
		textWidth(lines[1]) > 16 {
		t.Fatalf("m5: selected row wrong at width16: %q", joined)
	}
	// Bold proof: rebind the package-var style onto the forced
	// renderer, then the selected tiny row must carry bold ANSI.
	savedNotifStyle := notifSelectedStyle
	notifSelectedStyle = lipgloss.NewStyle().Bold(true)
	t.Cleanup(func() { notifSelectedStyle = savedNotifStyle })
	lines = nm.notificationsLines(16, 24)
	if len(lines) < 2 || !strings.Contains(lines[1], "\x1b[1") {
		t.Fatalf("m5: selected row not bold at width16: %q", strings.Join(lines, "\n"))
	}
	// Width-0 path highlights the full text column.
	nm0 := notifSearchModel()
	nm0.searchNotif = "login"
	nm0.applyNotifFilter(notifIdentity{}, false)
	joined0 := strings.Join(nm0.notificationsLines(0, 24), "\n")
	if !strings.Contains(joined0, "4;38;5;75") || !strings.Contains(joined0, "\x1b[1") {
		t.Fatalf("m5: width0 rows not bold+highlighted: %q", joined0)
	}
	if strings.Contains(joined, "4;38;5;75") {
		t.Fatalf("m5: date prefix highlighted at width16: %q", joined)
	}
}
