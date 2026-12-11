package tui

import (
	"strings"
	"testing"
	"time"

	"pr-manager/internal/core"
)

func TestMarkdownLinesConvertsHTMLSample(t *testing.T) {
	body := `<details><summary>Checks</summary>
<p>* ` + "`just run-apitests`" + ` passes.</p>
</details>
<!-- linear-review-link -->
<p><a href="https://linear.app/gyaanai/review/task-19549">Review in Linear</a></p>
Plain **bold** text follows.`
	m := Model{}
	lines := m.markdownLines(body, "  ", 60)
	joined := strings.Join(lines, "\n")
	for _, bad := range []string{"<p>", "<a", "<details", "<!--", "</p>"} {
		if strings.Contains(joined, bad) {
			t.Fatalf("rendered lines contain raw HTML %q:\n%s", bad, joined)
		}
	}
	for _, want := range []string{"Checks", "just run-apitests", "Review in Linear"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("rendered lines missing %q:\n%s", want, joined)
		}
	}
}

func TestSelectedBarSpansEntireItem(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 12, 11, h, 0, 0, 0, time.UTC) }
	view := &core.CommentsView{Items: []core.TimelineItem{
		{Kind: "comment", Author: "alice", Body: "first short body", CreatedAt: at(8)},
		{Kind: "comment", Author: "bob", Body: "second body with enough words to wrap onto several lines in a narrow pane width for sure yes indeed more words here", CreatedAt: at(9)},
	}}
	m := Model{commentsView: view, commentsSel: 1}
	lines, starts := m.buildCommentLines(40)
	if len(starts) != 2 {
		t.Fatalf("starts = %v, want 2 items", starts)
	}
	for i, l := range lines[:starts[1]] {
		if strings.Contains(l, "┃") {
			t.Fatalf("unselected line %d has bar: %q", i, l)
		}
	}
	selLines := lines[starts[1]:]
	if len(selLines) < 3 {
		t.Fatalf("selected item rendered %d lines, want >=3:\n%v", len(selLines), selLines)
	}
	for i, l := range selLines {
		if !strings.Contains(l, "┃") {
			t.Fatalf("selected line %d missing bar: %q (all: %v)", i, l, selLines)
		}
	}
}
