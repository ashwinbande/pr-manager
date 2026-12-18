package core

import (
	"os"
	"syscall"
	"testing"

	"pr-manager/internal/daemon"
	"pr-manager/internal/store"
)

func act(name, on, cmd string) store.ActionConfig {
	return store.ActionConfig{Name: name, On: on, Command: cmd}
}

func TestEffectiveActionsPrecedenceAndApplicability(t *testing.T) {
	global := []store.ActionConfig{act("ping", "pr", "g"), act("both", "pr", "g"), act("featonly", "feature", "g")}
	feature := []store.ActionConfig{act("both", "pr", "f"), act("shave", "feature", "f")}
	pr := []store.ActionConfig{act("both", "pr", "p"), act("shave", "feature", "p")}

	prRow := EffectiveActions(global, feature, pr, "pr")
	got := map[string]EffectiveAction{}
	for _, ea := range prRow {
		got[ea.Name] = ea
	}
	if got["both"].Level != "pr" || got["both"].Config.Command != "p" {
		t.Errorf("both = %+v, want pr-level p", got["both"])
	}
	if _, ok := got["featonly"]; ok {
		t.Errorf("featonly (on:feature) offered on PR row")
	}
	if _, ok := got["shave"]; ok {
		// feature-level shave is on:feature (not applicable); the
		// unreachable PR-entry on:feature copy never offers either.
		t.Errorf("shave offered on PR row: %+v", got["shave"])
	}
	if got["ping"].Level != "global" {
		t.Errorf("ping = %+v, want global", got["ping"])
	}

	featRow := EffectiveActions(global, feature, nil, "feature")
	gotF := map[string]EffectiveAction{}
	for _, ea := range featRow {
		gotF[ea.Name] = ea
	}
	if ea, ok := gotF["shave"]; !ok || ea.Level != "feature" {
		t.Errorf("shave on feature row = %+v ok=%v, want feature", ea, ok)
	}
	if _, ok := gotF["ping"]; ok {
		t.Errorf("ping (on:pr) offered on feature row")
	}
	// Alphabetical order.
	for i := 1; i < len(prRow); i++ {
		if prRow[i-1].Name > prRow[i].Name {
			t.Errorf("prRow not alphabetical: %v", prRow)
		}
	}
}

func TestEffectiveActionsDuplicateFirstWinsAndInvalidSkipped(t *testing.T) {
	global := []store.ActionConfig{
		act("dup", "pr", "first"),
		act("dup", "pr", "second"),
		act("bad name!", "pr", "x"),
		act("badon", "nope", "x"),
		{Name: "bothkinds", On: "pr", Command: "x", Notify: &store.NotifyConfig{Body: "y"}},
		{Name: "neither", On: "pr"},
	}
	eff := EffectiveActions(global, nil, nil, "pr")
	if len(eff) != 1 || eff[0].Name != "dup" || eff[0].Config.Command != "first" {
		t.Errorf("effective = %+v, want only dup=first", eff)
	}
}

const actionsTracking = `tracking_version: 1
features:
  - name: Feat
    archived: false
    prs:
      - url: https://github.com/owner/my-app/pull/7002
        stack: 1
`

func TestActionWritersRoundTripAllLevels(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.TrackingPath(), actionsTracking)
	writeFile(t, s.ConfigPath(), "config_version: 1\n")

	in := ActionInput{Name: "ping-reviewer", On: "pr", HookInput: HookInput{Command: "slack {{reviewers}}", CommandSet: true}}
	if _, err := svc.AddGlobalAction(in); err != nil {
		t.Fatalf("AddGlobalAction: %v", err)
	}
	if r, err := svc.AddGlobalAction(in); err != nil || !r.Noop {
		t.Errorf("identical global add = %+v err=%v, want noop", r, err)
	}
	diff := in
	diff.HookInput.Command = "other"
	if _, err := svc.AddGlobalAction(diff); err == nil {
		t.Errorf("different same-name global add = nil error, want action_exists")
	}
	if _, err := svc.AddFeatureAction("Feat", ActionInput{Name: "delete-workspace", On: "feature", Confirm: true, HookInput: HookInput{Command: "orca delete {{vars.ws}}", CommandSet: true}}); err != nil {
		t.Fatalf("AddFeatureAction: %v", err)
	}
	if _, err := svc.AddPRAction(PRRef{Raw: backend7002}, ActionInput{Name: "local", On: "feature", HookInput: HookInput{Command: "x", CommandSet: true}}); err == nil {
		t.Errorf("pr add-action on:feature = nil error, want unreachable rejection")
	}
	if _, err := svc.AddPRAction(PRRef{Raw: backend7002}, ActionInput{Name: "local", On: "pr", HookInput: HookInput{Command: "x", CommandSet: true}}); err != nil {
		t.Fatalf("AddPRAction: %v", err)
	}
	// PR list: global + pr-entry effective, pr-entry wins its name.
	view, err := svc.ListPRActions(PRRef{Raw: backend7002})
	if err != nil {
		t.Fatalf("ListPRActions: %v", err)
	}
	names := map[string]string{}
	for _, a := range view.Actions {
		names[a.Name] = a.Level
	}
	if names["ping-reviewer"] != "global" || names["local"] != "pr" {
		t.Errorf("pr list levels = %v, want ping=global local=pr", names)
	}
	if _, ok := names["delete-workspace"]; ok {
		t.Errorf("on:feature action listed on PR row")
	}
	// Remove last global action: block key deleted.
	if _, err := svc.RemoveGlobalAction("ping-reviewer"); err != nil {
		t.Fatalf("RemoveGlobalAction: %v", err)
	}
	if got := readFile(t, s.ConfigPath()); contains(got, "actions:") {
		t.Errorf("config still has actions block after last removal:\n%s", got)
	}
	// Feature list shows delete-workspace only.
	fv, err := svc.ListFeatureActions("Feat")
	if err != nil {
		t.Fatalf("ListFeatureActions: %v", err)
	}
	if len(fv.Actions) != 1 || fv.Actions[0].Name != "delete-workspace" || !fv.Actions[0].Confirm {
		t.Errorf("feature list = %+v", fv.Actions)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func liveDaemonPidfile(t *testing.T, s *store.Store) {
	t.Helper()
	writeFile(t, s.DaemonPIDPath(), itoa(os.Getpid())+"\n")
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

func noSignalService(svc *Service) {
	svc.Signal = func(pid int, sig syscall.Signal) error { return nil }
}

func TestRunActionDaemonDownRefuses(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.TrackingPath(), actionsTracking)
	writeFile(t, s.ConfigPath(), "config_version: 1\n")
	noSignalService(svc)
	_, err := svc.RunActionForPR(PRRef{Raw: backend7002}, "anything", true)
	ce, ok := err.(*Error)
	if !ok || ce.Code != "daemon_not_running" || ce.ExitCode != 2 {
		t.Errorf("err = %v, want daemon_not_running/2", err)
	}
	entries, _, lerr := daemon.ListQueuedActions(s.Dir)
	if lerr != nil || len(entries) != 0 {
		t.Errorf("queue = %v err=%v, want empty", entries, lerr)
	}
}

func TestRunActionConfirmGateAndEnqueue(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.TrackingPath(), actionsTracking)
	writeFile(t, s.ConfigPath(), "config_version: 1\n")
	noSignalService(svc)
	liveDaemonPidfile(t, s)
	if _, err := svc.AddFeatureAction("Feat", ActionInput{Name: "delete-workspace", On: "feature", Confirm: true, HookInput: HookInput{Command: "orca delete {{feature}}", CommandSet: true}}); err != nil {
		t.Fatalf("add: %v", err)
	}
	_, err := svc.RunActionForFeature("Feat", "delete-workspace", false)
	ce, ok := err.(*Error)
	if !ok || ce.Code != "confirmation_required" || ce.ExitCode != 4 {
		t.Fatalf("unconfirmed err = %v, want confirmation_required/4", err)
	}
	if ce.Message != `action "delete-workspace" requires confirmation` {
		t.Errorf("message = %q", ce.Message)
	}
	if !contains(ce.Hint, "orca delete") {
		t.Errorf("hint = %q, want rendered command", ce.Hint)
	}
	entries, _, _ := daemon.ListQueuedActions(s.Dir)
	if len(entries) != 0 {
		t.Fatalf("unconfirmed enqueue wrote %d entries", len(entries))
	}
	receipt, err := svc.RunActionForFeature("Feat", "delete-workspace", true)
	if err != nil {
		t.Fatalf("confirmed run: %v", err)
	}
	if !receipt.Queued || receipt.Level != "feature" || receipt.Feature != "Feat" {
		t.Errorf("receipt = %+v", receipt)
	}
	entries, _, _ = daemon.ListQueuedActions(s.Dir)
	if len(entries) != 1 || entries[0].Action.RenderedCommand != "orca delete 'Feat'" {
		t.Errorf("queued = %+v", entries)
	}
}

func TestRunActionUnsetVarSkipMarker(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.TrackingPath(), actionsTracking)
	writeFile(t, s.ConfigPath(), "config_version: 1\n")
	noSignalService(svc)
	liveDaemonPidfile(t, s)
	if _, err := svc.AddFeatureAction("Feat", ActionInput{Name: "needs-ws", On: "feature", HookInput: HookInput{Command: "orca delete {{vars.workspace_id}}", CommandSet: true}}); err != nil {
		t.Fatalf("add: %v", err)
	}
	receipt, err := svc.RunActionForFeature("Feat", "needs-ws", true)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if receipt.Outcome != "skipped_unset_var" || receipt.Var != "workspace_id" {
		t.Errorf("receipt = %+v, want skipped_unset_var/workspace_id", receipt)
	}
	entries, _, _ := daemon.ListQueuedActions(s.Dir)
	if len(entries) != 1 || entries[0].Action.Type != daemon.QueueEntrySkip {
		t.Errorf("queued = %+v, want one skip marker", entries)
	}
}

func TestRunActionNotFound(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.TrackingPath(), actionsTracking)
	writeFile(t, s.ConfigPath(), "config_version: 1\n")
	noSignalService(svc)
	liveDaemonPidfile(t, s)
	_, err := svc.RunActionForFeature("Feat", "nope", true)
	ce, ok := err.(*Error)
	if !ok || ce.Code != "action_not_found" || ce.ExitCode != 2 {
		t.Errorf("err = %v, want action_not_found/2", err)
	}
}

func TestInvalidNearestDefinitionShadowsLowerLevel(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	// Feature-level ping is kind-invalid (both kinds): it must shadow
	// the valid global ping — neither listed nor run (acceptance #3).
	writeFile(t, s.TrackingPath(), `tracking_version: 1
features:
  - name: Feat
    archived: false
    actions:
      - name: ping
        on: pr
        command: echo feature
        notify:
          body: hi
    prs:
      - url: https://github.com/owner/my-app/pull/7002
        stack: 1
`)
	writeFile(t, s.ConfigPath(), "config_version: 1\nactions:\n  - name: ping\n    on: pr\n    command: echo global\n")
	view, err := svc.ListPRActions(PRRef{Raw: backend7002})
	if err != nil {
		t.Fatalf("ListPRActions: %v", err)
	}
	for _, a := range view.Actions {
		if a.Name == "ping" {
			t.Errorf("invalid feature ping offered via global fallback: %+v", a)
		}
	}
}

func TestPrepareReviewerIsFirstPending(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.TrackingPath(), actionsTracking)
	writeFile(t, s.ConfigPath(), "config_version: 1\nactions:\n  - name: ping\n    on: pr\n    command: echo {{reviewer}} {{reviewers}}\n")
	writeFile(t, s.StatePath(), `state_version: 1
generated_at: 2026-12-11T10:00:00Z
prs:
  "https://github.com/owner/my-app/pull/7002":
    snapshot:
      number: 7002
      title: "t"
      url: "https://github.com/owner/my-app/pull/7002"
      state: OPEN
      reviewRequests:
        - kind: User
          login: carol
        - kind: Team
          slug: backend-reviewers
    cr_reviewers: ["alice"]
`)
	p, err := svc.PrepareActionRunForPR(PRRef{Raw: backend7002}, "ping")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if p.Entry.Context.Reviewer != "carol" {
		t.Errorf("reviewer = %q, want carol (first pending)", p.Entry.Context.Reviewer)
	}
	if got := p.Rendered; !contains(got, "'carol'") || !contains(got, "'carol,backend-reviewers'") {
		t.Errorf("rendered = %q, want carol + carol,backend-reviewers", got)
	}
	if contains(p.Rendered, "alice") {
		t.Errorf("rendered leaks cr_reviewers: %q", p.Rendered)
	}
	// CR-only: no pending requests -> reviewer/reviewers empty.
	writeFile(t, s.StatePath(), `state_version: 1
generated_at: 2026-12-11T10:00:00Z
prs:
  "https://github.com/owner/my-app/pull/7002":
    snapshot:
      number: 7002
      title: "t"
      url: "https://github.com/owner/my-app/pull/7002"
      state: OPEN
    cr_reviewers: ["alice"]
`)
	p, err = svc.PrepareActionRunForPR(PRRef{Raw: backend7002}, "ping")
	if err != nil {
		t.Fatalf("Prepare CR-only: %v", err)
	}
	if p.Entry.Context.Reviewer != "" || contains(p.Rendered, "alice") {
		t.Errorf("CR-only reviewer=%q rendered=%q, want empty", p.Entry.Context.Reviewer, p.Rendered)
	}
}

func TestConfirmUnsetVarSkipsGateAndEnqueuesMarker(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.TrackingPath(), actionsTracking)
	writeFile(t, s.ConfigPath(), "config_version: 1\n")
	noSignalService(svc)
	liveDaemonPidfile(t, s)
	if _, err := svc.AddFeatureAction("Feat", ActionInput{Name: "needs-ws", On: "feature", Confirm: true, HookInput: HookInput{Command: "orca delete {{vars.workspace_id}}", CommandSet: true}}); err != nil {
		t.Fatalf("add: %v", err)
	}
	// No --yes: a skip-marker preview never gates; marker enqueued.
	receipt, err := svc.RunActionForFeature("Feat", "needs-ws", false)
	if err != nil {
		t.Fatalf("run unconfirmed skip: %v", err)
	}
	if receipt.Outcome != "skipped_unset_var" {
		t.Errorf("receipt = %+v, want skipped_unset_var", receipt)
	}
}

func TestBogusOnNearestDefinitionShadows(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.TrackingPath(), `tracking_version: 1
features:
  - name: Feat
    archived: false
    actions:
      - name: ping
        command: echo feature-broken
    prs:
      - url: https://github.com/owner/my-app/pull/7002
        stack: 1
`)
	writeFile(t, s.ConfigPath(), "config_version: 1\nactions:\n  - name: ping\n    on: pr\n    command: echo global\n")
	view, err := svc.ListPRActions(PRRef{Raw: backend7002})
	if err != nil {
		t.Fatalf("ListPRActions: %v", err)
	}
	for _, a := range view.Actions {
		if a.Name == "ping" {
			t.Errorf("bogus-on feature ping fell through to global: %+v", a)
		}
	}
}
