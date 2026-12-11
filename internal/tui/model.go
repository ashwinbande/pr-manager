// Package tui is the BubbleTea tree UI (SPEC sections 9.1-9.3;
// coverage for Task 12 = tree, detail pane, diff pane, freshness).
//
// Parity rule (SPEC section 10.1): the TUI reads and acts only
// through internal/core (ListPRs / ShowPR / DiffPR) — never through
// store decoding or engine derivation directly, so its output
// cannot drift from `prtui pr list` / `pr show`. The one store
// exception is ui.yaml (TUI-owned view state, SPEC section 4.3)
// plus stat-only mtime watching of state.yaml/tracking.yaml.
//
// Task 12 keys (navigation/view only): j/k/arrows move,
// h/l/Enter/Space collapse/expand, v detail pane, d diff pane,
// pane-local r (diff refresh while the diff pane is open; Task 13
// wires the global r re-request key and will reconcile this — the
// pane-local choice is deliberate: in the tree `r` stays the
// Task 13 re-request key, so it must not refresh here), q and
// ctrl+c quit. Every Task 13 write-action key (o r a c m S T z n p
// f x A [ ] D L ...) is intentionally unhandled and ignored
// quietly in this task.
package tui

import (
	"context"
	"os"
	"sort"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"

	"prtui/internal/core"
	"prtui/internal/store"
)

// Reader is the core read/diff surface the TUI depends on.
// *core.Service implements it; tests inject recording fakes
// through the real service's GitHubOps seam instead.
type Reader interface {
	ListPRs(core.PRListFilter) (core.PRListView, error)
	ShowPR(core.PRRef) (core.PRShowView, error)
	DiffPR(context.Context, core.PRRef) (core.DiffResult, error)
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

	detailOpen bool
	detail     *core.PRShowView
	detailURL  string
	detailSeq  int
	detailErr  string

	diffOpen    bool
	diffURL     string
	diffResult  core.DiffResult
	diffErr     string
	diffLoading bool
	diffVP      viewport.Model

	notice      string
	noticeTicks int

	stateSig    fileSig
	trackingSig fileSig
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
		m.ensureVisible()
		return m, nil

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
		}
		// SPEC 9.3: cheap stat only on the ticker; a change
		// re-reads through core. The next tick is always chained.
		if changed {
			return m, tea.Batch(m.loadListCmd(trackingChanged), m.tickCmd())
		}
		return m, m.tickCmd()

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
		}
		if m.detailOpen {
			if pr := m.selectedPR(); pr != nil {
				m.detailSeq++
				m.detailURL = pr.URL
				return m, m.loadDetailCmd(pr.URL, m.detailSeq)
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

	case tea.KeyMsg:
		// A fast typist (or a scripted pty write) can deliver
		// several runes in one KeyMsg ("jj"); fold them into
		// sequential single-key updates so batched input behaves
		// exactly like separate keypresses.
		if msg.Type == tea.KeyRunes && len(msg.Runes) > 1 {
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
	m.notice = ""
	m.noticeTicks = 0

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
		m.detailOpen = !m.detailOpen
		if m.detailOpen {
			if pr := m.selectedPR(); pr != nil {
				m.detailSeq++
				m.detailURL = pr.URL
				m.detail = nil
				m.detailErr = ""
				return m, m.loadDetailCmd(pr.URL, m.detailSeq)
			}
		}
		return m, nil
	case "d":
		if pr := m.selectedPR(); pr != nil {
			m.diffOpen = true
			m.diffURL = pr.URL
			m.diffLoading = true
			m.diffErr = ""
			m.diffResult = core.DiffResult{}
			m.resizeDiff()
			return m, m.loadDiffCmd(pr.URL)
		}
		return m, nil
	case "esc":
		if m.detailOpen {
			m.detailOpen = false
		}
		return m, nil
	default:
		// Task 13 write-action keys (o r a c m S T z n p f x A [ ]
		// D L) and everything else unknown: ignored quietly.
		return m, nil
	}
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
		// Pane-local diff refresh (Task 12 decision, see the
		// package doc): only while the diff pane is open.
		// Task 13's global r re-request key will reconcile.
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
			return m, m.loadDetailCmd(pr.URL, m.detailSeq)
		}
		// Selection left the PRs: the pane shows its hint.
		m.detail = nil
		m.detailURL = ""
		m.detailErr = ""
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
	_, diffH := m.layoutHeights()
	vpH := diffH - 1 // header line
	if vpH < 1 {
		vpH = 1
	}
	m.diffVP.Width = m.effectiveWidth()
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
