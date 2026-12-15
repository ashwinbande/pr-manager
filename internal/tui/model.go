// Package tui is the BubbleTea tree UI (SPEC sections 9.1-9.5,
// 12; Tasks 12-13: tree, detail/diff panes, freshness, and every
// remaining SPEC 9.2 action key wired to core behind overlays).
//
// Parity rule (SPEC section 10.1): the TUI reads and acts only
// through internal/core — never through store decoding or engine
// derivation directly, so its output cannot drift from the CLI
// commands in the SPEC 10.4 matrix. The one store exception is
// ui.yaml (TUI-owned view state, SPEC section 4.3) plus stat-only
// mtime watching of state.yaml/tracking.yaml/config.yaml.
//
// Keys: navigation/view (j/k, h/l/Enter/Space, v, d), actions
// (o, r, a, c, m, S, T, z, n, p, f, x, A, [/], J/K feature move,
// D, L, ?), owner
// keybindings (SPEC 9.4), q/ctrl+c quit. `r` reconciles the Task 12
// pane-local choice with the global re-request key: with the diff
// pane open/focused, r refreshes the diff; with tree/detail focus,
// r re-requests review. PR-scoped keys on a feature/repo row show a
// transient "select a PR first" notice and call nothing. Overlay
// text survives tracking.yaml reloads (SPEC 9.3).
package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"pr-manager/internal/config"
	"pr-manager/internal/core"
	"pr-manager/internal/hooks"
)

// --- Update --------------------------------------------------------------

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := m.update(msg)
	if mm, ok := next.(Model); ok {
		mm.sanitizeSearchFocus()
		return mm, cmd
	}
	return next, cmd
}

func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width > 0 {
			m.width = msg.Width
		}
		if msg.Height > 0 {
			m.height = msg.Height
		}
		m.resizeDiff()
		m.resizeDetail()
		m.resizeComments()
		m.refreshCommentsContent(false)
		m.ensureVisible()
		m.marqueeOffset, m.marqueeHold, m.marqueeFor = 0, 0, 0
		m.notifMarqueeOffset, m.notifMarqueeHold, m.notifMarqueeFor = 0, 0, 0
		return m, nil

	case marqueeMsg:
		if !m.stepMarquee() {
			m.marqueeRunning = false
			return m, nil
		}
		m.marqueeRunning = true
		return m, m.marqueeCmd()

	case tickMsg:
		if !m.noticeError && m.noticeTicks > 0 {
			m.noticeTicks--
			if m.noticeTicks == 0 {
				m.notice = ""
			}
		}
		trackingChanged := false
		changed := false
		if m.store != nil {
			if sig := sigOf(m.store.StatePath()); !sig.equal(m.stateSig) {
				m.stateSig = sig
				changed = true
			}
			if sig := sigOf(m.store.TrackingPath()); !sig.equal(m.trackingSig) {
				m.trackingSig = sig
				trackingChanged = true
				changed = true
			}
			if sig := sigOf(m.store.ConfigPath()); !sig.equal(m.configSig) {
				m.configSig = sig
				// Config changed under the TUI (hand edit): reload
				// owner keybindings. An invalid map clears the custom
				// keys and shows a notice — never a crash (SPEC 9.4).
				if m.svc != nil {
					if bindings, err := m.svc.LoadKeybindings(); err != nil {
						m.keybindings = nil
						m.keybindingsErr = err.Error()
						m.setErrorNotice("config keybindings invalid: " + err.Error())
					} else {
						m.keybindings = bindings
						m.keybindingsErr = ""
						// The config is valid again: a sticky
						// config-invalid notice must not outlive
						// its fix (it never tick-expires).
						if m.noticeError && strings.HasPrefix(m.notice, "config keybindings invalid:") {
							m.clearNotice()
						}
					}
				}
			}
		}
		// SPEC 9.3: cheap stat only on the ticker; a change
		// re-reads through core. The next tick is always chained.
		cmds := []tea.Cmd{m.tickCmd()}
		if changed {
			cmds = append(cmds, m.loadListCmd(trackingChanged))
		}
		// Marquee kickoff: start the fast chain only when the
		// selected row overflows. Selection changes reach this
		// within one poll interval; the chain stops itself via
		// stepMarquee when the row stops overflowing.
		if !m.marqueeRunning && (m.selectedMarqueeOverflow() > 0 ||
			(m.overlay == overlayNotifications && m.notifMarqueeOverflow() > 0)) {
			m.marqueeRunning = true
			cmds = append(cmds, m.marqueeCmd())
		}
		return m, tea.Batch(cmds...)

	case listLoadedMsg:
		if msg.err != nil {
			m.loadErr = msg.err.Error()
			return m, nil
		}
		identity, _ := m.selectedIdentity()
		index := m.cursor
		m.view = msg.view
		m.loaded = true
		m.loadErr = ""
		// Under an active filter, poll reloads must not mutate
		// the collapse map or write ui.yaml (issue #32): clearing
		// the filter restores the pre-filter collapse state
		// exactly. Auto-collapse re-runs on the next unfiltered load.
		if !m.mainFilterActive() {
			m.applyDoneAutoCollapse()
		}
		m.rebuildRows()
		m.restoreSelection(identity, index)
		m.ensureVisible()
		if msg.trackingChanged && !m.noticeError {
			// ~10 ticks of visibility (5s at the default
			// interval); any keypress also dismisses it. A
			// sticky error notice survives the reload.
			m.setNotice("tracking.yaml reloaded")
		}
		// Capture the updated sigs for whatever we just read so
		// the ticker does not immediately reload again.
		if m.store != nil {
			m.stateSig = sigOf(m.store.StatePath())
			m.trackingSig = sigOf(m.store.TrackingPath())
			m.configSig = sigOf(m.store.ConfigPath())
		}
		// Overlay state (composer/prompt text, picker/menu cursors,
		// merge modal) is deliberately untouched by reloads: SPEC
		// 9.3 preserves in-progress text across a hand-edit reload.
		// Cursor clamping happens in the overlay render/key paths.
		if m.detailOpen {
			if pr := m.selectedPR(); pr != nil {
				m.detailSeq++
				m.detailURL = pr.URL
				return m, m.loadDetailCmd(pr.URL, m.detailSeq)
			}
		}
		if m.commentsOpen {
			if pr := m.selectedPR(); pr != nil && pr.URL == m.commentsURL {
				m.commentsSeq++
				m.commentsLoading = true
				return m, m.loadCommentsCmd(pr.URL, m.commentsSeq)
			}
		}
		return m, nil

	case detailLoadedMsg:
		if msg.seq == m.detailSeq && msg.url == m.detailURL {
			if msg.err != nil {
				m.detailErr = msg.err.Error()
				m.detail = nil
			} else {
				m.detailErr = ""
				v := msg.view
				m.detail = &v
			}
		}
		return m, nil

	case diffLoadedMsg:
		if msg.url == m.diffURL {
			m.diffLoading = false
			if msg.err != nil {
				m.diffErr = msg.err.Error()
			} else {
				m.diffErr = ""
				m.diffResult = msg.result
				m.resizeDiff()
				m.diffVP.SetContent(msg.result.Patch)
			}
		}
		return m, nil

	case commentsLoadedMsg:
		if msg.seq == m.commentsSeq && msg.url == m.commentsURL {
			m.commentsLoading = false
			if msg.err != nil {
				m.commentsErr = msg.err.Error()
				m.commentsView = nil
			} else {
				m.commentsErr = ""
				v := msg.view
				m.commentsView = &v
				if m.commentsSel < 0 || m.commentsSel >= len(v.Items) {
					// -1 sentinel (open/send) and overflow land on latest.
					m.commentsSel = len(v.Items) - 1
				}
				m.resizeComments()
				m.refreshCommentsContent(true)
			}
		}
		return m, nil

	case commentsSentMsg:
		if msg.err != nil {
			m.commentsBoxErr = msg.err.Error()
			m.setErrorNotice("send failed: " + msg.err.Error())
			return m, nil
		}
		m.commentsText.Reset()
		m.commentsBoxErr = ""
		m.replyThreadID = ""
		m.replyLabel = ""
		m.commentsTyping = true
		m.commentsSel = -1 // latest once reloaded
		m.setNotice("sent")
		if m.commentsOpen && m.commentsURL != "" {
			m.commentsSeq++
			m.commentsLoading = true
			return m, m.loadCommentsCmd(m.commentsURL, m.commentsSeq)
		}
		return m, nil

	case actionDoneMsg:
		if msg.err != nil {
			m.setErrorNotice(fmt.Sprintf("%s failed: %s", msg.kind, msg.err.Error()))
		} else {
			m.setNotice(msg.summary)
		}
		if msg.reload {
			// Capture sigs for the files our own action may have
			// written, so the tick watcher does not re-report our
			// write as a hand-edit "tracking.yaml reloaded" and
			// clobber the action's transient line.
			if m.store != nil {
				m.stateSig = sigOf(m.store.StatePath())
				m.trackingSig = sigOf(m.store.TrackingPath())
				m.configSig = sigOf(m.store.ConfigPath())
			}
			return m, m.loadListCmd(false)
		}
		return m, nil

	case mergePreflightMsg:
		if msg.url == m.mergeURL && m.overlay == overlayMerge {
			m.mergeLoading = false
			if msg.err != nil {
				m.mergeErr = msg.err.Error()
				m.mergePF = nil
			} else {
				m.mergeErr = ""
				pf := msg.pf
				m.mergePF = &pf
			}
		}
		return m, nil

	case keybindingDoneMsg:
		switch {
		case msg.result.Outcome == hooks.OutcomeSkippedUnsetVar:
			// D26: a keybinding skipped for an unset var writes only
			// to actions.log — the transient status line is its only
			// TUI trace. First missing key, exactly `unset var: <key>`.
			m.setNotice("unset var: " + msg.result.Var)
		case msg.err != nil:
			m.setErrorNotice(fmt.Sprintf("keybinding %s failed: %s", msg.key, msg.err.Error()))
		case msg.result.Error != "":
			m.setErrorNotice(fmt.Sprintf("keybinding %s failed: %s", msg.key, msg.result.Error))
		case msg.result.TimedOut:
			m.setErrorNotice(fmt.Sprintf("keybinding %s failed: timed out", msg.key))
		case msg.result.ExitCode != 0:
			m.setErrorNotice(fmt.Sprintf("keybinding %s failed: exit %d", msg.key, msg.result.ExitCode))
		default:
			m.setNotice(fmt.Sprintf("keybinding %s ok", msg.key))
		}
		return m, nil

	case tea.MouseMsg:
		return m.updateMouse(msg)

	case tea.KeyMsg:
		// A fast typist (or a scripted pty write) can deliver
		// several runes in one KeyMsg ("jj"); fold them into
		// sequential single-key updates so batched input behaves
		// exactly like separate keypresses. Text overlays are the
		// exception: there a multi-rune message is typed/pasted
		// text and must be inserted verbatim, not folded.
		if msg.Type == tea.KeyRunes && len(msg.Runes) > 1 && !msg.Paste && !m.overlayIsText() && !m.commentsIsTyping() && !m.searchFocusedAny() {
			var cmds []tea.Cmd
			cur := m
			for _, r := range msg.Runes {
				next, cmd := cur.updateKey(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
				cur = next.(Model)
				if cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
			return cur, tea.Batch(cmds...)
		}
		return m.updateKey(msg)
	}
	return m, nil
}

func (m Model) updateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	if key == "ctrl+c" {
		return m, tea.Quit
	}
	// Any keypress dismisses the transient reload notice.
	m.clearNotice()

	// Focused search is a text-entry state: every key goes to the
	// search box (printable/backspace/enter/esc act; ctrl+c above
	// still quits). This precedes overlay dispatch so a focused
	// notifications search does not open/close the pane.
	if m.searchFocusedAny() {
		return m.handleSearchKey(msg)
	}

	// Overlays capture every key next (SPEC 9.5): while one is open,
	// tree/diff keys (including the global r) do not fire underneath it.
	if m.overlay != overlayNone {
		return m.updateOverlayKey(msg)
	}

	// Comments drawer focused: typing-mode or scroll-mode keys only.
	if m.commentsOpen {
		return m.updateCommentsKey(msg)
	}

	// Detail pane open (tree focus retained): PgUp/PgDn scroll it.
	if m.detailOpen && (key == "pgup" || key == "pgdown") {
		m.resizeDetail()
		var cmd tea.Cmd
		m.detailVP, cmd = m.detailVP.Update(msg)
		m.detailYOffset = m.detailVP.YOffset
		return m, cmd
	}

	// Diff pane focused: pane-local keys only (r refreshes the diff —
	// the Task 13 reconciliation: the global re-request r applies
	// everywhere the diff pane is NOT open).
	if m.diffOpen {
		return m.updateDiffKey(msg)
	}

	switch key {
	case "/":
		if m.searchKind() == searchMainKind {
			m.searchMainFocus = true
		}
		return m, nil
	case "q":
		return m.openQuitConfirm()
	case "j", "down":
		return m.move(1)
	case "k", "up":
		return m.move(-1)
	case "h":
		return m.setCollapsed(false)
	case "l":
		return m.setCollapsed(true)
	case "enter", " ", "space":
		if m.selectedCollapsible() != nil {
			k := *m.selectedCollapsible()
			return m.toggleCollapse(k)
		}
		return m, nil
	case "v":
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		m.detailOpen = !m.detailOpen
		m.searchMainFocus = false
		if m.detailOpen {
			m.detailYOffset = 0
			m.detailSeq++
			m.detailURL = pr.URL
			m.detail = nil
			m.detailErr = ""
			return m, m.loadDetailCmd(pr.URL, m.detailSeq)
		}
		return m, nil
	case "d":
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		m.diffOpen = true
		m.searchMainFocus = false
		m.diffURL = pr.URL
		m.diffLoading = true
		m.diffErr = ""
		m.diffResult = core.DiffResult{}
		m.resizeDiff()
		return m, m.loadDiffCmd(pr.URL)
	case "esc":
		if m.detailOpen {
			m.detailOpen = false
		}
		return m, nil

	// --- Task 13 action keys (SPEC 9.2) --------------------------------
	// PR-scoped keys on a feature/repo row: transient
	// "select a PR first", no core call (requirePR guard).

	case "o":
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		return m.openPR(pr)
	case "r":
		// Tree/detail focus (diff focus handled above): confirm
		// first, then re-request (footer clicks route here too).
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		return m.openRerequestConfirm(pr.URL)
	case "a":
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		m.openComposer("approve", pr.URL)
		return m, nil
	case "c":
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		return m, m.openCommentsDrawer(pr.URL)
	case "m":
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		return m.openMerge(pr)
	case "S", "shift+s":
		// SPEC 9.2: S toggles self-reviewed, Shift+S unsets. See
		// selfReviewedUnsetForKey (actions.go) for the BubbleTea
		// shift-reporting note behind the combined case.
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		unset, _ := selfReviewedUnsetForKey(key, pr.SelfReviewedAt != nil)
		return m.markSelfReviewed(pr, unset)
	case "T":
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		return m.markTeamAsked(pr)
	case "z":
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		m.overlay = overlaySnooze
		m.snoozeURL = pr.URL
		m.snoozed = pr.Snoozed
		m.snoozeCustom = false
		m.snoozeCursor = 0
		m.promptText.Reset()
		m.promptErr = ""
		return m, nil
	case "n":
		m.overlay = overlayPrompt
		m.promptKind = "new-feature-name"
		m.promptText.Reset()
		m.promptErr = ""
		return m, nil
	case "p":
		row := m.selectedRow()
		if row == nil || row.feature == "" {
			m.setNotice("select a feature first")
			return m, nil
		}
		m.overlay = overlayMulti
		m.multiKind = "add-urls"
		m.targetFeature = row.feature
		m.multiText.Reset()
		m.multiErr = ""
		return m, nil
	case "f":
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		return m.openPicker(pr)
	case "x":
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		m.overlay = overlayConfirm
		m.confirmKind = "untrack"
		m.confirmURL = pr.URL
		return m, nil
	case "A":
		row := m.selectedRow()
		if row == nil || row.feature == "" {
			m.setNotice("select a feature first")
			return m, nil
		}
		m.overlay = overlayConfirm
		m.confirmFeature = row.feature
		if m.featureArchived(row.feature) {
			m.confirmKind = "unarchive"
		} else {
			m.confirmKind = "archive"
		}
		return m, nil
	case "J", "shift+j":
		// Issue #17: move the selected row's feature down one step
		// (shifted j; plain j/k still only move the cursor).
		return m.moveFeatureRow(+1)
	case "K", "shift+k":
		return m.moveFeatureRow(-1)
	case "[":
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		return m.moveStack(pr, -1)
	case "]":
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		return m.moveStack(pr, +1)
	case "D":
		return m.openDaemon()
	case ".":
		// Queue an immediate daemon poll (issue #6); `p` inside the
		// D menu does the same. Result shows as the transient notice.
		return m.pollDaemon()
	case "L":
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		return m.openLog(pr)
	case "N":
		return m.openNotifications()
	case "u":
		return m.openCustomActions()
	case "?":
		m.overlay = overlayHelp
		m.helpOffset = 0
		return m, nil
	default:
		// Owner keybindings (SPEC 9.4): checked only after every
		// built-in, and never for a reserved key (normalisation at
		// load already rejects those; this guard keeps a stale or
		// hand-built map from ever shadowing a built-in).
		if command, ok := m.keybindings[key]; ok && !config.IsReservedKeybinding(key) {
			return m.runKeybindingCmd(key, command)
		}
		return m, nil
	}
}
