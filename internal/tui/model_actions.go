package tui

import (
	"context"
	"errors"
	"fmt"
	tea "github.com/charmbracelet/bubbletea"
	"pr-manager/internal/core"
	"pr-manager/internal/daemon"
	"strings"
)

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
		m.setErrorNotice("open failed: no core service")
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

// reRequestURL runs core ReRequestReview off-thread. Called
// only from the rerequest confirm (actions.go confirmKey);
// the tree/detail `r` key and footer click open that confirm
// first and never call this directly.
func (m Model) reRequestURL(url string) (tea.Model, tea.Cmd) {
	svc := m.svc
	if svc == nil {
		m.setErrorNotice("re-request failed: no core service")
		return m, nil
	}
	ref := core.PRRef{Raw: url}
	label := prLabel(url)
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
		m.setErrorNotice("self-reviewed failed: no core service")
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
		m.setErrorNotice("team-asked failed: no core service")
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
		m.setErrorNotice("stack failed: no core service")
		return m, nil
	}
	ref := core.PRRef{Raw: pr.URL}
	label := prLabel(pr.URL)
	return m.runSyncAction("stack", func() (string, error) {
		res, err := svc.SetStack(ref, target)
		if err != nil {
			return "", err
		}
		numbered := 0
		for _, v := range res.Stack {
			if v.Stack > 0 {
				numbered++
			}
		}
		if res.PR.Stack == 0 {
			return fmt.Sprintf("stack %s now — (independent)", label), nil
		}
		return fmt.Sprintf("stack %s now %d/%d", label, res.PR.Stack, numbered), nil
	})
}

// moveFeatureRow moves the selected row's feature one step up (-1,
// K) or down (+1, J) in the persisted sequence via core MoveFeature,
// which saves immediately. Works from any row of the feature.
// At the visible top/bottom edge it is a no-op notice.
func (m Model) moveFeatureRow(delta int) (tea.Model, tea.Cmd) {
	row := m.selectedRow()
	if row == nil || row.feature == "" {
		m.setNotice("select a feature first")
		return m, nil
	}
	idx := -1
	for i, f := range m.view.Features {
		if f.Name == row.feature {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.setNotice("select a feature first")
		return m, nil
	}
	if delta < 0 && idx == 0 {
		m.setNotice("already at top")
		return m, nil
	}
	if delta > 0 && idx == len(m.view.Features)-1 {
		m.setNotice("already at bottom")
		return m, nil
	}
	svc := m.svc
	if svc == nil {
		m.setErrorNotice("move feature failed: no core service")
		return m, nil
	}
	name := row.feature
	next := ""
	if idx+delta >= 0 && idx+delta < len(m.view.Features) {
		next = m.view.Features[idx+delta].Name
	}
	// runSyncAction persists (MoveFeature writes immediately),
	// then reloads; selection identity restores onto the moved
	// feature, so the cursor follows it.
	return m.runSyncAction("move feature", func() (string, error) {
		res, err := svc.MoveFeature(name, delta)
		if err != nil {
			return "", err
		}
		if res.Noop {
			edge := "bottom"
			if delta < 0 {
				edge = "top"
			}
			return fmt.Sprintf("%q already at %s", name, edge), nil
		}
		if delta < 0 {
			return fmt.Sprintf("moved %q up (above %q)", name, next), nil
		}
		return fmt.Sprintf("moved %q down (below %q)", name, next), nil
	})
}

// openPicker loads the move-feature item list through core and opens
// the picker overlay.
func (m Model) openPicker(pr *core.PRListEntry) (tea.Model, tea.Cmd) {
	if m.svc == nil {
		m.setErrorNotice("move failed: no core service")
		return m, nil
	}
	features, err := m.svc.ListFeatures(false)
	if err != nil {
		m.setErrorNotice("move failed: " + err.Error())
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

// pollDaemon queues an immediate poll on the running daemon through
// core (SIGUSR1; issue #6) and shows the outcome as the transient
// notice. Synchronous: the signal is a local syscall, and the poll
// result itself arrives later via the state.yaml watcher reload.
func (m Model) pollDaemon() (Model, tea.Cmd) {
	if m.svc == nil {
		m.setErrorNotice("daemon poll failed: no core service")
		return m, nil
	}
	pid, err := m.svc.PollDaemon()
	switch {
	case err == nil:
		m.setNotice(fmt.Sprintf("daemon poll queued (pid %d)", pid))
	case errors.Is(err, daemon.ErrNotRunning):
		m.setErrorNotice(err.Error()) // already prefixed "daemon not running: …"
	default:
		m.setErrorNotice("daemon poll failed: " + err.Error())
	}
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
