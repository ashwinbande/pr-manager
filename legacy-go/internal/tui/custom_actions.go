package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"pr-manager/internal/core"
)

// Custom-actions menu (u, issue #26, SPEC 8.8/9.2): lists the
// effective named actions for the selected row (PR row: on=pr;
// feature row: on=feature), alphabetical with the winning level
// marked. Picking one enqueues it for the daemon (rendered at
// enqueue time in core); confirm:true actions first show the
// rendered payload in the generic confirm overlay. Mouse never
// confirms (overlays are zoneNone; footer clicks only open).

// openCustomActions opens the menu for the selected row. Repo rows
// and empty trees refuse with a notice (actions are never offered
// on repo rows — their context would be wrong).
func (m Model) openCustomActions() (tea.Model, tea.Cmd) {
	r := m.selectedRow()
	if r == nil {
		m.setNotice("select a feature or PR row first")
		return m, nil
	}
	if m.svc == nil {
		m.setErrorNotice("custom actions failed: no core service")
		return m, nil
	}
	var view core.ActionsView
	var err error
	switch r.kind {
	case rowPR:
		view, err = m.svc.ListPRActions(core.PRRef{Raw: r.pr.URL})
		m.customURL = r.pr.URL
		m.customFeature = r.feature
	case rowFeature:
		view, err = m.svc.ListFeatureActions(r.feature)
		m.customURL = ""
		m.customFeature = r.feature
	default: // rowRepo
		m.setNotice("custom actions are not offered on repo rows — pick a feature or PR row")
		return m, nil
	}
	if err != nil {
		// Core errors carry their message; screen it as a notice.
		m.setErrorNotice(fmt.Sprintf("custom actions failed: %s", err.Error()))
		return m, nil
	}
	m.customActions = view.Actions
	m.customCursor = 0
	m.customName = ""
	m.customRendered = ""
	m.overlay = overlayCustomActions
	return m, nil
}

func (m Model) customActionsKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	key := msg.String()
	switch key {
	case "esc", "q":
		m.closeOverlay()
		m.setNotice("custom actions cancelled")
		return m, nil
	case "j", "down":
		if m.customCursor < len(m.customActions)-1 {
			m.customCursor++
		}
	case "k", "up":
		if m.customCursor > 0 {
			m.customCursor--
		}
	case "enter":
		if len(m.customActions) == 0 {
			m.setNotice("no custom actions for this row")
			return m, nil
		}
		picked := m.customActions[m.customCursor]
		url, feature := m.customURL, m.customFeature
		// Prepare once: the previewed snapshot is the exact entry
		// enqueued (confirm overlay shows it; `y` runs it verbatim).
		if m.svc == nil {
			m.setErrorNotice("custom action failed: no core service")
			return m, nil
		}
		var prepared core.PreparedActionRun
		var err error
		if url != "" {
			prepared, err = m.svc.PrepareActionRunForPR(core.PRRef{Raw: url}, picked.Name)
		} else {
			prepared, err = m.svc.PrepareActionRunForFeature(feature, picked.Name)
		}
		if err != nil {
			m.setErrorNotice(fmt.Sprintf("action %s failed: %s", picked.Name, err.Error()))
			return m, nil
		}
		if picked.Confirm && !prepared.Skipped() {
			m.customName = picked.Name
			m.customRendered = prepared.Rendered
			m.customPrepared = prepared
			m.customPreparedSet = true
			m.overlay = overlayConfirm
			m.confirmKind = "custom-action"
			m.confirmURL = url
			m.confirmFeature = feature
			return m, nil
		}
		// confirm:false, or a skip-marker preview (nothing runs):
		// enqueue at once, skip notice shows immediately.
		return m.runPreparedNow(prepared)
	}
	return m, nil
}

// runPreparedNow enqueues one prepared snapshot verbatim
// (daemon liveness + confirm gate inside core) and notices it.
func (m Model) runPreparedNow(prepared core.PreparedActionRun) (tea.Model, tea.Cmd) {
	if m.svc == nil {
		m.setErrorNotice("custom action failed: no core service")
		return m, nil
	}
	svc := m.svc
	name := prepared.Name
	m.closeOverlay()
	return m.runSyncAction("custom action", func() (string, error) {
		receipt, err := svc.RunPreparedAction(prepared, true)
		if err != nil {
			return "", err
		}
		if receipt.Outcome != "" {
			detail := receipt.Outcome
			if receipt.Var != "" {
				detail += " " + receipt.Var
			}
			return fmt.Sprintf("action %s skipped: %s", name, detail), nil
		}
		return fmt.Sprintf("action %s queued for %s", name, receipt.Level), nil
	})
}

// customActionLines renders the menu (picker shape).
func (m Model) customActionLines(width int) []string {
	target := m.customFeature
	if m.customURL != "" {
		target = prLabel(m.customURL)
	}
	lines := []string{fmt.Sprintf("custom actions for %s — j/k choose · Enter run · Esc cancel", target)}
	if len(m.customActions) == 0 {
		lines = append(lines, "(none defined for this row — add one with `pr-manager config add-action` / `feature add-action` / `pr add-action`)")
		return lines
	}
	for i, a := range m.customActions {
		cursor := "  "
		if i == m.customCursor {
			cursor = "› "
		}
		confirm := ""
		if a.Confirm {
			confirm = " [confirm]"
		}
		lines = append(lines, fmt.Sprintf("%s%s [%s]%s", cursor, a.Name, a.Level, confirm))
	}
	return lines
}

// customActionConfirmLines renders the confirm:true payload.
func (m Model) customActionConfirmLines() []string {
	name := m.customName
	body := m.customRendered
	lines := []string{fmt.Sprintf("run custom action %q?", name)}
	for _, l := range strings.Split(body, "\n") {
		lines = append(lines, l)
	}
	lines = append(lines, "daemon runs it in the background · y confirm · esc cancel")
	return lines
}
