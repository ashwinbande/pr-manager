package core

import (
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

func writeConfigWithDefaults(t *testing.T, s *store.Store, defaultsYAML string) {
	t.Helper()
	content := "config_version: 1\nrepos:\n  - name: delightiq/diq-backend\n" + defaultsYAML
	writeFile(t, s.ConfigPath(), content)
}

const defaultsTemplateYAML = `defaults:
  hooks:
    pr_merged:
      - notify: {body: "Merged {{pr_url}}"}
    review_approved:
      - command: "echo approved"
  schedules:
    daily_nudge:
      cron: "0 9 * * 1-5"
      actions:
        - command: "echo nudge"
  vars:
    repo_path: /work/backend
    lucky: 007
  stamps:
    self_reviewed: true
    snooze: 24h
`

func trackedPR(t *testing.T, svc *Service, feature, url string) store.TrackedPR {
	t.Helper()
	tr, err := svc.loadTrackingDecoded()
	if err != nil {
		t.Fatalf("loadTracking: %v", err)
	}
	f, _, ok := findFeatureDecoded(tr, feature)
	if !ok {
		t.Fatalf("feature %q not found", feature)
	}
	for _, pr := range f.PRs {
		if pr.URL == url {
			return pr
		}
	}
	t.Fatalf("PR %s not found in feature %q (PRs: %+v)", url, feature, f.PRs)
	return store.TrackedPR{}
}

func featureEntry(t *testing.T, svc *Service, name string) store.TrackingFeature {
	t.Helper()
	tr, err := svc.loadTrackingDecoded()
	if err != nil {
		t.Fatalf("loadTracking: %v", err)
	}
	f, _, ok := findFeatureDecoded(tr, name)
	if !ok {
		t.Fatalf("feature %q not found", name)
	}
	return f
}

func TestDefaultsCopyOnAdd(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeConfigWithDefaults(t, s, defaultsTemplateYAML)
	mustCreate(t, svc, "feat")

	res, err := svc.AddPRsWithOptions("feat", []string{backend7002}, AddPRsOptions{WithDefaults: true})
	if err != nil {
		t.Fatalf("AddPRs: %v", err)
	}
	rep := res.DefaultsApplied[backend7002]
	if rep == nil {
		t.Fatalf("DefaultsApplied missing: %+v", res)
	}
	if len(rep.Hooks) != 2 || len(rep.Schedules) != 1 || len(rep.Vars) != 2 || len(rep.Stamps) != 2 {
		t.Errorf("report = %+v, want 2 hooks/1 schedule/2 vars/2 stamps", rep)
	}
	pr := trackedPR(t, svc, "feat", backend7002)
	// Hooks landed at pr scope; command timeout materialized (30 default).
	merged := pr.Hooks["pr_merged"]
	if len(merged) != 1 || merged[0].Notify == nil || merged[0].Notify.Body != "Merged {{pr_url}}" {
		t.Errorf("pr_merged hooks = %+v", merged)
	}
	approved := pr.Hooks["review_approved"]
	if len(approved) != 1 || approved[0].Command != "echo approved" {
		t.Fatalf("review_approved hooks = %+v", approved)
	}
	if approved[0].TimeoutSeconds == nil || *approved[0].TimeoutSeconds != 30 {
		t.Errorf("copied command timeout = %v, want materialized 30", approved[0].TimeoutSeconds)
	}
	// Schedule + vars + stamps copied.
	if _, ok := pr.Schedules["daily_nudge"]; !ok {
		t.Errorf("daily_nudge schedule missing: %+v", pr.Schedules)
	}
	if got := pr.Vars["repo_path"].Value; got != "/work/backend" {
		t.Errorf("repo_path var = %q", got)
	}
	if got := pr.Vars["lucky"].Value; got != "007" {
		t.Errorf("lucky var = %q, want verbatim 007", got)
	}
	if pr.SelfReviewedAt == nil || !pr.SelfReviewedAt.Equal(baseTime) {
		t.Errorf("self_reviewed_at = %v, want %v", pr.SelfReviewedAt, baseTime)
	}
	wantSnooze := baseTime.Add(24 * time.Hour)
	if pr.SnoozedUntil == nil || !pr.SnoozedUntil.Equal(wantSnooze) {
		t.Errorf("snoozed_until = %v, want %v", pr.SnoozedUntil, wantSnooze)
	}
	// Feature entry carries nothing (pr scope only).
	f := featureEntry(t, svc, "feat")
	if len(f.Hooks) > 0 || len(f.Schedules) > 0 || len(f.Vars) > 0 {
		t.Errorf("feature entry polluted by defaults copy: hooks=%v schedules=%v vars=%v", f.Hooks, f.Schedules, f.Vars)
	}
}

func TestDefaultsTimeoutMaterializedFromHookDefaults(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.ConfigPath(), `config_version: 1
repos:
  - name: delightiq/diq-backend
hook_defaults:
  timeout_seconds: 45
defaults:
  hooks:
    review_approved:
      - command: "echo approved"
`)
	mustCreate(t, svc, "feat")
	if _, err := svc.AddPRsWithOptions("feat", []string{backend7002}, AddPRsOptions{WithDefaults: true}); err != nil {
		t.Fatalf("AddPRs: %v", err)
	}
	pr := trackedPR(t, svc, "feat", backend7002)
	h := pr.Hooks["review_approved"][0]
	if h.TimeoutSeconds == nil || *h.TimeoutSeconds != 45 {
		t.Errorf("timeout = %v, want hook_defaults 45 materialized", h.TimeoutSeconds)
	}
}

func TestDefaultsSnapshotImmutableAfterTemplateEdit(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeConfigWithDefaults(t, s, defaultsTemplateYAML)
	mustCreate(t, svc, "feat")
	if _, err := svc.AddPRsWithOptions("feat", []string{backend7002}, AddPRsOptions{WithDefaults: true}); err != nil {
		t.Fatalf("AddPRs: %v", err)
	}
	before := trackedPR(t, svc, "feat", backend7002)
	// Edit the template: different command, different var value.
	writeConfigWithDefaults(t, s, `defaults:
  hooks:
    review_approved:
      - command: "echo DIFFERENT"
  vars:
    repo_path: /elsewhere
`)
	after := trackedPR(t, svc, "feat", backend7002)
	if after.Hooks["review_approved"][0].Command != before.Hooks["review_approved"][0].Command {
		t.Errorf("template edit retuned copied hook: %q -> %q", before.Hooks["review_approved"][0].Command, after.Hooks["review_approved"][0].Command)
	}
	if after.Vars["repo_path"].Value != "/work/backend" {
		t.Errorf("template edit changed copied var: %q", after.Vars["repo_path"].Value)
	}
}

func TestDefaultsNotCopiedWithoutOptIn(t *testing.T) {
	// The TUI seam: core adds without WithDefaults copy nothing
	// even when a template exists (CLI layer opts in).
	svc, s, _ := newTestService(t, baseTime)
	writeConfigWithDefaults(t, s, defaultsTemplateYAML)
	mustCreate(t, svc, "feat")
	if _, err := svc.AddPRsWithOptions("feat", []string{backend7002}, AddPRsOptions{}); err != nil {
		t.Fatalf("AddPRs: %v", err)
	}
	pr := trackedPR(t, svc, "feat", backend7002)
	if len(pr.Hooks) > 0 || len(pr.Schedules) > 0 || len(pr.Vars) > 0 || pr.SelfReviewedAt != nil || pr.SnoozedUntil != nil {
		t.Errorf("plain core add copied defaults (TUI parity broken): %+v", pr)
	}
}

func TestDefaultsExplicitWins(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeConfigWithDefaults(t, s, `defaults:
  hooks:
    review_approved:
      - command: "echo approved"
  schedules:
    daily_nudge:
      cron: "0 9 * * 1-5"
      actions:
        - command: "echo nudge"
  vars:
    repo_path: /from/defaults
    a-b: "from-defaults"
`)
	mustCreate(t, svc, "feat")
	cmd := "echo approved"
	timeout := 60
	vars, err := ParseVarAssignments([]VarFlagInput{
		{Raw: "repo_path=/from/explicit"},
		{Raw: "a_b=from-explicit"},
	})
	if err != nil {
		t.Fatalf("ParseVarAssignments: %v", err)
	}
	res, err := svc.AddPRsWithOptions("feat", []string{backend7002}, AddPRsOptions{
		WithDefaults: true,
		Vars:         vars,
		Hooks:        []HookSpec{{Event: "review_approved", Command: &cmd, TimeoutSeconds: &timeout}},
		Schedules: []ScheduleSpec{{
			Name:    "daily_nudge",
			Cron:    "0 10 * * *",
			Actions: []ScheduleActionSpec{{Command: &cmd}},
		}},
	})
	if err != nil {
		t.Fatalf("AddPRs: %v", err)
	}
	pr := trackedPR(t, svc, "feat", backend7002)
	// One hook, explicit timeout wins.
	approved := pr.Hooks["review_approved"]
	if len(approved) != 1 {
		t.Fatalf("review_approved hooks = %+v, want exactly 1 (explicit)", approved)
	}
	if approved[0].TimeoutSeconds == nil || *approved[0].TimeoutSeconds != 60 {
		t.Errorf("explicit timeout = %v, want 60", approved[0].TimeoutSeconds)
	}
	// Explicit schedule wins by name (no merge).
	if got := pr.Schedules["daily_nudge"].Cron; got != "0 10 * * *" {
		t.Errorf("schedule cron = %q, want explicit", got)
	}
	// Explicit var wins same key; env-colliding defaults var skipped.
	if got := pr.Vars["repo_path"].Value; got != "/from/explicit" {
		t.Errorf("repo_path = %q, want explicit", got)
	}
	if _, ok := pr.Vars["a-b"]; ok {
		t.Errorf("a-b defaults var should be skipped (env collision with explicit a_b): %+v", pr.Vars)
	}
	rep := res.DefaultsApplied[backend7002]
	reasons := map[string]bool{}
	for _, sk := range rep.Skipped {
		reasons[sk.Kind+"/"+sk.Reason] = true
	}
	for _, want := range []string{"hook/explicit_wins", "schedule/explicit_wins", "var/explicit_wins", "var/env_collision"} {
		if !reasons[want] {
			t.Errorf("skipped reasons %v missing %s (report %+v)", reasons, want, rep.Skipped)
		}
	}
}

func TestDefaultsNoopAddFillMissingAndStampsNotReset(t *testing.T) {
	svc, s, now := newTestService(t, baseTime)
	mustCreate(t, svc, "feat")
	// Add plain, mark self-reviewed at T0.
	if _, err := svc.AddPRsWithOptions("feat", []string{backend7002}, AddPRsOptions{}); err != nil {
		t.Fatalf("AddPRs plain: %v", err)
	}
	if _, err := svc.MarkSelfReviewed(PRRef{Raw: backend7002}, false); err != nil {
		t.Fatalf("MarkSelfReviewed: %v", err)
	}
	writeConfigWithDefaults(t, s, defaultsTemplateYAML)
	*now = baseTime.Add(2 * time.Hour)
	res, err := svc.AddPRsWithOptions("feat", []string{backend7002}, AddPRsOptions{WithDefaults: true})
	if err != nil {
		t.Fatalf("noop AddPRs: %v", err)
	}
	if !res.Noop || len(res.Added) != 0 {
		t.Errorf("result noop=%v added=%v, want noop with no added", res.Noop, res.Added)
	}
	rep := res.DefaultsApplied[backend7002]
	if rep == nil {
		t.Fatalf("DefaultsApplied missing on noop-add: %+v", res)
	}
	// Everything except the already-stamped self_reviewed filled.
	if len(rep.Hooks) != 2 || len(rep.Vars) != 2 {
		t.Errorf("noop fill report = %+v", rep)
	}
	pr := trackedPR(t, svc, "feat", backend7002)
	if pr.SelfReviewedAt == nil || !pr.SelfReviewedAt.Equal(baseTime) {
		t.Errorf("self_reviewed_at reset to %v, want original %v", pr.SelfReviewedAt, baseTime)
	}
	if pr.SnoozedUntil == nil || !pr.SnoozedUntil.Equal(baseTime.Add(26*time.Hour)) {
		t.Errorf("snoozed_until = %v, want backfill time +24h", pr.SnoozedUntil)
	}
	// Different-feature duplicate still exit 2 with defaults.
	mustCreate(t, svc, "other")
	if _, err := svc.AddPRsWithOptions("other", []string{backend7002}, AddPRsOptions{WithDefaults: true}); err == nil {
		t.Error("different-feature add with defaults succeeded, want exit 2")
	}
}

func TestDefaultsInvalidTemplateFailsAddAtomically(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeConfigWithDefaults(t, s, `defaults:
  hooks:
    all_ci_passed:
      - command: "echo never"
`)
	mustCreate(t, svc, "feat")
	before := readFile(t, s.TrackingPath())
	if _, err := svc.AddPRsWithOptions("feat", []string{backend7002}, AddPRsOptions{WithDefaults: true}); err == nil {
		t.Fatal("add with feature-event defaults template succeeded, want strict failure")
	} else if ce, ok := err.(*Error); !ok || ce.Code != "config_invalid" {
		t.Errorf("err = %v, want config_invalid", err)
	}
	if after := readFile(t, s.TrackingPath()); after != before {
		t.Errorf("tracking.yaml changed on failed defaults copy:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

func TestDefaultsApplyTwiceAndDivergentVar(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "feat")
	if _, err := svc.AddPRsWithOptions("feat", []string{backend7002}, AddPRsOptions{}); err != nil {
		t.Fatalf("AddPRs: %v", err)
	}
	// Divergent explicit var already on the PR.
	a, err := NewVarAssignment("repo_path", "/mine", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetPRVar(PRRef{Raw: backend7002}, a); err != nil {
		t.Fatalf("SetPRVar: %v", err)
	}
	writeConfigWithDefaults(t, s, defaultsTemplateYAML)

	res1, err := svc.ApplyDefaultsToPR(PRRef{Raw: backend7002})
	if err != nil {
		t.Fatalf("ApplyDefaultsToPR: %v", err)
	}
	if res1.Noop {
		t.Errorf("first apply reported noop: %+v", res1)
	}
	pr := trackedPR(t, svc, "feat", backend7002)
	if got := pr.Vars["repo_path"].Value; got != "/mine" {
		t.Errorf("divergent var overwritten: %q, want /mine", got)
	}
	if len(pr.Hooks["pr_merged"]) != 1 {
		t.Errorf("pr_merged defaults hook missing after apply: %+v", pr.Hooks)
	}

	res2, err := svc.ApplyDefaultsToPR(PRRef{Raw: backend7002})
	if err != nil {
		t.Fatalf("second ApplyDefaultsToPR: %v", err)
	}
	if !res2.Noop {
		t.Errorf("second apply not noop: %+v", res2)
	}
	pr2 := trackedPR(t, svc, "feat", backend7002)
	if len(pr2.Hooks["review_approved"]) != 1 || len(pr2.Schedules) != 1 {
		t.Errorf("second apply duplicated items: hooks=%v schedules=%v", pr2.Hooks, pr2.Schedules)
	}
}

func TestDefaultsApplyArchivedRejected(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeConfigWithDefaults(t, s, defaultsTemplateYAML)
	mustCreate(t, svc, "feat")
	if _, err := svc.AddPRsWithOptions("feat", []string{backend7002}, AddPRsOptions{}); err != nil {
		t.Fatalf("AddPRs: %v", err)
	}
	if _, err := svc.ArchiveFeature("feat", true); err != nil {
		t.Fatalf("ArchiveFeature: %v", err)
	}
	if _, err := svc.ApplyDefaultsToFeature("feat"); err == nil {
		t.Error("feature apply-defaults on archived succeeded, want exit 2")
	}
	if _, err := svc.ApplyDefaultsToPR(PRRef{Raw: backend7002}); err == nil {
		t.Error("pr apply-defaults in archived feature succeeded, want exit 2")
	}
	pr := trackedPR(t, svc, "feat", backend7002)
	if len(pr.Hooks) > 0 || len(pr.Vars) > 0 {
		t.Errorf("archived apply wrote something: %+v", pr)
	}
}

func TestDefaultsFeatureCreateCopiesToPRNotFeature(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeConfigWithDefaults(t, s, defaultsTemplateYAML)
	res, err := svc.CreateFeatureWithOptions("feat", []string{backend7002}, CreateFeatureOptions{WithDefaults: true})
	if err != nil {
		t.Fatalf("CreateFeature: %v", err)
	}
	if res.DefaultsApplied[backend7002] == nil {
		t.Fatalf("DefaultsApplied missing on feature create: %+v", res)
	}
	f := featureEntry(t, svc, "feat")
	if len(f.Hooks) > 0 || len(f.Schedules) > 0 || len(f.Vars) > 0 {
		t.Errorf("defaults landed on feature entry: %+v", f)
	}
	pr := trackedPR(t, svc, "feat", backend7002)
	if len(pr.Hooks["pr_merged"]) != 1 || len(pr.Vars) != 2 {
		t.Errorf("PR copies missing: %+v", pr)
	}
	// Feature-level apply backfills the existing PR too.
	res2, err := svc.ApplyDefaultsToFeature("feat")
	if err != nil {
		t.Fatalf("ApplyDefaultsToFeature: %v", err)
	}
	if !res2.Noop {
		t.Errorf("feature apply after create-copy not noop: %+v", res2)
	}
}

func TestDefaultsStampExplicitSuppressesDefault(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeConfigWithDefaults(t, s, defaultsTemplateYAML)
	mustCreate(t, svc, "feat")
	snoozeFor := time.Hour
	res, err := svc.AddPRsWithOptions("feat", []string{backend7002}, AddPRsOptions{
		WithDefaults: true, SelfReviewed: true, SnoozeFor: &snoozeFor,
	})
	if err != nil {
		t.Fatalf("AddPRs: %v", err)
	}
	pr := trackedPR(t, svc, "feat", backend7002)
	if pr.SnoozedUntil == nil || !pr.SnoozedUntil.Equal(baseTime.Add(time.Hour)) {
		t.Errorf("snoozed_until = %v, want explicit +1h (default 24h suppressed)", pr.SnoozedUntil)
	}
	rep := res.DefaultsApplied[backend7002]
	found := false
	for _, sk := range rep.Skipped {
		if sk.Kind == "stamp" && sk.Reason == "explicit_wins" {
			found = true
		}
	}
	if !found {
		t.Errorf("stamp explicit_wins skips missing: %+v", rep.Skipped)
	}
}

// Finding (review): the copy bar must reject — never silently
// mutate — template items that config validate rejects.
func TestDefaultsCopyBarRejectsSilentMutations(t *testing.T) {
	cases := []struct {
		name string
		tpl  string
	}{
		{"both kinds hook", `defaults:
  hooks:
    pr_merged:
      - command: "echo cmd"
        notify: {body: "hi"}
`},
		{"schedule action mode", `defaults:
  schedules:
    daily:
      cron: "0 9 * * *"
      actions:
        - command: "echo x"
          mode: feature
`},
		{"empty mode hook", `defaults:
  hooks:
    pr_merged:
      - command: "echo x"
        mode: ""
`},
		{"null mode hook", `defaults:
  hooks:
    pr_merged:
      - command: "echo x"
        mode:
`},
		{"empty schedule name", `defaults:
  schedules:
    "":
      cron: "0 9 * * *"
      actions:
        - command: "echo x"
`},
		{"duplicate schedule actions", `defaults:
  schedules:
    daily:
      cron: "0 9 * * *"
      actions:
        - command: "echo x"
        - command: "echo x"
`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc, s, _ := newTestService(t, baseTime)
			writeConfigWithDefaults(t, s, tc.tpl)
			mustCreate(t, svc, "feat")
			_, err := svc.AddPRsWithOptions("feat", []string{backend7002}, AddPRsOptions{WithDefaults: true})
			if err == nil {
				t.Fatalf("copy succeeded with invalid template, want atomic config_invalid")
			}
			if ce, ok := err.(*Error); !ok || ce.Code != "config_invalid" {
				t.Errorf("err = %v, want config_invalid", err)
			}
			if f := featureEntry(t, svc, "feat"); len(f.PRs) != 0 {
				t.Errorf("PR was added despite invalid template: %+v", f.PRs)
			}
		})
	}
}

func TestDefaultsInvalidTemplateLeavesConfigUntouched(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	// acme/widgets is NOT in repos: a reordered implementation
	// that appends repos before template validation would mutate
	// config.yaml here.
	writeConfigWithDefaults(t, s, `defaults:
  hooks:
    all_ci_passed:
      - command: "echo never"
`)
	mustCreate(t, svc, "feat")
	cfgBefore := readFile(t, s.ConfigPath())
	trBefore := readFile(t, s.TrackingPath())
	if _, err := svc.AddPRsWithOptions("feat", []string{newRepo9001}, AddPRsOptions{WithDefaults: true}); err == nil {
		t.Fatal("add succeeded with invalid template")
	}
	if got := readFile(t, s.ConfigPath()); got != cfgBefore {
		t.Errorf("config.yaml mutated by failed defaults add (repo appended?):\nbefore:\n%s\nafter:\n%s", cfgBefore, got)
	}
	if got := readFile(t, s.TrackingPath()); got != trBefore {
		t.Errorf("tracking.yaml mutated by failed defaults add")
	}
}

func TestDefaultsSameLiteralGlobalVarCopiesAndShadows(t *testing.T) {
	// Decision pinned (review finding 7): a same-literal global
	// var is NOT a collision — the copy lands in P and shadows G
	// (that is the snapshot design). Only cross-literal env-name
	// collisions skip.
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.ConfigPath(), `config_version: 1
repos:
  - name: delightiq/diq-backend
vars:
  repo_path: /global
defaults:
  vars:
    repo_path: /template
`)
	mustCreate(t, svc, "feat")
	res, err := svc.AddPRsWithOptions("feat", []string{backend7002}, AddPRsOptions{WithDefaults: true})
	if err != nil {
		t.Fatalf("AddPRs: %v", err)
	}
	pr := trackedPR(t, svc, "feat", backend7002)
	if got := pr.Vars["repo_path"].Value; got != "/template" {
		t.Errorf("PR repo_path = %q, want /template copied (shadowing global)", got)
	}
	rep := res.DefaultsApplied[backend7002]
	if rep == nil || len(rep.Vars) != 1 {
		t.Errorf("report = %+v, want the var applied (not skipped)", rep)
	}
}

func TestDefaultsDecodeSeparationFromLiveHooks(t *testing.T) {
	// Poll-seam pin: the decoded live-global Hooks map never
	// contains template hooks (poll reads only cfg.Hooks).
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.ConfigPath(), `config_version: 1
repos:
  - name: delightiq/diq-backend
hooks:
  pr_closed:
    - command: "echo live"
defaults:
  hooks:
    pr_merged:
      - command: "echo template"
`)
	cfg, err := svc.loadGlobalConfig()
	if err != nil {
		t.Fatalf("loadGlobalConfig: %v", err)
	}
	if _, ok := cfg.Hooks["pr_merged"]; ok {
		t.Errorf("live global hooks contain the template event (poll would fire it): %v", cfg.Hooks)
	}
	if len(cfg.Hooks["pr_closed"]) != 1 {
		t.Errorf("live global hooks lost: %v", cfg.Hooks)
	}
	if cfg.Defaults == nil || len(cfg.Defaults.Hooks["pr_merged"]) != 1 {
		t.Errorf("defaults template missing after decode: %+v", cfg.Defaults)
	}
}

func TestDefaultsNullSelfReviewedStampIsNotStamped(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "feat")
	if _, err := svc.AddPRsWithOptions("feat", []string{backend7002}, AddPRsOptions{}); err != nil {
		t.Fatalf("AddPRs: %v", err)
	}
	// Hand-edit a null self_reviewed_at onto the PR entry.
	loaded, err := s.LoadTracking()
	if err != nil {
		t.Fatal(err)
	}
	err = s.UpdateTracking(loaded, func(doc *yaml.Node) error {
		_, prNode, ferr := findPRNode(doc, backend7002)
		if ferr != nil {
			return ferr
		}
		store.MappingSet(prNode, "self_reviewed_at", store.NullNode())
		return nil
	})
	if err != nil {
		t.Fatalf("plant null stamp: %v", err)
	}
	writeConfigWithDefaults(t, s, `defaults:
  stamps:
    self_reviewed: true
`)
	res, err := svc.ApplyDefaultsToPR(PRRef{Raw: backend7002})
	if err != nil {
		t.Fatalf("ApplyDefaultsToPR: %v", err)
	}
	if res.Noop {
		t.Errorf("null stamp treated as already-stamped (noop): %+v", res)
	}
	if pr := trackedPR(t, svc, "feat", backend7002); pr.SelfReviewedAt == nil {
		t.Error("self_reviewed_at still unset after apply over null")
	}
}
