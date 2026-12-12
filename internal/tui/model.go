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
// (o, r, a, c, m, S, T, z, n, p, f, x, A, [/], D, L, ?), owner
// keybindings (SPEC 9.4), q/ctrl+c quit. `r` reconciles the Task 12
// pane-local choice with the global re-request key: with the diff
// pane open/focused, r refreshes the diff; with tree/detail focus,
// r re-requests review. PR-scoped keys on a feature/repo row show a
// transient "select a PR first" notice and call nothing. Overlay
// text survives tracking.yaml reloads (SPEC 9.3).
package tui

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/glamour"

	"pr-manager/internal/config"
	"pr-manager/internal/core"
	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
	"pr-manager/internal/store"
)

// Reader is the core surface the TUI depends on (Task 13: the Task 12
// reads plus every write/read op the action overlays call).
// *core.Service implements it; tests inject recording fakes through
// the real service's GitHubOps seam instead, so stub call logs prove
// what the TUI asked core (and core asked gh) to do.
type Reader interface {
	ListPRs(core.PRListFilter) (core.PRListView, error)
	ShowPR(core.PRRef) (core.PRShowView, error)
	DiffPR(context.Context, core.PRRef) (core.DiffResult, error)
	OpenPR(context.Context, core.PRRef) (core.OpenResult, error)
	ReRequestReview(context.Context, core.PRRef) (core.ReRequestResult, error)
	ApprovePR(context.Context, core.PRRef, core.BodyInput) (core.ReviewResult, error)
	CommentPR(context.Context, core.PRRef, core.BodyInput) (core.ReviewResult, error)
	ListPRComments(context.Context, core.PRRef) (core.CommentsView, error)
	PostTopLevelComment(context.Context, core.PRRef, core.BodyInput) (core.ReviewResult, error)
	ReplyToThread(context.Context, core.PRRef, string, core.BodyInput) (core.ReplyResult, error)
	MergePreflight(context.Context, core.PRRef) (core.MergePreflightView, error)
	MergePR(context.Context, core.PRRef, core.MergeOptions) (core.MergeResult, error)
	MarkSelfReviewed(core.PRRef, bool) (core.PRResult, error)
	MarkTeamAsked(core.PRRef) (core.PRResult, error)
	SnoozeFor(core.PRRef, time.Duration) (core.PRResult, error)
	Unsnooze(core.PRRef) (core.PRResult, error)
	SetStack(core.PRRef, int) (core.StackResult, error)
	UntrackPR(core.PRRef, bool) (core.PRResult, error)
	ArchiveFeature(string, bool) (core.FeatureResult, error)
	UnarchiveFeature(string) (core.FeatureResult, error)
	MovePR(core.PRRef, string) (core.MovePRResult, error)
	CreateFeature(string, []string) (core.FeatureResult, error)
	AddPRs(string, []string) (core.AddPRResult, error)
	ListFeatures(bool) ([]core.Feature, error)
	DaemonStatus() (core.DaemonStatusView, error)
	ActionLogTail(string, int) ([]hooks.LogEntry, error)
	LoadKeybindings() (map[string]string, error)
	HookContextForTest(core.PRRef, string) (core.HookTestContext, error)
	RunKeybinding(context.Context, string, engine.EventContext) (hooks.CommandResult, error)
}

// Options carries model construction knobs (tests override the
// poll interval and clock; production uses the defaults).
type Options struct {
	PollInterval time.Duration
	Now          func() time.Time
}

// Run starts the TUI against svc/store on the real terminal
// (alternate screen; BubbleTea restores the terminal on quit).
func Run(svc *core.Service, st *store.Store) error {
	return RunWithOptions(svc, st, Options{})
}

// RunWithOptions is Run with explicit options.
func RunWithOptions(svc *core.Service, st *store.Store, opts Options) error {
	m := New(svc, st, opts)
	p := tea.NewProgram(m, tea.WithAltScreen())
	_, err := p.Run()
	return err
}

const defaultPollInterval = 500 * time.Millisecond

// fileSig is a cheap stat fingerprint (mtime + size + existence)
// used by the freshness watch: the ticker stats the watched files
// and only a changed signature triggers a core reload.
type fileSig struct {
	mod    time.Time
	size   int64
	exists bool
}

func sigOf(path string) fileSig {
	info, err := os.Stat(path)
	if err != nil {
		return fileSig{}
	}
	return fileSig{mod: info.ModTime(), size: info.Size(), exists: true}
}

func (s fileSig) equal(o fileSig) bool {
	return s.exists == o.exists && s.size == o.size && s.mod.Equal(o.mod)
}

// --- Messages ------------------------------------------------------------

type tickMsg time.Time

// marqueeMsg drives the selected-row marquee (see stepMarquee in
// tree.go). The chain runs only while the selected row has an
// overflowing TITLE/REVIEWERS cell; the poll tickMsg starts it.
type marqueeMsg time.Time

const marqueeInterval = 150 * time.Millisecond

// marqueeDwellTicks is the pause at each end of the scroll, in
// marquee ticks (~1s at marqueeInterval).
const marqueeDwellTicks = 7

type listLoadedMsg struct {
	view            core.PRListView
	err             error
	trackingChanged bool
}

type detailLoadedMsg struct {
	url  string
	seq  int
	view core.PRShowView
	err  error
}

type diffLoadedMsg struct {
	url    string
	result core.DiffResult
	err    error
}

type commentsLoadedMsg struct {
	url  string
	seq  int
	view core.CommentsView
	err  error
}

// commentsSentMsg reports a drawer send (top-level or reply) outcome.
type commentsSentMsg struct {
	err error
}

// Model is the BubbleTea model. It is used by value (the BubbleTea
// convention); maps/slices are rebuilt rather than mutated in
// place where sharing would be unsafe.
type Model struct {
	svc          Reader
	store        *store.Store
	pollInterval time.Duration
	nowFn        func() time.Time

	width  int
	height int

	view      core.PRListView
	loaded    bool
	loadErr   string
	rows      []row
	cursor    int
	offset    int
	collapsed map[collapseKey]bool
	ui        *store.UI

	detailOpen    bool
	detail        *core.PRShowView
	detailURL     string
	detailSeq     int
	detailErr     string
	detailVP      viewport.Model
	detailYOffset int

	diffOpen    bool
	diffURL     string
	diffResult  core.DiffResult
	diffErr     string
	diffLoading bool
	diffVP      viewport.Model

	// Comments drawer (c): chat timeline + pinned bottom composer.
	commentsOpen    bool
	commentsURL     string
	commentsSeq     int
	commentsView    *core.CommentsView
	commentsErr     string
	commentsLoading bool
	commentsVP      viewport.Model
	commentsStarts  []int // first rendered line per timeline item
	commentsSel     int   // selected timeline item (scroll mode)
	commentsTyping  bool  // true = keys go to bottom box; false = scroll mode
	commentsText    textBuffer
	commentsBoxErr  string
	replyThreadID   string
	replyLabel      string

	commentsRenderCache map[string][]string
	commentsGlCache     map[int]*glamour.TermRenderer

	notice      string
	noticeTicks int

	// Selected-row marquee state (tree.go stepMarquee). marqueeFor
	// is the PR number the offset belongs to; 0 = none.
	marqueeOffset  int
	marqueeHold    int
	marqueeFor     int
	marqueeRunning bool

	// Task 13 overlay state (single modal at a time; see actions.go).
	// All of it lives in the Model so a tracking.yaml reload
	// (listLoadedMsg) preserves in-progress composer/prompt text
	// (SPEC 9.3).
	overlay overlayKind

	composerKind string // "approve" | "comment"
	composerURL  string
	composerText textBuffer
	composerErr  string

	promptKind string // "new-feature-name"
	promptText textBuffer
	promptErr  string

	multiKind          string // "new-feature-urls" | "add-urls"
	multiText          textBuffer
	multiErr           string
	pendingFeatureName string
	targetFeature      string

	snoozeURL    string
	snoozed      bool // captured at menu open (active snooze)
	snoozeCustom bool
	snoozeCursor int

	pickerItems  []string
	pickerCursor int
	pickerURL    string

	confirmKind    string // "untrack" | "archive" | "unarchive"
	confirmURL     string
	confirmFeature string

	mergeURL     string
	mergePF      *core.MergePreflightView
	mergeErr     string
	mergeLoading bool
	mergeStage   int // 0 = first confirm, 1 = stack-override confirm

	daemonStatus *core.DaemonStatusView
	daemonErr    string

	logEntries []hooks.LogEntry
	logURL     string
	logErr     string
	logOffset  int

	helpOffset int

	keybindings    map[string]string
	keybindingsErr string

	stateSig    fileSig
	trackingSig fileSig
	configSig   fileSig
}

// New builds a model reading through svc (a *core.Service in
// production). st may be nil (pure rendering tests); with a store
// the model loads ui.yaml, persists collapse toggles through it,
// and watches state/tracking mtimes.
func New(svc Reader, st *store.Store, opts Options) Model {
	interval := opts.PollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	m := Model{
		svc:          svc,
		store:        st,
		pollInterval: interval,
		nowFn:        nowFn,
		width:        80,
		height:       24,
		collapsed:    map[collapseKey]bool{},
		ui:           &store.UI{},
		diffVP:       viewport.New(80, 10),
	}
	if st != nil {
		if ui, err := st.LoadUI(); err == nil && ui != nil {
			m.ui = ui
			for _, e := range ui.Collapsed {
				m.collapsed[keyForEntry(e)] = true
			}
		}
		m.stateSig = sigOf(st.StatePath())
		m.trackingSig = sigOf(st.TrackingPath())
		m.configSig = sigOf(st.ConfigPath())
	}
	// Owner keybindings (SPEC 9.4): load normalised through core. An
	// invalid map (e.g. a reserved-key collision hand-edited in
	// after the last validate) must never crash the TUI — surface it
	// as a notice / help line and run with no custom keys until the
	// config is fixed (the tick watcher reloads on change).
	if svc != nil {
		if bindings, err := svc.LoadKeybindings(); err != nil {
			m.keybindingsErr = err.Error()
			m.notice = "config keybindings invalid: " + err.Error()
		} else {
			m.keybindings = bindings
		}
	}
	return m
}

func keyForEntry(e store.CollapsedEntry) collapseKey {
	if e.Repo == nil {
		return collapseKey{feature: e.Feature}
	}
	return collapseKey{feature: e.Feature, repo: *e.Repo, repoLevel: true}
}

func (m Model) now() time.Time { return m.nowFn().UTC() }

func (m Model) Init() tea.Cmd {
	return tea.Batch(m.loadListCmd(false), m.tickCmd())
}

func (m Model) tickCmd() tea.Cmd {
	return tea.Tick(m.pollInterval, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m Model) marqueeCmd() tea.Cmd {
	return tea.Tick(marqueeInterval, func(t time.Time) tea.Msg { return marqueeMsg(t) })
}

func (m Model) loadListCmd(trackingChanged bool) tea.Cmd {
	svc := m.svc
	return func() tea.Msg {
		view, err := svc.ListPRs(core.PRListFilter{})
		return listLoadedMsg{view: view, err: err, trackingChanged: trackingChanged}
	}
}

func (m Model) loadDetailCmd(url string, seq int) tea.Cmd {
	svc := m.svc
	return func() tea.Msg {
		view, err := svc.ShowPR(core.PRRef{Raw: url})
		return detailLoadedMsg{url: url, seq: seq, view: view, err: err}
	}
}

func (m Model) loadCommentsCmd(url string, seq int) tea.Cmd {
	svc := m.svc
	return func() tea.Msg {
		view, err := svc.ListPRComments(context.Background(), core.PRRef{Raw: url})
		return commentsLoadedMsg{url: url, seq: seq, view: view, err: err}
	}
}

func (m Model) loadDiffCmd(url string) tea.Cmd {
	svc := m.svc
	return func() tea.Msg {
		res, err := svc.DiffPR(context.Background(), core.PRRef{Raw: url})
		return diffLoadedMsg{url: url, result: res, err: err}
	}
}

// --- Update --------------------------------------------------------------

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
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
		return m, nil

	case marqueeMsg:
		if !m.stepMarquee() {
			m.marqueeRunning = false
			return m, nil
		}
		m.marqueeRunning = true
		return m, m.marqueeCmd()

	case tickMsg:
		if m.noticeTicks > 0 {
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
						m.setNotice("config keybindings invalid: " + err.Error())
					} else {
						m.keybindings = bindings
						m.keybindingsErr = ""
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
		if !m.marqueeRunning && m.selectedMarqueeOverflow() > 0 {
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
		m.applyDoneAutoCollapse()
		m.rebuildRows()
		m.restoreSelection(identity, index)
		m.ensureVisible()
		if msg.trackingChanged {
			m.notice = "tracking.yaml reloaded"
			// ~10 ticks of visibility (5s at the default
			// interval); any keypress also dismisses it.
			m.noticeTicks = 10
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
			m.setNotice("send failed: " + msg.err.Error())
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
			m.setNotice(fmt.Sprintf("%s failed: %s", msg.kind, msg.err.Error()))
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
			m.setNotice(fmt.Sprintf("keybinding %s failed: %s", msg.key, msg.err.Error()))
		case msg.result.Error != "":
			m.setNotice(fmt.Sprintf("keybinding %s failed: %s", msg.key, msg.result.Error))
		case msg.result.TimedOut:
			m.setNotice(fmt.Sprintf("keybinding %s failed: timed out", msg.key))
		case msg.result.ExitCode != 0:
			m.setNotice(fmt.Sprintf("keybinding %s failed: exit %d", msg.key, msg.result.ExitCode))
		default:
			m.setNotice(fmt.Sprintf("keybinding %s ok", msg.key))
		}
		return m, nil

	case tea.KeyMsg:
		// A fast typist (or a scripted pty write) can deliver
		// several runes in one KeyMsg ("jj"); fold them into
		// sequential single-key updates so batched input behaves
		// exactly like separate keypresses. Text overlays are the
		// exception: there a multi-rune message is typed/pasted
		// text and must be inserted verbatim, not folded.
		if msg.Type == tea.KeyRunes && len(msg.Runes) > 1 && !msg.Paste && !m.overlayIsText() && !m.commentsIsTyping() {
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
	case "q":
		return m, tea.Quit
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
		// Tree/detail focus (diff focus handled above): re-request.
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		return m.reRequest(pr)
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
	case "L":
		pr, ok := m.requirePR()
		if !ok {
			m.selectPRFirst()
			return m, nil
		}
		return m.openLog(pr)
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

// openComposer opens the approve/comment textarea overlay (SPEC 9.5).
func (m *Model) openComposer(kind, url string) {
	m.overlay = overlayComposer
	m.composerKind = kind
	m.composerURL = url
	m.composerText.Reset()
	m.composerErr = ""
}

// openPR runs core OpenPR (`gh pr view --web`) off-thread.
func (m Model) openPR(pr *core.PRListEntry) (tea.Model, tea.Cmd) {
	svc := m.svc
	if svc == nil {
		m.setNotice("open failed: no core service")
		return m, nil
	}
	ref := core.PRRef{Raw: pr.URL}
	label := prLabel(pr.URL)
	return m, actionCmd("open", false, func() (string, error) {
		if _, err := svc.OpenPR(context.Background(), ref); err != nil {
			return "", err
		}
		return "opened " + label + " in browser", nil
	})
}

// reRequest runs core ReRequestReview (tree/detail-focus `r`).
func (m Model) reRequest(pr *core.PRListEntry) (tea.Model, tea.Cmd) {
	svc := m.svc
	if svc == nil {
		m.setNotice("re-request failed: no core service")
		return m, nil
	}
	ref := core.PRRef{Raw: pr.URL}
	label := prLabel(pr.URL)
	return m, actionCmd("re-request", true, func() (string, error) {
		res, err := svc.ReRequestReview(context.Background(), ref)
		if err != nil {
			return "", err
		}
		// Name both reviewer kinds that were POSTed (users then
		// teams, one gh POST per kind — SPEC 11).
		parts := []string{}
		if len(res.Users) > 0 {
			parts = append(parts, "users "+strings.Join(res.Users, ", "))
		}
		if len(res.Teams) > 0 {
			parts = append(parts, "teams "+strings.Join(res.Teams, ", "))
		}
		return fmt.Sprintf("re-requested review on %s (%s)", label, strings.Join(parts, ", ")), nil
	})
}

// openMerge opens the merge modal and loads the LIVE core preflight
// (SPEC 12) off-thread; the modal states render from mergePF.
func (m Model) openMerge(pr *core.PRListEntry) (tea.Model, tea.Cmd) {
	m.overlay = overlayMerge
	m.mergeURL = pr.URL
	m.mergePF = nil
	m.mergeErr = ""
	m.mergeLoading = true
	m.mergeStage = 0
	svc := m.svc
	url := pr.URL
	if svc == nil {
		m.mergeLoading = false
		m.mergeErr = "no core service"
		return m, nil
	}
	ref := core.PRRef{Raw: url}
	return m, func() tea.Msg {
		pf, err := svc.MergePreflight(context.Background(), ref)
		return mergePreflightMsg{url: url, pf: pf, err: err}
	}
}

// markSelfReviewed sets (unset=false) or unsets (unset=true) the
// self-reviewed flag via core.
func (m Model) markSelfReviewed(pr *core.PRListEntry, unset bool) (tea.Model, tea.Cmd) {
	svc := m.svc
	if svc == nil {
		m.setNotice("self-reviewed failed: no core service")
		return m, nil
	}
	ref := core.PRRef{Raw: pr.URL}
	label := prLabel(pr.URL)
	return m.runSyncAction("self-reviewed", func() (string, error) {
		res, err := svc.MarkSelfReviewed(ref, unset)
		if err != nil {
			return "", err
		}
		if unset {
			return "self-reviewed unset " + label, nil
		}
		if res.Noop {
			return "already self-reviewed " + label, nil
		}
		return "self-reviewed " + label, nil
	})
}

// markTeamAsked stamps team_asked_at=now via core.
func (m Model) markTeamAsked(pr *core.PRListEntry) (tea.Model, tea.Cmd) {
	svc := m.svc
	if svc == nil {
		m.setNotice("team-asked failed: no core service")
		return m, nil
	}
	ref := core.PRRef{Raw: pr.URL}
	label := prLabel(pr.URL)
	return m.runSyncAction("team-asked", func() (string, error) {
		if _, err := svc.MarkTeamAsked(ref); err != nil {
			return "", err
		}
		return "team-asked " + label + " now", nil
	})
}

// moveStack moves the PR one stack position up (-1, `[`) or down
// (+1, `]`) via core SetStack (which renumbers the group).
func (m Model) moveStack(pr *core.PRListEntry, delta int) (tea.Model, tea.Cmd) {
	target := pr.Stack + delta
	if target < 1 {
		m.setNotice("already at top of stack")
		return m, nil
	}
	if pr.StackTotal > 0 && target > pr.StackTotal {
		m.setNotice("already at bottom of stack")
		return m, nil
	}
	svc := m.svc
	if svc == nil {
		m.setNotice("stack failed: no core service")
		return m, nil
	}
	ref := core.PRRef{Raw: pr.URL}
	label := prLabel(pr.URL)
	return m.runSyncAction("stack", func() (string, error) {
		res, err := svc.SetStack(ref, target)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("stack %s now %d/%d", label, res.PR.Stack, len(res.Stack)), nil
	})
}

// openPicker loads the move-feature item list through core and opens
// the picker overlay.
func (m Model) openPicker(pr *core.PRListEntry) (tea.Model, tea.Cmd) {
	if m.svc == nil {
		m.setNotice("move failed: no core service")
		return m, nil
	}
	features, err := m.svc.ListFeatures(false)
	if err != nil {
		m.setNotice("move failed: " + err.Error())
		return m, nil
	}
	m.overlay = overlayPicker
	m.pickerURL = pr.URL
	m.pickerItems = nil
	m.pickerCursor = 0
	for i, f := range features {
		m.pickerItems = append(m.pickerItems, f.Name)
		if f.Name == pr.Feature {
			m.pickerCursor = i
		}
	}
	return m, nil
}

// openDaemon loads the file-based daemon status through core and
// opens the D menu. Display + CLI hints only (SPEC 6): this never
// installs, uninstalls or restarts launchd.
func (m Model) openDaemon() (tea.Model, tea.Cmd) {
	m.overlay = overlayDaemon
	m.daemonStatus = nil
	m.daemonErr = ""
	if m.svc == nil {
		m.daemonErr = "no core service"
		return m, nil
	}
	status, err := m.svc.DaemonStatus()
	if err != nil {
		m.daemonErr = err.Error()
		return m, nil
	}
	st := status
	m.daemonStatus = &st
	return m, nil
}

// openLog loads the actions.log tail for the selected PR through
// core (hooks ReadTail) and opens the read-only L pane.
func (m Model) openLog(pr *core.PRListEntry) (tea.Model, tea.Cmd) {
	m.overlay = overlayLog
	m.logURL = pr.URL
	m.logEntries = nil
	m.logErr = ""
	m.logOffset = 0
	if m.svc == nil {
		m.logErr = "no core service"
		return m, nil
	}
	entries, err := m.svc.ActionLogTail(pr.URL, 50)
	if err != nil {
		m.logErr = err.Error()
		return m, nil
	}
	m.logEntries = entries
	return m, nil
}

func (m Model) updateDiffKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "q":
		return m, tea.Quit
	case "d", "esc":
		// Close returns focus to the tree.
		m.diffOpen = false
		m.diffLoading = false
		return m, nil
	case "r":
		// Pane-local diff refresh: while the diff pane is
		// open/focused r refreshes the diff; with tree/detail
		// focus r re-requests review (SPEC 9.2 reconciliation).
		if m.diffURL != "" {
			m.diffLoading = true
			m.diffErr = ""
			return m, m.loadDiffCmd(m.diffURL)
		}
		return m, nil
	case "j", "down":
		m.diffVP.LineDown(1)
		return m, nil
	case "k", "up":
		m.diffVP.LineUp(1)
		return m, nil
	default:
		// Let the viewport handle paging/mousewheel; all other
		// keys (incl. Task 13 write keys) are ignored.
		var cmd tea.Cmd
		m.diffVP, cmd = m.diffVP.Update(msg)
		return m, cmd
	}
}

func (m Model) move(delta int) (tea.Model, tea.Cmd) {
	if len(m.rows) == 0 {
		return m, nil
	}
	m.cursor += delta
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.cursor >= len(m.rows) {
		m.cursor = len(m.rows) - 1
	}
	m.ensureVisible()
	if m.detailOpen {
		if pr := m.selectedPR(); pr != nil {
			m.detailSeq++
			m.detailURL = pr.URL
			m.detail = nil
			m.detailErr = ""
			m.detailYOffset = 0
			return m, m.loadDetailCmd(pr.URL, m.detailSeq)
		}
		// Selection left the PRs: the pane shows its hint.
		m.detail = nil
		m.detailURL = ""
		m.detailErr = ""
	}
	if m.commentsOpen {
		if pr := m.selectedPR(); pr != nil {
			m.commentsSeq++
			m.commentsURL = pr.URL
			m.commentsView = nil
			m.commentsErr = ""
			m.commentsSel = -1 // latest once loaded
			m.commentsLoading = true
			m.resizeComments()
			return m, m.loadCommentsCmd(pr.URL, m.commentsSeq)
		}
		m.commentsView = nil
		m.commentsURL = ""
		m.commentsErr = ""
	}
	return m, nil
}

// setCollapsed collapses (expand=false, the h key) or expands
// (expand=true, the l key) the selected feature/repo row.
func (m Model) setCollapsed(expand bool) (tea.Model, tea.Cmd) {
	k := m.selectedCollapsible()
	if k == nil {
		return m, nil
	}
	if expand {
		delete(m.collapsed, *k)
	} else {
		m.collapsed[*k] = true
	}
	m.persistUI()
	identity, _ := m.selectedIdentity()
	index := m.cursor
	m.rebuildRows()
	m.restoreSelection(identity, index)
	m.ensureVisible()
	return m, nil
}

func (m Model) toggleCollapse(k collapseKey) (tea.Model, tea.Cmd) {
	if m.collapsed[k] {
		delete(m.collapsed, k)
	} else {
		m.collapsed[k] = true
	}
	m.persistUI()
	identity, _ := m.selectedIdentity()
	index := m.cursor
	m.rebuildRows()
	m.restoreSelection(identity, index)
	m.ensureVisible()
	return m, nil
}

// resizeDiff sizes the diff viewport to the current diff pane
// geometry (see layoutHeights).
func (m *Model) resizeDiff() {
	vpW, vpH := m.diffViewportSize()
	m.diffVP.Width = vpW
	m.diffVP.Height = vpH
}

func (m Model) effectiveWidth() int {
	if m.width <= 0 {
		return 80
	}
	return m.width
}

func (m Model) effectiveHeight() int {
	if m.height <= 0 {
		return 24
	}
	return m.height
}

// persistUI writes the collapsed set (structured entries,
// sorted deterministically) to ui.yaml through the store.
func (m *Model) persistUI() {
	if m.store == nil || m.ui == nil {
		return
	}
	if m.collapsed == nil {
		m.collapsed = map[collapseKey]bool{}
	}
	m.ui.Collapsed = collapsedEntries(m.collapsed)
	_ = m.store.SaveUI(m.ui)
}

func collapsedEntries(c map[collapseKey]bool) []store.CollapsedEntry {
	keys := make([]collapseKey, 0, len(c))
	for k, on := range c {
		if on {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].feature != keys[j].feature {
			return keys[i].feature < keys[j].feature
		}
		if keys[i].repoLevel != keys[j].repoLevel {
			return !keys[i].repoLevel // feature-level first
		}
		return keys[i].repo < keys[j].repo
	})
	out := make([]store.CollapsedEntry, 0, len(keys))
	for _, k := range keys {
		if k.repoLevel {
			repo := k.repo
			out = append(out, store.CollapsedEntry{Feature: k.feature, Repo: &repo})
		} else {
			out = append(out, store.CollapsedEntry{Feature: k.feature, Repo: nil})
		}
	}
	return out
}

// applyDoneAutoCollapse implements SPEC 9.1's "Done features
// auto-collapse on becoming Done (once)": a Done feature not yet
// in ui.DoneAutoCollapsed gains a persisted feature-level
// collapsed entry and is recorded; a feature that is not Done is
// removed from the record (re-armed for its next Done transition).
// A user re-expanding a Done feature therefore stays expanded
// across restarts until it leaves and re-enters Done.
func (m *Model) applyDoneAutoCollapse() {
	if m.ui == nil {
		m.ui = &store.UI{}
	}
	if m.collapsed == nil {
		m.collapsed = map[collapseKey]bool{}
	}
	seen := map[string]bool{}
	for _, name := range m.ui.DoneAutoCollapsed {
		seen[name] = true
	}
	present := map[string]bool{}
	changed := false
	for _, f := range m.view.Features {
		present[f.Name] = true
		switch {
		case f.Done && !seen[f.Name]:
			m.collapsed[collapseKey{feature: f.Name}] = true
			seen[f.Name] = true
			changed = true
		case !f.Done && seen[f.Name]:
			delete(seen, f.Name)
			changed = true
		}
	}
	// Prune records for features no longer in the (non-archived)
	// tree so a recreated feature starts fresh.
	for name := range seen {
		if !present[name] {
			delete(seen, name)
			changed = true
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	if !equalStrings(names, m.ui.DoneAutoCollapsed) {
		changed = true
	}
	m.ui.DoneAutoCollapsed = names
	if changed {
		m.persistUI()
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
