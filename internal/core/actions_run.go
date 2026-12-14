package core

import (
	"errors"
	"fmt"
	"strings"

	"pr-manager/internal/config"
	"pr-manager/internal/daemon"
	"pr-manager/internal/engine"
	"pr-manager/internal/hooks"
	"pr-manager/internal/store"
)

// Manual-action enqueue (issue #26, SPEC 8.8): the writer resolves
// the winning definition, builds the row context, merges vars, and
// renders the template NOW (confirm/enqueue time). The daemon later
// executes the frozen snapshot verbatim and re-resolves nothing.
// Unset-var / rendered-empty outcomes become skip-marker queue
// entries (the daemon writes their actions.log record at drain);
// the caller still sees the skip notice immediately.

// ActionRunReceipt is the successful-enqueue result (modelled on
// `daemon poll`): action, winning level, row identity, queued.
type ActionRunReceipt struct {
	Action  string `json:"action"`
	Level   string `json:"level"`
	PRURL   string `json:"pr_url,omitempty"`
	Feature string `json:"feature,omitempty"`
	Queued  bool   `json:"queued"`
	// Outcome/Var describe a skip-marker enqueue (nothing will run):
	// "skipped_unset_var" (Var set) or "skipped_empty".
	Outcome string `json:"outcome,omitempty"`
	Var     string `json:"var,omitempty"`
}

// PreparedActionRun is a resolved+rendered action ready to enqueue
// (or to show in a confirm overlay). Entry is a run snapshot, or a
// skip-marker when Type is daemon.QueueEntrySkip.

type PreparedActionRun struct {
	Entry   daemon.QueuedAction
	Confirm bool
	// Rendered is the display payload: the rendered command, or
	// "title\nbody" for notify actions (title line first).
	Rendered string
	Level    string
	Name     string
}

// Skipped reports whether this preview is a skip-marker (unset var
// or rendered-empty): nothing will execute, so no confirm gate.
func (p PreparedActionRun) Skipped() bool { return p.Entry.Type == daemon.QueueEntrySkip }

func daemonNotRunningError() error {
	return usageError("daemon_not_running",
		"daemon is not running; the action was not queued",
		"Start the daemon with 'pr-manager daemon start', then retry")
}

// CheckDaemonRunning reports daemon_not_running unless the pidfile
// records a live PID.
func (s *Service) CheckDaemonRunning() error {
	if err := s.requireStore(); err != nil {
		return err
	}
	pid, present, err := daemon.ReadPIDFile(s.Store.DaemonPIDPath())
	if err != nil || !present || pid <= 0 || !store.PIDAlive(pid) {
		return daemonNotRunningError()
	}
	return nil
}

func actionNotFoundRunError(name string, effective []EffectiveAction) error {
	msg := fmt.Sprintf("action %q not found for this row", name)
	var names []string
	for _, ea := range effective {
		names = append(names, ea.Name)
	}
	if len(names) > 0 {
		msg += fmt.Sprintf("; available actions: %s", strings.Join(names, ", "))
	}
	return usageError("action_not_found", msg, "Run list-actions to see the effective actions for this row")
}

func confirmationRunError(name, rendered string) error {
	return &Error{
		Code:     ConfirmationRequiredCode,
		Message:  fmt.Sprintf("action %q requires confirmation", name),
		Hint:     fmt.Sprintf("re-run with --yes to execute: %s", rendered),
		ExitCode: 4,
	}
}

// mergedActionVars merges var scopes nearer-wins and applies the
// runtime drop rule (same as poll snapshots).
func mergedActionVars(scopes ...store.VarMap) store.VarMap {
	kept, _ := config.DropInvalidVars(config.MergeVars(scopes...))
	return kept
}

func resolvedVarStrings(vars store.VarMap) map[string]string {
	out := make(map[string]string, len(vars))
	for k, node := range vars {
		if v, err := store.RenderVarValue(node); err == nil {
			out[k] = v
		}
	}
	return out
}

// prepareAction renders one effective action against a row context
// into a queue entry (run snapshot or skip-marker).
func (s *Service) prepareAction(ea EffectiveAction, ectx engine.EventContext, vars store.VarMap, cfg store.Config) (PreparedActionRun, error) {
	ectx.Event = engine.EventAction
	if ectx.ConfigDir == "" {
		ectx.ConfigDir = s.Store.Dir
	}
	entry := daemon.QueuedAction{
		SchemaVersion: 1,
		Type:          daemon.QueueEntryRun,
		Action:        ea.Name,
		Level:         ea.Level,
		On:            ea.Config.On,
		PRURL:         ectx.PRURL,
		Feature:       ectx.Feature,
		Context:       ectx,
		Vars:          resolvedVarStrings(vars),
		EnqueuedAt:    s.now(),
	}
	ac := ea.Config
	prepared := PreparedActionRun{Entry: entry, Confirm: ac.Confirm, Level: ea.Level, Name: ea.Name}
	if ac.Notify != nil {
		entry.Kind = "notify"
		entry.NotifyTitle = ac.Notify.Title
		entry.NotifyBody = ac.Notify.Body
		renderedTitle, renderedBody, err := hooks.RenderPlainPair(ac.Notify.Title, ac.Notify.Body, ectx, vars)
		if err != nil {
			var unset *hooks.UnsetVarError
			if errors.As(err, &unset) {
				entry.Type = daemon.QueueEntrySkip
				entry.Outcome = hooks.OutcomeSkippedUnsetVar
				entry.Var = unset.Var
				prepared.Entry = entry
				prepared.Rendered = ""
				return prepared, nil
			}
			return PreparedActionRun{}, usageError("action_render_failed",
				fmt.Sprintf("action %q cannot be rendered: %v", ea.Name, err),
				"Fix the action template in config.yaml/tracking.yaml")
		}
		entry.RenderedTitle = hooks.EffectiveNotifyTitle(renderedTitle)
		entry.RenderedBody = renderedBody
		if strings.TrimSpace(renderedBody) == "" {
			entry.Type = daemon.QueueEntrySkip
			entry.Outcome = hooks.OutcomeSkippedEmpty
			prepared.Entry = entry
			return prepared, nil
		}
		prepared.Rendered = entry.RenderedTitle + "\n" + renderedBody
		prepared.Entry = entry
		return prepared, nil
	}
	entry.Kind = "command"
	entry.Command = ac.Command
	entry.TimeoutSeconds = store.EffectiveTimeoutSeconds(store.HookConfig{
		Command: ac.Command, TimeoutSeconds: ac.TimeoutSeconds,
	}, cfg)
	rendered, err := hooks.Render(ac.Command, ectx, vars)
	if err != nil {
		var unset *hooks.UnsetVarError
		if errors.As(err, &unset) {
			entry.Type = daemon.QueueEntrySkip
			entry.Outcome = hooks.OutcomeSkippedUnsetVar
			entry.Var = unset.Var
			prepared.Entry = entry
			return prepared, nil
		}
		return PreparedActionRun{}, usageError("action_render_failed",
			fmt.Sprintf("action %q cannot be rendered: %v", ea.Name, err),
			"Fix the action template in config.yaml/tracking.yaml")
	}
	entry.RenderedCommand = rendered
	prepared.Rendered = rendered
	prepared.Entry = entry
	return prepared, nil
}

// PrepareActionRunForPR resolves and renders one action for a PR
// row (preview; no daemon check, no enqueue). Manual {{reviewer}}
// is the first pending reviewer (snapshot ReviewRequests order);
// a never-polled PR renders from tracked fields + vars with
// GitHub placeholders empty. Merged/closed PRs are refused.
func (s *Service) PrepareActionRunForPR(ref PRRef, name string) (PreparedActionRun, error) {
	if err := s.requireStore(); err != nil {
		return PreparedActionRun{}, err
	}
	resolved, err := s.Resolve(ref)
	if err != nil {
		return PreparedActionRun{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return PreparedActionRun{}, err
	}
	feat, _, found := findFeatureDecoded(tr, resolved.Feature)
	if !found {
		return PreparedActionRun{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	if feat.Archived {
		return PreparedActionRun{}, usageError("action_row_ineligible",
			fmt.Sprintf("feature %q is archived; its actions cannot run", resolved.Feature),
			"Unarchive the feature first")
	}
	var prEntry *store.TrackedPR
	for i := range feat.PRs {
		if feat.PRs[i].URL == resolved.PR.URL {
			prEntry = &feat.PRs[i]
			break
		}
	}
	if prEntry == nil {
		return PreparedActionRun{}, usageError("pr_not_found", fmt.Sprintf("no tracked PR matches %q", ref.Raw), "")
	}
	cfg, err := s.loadGlobalConfigLenient()
	if err != nil {
		return PreparedActionRun{}, err
	}
	effective := EffectiveActions(cfg.Actions, feat.Actions, prEntry.Actions, "pr")
	ea, ok := FindEffectiveAction(effective, name)
	if !ok {
		return PreparedActionRun{}, actionNotFoundRunError(name, effective)
	}
	htc, err := s.HookContextForTest(ref, string(engine.EventAction))
	if err != nil {
		return PreparedActionRun{}, err
	}
	ectx := htc.Context
	if ectx.Status == engine.StatusMerged || ectx.Status == engine.StatusClosed {
		return PreparedActionRun{}, usageError("action_row_ineligible",
			fmt.Sprintf("PR %s is %s; its actions cannot run", resolved.PR.URL, ectx.Status),
			"Pick an action on an open PR row")
	}
	// Manual {{reviewer}} (issue #26 N2): first pending reviewer.
	ectx.Reviewer = ""
	if len(ectx.Reviewers) > 0 {
		ectx.Reviewer = ectx.Reviewers[0]
	}
	vars := mergedActionVars(cfg.Vars, feat.Vars, prEntry.Vars)
	return s.prepareAction(ea, ectx, vars, cfg)
}

// PrepareActionRunForFeature resolves and renders one action for a
// feature row (preview). Archived features are refused.
func (s *Service) PrepareActionRunForFeature(featureName, name string) (PreparedActionRun, error) {
	if err := s.requireStore(); err != nil {
		return PreparedActionRun{}, err
	}
	tr, err := s.loadTrackingDecoded()
	if err != nil {
		return PreparedActionRun{}, err
	}
	feat, _, found := findFeatureDecoded(tr, featureName)
	if !found {
		return PreparedActionRun{}, featureNotFoundError(featureName, tr)
	}
	if feat.Archived {
		return PreparedActionRun{}, usageError("action_row_ineligible",
			fmt.Sprintf("feature %q is archived; its actions cannot run", featureName),
			"Unarchive the feature first")
	}
	cfg, err := s.loadGlobalConfigLenient()
	if err != nil {
		return PreparedActionRun{}, err
	}
	effective := EffectiveActions(cfg.Actions, feat.Actions, nil, "feature")
	ea, ok := FindEffectiveAction(effective, name)
	if !ok {
		return PreparedActionRun{}, actionNotFoundRunError(name, effective)
	}
	counts, _ := s.featureCounts(feat)
	ectx := counts.Stamp(engine.EventContext{
		Event:     engine.EventAction,
		Feature:   featureName,
		ConfigDir: s.Store.Dir,
	})
	vars := mergedActionVars(cfg.Vars, feat.Vars)
	return s.prepareAction(ea, ectx, vars, cfg)
}

// EnqueuePreparedAction writes the prepared entry to the queue and
// wakes the daemon (best effort: a failed wake leaves the entry
// queued for the next cycle — the receipt still says queued).
func (s *Service) EnqueuePreparedAction(p PreparedActionRun) (ActionRunReceipt, error) {
	if err := s.requireStore(); err != nil {
		return ActionRunReceipt{}, err
	}
	// The expiry/drain-order clock starts at enqueue, not at
	// preview: a confirm overlay left open must not eat the bound.
	p.Entry.EnqueuedAt = s.now()
	if err := daemon.EnqueueAction(s.Store.Dir, p.Entry); err != nil {
		return ActionRunReceipt{}, err
	}
	_, _ = s.PollDaemon()
	receipt := ActionRunReceipt{
		Action: p.Name, Level: p.Level, Queued: true,
		PRURL: p.Entry.PRURL, Feature: p.Entry.Feature,
		Outcome: p.Entry.Outcome, Var: p.Entry.Var,
	}
	return receipt, nil
}

// checkConfirmGate refuses an unconfirmed confirm:true preview.
// Skip-marker previews (unset var / rendered-empty) never gate:
// nothing will execute, and the skip must surface immediately.
func checkConfirmGate(p PreparedActionRun, confirmed bool) error {
	if p.Entry.Type == daemon.QueueEntrySkip {
		return nil
	}
	if p.Confirm && !confirmed {
		return confirmationRunError(p.Name, p.Rendered)
	}
	return nil
}

// RunPreparedAction enqueues an already-previewed snapshot exactly
// as rendered (what the owner confirmed is what runs): daemon
// liveness first, then the confirm gate, then enqueue.
func (s *Service) RunPreparedAction(p PreparedActionRun, confirmed bool) (ActionRunReceipt, error) {
	if err := s.CheckDaemonRunning(); err != nil {
		return ActionRunReceipt{}, err
	}
	if err := checkConfirmGate(p, confirmed); err != nil {
		return ActionRunReceipt{}, err
	}
	return s.EnqueuePreparedAction(p)
}

// RunActionForPR enqueues one named action for a PR row. Order:
// daemon liveness first (daemon_not_running), then resolution/
// eligibility/render, then the confirm gate (exit 4), then enqueue.
func (s *Service) RunActionForPR(ref PRRef, name string, confirmed bool) (ActionRunReceipt, error) {
	if err := s.CheckDaemonRunning(); err != nil {
		return ActionRunReceipt{}, err
	}
	p, err := s.PrepareActionRunForPR(ref, name)
	if err != nil {
		return ActionRunReceipt{}, err
	}
	if err := checkConfirmGate(p, confirmed); err != nil {
		return ActionRunReceipt{}, err
	}
	return s.EnqueuePreparedAction(p)
}

// RunActionForFeature enqueues one named action for a feature row
// (same gate order as RunActionForPR).
func (s *Service) RunActionForFeature(featureName, name string, confirmed bool) (ActionRunReceipt, error) {
	if err := s.CheckDaemonRunning(); err != nil {
		return ActionRunReceipt{}, err
	}
	p, err := s.PrepareActionRunForFeature(featureName, name)
	if err != nil {
		return ActionRunReceipt{}, err
	}
	if err := checkConfirmGate(p, confirmed); err != nil {
		return ActionRunReceipt{}, err
	}
	return s.EnqueuePreparedAction(p)
}
