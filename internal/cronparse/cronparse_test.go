package cronparse_test

import (
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/robfig/cron/v3"

	"pr-manager/internal/cronparse"
)

// D1 spike pinning tests (SPEC-HOOKS-V2 §6): each test records the
// ACTUAL robfig/cron v3.0.1 behaviour, not the spec's expectation.
// Where reality contradicted the spec draft (DST fall-back repeats,
// no-prefix location follows the input time), the spec was amended
// to match these tests.

func mustParse(t *testing.T, expr, tz string) cron.Schedule {
	t.Helper()
	s, err := cronparse.Parse(expr, tz)
	if err != nil {
		t.Fatalf("Parse(%q, %q): %v", expr, tz, err)
	}
	return s
}

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("LoadLocation(%q): %v", name, err)
	}
	return loc
}

// nextN collects the next n firings strictly after from.
func nextN(s cron.Schedule, from time.Time, n int) []time.Time {
	out := make([]time.Time, 0, n)
	t := from
	for range n {
		t = s.Next(t)
		out = append(out, t)
	}
	return out
}

func wall(t time.Time) string { return t.Format("2006-01-02 15:04 Mon") }

// (a) CRON_TZ=Asia/Kolkata 0 9 * * 1-5: next from Sat 2026-01-03 is
// Mon 09:00 IST (= 03:30 UTC), then Tue, Wed — Mon-Fri only.
func TestCronTZ_KolkataWeekday0900(t *testing.T) {
	s := mustParse(t, "0 9 * * 1-5", "Asia/Kolkata")
	kol := mustLoc(t, "Asia/Kolkata")
	got := nextN(s, time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), 3)
	wantWall := []string{"2026-01-05 09:00 Mon", "2026-01-06 09:00 Tue", "2026-01-07 09:00 Wed"}
	for i, w := range got {
		if g := wall(w.In(kol)); g != wantWall[i] {
			t.Errorf("firing %d: Kolkata wall = %q, want %q (instant %s)", i, g, wantWall[i], w)
		}
	}
	if !got[0].Equal(time.Date(2026, 1, 5, 3, 30, 0, 0, time.UTC)) {
		t.Errorf("first firing instant = %s, want 2026-01-05T03:30Z", got[0])
	}
}

// (b) L is not in the standard parser: parse error.
func TestL_Rejected(t *testing.T) {
	if _, err := cronparse.Parse("0 0 L * *", ""); err == nil {
		t.Fatal("Parse(\"0 0 L * *\"): want error, got nil")
	}
}

// (c) # (nth weekday) and W (nearest weekday) are not supported: errors.
func TestHashAndW_Rejected(t *testing.T) {
	for _, expr := range []string{"0 9 * * 1#2", "0 9 15W * *"} {
		if _, err := cronparse.Parse(expr, ""); err == nil {
			t.Errorf("Parse(%q): want error, got nil", expr)
		}
	}
}

// (d) The library parser ACCEPTS @every (ConstantDelaySchedule);
// cronparse.Parse must reject it explicitly, with or without tz.
func TestEvery_LibraryAccepts_HelperRejects(t *testing.T) {
	p := cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)
	for _, expr := range []string{"@every 30s", "@every 1h"} {
		s, err := p.Parse(expr)
		if err != nil {
			t.Fatalf("library parser Parse(%q): %v (spike assumption broken)", expr, err)
		}
		if _, ok := s.(cron.ConstantDelaySchedule); !ok {
			t.Errorf("library Parse(%q) type = %T, want cron.ConstantDelaySchedule", expr, s)
		}
		if _, err := cronparse.Parse(expr, ""); err == nil {
			t.Errorf("cronparse.Parse(%q): want @every rejection, got nil", expr)
		}
		if _, err := cronparse.Parse(expr, "Asia/Kolkata"); err == nil {
			t.Errorf("cronparse.Parse(%q, tz): want @every rejection, got nil", expr)
		}
	}
}

// (e) 6-field seconds expression: error under the 5-field parser.
func TestSixFieldSeconds_Rejected(t *testing.T) {
	if _, err := cronparse.Parse("*/30 * * * * *", ""); err == nil {
		t.Fatal("Parse(6-field): want error, got nil")
	}
}

// (f) Descriptors accepted: @daily/@midnight = 00:00 next day,
// @weekly = Sunday 00:00.
func TestDescriptors_Accepted(t *testing.T) {
	from := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) // Thu
	cases := map[string]string{
		"@daily":    "2026-01-02 00:00 Fri",
		"@midnight": "2026-01-02 00:00 Fri",
		"@weekly":   "2026-01-04 00:00 Sun",
	}
	for expr, want := range cases {
		next := mustParse(t, expr, "").Next(from)
		if g := wall(next); g != want {
			t.Errorf("Parse(%q).Next = %q, want %q", expr, g, want)
		}
	}
}

// (g) dom/dow both restricted = OR (not AND): 0 0 13 * 5 fires on
// Fridays AND on the 13th. From Thu 2026-01-01: Fri Jan 2 (not 13th),
// Fri Jan 9 (not 13th), Tue Jan 13 (not Friday), Fri Jan 16.
func TestDomDow_OR(t *testing.T) {
	s := mustParse(t, "0 0 13 * 5", "")
	got := nextN(s, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 4)
	want := []string{
		"2026-01-02 00:00 Fri", "2026-01-09 00:00 Fri",
		"2026-01-13 00:00 Tue", "2026-01-16 00:00 Fri",
	}
	for i := range want {
		if g := wall(got[i]); g != want[i] {
			t.Errorf("firing %d = %q, want %q (OR semantics)", i, g, want[i])
		}
	}
}

// (h) DST spring-forward, America/New_York 2026-03-08 (02:00→03:00):
// 30 2 * * * from 2026-03-07 12:00 EST skips the nonexistent Mar 8
// 02:30 entirely — next is Mon Mar 9 02:30 EDT. Not shifted to 03:30.
func TestDST_SpringForward_SlotSkipped(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	s := mustParse(t, "30 2 * * *", "America/New_York")
	next := s.Next(time.Date(2026, 3, 7, 12, 0, 0, 0, ny))
	if g := wall(next.In(ny)); g != "2026-03-09 02:30 Mon" {
		t.Fatalf("spring-forward next = %q (%s), want %q — slot skipped, not shifted",
			g, next, "2026-03-09 02:30 Mon")
	}
}

// (i) DST fall-back, America/New_York 2026-11-01 (01:00-02:00 repeated):
// 30 1 * * * from 2026-10-31 returns BOTH 01:30 EDT and 01:30 EST —
// two distinct instants for one wall-clock slot. (Contradicts the
// spec draft's "fires once"; spec amended at D1.)
func TestDST_FallBack_SlotRepeats(t *testing.T) {
	ny := mustLoc(t, "America/New_York")
	s := mustParse(t, "30 1 * * *", "America/New_York")
	got := nextN(s, time.Date(2026, 10, 31, 12, 0, 0, 0, ny), 3)
	if got[0].Format("2006-01-02 15:04 -0700") != "2026-11-01 01:30 -0400" {
		t.Errorf("firing 0 = %s, want 2026-11-01 01:30 -0400 (EDT)", got[0])
	}
	if got[1].Format("2006-01-02 15:04 -0700") != "2026-11-01 01:30 -0500" {
		t.Errorf("firing 1 = %s, want 2026-11-01 01:30 -0500 (EST repeat)", got[1])
	}
	if got[0].Equal(got[1]) {
		t.Fatal("both fall-back firings are the same instant; want distinct EDT/EST instants")
	}
	if g := wall(got[2].In(ny)); g != "2026-11-02 01:30 Mon" {
		t.Errorf("firing 2 = %q, want 2026-11-02 01:30 Mon", g)
	}
}

// (j) Month/weekday names, step */15, list 1,15, and range-step 2/5
// (hour field: range 2-max step 5 → 2, 7, 12, 17, 22).
func TestNamesStepsLists(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) // Thu

	s := mustParse(t, "0 9 * JAN MON", "")
	if g := wall(s.Next(from)); g != "2026-01-05 09:00 Mon" {
		t.Errorf("JAN/MON next = %q, want 2026-01-05 09:00 Mon", g)
	}

	s = mustParse(t, "*/15 * * * *", "")
	got := nextN(s, from, 2)
	if wall(got[0]) != "2026-01-01 00:15 Thu" || wall(got[1]) != "2026-01-01 00:30 Thu" {
		t.Errorf("*/15 firings = %q, %q; want 00:15, 00:30", wall(got[0]), wall(got[1]))
	}

	s = mustParse(t, "0 9 1,15 * *", "")
	got = nextN(s, from, 2)
	if wall(got[0]) != "2026-01-01 09:00 Thu" || wall(got[1]) != "2026-01-15 09:00 Thu" {
		t.Errorf("1,15 firings = %q, %q; want Jan 1 09:00, Jan 15 09:00", wall(got[0]), wall(got[1]))
	}

	s = mustParse(t, "0 2/5 * * *", "")
	got = nextN(s, from, 4)
	for i, wantHour := range []int{2, 7, 12, 17} {
		if h := got[i].Hour(); h != wantHour {
			t.Errorf("2/5 firing %d hour = %d, want %d (2-max step 5)", i, h, wantHour)
		}
	}
}

// (k) Invalid zone: LoadLocation validation in Parse errors before
// the prefix is built (padded input is trimmed, then rejected).
func TestCronTZ_InvalidZone_Rejected(t *testing.T) {
	for _, tz := range []string{"Foo/Bar", " Foo/Bar "} {
		if _, err := cronparse.Parse("0 9 * * *", tz); err == nil {
			t.Errorf("Parse with tz %q: want error, got nil", tz)
		}
	}
}

// Blank/whitespace tz counts as unset: no prefix, no error, Next
// follows the input time's location (UTC here).
func TestCronTZ_BlankIsUnset(t *testing.T) {
	for _, tz := range []string{"", " ", "  \t "} {
		s := mustParse(t, "0 9 * * *", tz)
		next := s.Next(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
		if next.Location() != time.UTC || wall(next) != "2026-01-01 09:00 Thu" {
			t.Errorf("Parse(tz=%q).Next = %s in %v, want 09:00 UTC (tz unset)", tz, next, next.Location())
		}
	}
}

// Embedded CRON_TZ=/TZ= in expr is rejected whether or not the tz
// argument is set — the timezone field is the only way to set a zone.
func TestEmbeddedTZPrefix_Rejected(t *testing.T) {
	for _, expr := range []string{
		"CRON_TZ=Asia/Kolkata 0 9 * * *",
		"TZ=UTC 0 9 * * *",
	} {
		for _, tz := range []string{"", "America/New_York"} {
			if _, err := cronparse.Parse(expr, tz); err == nil {
				t.Errorf("Parse(%q, %q): want embedded-prefix error, got nil", expr, tz)
			}
		}
	}
}

// (l) No tz prefix: the schedule's Location is the time.Local
// sentinel, which Next(t) treats as "use t.Location()" — NOT the
// process Local zone directly. Production passes time.Now() (Local),
// so wall time follows Local; pinned both ways via time.Local
// assignment and a UTC input time.
func TestNoTZ_FollowsInputTimeLocation(t *testing.T) {
	kol := mustLoc(t, "Asia/Kolkata")
	old := time.Local
	time.Local = kol
	t.Cleanup(func() { time.Local = old })

	s := mustParse(t, "0 9 * * *", "")

	fromLocal := time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local)
	if g := wall(s.Next(fromLocal)); g != "2026-01-01 09:00 Thu" {
		t.Errorf("Next(Local input) = %q, want 2026-01-01 09:00 Thu in Local", g)
	}

	fromUTC := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	next := s.Next(fromUTC)
	if next.Location() != time.UTC || wall(next) != "2026-01-01 09:00 Thu" {
		t.Errorf("Next(UTC input) = %s in %v, want 09:00 UTC (input location wins)", next, next.Location())
	}
}

// D5 next-due definition: Next(max(now, lastSlot)); a future last
// slot (clock skew) pushes from that slot; bad cron errors.
func TestNextDue_MaxNowLastSlot(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	mustDue := func(last *time.Time) time.Time {
		t.Helper()
		next, err := cronparse.NextDue("0 9 * * *", "UTC", last, now)
		if err != nil {
			t.Fatalf("NextDue: %v", err)
		}
		return next
	}
	if got := mustDue(nil); !got.Equal(time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("nil last = %s, want 2026-12-12T09:00Z", got)
	}
	past := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	if got := mustDue(&past); !got.Equal(time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("past last = %s, want 2026-12-12T09:00Z (from now)", got)
	}
	future := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	if got := mustDue(&future); !got.Equal(time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("future last = %s, want 2026-12-14T09:00Z (from last slot)", got)
	}
	if _, err := cronparse.NextDue("bogus", "", nil, now); err == nil {
		t.Error("NextDue bogus cron: want error, got nil")
	}
	if _, err := cronparse.NextDue("@every 1h", "", nil, now); err == nil {
		t.Error("NextDue @every: want error, got nil")
	}
}
