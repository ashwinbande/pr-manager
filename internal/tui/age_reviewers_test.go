package tui

import (
	"strings"
	"testing"
	"time"

	"pr-manager/internal/core"
)

func TestReviewersCellTextNoneVsNames(t *testing.T) {
	if got := reviewersCellText(&core.PRListEntry{}); got != "[NONE]" {
		t.Fatalf("empty reviewers = %q, want [NONE]", got)
	}
	if got := reviewersCellText(nil); got != "[NONE]" {
		t.Fatalf("nil pr = %q, want [NONE]", got)
	}
	if got := reviewersCellText(&core.PRListEntry{Reviewers: []string{"carol", "backend-reviewers"}}); got != "carol backen" {
		t.Fatalf("reviewers = %q, want capped names", got)
	}
}

func TestFormatPRAgeThresholds(t *testing.T) {
	now := baseTime
	cases := []struct {
		d    time.Duration
		want string
	}{
		{0, "0m"}, {5 * time.Minute, "5m"}, {59 * time.Minute, "59m"},
		{60 * time.Minute, "1H"}, {8 * time.Hour, "8H"}, {47 * time.Hour, "47H"},
		{48 * time.Hour, "2D"}, {3 * 24 * time.Hour, "3D"}, {59 * 24 * time.Hour, "59D"},
		{60 * 24 * time.Hour, "2M"}, {90 * 24 * time.Hour, "3M"},
	}
	for _, c := range cases {
		if got := formatPRAge(now, now.Add(-c.d)); got != c.want {
			t.Errorf("age %v = %q, want %q", c.d, got, c.want)
		}
	}
	// Future createdAt clamps to 0m.
	if got := formatPRAge(now, now.Add(time.Hour)); got != "0m" {
		t.Fatalf("future age = %q, want 0m", got)
	}
}

func TestAgeTierAndStyle(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
		code string // dark ANSI256 fg
	}{
		{1 * time.Hour, "fresh", "38;5;42"},
		{10 * 24 * time.Hour, "aging", "38;5;228"},
		{40 * 24 * time.Hour, "old", "38;5;214"},
		{90 * 24 * time.Hour, "stale", "38;5;203"},
	}
	forceRenderer(t, true)
	for _, c := range cases {
		if got := ageTier(c.d); got != c.want {
			t.Errorf("tier %v = %q, want %q", c.d, got, c.want)
		}
		rendered := ageStyleFor(baseTime.Add(-c.d), baseTime, false).Render("1M")
		if !strings.Contains(rendered, c.code) {
			t.Errorf("age style %v (%s) = %q, want fg %s", c.d, c.want, rendered, c.code)
		}
	}
}

func TestTableStateAgeFirstAndNoneReviewers(t *testing.T) {
	forceRenderer(t, true)
	m := tableTestModel(2)
	// pr1 (6004): 5m old, has reviewers. pr2 (6005): 3D old, no reviewers.
	c1 := baseTime.Add(-5 * time.Minute)
	c2 := baseTime.Add(-3 * 24 * time.Hour)
	m.rows[2].pr.CreatedAt = &c1
	m.rows[3].pr.CreatedAt = &c2
	out := stripANSI([]byte(m.renderTreeTable(140, 20)))
	var l1, l2 string
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, "#6004") && strings.Contains(l, "5m") {
			l1 = l
		}
		if strings.Contains(l, "#6005") && strings.Contains(l, "3D") {
			l2 = l
		}
	}
	if l1 == "" || l2 == "" {
		t.Fatalf("age missing in rows:\n%s", out)
	}
	// Age before CI dot in STATE cell.
	if i, j := strings.Index(l1, "5m"), strings.Index(l1, "●"); i < 0 || j < 0 || i > j {
		t.Fatalf("6004 age not before CI dot: %q", l1)
	}
	if !strings.Contains(l2, "[NONE]") {
		t.Fatalf("6005 reviewers should be [NONE]: %q", l2)
	}
	if strings.Contains(l1, "[NONE]") {
		t.Fatalf("6004 has reviewers, should not show [NONE]: %q", l1)
	}
}
