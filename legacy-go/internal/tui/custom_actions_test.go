package tui

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"pr-manager/internal/core"
	"pr-manager/internal/daemon"
	"pr-manager/internal/store"
)

// Custom-actions menu (issue #26): `u` lists effective actions for
// the row; confirm:true shows the rendered payload and enqueues
// only after `y`; confirm:false enqueues at once.

func customActionsModel(t *testing.T) (Model, *core.Service, *store.Store) {
	t.Helper()
	svc, st, _ := newFixture(t, baseTime, "")
	// Global confirm action + feature action via core writers.
	if _, err := svc.AddGlobalAction(core.ActionInput{
		Name: "delete-workspace", On: "feature", Confirm: true,
		HookInput: core.HookInput{Command: "orca workspace delete {{feature}}", CommandSet: true},
	}); err != nil {
		t.Fatalf("AddGlobalAction: %v", err)
	}
	if _, err := svc.AddFeatureAction("Entity resolution", core.ActionInput{
		Name:      "ping-reviewer",
		On:        "pr",
		HookInput: core.HookInput{Command: "slack {{reviewers}}", CommandSet: true},
	}); err != nil {
		t.Fatalf("AddFeatureAction: %v", err)
	}
	svc.Signal = func(pid int, sig syscall.Signal) error { return nil }
	writeFixtureFile(t, st.DaemonPIDPath(), itoaPID(os.Getpid())+"\n")
	m := New(svc, st, Options{PollInterval: 50 * time.Millisecond, Now: func() time.Time { return baseTime }})
	view, err := svc.ListPRs(core.PRListFilter{})
	if err != nil {
		t.Fatalf("ListPRs: %v", err)
	}
	m.view = view
	m.loaded = true
	m.rebuildRows()
	return m, svc, st
}

func itoaPID(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func keyRunes(s string) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)}
}

func TestCustomActionsMenuFeatureRowConfirmFlow(t *testing.T) {
	m, _, st := customActionsModel(t)
	// Cursor starts on the first feature row ("Entity resolution").
	if m.selectedRow() == nil || m.selectedRow().kind != rowFeature {
		t.Fatalf("selected row = %+v, want feature row", m.selectedRow())
	}
	updated, _ := m.Update(keyRunes("u"))
	m = updated.(Model)
	if m.overlay != overlayCustomActions {
		t.Fatalf("overlay = %v, want custom actions", m.overlay)
	}
	lines := strings.Join(m.customActionLines(80), "\n")
	if !strings.Contains(lines, "delete-workspace [global] [confirm]") {
		t.Errorf("menu lines = %q, want delete-workspace global+confirm", lines)
	}
	if strings.Contains(lines, "ping-reviewer") {
		t.Errorf("on:pr action listed on feature row: %q", lines)
	}
	// Enter on the confirm:true action: confirm overlay with rendered payload.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	if m.overlay != overlayConfirm || m.confirmKind != "custom-action" {
		t.Fatalf("overlay/kind = %v/%q, want custom-action confirm", m.overlay, m.confirmKind)
	}
	if !strings.Contains(m.customRendered, "orca workspace delete") {
		t.Errorf("rendered = %q", m.customRendered)
	}
	if entries, _, _ := daemon.ListQueuedActions(st.Dir); len(entries) != 0 {
		t.Fatalf("queued before yes: %d entries", len(entries))
	}
	// esc cancels: still nothing queued.
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	m = updated.(Model)
	if entries, _, _ := daemon.ListQueuedActions(st.Dir); len(entries) != 0 {
		t.Fatalf("queued after esc: %d entries", len(entries))
	}
	// Reopen, enter, y: enqueued.
	updated, _ = m.Update(keyRunes("u"))
	m = updated.(Model)
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	updated, _ = m.Update(keyRunes("y"))
	m = updated.(Model)
	entries, _, _ := daemon.ListQueuedActions(st.Dir)
	if len(entries) != 1 || entries[0].Action.Action != "delete-workspace" {
		t.Fatalf("queued after y = %+v", entries)
	}
	_ = filepath.Join
}

func TestCustomActionsMenuRepoRowRefused(t *testing.T) {
	m, _, _ := customActionsModel(t)
	// Move to a repo row: feature row -> repo row is one `l`/enter away;
	// simulate by selecting the repo row directly.
	for i, r := range m.rows {
		if r.kind == rowRepo {
			m.cursor = i
			break
		}
	}
	if m.selectedRow() == nil || m.selectedRow().kind != rowRepo {
		t.Skip("fixture has no repo row")
	}
	updated, _ := m.Update(keyRunes("u"))
	m = updated.(Model)
	if m.overlay == overlayCustomActions {
		t.Errorf("menu opened on repo row")
	}
	if !strings.Contains(m.notice, "repo rows") {
		t.Errorf("notice = %q, want repo-row refusal", m.notice)
	}
}

func TestCustomActionsMenuPRRowImmediateRun(t *testing.T) {
	m, _, st := customActionsModel(t)
	// Select a PR row.
	for i, r := range m.rows {
		if r.kind == rowPR {
			m.cursor = i
			break
		}
	}
	if m.selectedPR() == nil {
		t.Fatal("no PR row selected")
	}
	updated, _ := m.Update(keyRunes("u"))
	m = updated.(Model)
	if m.overlay != overlayCustomActions {
		t.Fatalf("overlay = %v, want custom actions", m.overlay)
	}
	lines := strings.Join(m.customActionLines(80), "\n")
	if !strings.Contains(lines, "ping-reviewer [feature]") {
		t.Errorf("menu = %q, want ping-reviewer [feature] on PR row", lines)
	}
	if strings.Contains(lines, "delete-workspace") {
		t.Errorf("on:feature action listed on PR row: %q", lines)
	}
	// confirm:false -> Enter enqueues immediately (no overlay between).
	updated, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m = updated.(Model)
	entries, _, _ := daemon.ListQueuedActions(st.Dir)
	if len(entries) != 1 || entries[0].Action.Action != "ping-reviewer" {
		t.Fatalf("queued = %+v, want ping-reviewer", entries)
	}
	if entries[0].Action.PRURL == "" {
		t.Errorf("queued entry missing pr_url: %+v", entries[0].Action)
	}
}
