package tui

import (
	"context"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"pr-manager/internal/core"
	"pr-manager/internal/store"
	"time"
)

// Run starts the TUI against svc/store on the real terminal
// (alternate screen; BubbleTea restores the terminal on quit).
func Run(svc *core.Service, st *store.Store) error {
	return RunWithOptions(svc, st, Options{})
}

// RunWithOptions is Run with explicit options.
func RunWithOptions(svc *core.Service, st *store.Store, opts Options) error {
	m := New(svc, st, opts)
	p := tea.NewProgram(m, tea.WithAltScreen(), tea.WithMouseCellMotion())
	_, err := p.Run()
	return err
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
			m.setErrorNotice("config keybindings invalid: " + err.Error())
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
