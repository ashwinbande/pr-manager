package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"pr-manager/internal/core"
	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
)

// Task 13 action overlays (SPEC sections 9.2, 9.4, 9.5, 12): composer,
// merge modal, confirms, snooze menu, feature picker, multi-line URL
// prompts, help, daemon menu and log pane, plus custom keybinding
// execution. Every action goes through core (the Reader seam is
// *core.Service in production; tests inject a recording GitHubOps
// fake through it and assert stub call logs — no real GitHub writes
// ever happen from tests). GitHub-writing and hook-executing calls run
// as tea.Cmds and report back as actionDoneMsg / keybindingDoneMsg so
// the UI never blocks on gh or an owner command, and failures surface
// as the transient notice line.
//
// Key reconciliation (SPEC 9.2): `r` is pane-local while the diff pane
// is open/focused (refreshes the diff, updateDiffKey) and the global
// re-request key everywhere else (tree/detail focus). Overlays take
// precedence over both: while an overlay is open, `r` is text or a
// menu key, never either action.
//
// Self-reviewed keys: SPEC 9.2 lists `S` (toggle) and `Shift+S`
// (unset). BubbleTea v1 reports a letter keypress purely by its rune
// — Shift+S and a capital S are the same "S" rune (there is no shift
// modifier for letter keys, unlike shift+tab/arrows) — so the two
// spellings cannot be told apart on a normal terminal. We therefore
// wire "S" to the toggle (set when unset, unset when set — the unset
// half is reachable) and also accept the literal "shift+s" spelling
// for unset if a terminal/protocol ever reports it that way. The help
// overlay documents this.

// overlayKind identifies the single modal overlay currently open
// (SPEC 9.5's overlay stack collapses to one at a time in v1: a
// second confirm inside the merge modal is mergeStage, the snooze
// custom-days prompt is snoozeCustom inside the snooze overlay).
type overlayKind int

const (
	overlayNone          overlayKind = iota
	overlayComposer                  // approve / comment textarea
	overlayMerge                     // merge confirm modal (SPEC 12)
	overlayConfirm                   // untrack / archive / unarchive confirms
	overlaySnooze                    // snooze menu (+ custom-days prompt stage)
	overlayPicker                    // move-feature picker
	overlayPrompt                    // single-line prompt (new feature name)
	overlayMulti                     // multi-line URL prompt (new feature / add PRs)
	overlayHelp                      // ? help overlay
	overlayDaemon                    // D daemon menu (display + hints only)
	overlayLog                       // L action-log pane
	overlayNotifications             // N notification-history pane (issue #29)
	overlayCustomActions             // u custom-actions menu (issue #26)
)

// selfReviewedUnsetForKey resolves the self-reviewed keys (SPEC 9.2):
// "S" toggles (unset when currently set, set when not); "shift+s"
// always unsets. handled is false for any other key. BubbleTea v1
// reports Shift+S as the plain "S" rune on normal terminals, so the
// toggle is the reachable unset path there; the literal "shift+s"
// spelling is kept for terminals/protocols that do report it.
func selfReviewedUnsetForKey(key string, currentlySet bool) (unset bool, handled bool) {
	switch key {
	case "S":
		return currentlySet, true
	case "shift+s":
		return true, true
	}
	return false, false
}

// --- Messages ------------------------------------------------------------

type actionDoneMsg struct {
	kind    string // human kind for "X failed: …" notices
	summary string // success transient line
	err     error
	reload  bool // re-read the tree through core afterwards
}

type mergePreflightMsg struct {
	url string
	pf  core.MergePreflightView
	err error
}

type keybindingDoneMsg struct {
	key    string
	result hooks.CommandResult
	err    error
}

// actionCmd runs fn (a core call) off the Update goroutine and reports
// its (summary, error) back as an actionDoneMsg.
func actionCmd(kind string, reload bool, fn func() (string, error)) tea.Cmd {
	return func() tea.Msg {
		summary, err := fn()
		return actionDoneMsg{kind: kind, summary: summary, err: err, reload: reload}
	}
}

// runSyncAction executes a local tracking-file core op synchronously
// inside Update and shows its transient line, then reloads the tree.
// Synchronous on purpose: these are fast YAML edits (lock + atomic
// write), and running them in Update means the tick watcher cannot
// interleave between the write and the signature capture below — so
// our own write is never misreported as a hand-edit "tracking.yaml
// reloaded" notice that clobbers the action's result line. (GitHub
// writes stay async via actionCmd: they touch no tracking file.)
func (m Model) runSyncAction(kind string, fn func() (string, error)) (tea.Model, tea.Cmd) {
	summary, err := fn()
	if err != nil {
		m.setErrorNotice(fmt.Sprintf("%s failed: %s", kind, err.Error()))
	} else {
		m.setNotice(summary)
	}
	if m.store != nil {
		m.stateSig = sigOf(m.store.StatePath())
		m.trackingSig = sigOf(m.store.TrackingPath())
		m.configSig = sigOf(m.store.ConfigPath())
	}
	return m, m.loadListCmd(false)
}

// prLabel renders "repo#number" for notices from a PR URL (falling
// back to the raw URL when it does not parse).
func prLabel(url string) string {
	if repo, number, _, err := core.ParsePRURL(url); err == nil {
		return fmt.Sprintf("%s#%d", repo, number)
	}
	return url
}

// clearNotice resets the notice line (any keypress dismisses it,
// SPEC 9.3's reload-notice behaviour generalised) — transient and
// sticky error notices alike.
func (m *Model) clearNotice() {
	m.notice = ""
	m.noticeTicks = 0
	m.noticeError = false
}

// setNotice shows a transient result line; it expires after ~10
// ticks or on the next keypress.
func (m *Model) setNotice(s string) {
	m.notice = s
	m.noticeTicks = 10
	m.noticeError = false
}

// setErrorNotice shows a sticky error line: warn-styled, never
// tick-expired, and a reload notice must not clobber it. Any
// keypress dismisses it (clearNotice in updateKey).
func (m *Model) setErrorNotice(s string) {
	m.notice = s
	m.noticeTicks = 0
	m.noticeError = true
}

// selectPRFirst is the SPEC 9.2 guard for PR-scoped keys pressed on a
// feature/repo row (or with no rows): a transient notice, no core call.
func (m *Model) selectPRFirst() {
	m.setNotice("select a PR first")
}

// requirePR returns the selected PR entry, or sets the guard notice.
func (m Model) requirePR() (*core.PRListEntry, bool) {
	if pr := m.selectedPR(); pr != nil {
		return pr, true
	}
	return nil, false
}

// --- textBuffer: the minimal multi-line textarea ------------------------
//
// A rune slice + cursor offset. Supports insertion (including pasted
// multi-rune input), backspace/delete, and line-aware arrow/home/end
// movement — enough for the composer and URL prompts without pulling
// in a full editor widget's blink/focus machinery. The buffer lives
// in the Model, so in-progress text survives tracking.yaml reloads
// (SPEC 9.3: listLoadedMsg never touches overlay state).

type textBuffer struct {
	runes  []rune
	cursor int // rune offset, 0..len(runes)
}

func (b *textBuffer) String() string { return string(b.runes) }

func (b *textBuffer) Reset() {
	b.runes = nil
	b.cursor = 0
}

func (b *textBuffer) InsertRunes(rs []rune) {
	if len(rs) == 0 {
		return
	}
	next := make([]rune, 0, len(b.runes)+len(rs))
	next = append(next, b.runes[:b.cursor]...)
	next = append(next, rs...)
	next = append(next, b.runes[b.cursor:]...)
	b.runes = next
	b.cursor += len(rs)
}

func (b *textBuffer) Backspace() {
	if b.cursor <= 0 {
		return
	}
	b.runes = append(b.runes[:b.cursor-1], b.runes[b.cursor:]...)
	b.cursor--
}

func (b *textBuffer) Delete() {
	if b.cursor >= len(b.runes) {
		return
	}
	b.runes = append(b.runes[:b.cursor], b.runes[b.cursor+1:]...)
}

// lineStartRunes returns the rune offset of each line's start.
func (b textBuffer) lineStartRunes() []int {
	starts := []int{0}
	for i, r := range b.runes {
		if r == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func (b textBuffer) lineCol() (line, col int) {
	line = 0
	lineStart := 0
	for i := 0; i < b.cursor && i < len(b.runes); i++ {
		if b.runes[i] == '\n' {
			line++
			lineStart = i + 1
		}
	}
	return line, b.cursor - lineStart
}

func (b textBuffer) lineLen(line int) int {
	starts := b.lineStartRunes()
	if line < 0 || line >= len(starts) {
		return 0
	}
	start := starts[line]
	end := len(b.runes)
	if line+1 < len(starts) {
		end = starts[line+1] - 1 // exclude '\n'
	}
	return end - start
}

// CurrentLine returns the full text of the line containing the cursor.
func (b textBuffer) CurrentLine() string {
	line, _ := b.lineCol()
	starts := b.lineStartRunes()
	if line >= len(starts) {
		return ""
	}
	start := starts[line]
	end := start + b.lineLen(line)
	return string(b.runes[start:end])
}

// AtBlankLine reports whether the cursor's line is empty (the
// multi-line prompt's "blank line ends" condition).
func (b textBuffer) AtBlankLine() bool {
	return strings.TrimSpace(b.CurrentLine()) == ""
}

func (b *textBuffer) Left() {
	if b.cursor > 0 {
		b.cursor--
	}
}

func (b *textBuffer) Right() {
	if b.cursor < len(b.runes) {
		b.cursor++
	}
}

func (b *textBuffer) Up() {
	line, col := b.lineCol()
	if line == 0 {
		b.cursor = 0
		return
	}
	start := b.lineStartRunes()[line-1]
	if col > b.lineLen(line-1) {
		col = b.lineLen(line - 1)
	}
	b.cursor = start + col
}

func (b *textBuffer) Down() {
	line, col := b.lineCol()
	starts := b.lineStartRunes()
	if line+1 >= len(starts) {
		b.cursor = len(b.runes)
		return
	}
	if col > b.lineLen(line+1) {
		col = b.lineLen(line + 1)
	}
	b.cursor = starts[line+1] + col
}

func (b *textBuffer) Home() {
	line, _ := b.lineCol()
	b.cursor = b.lineStartRunes()[line]
}

func (b *textBuffer) End() {
	line, _ := b.lineCol()
	b.cursor = b.lineStartRunes()[line] + b.lineLen(line)
}

// Lines returns the buffer split into lines (always ≥1).
func (b textBuffer) Lines() []string {
	return strings.Split(string(b.runes), "\n")
}

// renderLines returns display lines with a cursor block inserted at
// the cursor position (the underlying text stays contiguous around it
// for substring checks at line granularity).
func (b textBuffer) renderLines() []string {
	lines := b.Lines()
	line, col := b.lineCol()
	if line < len(lines) {
		r := []rune(lines[line])
		if col > len(r) {
			col = len(r)
		}
		withMark := string(r[:col]) + "█" + string(r[col:])
		lines[line] = withMark
	}
	return lines
}

// textKeyOutcome is what one keypress meant in a text overlay.
type textKeyOutcome int

const (
	textNone   textKeyOutcome = iota
	textEnter                 // Enter pressed (caller: newline or submit)
	textSubmit                // Ctrl+S pressed
	textCancel                // Esc pressed
)

// handleTextKey applies one keypress to buf. Pasted input (Paste flag
// or a multi-rune KeyMsg, which the top-level Update routes here
// un-folded for text overlays) inserts verbatim.
func handleTextKey(msg tea.KeyMsg, buf *textBuffer) textKeyOutcome {
	if msg.Paste {
		buf.InsertRunes(msg.Runes)
		return textNone
	}
	key := msg.String()
	switch key {
	case "ctrl+s":
		return textSubmit
	case "esc":
		return textCancel
	case "enter":
		return textEnter
	case "backspace":
		buf.Backspace()
	case "delete":
		buf.Delete()
	case "left":
		buf.Left()
	case "right":
		buf.Right()
	case "up":
		buf.Up()
	case "down":
		buf.Down()
	case "home":
		buf.Home()
	case "end":
		buf.End()
	default:
		if msg.Type == tea.KeyRunes && len(msg.Runes) > 0 {
			buf.InsertRunes(msg.Runes)
		}
	}
	return textNone
}

// parseURLLines extracts the non-empty trimmed lines of a multi-line
// URL prompt buffer.
func parseURLLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}

// closeOverlay discards the current overlay and all its in-progress
// text/state (cancel semantics: nothing half-typed survives a cancel,
// and nothing is submitted).
func (m *Model) closeOverlay() {
	if m.overlay == overlayNotifications {
		m.saveNotifIdentity()
		m.searchNotifFocus = false
	}
	m.overlay = overlayNone
	m.composerKind = ""
	m.composerURL = ""
	m.composerText.Reset()
	m.composerErr = ""
	m.promptKind = ""
	m.promptText.Reset()
	m.promptErr = ""
	m.multiKind = ""
	m.multiText.Reset()
	m.multiErr = ""
	m.pendingFeatureName = ""
	m.targetFeature = ""
	m.snoozeURL = ""
	m.snoozed = false
	m.snoozeCustom = false
	m.snoozeCursor = 0
	m.pickerItems = nil
	m.pickerCursor = 0
	m.pickerURL = ""
	m.confirmKind = ""
	m.confirmURL = ""
	m.confirmFeature = ""
	m.customActions = nil
	m.customCursor = 0
	m.customURL = ""
	m.customFeature = ""
	m.customName = ""
	m.customRendered = ""
	m.customPrepared = core.PreparedActionRun{}
	m.customPreparedSet = false
	m.mergeURL = ""
	m.mergePF = nil
	m.mergeErr = ""
	m.mergeLoading = false
	m.mergeStage = 0
	m.notifEntries = nil
	m.notifDays = 0
	m.notifErr = ""
	m.notifCursor = 0
	m.notifMarqueeOffset, m.notifMarqueeHold, m.notifMarqueeFor = 0, 0, 0
}

// --- Overlay key dispatch -------------------------------------------------

// overlayIsText reports whether the open overlay takes free-text input
// (multi-rune KeyMsgs are typed/pasted text there, never folded into
// sequential shortcut presses).
func (m Model) overlayIsText() bool {
	if m.overlay == overlayNotifications && m.searchNotifFocus {
		return true
	}
	switch m.overlay {
	case overlayComposer, overlayPrompt, overlayMulti:
		return true
	case overlaySnooze:
		return m.snoozeCustom
	}
	return false
}

func (m Model) updateOverlayKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.Paste && !m.overlayIsText() {
		return m, nil
	}
	switch m.overlay {
	case overlayComposer:
		return m.composerKey(msg)
	case overlayMerge:
		return m.mergeKey(msg)
	case overlayConfirm:
		return m.confirmKey(msg)
	case overlaySnooze:
		if m.snoozeCustom {
			return m.snoozeCustomKey(msg)
		}
		return m.snoozeMenuKey(msg)
	case overlayCustomActions:
		return m.customActionsKey(msg)
	case overlayPicker:
		return m.pickerKey(msg)
	case overlayPrompt:
		return m.promptKey(msg)
	case overlayMulti:
		return m.multiPromptKey(msg)
	case overlayHelp:
		return m.helpKey(msg)
	case overlayDaemon:
		switch msg.String() {
		case "esc", "q":
			m.closeOverlay()
		case "p":
			// Queue an immediate poll (issue #6), then reload the
			// status facts (the poll lands later via state.yaml).
			polled, _ := m.pollDaemon()
			updated, _ := polled.openDaemon()
			return updated, nil
		}
		return m, nil
	case overlayLog:
		return m.logKey(msg)
	case overlayNotifications:
		return m.notificationsKey(msg)
	}
	m.closeOverlay()
	return m, nil
}

// --- Composer (approve / comment) -----------------------------------------

func (m Model) composerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	outcome := handleTextKey(msg, &m.composerText)
	switch outcome {
	case textCancel:
		kind := m.composerKind
		m.closeOverlay()
		m.setNotice(kind + " cancelled")
		return m, nil
	case textEnter:
		// Multi-line textarea: Enter is a newline, never a submit.
		m.composerText.InsertRunes([]rune{'\n'})
		return m, nil
	case textSubmit:
		return m.submitComposer()
	}
	return m, nil
}

func (m Model) submitComposer() (tea.Model, tea.Cmd) {
	kind := m.composerKind
	url := m.composerURL
	body := m.composerText.String()
	if kind == "comment" && strings.TrimSpace(body) == "" {
		// A comment needs a body (core would exit 2 missing_body);
		// keep the composer open with the reason instead of closing.
		m.composerErr = "comment body required — type text, Ctrl+S submits, Esc cancels"
		return m, nil
	}
	svc := m.svc
	label := prLabel(url)
	m.closeOverlay()
	if svc == nil {
		m.setErrorNotice(kind + " failed: no core service")
		return m, nil
	}
	ref := core.PRRef{Raw: url}
	if kind == "approve" {
		var input core.BodyInput
		if strings.TrimSpace(body) != "" {
			text := body
			input = core.BodyInput{Text: &text}
		}
		// Empty body = approve with no body (core semantics: no
		// --body-file); whitespace-only is also no body.
		return m, actionCmd("approve", true, func() (string, error) {
			if _, err := svc.ApprovePR(context.Background(), ref, input); err != nil {
				return "", err
			}
			return "approved " + label, nil
		})
	}
	text := body
	return m, actionCmd("comment", true, func() (string, error) {
		if _, err := svc.CommentPR(context.Background(), ref, core.BodyInput{Text: &text}); err != nil {
			return "", err
		}
		return "commented on " + label, nil
	})
}

// --- Merge modal ------------------------------------------------------------

func (m Model) mergeKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "esc":
		m.closeOverlay()
		m.setNotice("merge cancelled")
		return m, nil
	case "y", "Y", "enter":
		if m.mergeLoading || m.mergePF == nil {
			m.setNotice("merge preflight still loading")
			return m, nil
		}
		pf := *m.mergePF
		if pf.HardBlocked() {
			// Hard-blocked (SPEC 12): the modal shows the blocks and
			// confirming is refused here — no core merge call is ever
			// issued from a blocked modal (teatest proves zero stub
			// merge calls).
			codes := make([]string, len(pf.HardBlocks))
			for i, b := range pf.HardBlocks {
				codes[i] = b.Code
			}
			m.setErrorNotice("merge blocked: " + strings.Join(codes, ", ") + " — fix the block(s), esc to close")
			return m, nil
		}
		if pf.StackBlocked && m.mergeStage == 0 {
			// Warning + explicit second confirm (SPEC 12).
			m.mergeStage = 1
			return m, nil
		}
		svc := m.svc
		url := m.mergeURL
		label := prLabel(url)
		override := pf.StackBlocked
		method := pf.Method
		m.closeOverlay()
		if svc == nil {
			m.setErrorNotice("merge failed: no core service")
			return m, nil
		}
		ref := core.PRRef{Raw: url}
		return m, actionCmd("merge", true, func() (string, error) {
			if _, err := svc.MergePR(context.Background(), ref, core.MergeOptions{
				Confirmed:     true,
				OverrideStack: override,
			}); err != nil {
				return "", err
			}
			return fmt.Sprintf("merged %s (%s)", label, method), nil
		})
	}
	return m, nil
}

// openRerequestConfirm / openQuitConfirm open the generic confirm
// overlay for the two actions that used to fire instantly on a
// keypress: tree/detail `r` (GitHub write) and `q` at the sites
// that quit (tree/detail/diff/comments-scroll). Keyboard and
// footer-click paths both route here. `ctrl+c` stays an instant
// emergency quit (updateKey checks it before overlays).
func (m Model) openRerequestConfirm(url string) (tea.Model, tea.Cmd) {
	m.overlay = overlayConfirm
	m.confirmKind = "rerequest"
	m.confirmURL = url
	m.confirmFeature = ""
	return m, nil
}

func (m Model) openQuitConfirm() (tea.Model, tea.Cmd) {
	m.overlay = overlayConfirm
	m.confirmKind = "quit"
	m.confirmURL = ""
	m.confirmFeature = ""
	return m, nil
}

// --- Generic confirms (untrack / archive / unarchive / rerequest / quit) ------

func (m Model) confirmKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "esc":
		kind := m.confirmKind
		m.closeOverlay()
		m.setNotice(kind + " cancelled")
		return m, nil
	case "y", "Y", "enter":
		// Enter confirms every kind except quit: quitting
		// needs an explicit y (Enter is too easy to hit by
		// reflex, e.g. right after opening the dialog).
		if key == "enter" && m.confirmKind == "quit" {
			return m, nil
		}
		svc := m.svc
		kind := m.confirmKind
		url := m.confirmURL
		feature := m.confirmFeature
		customName := m.customName
		customPrepared := m.customPrepared
		customPreparedSet := m.customPreparedSet
		label := prLabel(url)
		m.closeOverlay()
		if kind == "quit" {
			return m, tea.Quit
		}
		if svc == nil {
			m.setErrorNotice(kind + " failed: no core service")
			return m, nil
		}
		switch kind {
		case "untrack":
			ref := core.PRRef{Raw: url}
			return m.runSyncAction("untrack", func() (string, error) {
				if _, err := svc.UntrackPR(ref, true); err != nil {
					return "", err
				}
				return "untracked " + label, nil
			})
		case "archive":
			return m.runSyncAction("archive", func() (string, error) {
				if _, err := svc.ArchiveFeature(feature, true); err != nil {
					return "", err
				}
				return fmt.Sprintf("archived feature %q", feature), nil
			})
		case "unarchive":
			return m.runSyncAction("unarchive", func() (string, error) {
				if _, err := svc.UnarchiveFeature(feature); err != nil {
					return "", err
				}
				return fmt.Sprintf("unarchived feature %q", feature), nil
			})
		case "rerequest":
			// GitHub write: async like the old direct `r` path.
			return m.reRequestURL(url)
		case "custom-action":
			// The prepared snapshot was captured before
			// closeOverlay cleared it: enqueue it verbatim.
			if !customPreparedSet {
				// Unreachable by construction: the custom-action
				// confirm is only ever opened with a prepared
				// snapshot (custom_actions.go). Never re-prepare
				// here — that would resurrect preview != executed.
				m.setErrorNotice("custom action failed: no prepared snapshot")
				return m, nil
			}
			_ = customName
			return m.runPreparedNow(customPrepared)
		}
	}
	return m, nil
}

// --- Snooze menu ------------------------------------------------------------

type snoozeItem struct {
	label string
	kind  string // "dur" | "custom" | "unsnooze"
	dur   time.Duration
}

func (m Model) snoozeItems() []snoozeItem {
	items := []snoozeItem{
		{label: "1h", kind: "dur", dur: time.Hour},
		{label: "1d", kind: "dur", dur: 24 * time.Hour},
		{label: "1w", kind: "dur", dur: 7 * 24 * time.Hour},
		{label: "custom days…", kind: "custom"},
	}
	if m.snoozed {
		items = append(items, snoozeItem{label: "Unsnooze", kind: "unsnooze"})
	}
	return items
}

func (m Model) snoozeMenuKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	items := m.snoozeItems()
	if m.snoozeCursor >= len(items) {
		m.snoozeCursor = len(items) - 1
	}
	if m.snoozeCursor < 0 {
		m.snoozeCursor = 0
	}
	switch key {
	case "esc":
		m.closeOverlay()
		m.setNotice("snooze cancelled")
		return m, nil
	case "j", "down":
		if m.snoozeCursor < len(items)-1 {
			m.snoozeCursor++
		}
		return m, nil
	case "k", "up":
		if m.snoozeCursor > 0 {
			m.snoozeCursor--
		}
		return m, nil
	case "1", "2", "3", "4", "5":
		// Number quick-select (1=1h, 2=1d, 3=1w, 4=custom, 5=Unsnooze).
		if idx := int(key[0] - '1'); idx < len(items) {
			m.snoozeCursor = idx
			return m.snoozeMenuKey(tea.KeyMsg{Type: tea.KeyEnter})
		}
		return m, nil
	case "enter":
		if len(items) == 0 {
			return m, nil
		}
		item := items[m.snoozeCursor]
		url := m.snoozeURL
		label := prLabel(url)
		svc := m.svc
		ref := core.PRRef{Raw: url}
		switch item.kind {
		case "custom":
			m.snoozeCustom = true
			m.promptText.Reset()
			m.promptErr = ""
			return m, nil
		case "unsnooze":
			m.closeOverlay()
			if svc == nil {
				m.setErrorNotice("unsnooze failed: no core service")
				return m, nil
			}
			return m.runSyncAction("unsnooze", func() (string, error) {
				if _, err := svc.Unsnooze(ref); err != nil {
					return "", err
				}
				return "unsnoozed " + label, nil
			})
		default:
			dur := item.dur
			m.closeOverlay()
			if svc == nil {
				m.setErrorNotice("snooze failed: no core service")
				return m, nil
			}
			return m.runSyncAction("snooze", func() (string, error) {
				res, err := svc.SnoozeFor(ref, dur)
				if err != nil {
					return "", err
				}
				until := ""
				if res.PR.SnoozedUntil != nil {
					until = res.PR.SnoozedUntil.UTC().Format(time.RFC3339)
				}
				return fmt.Sprintf("snoozed %s until %s", label, until), nil
			})
		}
	}
	return m, nil
}

func (m Model) snoozeCustomKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	outcome := handleTextKey(msg, &m.promptText)
	switch outcome {
	case textCancel:
		// Esc cancels the days prompt, back to the menu (text discarded).
		m.snoozeCustom = false
		m.promptText.Reset()
		m.promptErr = ""
		return m, nil
	case textEnter, textSubmit:
		text := strings.TrimSpace(m.promptText.String())
		days, err := strconv.Atoi(text)
		if err != nil || days <= 0 {
			m.promptErr = "enter a positive number of days"
			return m, nil
		}
		url := m.snoozeURL
		label := prLabel(url)
		svc := m.svc
		ref := core.PRRef{Raw: url}
		dur := time.Duration(days) * 24 * time.Hour
		m.closeOverlay()
		if svc == nil {
			m.setErrorNotice("snooze failed: no core service")
			return m, nil
		}
		return m.runSyncAction("snooze", func() (string, error) {
			res, err := svc.SnoozeFor(ref, dur)
			if err != nil {
				return "", err
			}
			until := ""
			if res.PR.SnoozedUntil != nil {
				until = res.PR.SnoozedUntil.UTC().Format(time.RFC3339)
			}
			return fmt.Sprintf("snoozed %s until %s", label, until), nil
		})
	}
	return m, nil
}

// --- Move-feature picker ------------------------------------------------------

func (m Model) pickerKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "esc":
		m.closeOverlay()
		m.setNotice("move cancelled")
		return m, nil
	case "j", "down":
		if m.pickerCursor < len(m.pickerItems)-1 {
			m.pickerCursor++
		}
		return m, nil
	case "k", "up":
		if m.pickerCursor > 0 {
			m.pickerCursor--
		}
		return m, nil
	case "enter":
		if len(m.pickerItems) == 0 {
			m.setNotice("no features to move to")
			return m, nil
		}
		dest := m.pickerItems[m.pickerCursor]
		url := m.pickerURL
		label := prLabel(url)
		svc := m.svc
		ref := core.PRRef{Raw: url}
		m.closeOverlay()
		if svc == nil {
			m.setErrorNotice("move failed: no core service")
			return m, nil
		}
		return m.runSyncAction("move-feature", func() (string, error) {
			if _, err := svc.MovePR(ref, dest); err != nil {
				return "", err
			}
			return fmt.Sprintf("moved %s to feature %q", label, dest), nil
		})
	}
	return m, nil
}

// --- Single-line prompt (new feature name) ------------------------------------

func (m Model) promptKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	outcome := handleTextKey(msg, &m.promptText)
	switch outcome {
	case textCancel:
		m.closeOverlay()
		m.setNotice("cancelled")
		return m, nil
	case textEnter, textSubmit:
		if m.promptKind == "new-feature-name" {
			name := strings.TrimSpace(m.promptText.String())
			if name == "" {
				m.promptErr = "feature name must not be empty"
				return m, nil
			}
			m.pendingFeatureName = name
			m.promptKind = ""
			m.promptText.Reset()
			m.promptErr = ""
			m.overlay = overlayMulti
			m.multiKind = "new-feature-urls"
			m.multiText.Reset()
			m.multiErr = ""
			return m, nil
		}
	}
	return m, nil
}

// --- Multi-line URL prompt ------------------------------------------------------

func (m Model) multiPromptKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	outcome := handleTextKey(msg, &m.multiText)
	switch outcome {
	case textCancel:
		m.closeOverlay()
		m.setNotice("cancelled")
		return m, nil
	case textEnter:
		if m.multiText.AtBlankLine() {
			// Blank line ends the paste (SPEC 9.2).
			return m.submitMulti()
		}
		m.multiText.InsertRunes([]rune{'\n'})
		return m, nil
	case textSubmit:
		return m.submitMulti()
	}
	return m, nil
}

func (m Model) submitMulti() (tea.Model, tea.Cmd) {
	urls := parseURLLines(m.multiText.String())
	kind := m.multiKind
	name := m.pendingFeatureName
	feature := m.targetFeature
	svc := m.svc
	if kind == "add-urls" && len(urls) == 0 {
		m.multiErr = "no PR URLs given — paste URL(s), then a blank line (or Ctrl+S)"
		return m, nil
	}
	m.closeOverlay()
	if svc == nil {
		m.setErrorNotice("failed: no core service")
		return m, nil
	}
	switch kind {
	case "new-feature-urls":
		return m.runSyncAction("create-feature", func() (string, error) {
			res, err := svc.CreateFeature(name, urls)
			if err != nil {
				return "", err
			}
			if res.Noop {
				return fmt.Sprintf("feature %q already exists (no change)", name), nil
			}
			if len(res.Feature.PRs) > len(urls) {
				return fmt.Sprintf("added %d PR(s) to existing feature %q", len(urls), name), nil
			}
			return fmt.Sprintf("created feature %q with %d PR(s)", name, len(urls)), nil
		})
	case "add-urls":
		return m.runSyncAction("add-prs", func() (string, error) {
			if _, err := svc.AddPRs(feature, urls); err != nil {
				return "", err
			}
			return fmt.Sprintf("added %d PR(s) to feature %q", len(urls), feature), nil
		})
	}
	return m, nil
}

// --- Help / log keys ------------------------------------------------------------

func (m Model) helpKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q", "?":
		m.closeOverlay()
		return m, nil
	case "j", "down":
		m.helpOffset++
		return m, nil
	case "k", "up":
		if m.helpOffset > 0 {
			m.helpOffset--
		}
		return m, nil
	}
	return m, nil
}

func (m Model) logKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "esc", "q":
		m.closeOverlay()
		return m, nil
	case "j", "down":
		m.logOffset++
		return m, nil
	case "k", "up":
		if m.logOffset > 0 {
			m.logOffset--
		}
		return m, nil
	}
	return m, nil
}

// --- Custom keybindings (SPEC 9.4) ----------------------------------------------

// runKeybindingCmd executes an owner keybinding command like a hook
// command (core.RunKeybinding → hooks.Runner.RunCommand,
// via=keybinding) with the selected-PR context, or the empty-PR
// context on a feature/repo row (PR fields empty, PR_MANAGER_FEATURE set
// when a feature is known). Runs as a tea.Cmd; the outcome returns as
// keybindingDoneMsg and surfaces as a transient line — a failing,
// timing-out or unrenderable command never crashes the TUI.
func (m Model) runKeybindingCmd(key, command string) (tea.Model, tea.Cmd) {
	svc := m.svc
	if svc == nil {
		m.setErrorNotice(fmt.Sprintf("keybinding %s failed: no core service", key))
		return m, nil
	}
	var url, feature, repo string
	if pr := m.selectedPR(); pr != nil {
		url = pr.URL
	}
	if r := m.selectedRow(); r != nil {
		feature = r.feature
		if r.kind == rowRepo {
			repo = r.repo
		}
	}
	configDir := ""
	if m.store != nil {
		configDir = m.store.Dir
	}
	return m, func() tea.Msg {
		var ectx engine.EventContext
		if url != "" {
			built, err := svc.HookContextForTest(core.PRRef{Raw: url}, "keybinding")
			if err != nil {
				return keybindingDoneMsg{key: key, err: err}
			}
			ectx = built.Context
		} else {
			ectx = engine.EventContext{
				Event:     engine.EventName("keybinding"),
				Feature:   feature,
				Repo:      repo,
				ConfigDir: configDir,
			}
		}
		result, err := svc.RunKeybinding(context.Background(), command, ectx)
		return keybindingDoneMsg{key: key, result: result, err: err}
	}
}
