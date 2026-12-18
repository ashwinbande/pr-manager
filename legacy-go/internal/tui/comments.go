package tui

import (
	"context"
	"fmt"
	"strings"

	htmltomd "github.com/JohannesKaufmann/html-to-markdown"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/glamour/styles"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"pr-manager/internal/core"
)

// Comments drawer (c): GitHub-style chat timeline — oldest message at
// top, latest at bottom, auto-scrolled to bottom on open/send — with
// the composer pinned at the bottom of the pane. Two modes: typing
// (keys go to the bottom box) and scroll (Esc; j/k select a message,
// Enter replies to a thread, c focuses the box for a new comment).

func (m Model) commentsIsTyping() bool {
	return m.commentsOpen && m.commentsTyping && m.overlay == overlayNone
}

// openCommentsDrawer opens the drawer for url in scroll mode
// (selection lands on the latest message once loaded; c focuses the
// box, Enter on a thread focuses it for a reply).
func (m *Model) openCommentsDrawer(url string) tea.Cmd {
	m.searchMainFocus = false
	m.commentsOpen = true
	m.diffOpen = false
	m.detailOpen = false
	m.commentsURL = url
	m.commentsSeq++
	m.commentsView = nil
	m.commentsErr = ""
	m.commentsLoading = true
	m.commentsSel = -1 // sentinel: latest once loaded
	m.commentsTyping = false
	m.commentsText.Reset()
	m.commentsBoxErr = ""
	m.replyThreadID = ""
	m.replyLabel = ""
	m.resizeComments()
	return m.loadCommentsCmd(url, m.commentsSeq)
}

func (m *Model) closeCommentsDrawer() {
	m.commentsOpen = false
	m.commentsLoading = false
	m.commentsTyping = false
	m.commentsText.Reset()
	m.commentsBoxErr = ""
	m.replyThreadID = ""
	m.replyLabel = ""
}

// --- geometry (mirrors diffLayout) ------------------------------------------

func (m Model) commentsLayout() (treeH, paneH int, wide, stacked bool) {
	body := m.bodyHeight()
	width := m.effectiveWidth()
	if !m.commentsOpen {
		return body, 0, false, false
	}
	if width >= 90 && body >= 8 {
		treeOuterW := width * 55 / 100
		paneOuterW := width - treeOuterW - 1
		if treeOuterW-4 >= 10 && paneOuterW-4 >= 10 {
			return body, body, true, false
		}
	}
	if body >= 10 && width >= 10 {
		th, dh := detailStackHeights(body)
		if th-2 >= 3 && dh-2 >= 3 {
			return th, dh, false, true
		}
	}
	if body < 4 {
		return 1, body - 1, false, false
	}
	paneH = body * 2 / 3
	if paneH < 3 {
		paneH = 3
	}
	treeH = body - paneH
	if treeH < 1 {
		treeH = 1
		paneH = body - 1
	}
	return treeH, paneH, false, false
}

const commentsInputLines = 3

// commentsComposerHeight is the pinned bottom block height: optional
// reply chip + bordered box (top border + fixed input lines + bottom
// border) + optional error + hint. Fixed input height: no layout jump
// while typing.
func (m Model) commentsComposerHeight() int {
	h := 1 + commentsInputLines + 1 + 1 // box borders + input + hint
	if m.replyThreadID != "" {
		h++
	}
	if m.commentsBoxErr != "" {
		h++
	}
	return h
}

func (m Model) commentsViewportSize() (int, int) {
	width := m.effectiveWidth()
	_, paneH, wide, stacked := m.commentsLayout()
	atLeast1 := func(n int) int {
		if n < 1 {
			return 1
		}
		return n
	}
	vpH := atLeast1(paneH - 2 - 1 - m.commentsComposerHeight()) // border + header + box
	if wide {
		treeOuterW := width * 55 / 100
		paneOuterW := width - treeOuterW - 1
		return atLeast1(paneOuterW - 4), vpH
	}
	if stacked {
		return atLeast1(width - 4), vpH
	}
	return width, atLeast1(paneH - 1 - m.commentsComposerHeight())
}

func (m *Model) resizeComments() {
	if !m.commentsOpen {
		return
	}
	vpW, vpH := m.commentsViewportSize()
	m.commentsVP.Width = vpW
	m.commentsVP.Height = vpH
}

// refreshCommentsContent rebuilds the viewport content at the current
// width. toBottom pins to the latest message (open/refresh/send);
// otherwise the selected message is kept visible.
func (m *Model) refreshCommentsContent(toBottom bool) {
	if m.commentsRenderCache == nil {
		m.commentsRenderCache = map[string][]string{}
	}
	if m.commentsGlCache == nil {
		m.commentsGlCache = map[int]*glamour.TermRenderer{}
	}
	if m.commentsView == nil {
		m.commentsStarts = nil
		m.commentsVP.SetContent("")
		return
	}
	w := m.commentsVP.Width
	if w < 10 {
		w = 10
	}
	lines, starts := m.buildCommentLines(w)
	m.commentsStarts = starts
	m.commentsVP.SetContent(strings.Join(lines, "\n"))
	if toBottom {
		m.commentsVP.GotoBottom()
	} else {
		m.ensureCommentSelectedVisible()
	}
}

func (m *Model) ensureCommentSelectedVisible() {
	if m.commentsSel < 0 || m.commentsSel >= len(m.commentsStarts) {
		return
	}
	start := m.commentsStarts[m.commentsSel]
	h := m.commentsVP.Height
	if h < 1 {
		h = 1
	}
	if start < m.commentsVP.YOffset {
		m.commentsVP.YOffset = start
	} else if start >= m.commentsVP.YOffset+h {
		m.commentsVP.YOffset = start - h + 1
		if m.commentsVP.YOffset < 0 {
			m.commentsVP.YOffset = 0
		}
	}
}

// --- rendering ---------------------------------------------------------------

func (m Model) renderCommentsBody(width, bodyH int) string {
	treeH, paneH, wide, stacked := m.commentsLayout()
	if wide {
		treeOuterW := width * 55 / 100
		paneOuterW := width - treeOuterW - 1
		innerH := bodyH - 2
		left := borderedPane("tree", m.renderTreeTableContent(treeOuterW-4, innerH), treeOuterW, bodyH)
		right := borderedPane("comments", m.renderComments(paneOuterW-4, innerH), paneOuterW, bodyH)
		return joinSideBySide(left, right)
	}
	if stacked {
		innerW := width - 4
		top := borderedPane("tree", m.renderTreeTableContent(innerW, treeH-2), width, treeH)
		bottom := borderedPane("comments", m.renderComments(innerW, paneH-2), width, paneH)
		return top + "\n" + bottom
	}
	_ = paneH
	return m.renderTreeTableContent(width, treeH) + "\n" + m.renderComments(width, paneH)
}

func (m Model) renderComments(width, height int) string {
	if height < 1 {
		height = 1
	}
	if width < 1 {
		width = 1
	}
	label := prLabel(m.commentsURL)
	head := label
	if m.commentsView != nil {
		head += fmt.Sprintf(" · %d unresolved", m.commentsView.UnresolvedThreads)
		if len(m.commentsView.Items) > 0 {
			if m.commentsVP.AtBottom() {
				head += " · latest"
			} else {
				head += " · scrolled"
			}
		}
	}
	if m.commentsLoading {
		head += " · loading…"
	}
	if m.commentsErr != "" {
		head += " · error: " + m.commentsErr
	}
	head = truncateLine(head, width)
	boxH := m.commentsComposerHeight()
	bodyH := height - 1 - boxH
	if bodyH < 1 {
		bodyH = 1
	}
	var bodyLines []string
	if m.commentsErr != "" && m.commentsView == nil {
		bodyLines = []string{warnStyle.Render("comments error: " + m.commentsErr)}
	} else if m.commentsView == nil {
		bodyLines = []string{dimStyle.Render("loading comments…")}
	} else if len(m.commentsView.Items) == 0 {
		bodyLines = []string{dimStyle.Render("no comments yet — press c to write, Ctrl+S to send")}
	} else {
		bodyLines = strings.Split(m.commentsVP.View(), "\n")
		if len(bodyLines) > bodyH {
			bodyLines = bodyLines[:bodyH]
		}
	}
	lines := []string{head}
	lines = append(lines, bodyLines...)
	for len(lines) < 1+bodyH {
		lines = append(lines, "")
	}
	// Pinned bottom composer: bordered box, fixed input height.
	if m.replyThreadID != "" {
		lines = append(lines, truncateLine("↩ reply to "+m.replyLabel, width))
	}
	lines = append(lines, m.composerBoxLines(width)...)
	if m.commentsBoxErr != "" {
		lines = append(lines, warnStyle.Render(truncateLine(m.commentsBoxErr, width)))
	}
	hint := "[typing] ctrl+s send · esc scroll"
	if !m.commentsTyping {
		hint = "[scroll] j/k select · enter reply · c new · esc close"
	}
	lines = append(lines, dimStyle.Render(truncateLine(hint, width)))
	if len(lines) > height {
		lines = lines[:height]
	}
	for len(lines) < height {
		lines = append(lines, "")
	}
	return strings.Join(lines, "\n")
}

// composerBoxLines renders the pinned input as a bordered box of
// fixed height (commentsInputLines), showing the tail of the text.
func (m Model) composerBoxLines(width int) []string {
	if width < 6 {
		input := m.commentsText.renderLines()
		if len(input) > commentsInputLines {
			input = input[len(input)-commentsInputLines:]
		}
		out := []string{}
		for _, l := range input {
			out = append(out, truncateLine(l, width))
		}
		for len(out) < commentsInputLines {
			out = append(out, "")
		}
		return out
	}
	inner := width - 4 // "│ " + " │"
	dashes := strings.Repeat("─", width-2)
	out := []string{dimStyle.Render("╭" + dashes + "╮")}
	input := m.commentsText.renderLines()
	if len(input) > commentsInputLines {
		input = input[len(input)-commentsInputLines:]
	}
	isEmpty := strings.TrimSpace(m.commentsText.String()) == ""
	for i := 0; i < commentsInputLines; i++ {
		var l string
		switch {
		case i < len(input) && !(isEmpty && i == 0 && !m.commentsTyping):
			l = truncateLine(input[i], inner)
		case isEmpty && i == 0 && !m.commentsTyping:
			l = truncateLine("Type a comment…  (c to write)", inner)
			l = dimStyle.Render(l)
		default:
			l = ""
		}
		out = append(out, dimStyle.Render("│")+" "+padTo(l, inner)+" "+dimStyle.Render("│"))
	}
	out = append(out, dimStyle.Render("╰"+dashes+"╯"))
	return out
}

var commentMDConverter = htmltomd.NewConverter("", true, nil)

// htmlToMarkdown converts embedded HTML fragments in a GitHub comment
// body to Markdown (body Markdown passes through untouched). Falls
// back to the raw body on error.
func htmlToMarkdown(body string) string {
	md, err := commentMDConverter.ConvertString(body)
	if err != nil {
		return body
	}
	return md
}

// markdownLines renders one message body: HTML→Markdown→glamour at
// the given width, each line prefixed with indent. Cached per
// body+width+indent on the model (glamour parsing is not free and
// the timeline rebuilds on every keypress). Falls back to plain
// wrapBody on any error or empty render.
func (m Model) markdownLines(body, indent string, width int) []string {
	if width < 8 || strings.TrimSpace(body) == "" {
		return wrapBody(body, width, indent)
	}
	key := fmt.Sprintf("%d|%s|%s", width, indent, body)
	if m.commentsRenderCache != nil {
		if hit, ok := m.commentsRenderCache[key]; ok {
			return hit
		}
	}
	r := m.glamourFor(width - textWidth(indent))
	if r == nil {
		return wrapBody(body, width, indent)
	}
	out, err := r.Render(htmlToMarkdown(body))
	if err != nil {
		return wrapBody(body, width, indent)
	}
	var lines []string
	for _, l := range strings.Split(out, "\n") {
		l = strings.TrimRight(l, " ")
		if l == "" {
			lines = append(lines, "")
		} else {
			lines = append(lines, indent+l)
		}
	}
	// Glamour pads top/bottom with blank lines.
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return wrapBody(body, width, indent)
	}
	if m.commentsRenderCache != nil {
		m.commentsRenderCache[key] = lines
	}
	return lines
}

func (m Model) glamourFor(width int) *glamour.TermRenderer {
	if m.commentsGlCache != nil {
		if r, ok := m.commentsGlCache[width]; ok {
			return r
		}
	}
	style := styles.DarkStyleConfig
	zero := uint(0)
	style.Document.Margin = &zero
	style.CodeBlock.Margin = &zero
	r, err := glamour.NewTermRenderer(
		glamour.WithStyles(style),
		glamour.WithWordWrap(width),
		glamour.WithColorProfile(termenv.ANSI256),
	)
	if err != nil {
		return nil
	}
	if m.commentsGlCache != nil {
		m.commentsGlCache[width] = r
	}
	return r
}

// plainFirstLine is the collapsed one-liner for resolved threads:
// first non-empty line of the converted body, MD markers stripped.
func plainFirstLine(body string) string {
	for _, l := range strings.Split(htmlToMarkdown(body), "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		l = strings.TrimLeft(l, "#>-|*`_ ")
		l = strings.ReplaceAll(l, "**", "")
		l = strings.ReplaceAll(l, "`", "")
		return l
	}
	return ""
}

// prefixItemLines prefixes every line of item idx (from start) with
// the accent bar when selected, else a 2-space gutter. Mutates the
// shared backing array.
func (m Model) prefixItemLines(lines []string, start, idx int) {
	prefix := "  "
	if idx == m.commentsSel {
		prefix = lipgloss.NewStyle().Foreground(accentColor).Render("┃") + " "
	}
	for i := start; i < len(lines); i++ {
		lines[i] = prefix + lines[i]
	}
}

// buildCommentLines renders the chat timeline (oldest first) and
// returns the first line index of each item.
func (m Model) buildCommentLines(width int) ([]string, []int) {
	var lines []string
	starts := []int{}
	if m.commentsView == nil {
		return lines, starts
	}
	blank := func(n int) {
		for i := 0; i < n; i++ {
			lines = append(lines, "")
		}
	}
	// Item lines are built at effW; a 2-col gutter (accent bar on the
	// selected item, spaces otherwise) is prefixed afterwards.
	effW := width - 2
	if effW < 8 {
		effW = 8
	}
	for idx, it := range m.commentsView.Items {
		if idx > 0 {
			blank(1)
		}
		start := len(lines)
		starts = append(starts, start)
		when := ""
		if !it.CreatedAt.IsZero() {
			when = it.CreatedAt.UTC().Format("2006-01-02 15:04")
		}
		author := it.Author
		if author == "" {
			author = "(deleted user)"
		}
		header := titleStyle.Render("@" + author)
		if when != "" {
			header += " " + dimStyle.Render(when)
		}
		switch it.Kind {
		case "thread":
			loc := it.Path
			if it.Line > 0 {
				loc = fmt.Sprintf("%s:%d", it.Path, it.Line)
			}
			if it.Resolved {
				one := dimStyle.Render(fmt.Sprintf("@%s %s [resolved] %s", author, loc, plainFirstLine(it.Body)))
				lines = append(lines, truncateLine(one, effW))
				m.prefixItemLines(lines, start, idx)
				continue
			}
			if loc != "" {
				header += " " + dimStyle.Render(loc)
			}
			header += " " + warnStyle.Render("[unresolved]")
			lines = append(lines, truncateLine(header, effW))
			lines = append(lines, m.markdownLines(it.Body, "  ", effW)...)
			for ri, r := range it.Replies {
				if ri == 0 {
					continue
				}
				ra := r.Author
				if ra == "" {
					ra = "(deleted user)"
				}
				rwhen := ""
				if !r.CreatedAt.IsZero() {
					rwhen = " " + r.CreatedAt.UTC().Format("2006-01-02 15:04")
				}
				lines = append(lines, truncateLine("    "+dimStyle.Render("@"+ra+rwhen), effW))
				lines = append(lines, m.markdownLines(r.Body, "    ", effW)...)
			}
		case "review":
			if it.State != "" {
				header += " " + reviewStateStyle(it.State).Render("["+it.State+"]")
			}
			lines = append(lines, truncateLine(header, effW))
			if strings.TrimSpace(it.Body) == "" {
				lines = append(lines, "  "+dimStyle.Render("(no body)"))
			} else {
				lines = append(lines, m.markdownLines(it.Body, "  ", effW)...)
			}
		default:
			lines = append(lines, truncateLine(header, effW))
			lines = append(lines, m.markdownLines(it.Body, "  ", effW)...)
		}
		m.prefixItemLines(lines, start, idx)
	}
	return lines, starts
}

// wrapBody wraps a message body line by line with indent. Short
// lines pass through verbatim (code indentation preserved); wrapped
// continuations align under the indent.
func wrapBody(body string, width int, indent string) []string {
	var out []string
	for _, para := range strings.Split(body, "\n") {
		if strings.TrimSpace(para) == "" {
			out = append(out, "")
			continue
		}
		lead := para[:len(para)-len(strings.TrimLeft(para, " \t"))]
		for i, l := range wrapLine(para, width-textWidth(indent)) {
			if i == 0 {
				out = append(out, indent+lead+strings.TrimLeft(l, " \t"))
			} else {
				out = append(out, indent+lead+l)
			}
		}
	}
	if len(out) == 0 {
		out = append(out, indent+dimStyle.Render("(empty)"))
	}
	return out
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// --- keys ---------------------------------------------------------------------

func (m Model) updateCommentsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.commentsTyping {
		if msg.Paste {
			m.commentsText.InsertRunes(msg.Runes)
			m.resizeComments()
			m.refreshCommentsContent(false)
			return m, nil
		}
		outcome := handleTextKey(msg, &m.commentsText)
		switch outcome {
		case textCancel:
			m.commentsTyping = false
		case textEnter:
			m.commentsText.InsertRunes([]rune{'\n'})
			m.resizeComments()
		case textSubmit:
			return m.submitComments()
		default:
			m.resizeComments()
		}
		return m, nil
	}
	// Scroll mode.
	key := msg.String()
	switch key {
	case "q":
		return m.openQuitConfirm()
	case "esc":
		m.closeCommentsDrawer()
		return m, nil
	case "c":
		m.replyThreadID = ""
		m.replyLabel = ""
		m.commentsTyping = true
		m.resizeComments()
		m.refreshCommentsContent(false)
		return m, nil
	case "j", "down":
		if m.commentsView != nil && m.commentsSel < len(m.commentsView.Items)-1 {
			m.commentsSel++
		}
		m.refreshCommentsContent(false)
		return m, nil
	case "k", "up":
		if m.commentsSel > 0 {
			m.commentsSel--
		}
		m.refreshCommentsContent(false)
		return m, nil
	case "g", "home":
		m.commentsSel = 0
		m.refreshCommentsContent(false)
		return m, nil
	case "G", "end":
		if m.commentsView != nil && len(m.commentsView.Items) > 0 {
			m.commentsSel = len(m.commentsView.Items) - 1
		}
		m.refreshCommentsContent(false)
		return m, nil
	case "enter":
		if m.commentsView == nil || m.commentsSel < 0 || m.commentsSel >= len(m.commentsView.Items) {
			return m, nil
		}
		it := m.commentsView.Items[m.commentsSel]
		if it.Kind != "thread" {
			m.setNotice("select a review thread to reply")
			return m, nil
		}
		if it.Resolved {
			m.setNotice("thread is resolved")
			return m, nil
		}
		m.replyThreadID = it.ThreadID
		m.replyLabel = "@" + it.Author
		if it.Path != "" {
			loc := it.Path
			if it.Line > 0 {
				loc = fmt.Sprintf("%s:%d", it.Path, it.Line)
			}
			m.replyLabel += " · " + loc
		}
		m.commentsTyping = true
		m.resizeComments()
		return m, nil
	case "r":
		m.commentsSeq++
		m.commentsLoading = true
		return m, m.loadCommentsCmd(m.commentsURL, m.commentsSeq)
	case "pgup", "pgdown":
		var cmd tea.Cmd
		m.commentsVP, cmd = m.commentsVP.Update(msg)
		return m, cmd
	default:
		var cmd tea.Cmd
		m.commentsVP, cmd = m.commentsVP.Update(msg)
		return m, cmd
	}
}

func (m Model) submitComments() (tea.Model, tea.Cmd) {
	body := m.commentsText.String()
	if strings.TrimSpace(body) == "" {
		m.commentsBoxErr = "comment body required — type text, Ctrl+S sends, Esc scrolls"
		return m, nil
	}
	svc := m.svc
	if svc == nil {
		m.setErrorNotice("send failed: no core service")
		return m, nil
	}
	url := m.commentsURL
	threadID := m.replyThreadID
	m.commentsBoxErr = ""
	ref := core.PRRef{Raw: url}
	text := body
	return m, func() tea.Msg {
		var err error
		if threadID != "" {
			_, err = svc.ReplyToThread(context.Background(), ref, threadID, core.BodyInput{Text: &text})
		} else {
			_, err = svc.PostTopLevelComment(context.Background(), ref, core.BodyInput{Text: &text})
		}
		return commentsSentMsg{err: err}
	}
}
