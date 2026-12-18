package poll_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"pr-manager/internal/core"
	"pr-manager/internal/hooks"
	"pr-manager/internal/store"
)

// C3 end-to-end (SPEC-HOOKS-V2 section 3, D21): a feature-event
// flip resolves global+feature runs (once per feature, feature
// context, G+F vars) into the poll snapshot and the runner
// executes them verbatim; mode-bearing global hooks, per_pr and
// invalid feature-hook modes skip+record; PR-scope hooks never
// resolve for a feature event. Also pins parity with
// `hooks test --feature` resolution (core.HookTestRunsForFeature)
// on the same fixture, and a tracking-caused (untrack) flip
// firing feature hooks end-to-end (D22).

func c3Marker(label string) string {
	return "printf '" + label + "|%s|%s|%s|%s|%s|%s|%s\\n' {{feature}} {{feature_pr_count}} {{feature_open_count}} {{feature_merged_count}} {{prs}} \"$PR_MANAGER_PR_URL\" \"$PR_MANAGER_SCOPE\" >> order.txt"
}

func c3ConfigYAML() string {
	return "config_version: 1\n" +
		"poll_interval_seconds: 90\n" +
		"vars:\n  shared: G\n  g_only: G\n" +
		"repos:\n  - name: " + backendRepo + "\n" +
		"hooks:\n  all_ci_passed:\n" +
		"    - " + hookBlock(c3Marker("global-mode"), "      mode: x") + "\n" +
		"    - " + hookBlock(c3Marker("global"), "") + "\n"
}

func c3TrackingYAML(urls ...string) string {
	var b strings.Builder
	b.WriteString("tracking_version: 1\nfeatures:\n" +
		"  - name: Feature\n" +
		"    vars:\n      shared: F\n      f_only: F\n" +
		"    hooks:\n      all_ci_passed:\n" +
		"        - " + hookBlock(c3Marker("feat-absent"), "") + "\n" +
		"        - " + hookBlock(c3Marker("feat-explicit"), "          mode: feature") + "\n" +
		"        - " + hookBlock(c3Marker("feat-perpr"), "          mode: per_pr") + "\n" +
		"        - " + hookBlock(c3Marker("feat-invalid"), "          mode: bogus") + "\n" +
		"    prs:\n")
	for i, u := range urls {
		b.WriteString("      - url: " + u + "\n        stack: " + string(rune('1'+i)) + "\n")
		if i == 0 {
			b.WriteString("        vars:\n          shared: P\n          p_only: P\n" +
				"        hooks:\n" +
				"          ci_failed:\n" +
				"            - " + hookBlock(appendLine("pr-ci-failed"), "") + "\n" +
				"          all_ci_passed:\n" +
				"            - " + hookBlock(appendLine("pr-feat-event"), "") + "\n")
		}
	}
	return b.String()
}

func TestPollFeatureEventHookRunsEndToEnd(t *testing.T) {
	draftPending := prSpec{repo: backendRepo, number: 7004, isDraft: true, checks: pendingCI()}
	responses := writeScenario(t,
		chunkPayload([]prSpec{pendingSpecN(7002, backendRepo), pendingSpecN(7003, backendRepo), draftPending}),
		chunkPayload([]prSpec{greenSpec(7002, backendRepo), pendingSpecN(7003, backendRepo), draftPending}),
		chunkPayload([]prSpec{greenSpec(7002, backendRepo), greenSpec(7003, backendRepo), draftPending}),
	)
	st, now, poller, _ := newEventEnv(t, responses, c3ConfigYAML(), c3TrackingYAML(backend7002, backend7003, backend7004))

	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added", "pr_added", "pr_added")
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "ci_passed", "status_changed")
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "ci_passed", "status_changed", "all_ci_passed")

	feat := res.Events[len(res.Events)-1]
	// Context flows from DetectFeatures unchanged: counts include
	// the draft in the total/open (universe B) counts, Prs is
	// universe A only (draft excluded), PR fields empty.
	ctx := feat.Context
	if ctx.Feature != "Feature" || ctx.PRURL != "" || ctx.Status != "" || ctx.Event != "all_ci_passed" {
		t.Errorf("feature context = %+v, want all_ci_passed/Feature with empty PRURL/status", ctx)
	}
	if ctx.FeaturePRCount != 3 || ctx.FeatureOpenCount != 3 || ctx.FeatureMergedCount != 0 {
		t.Errorf("counts = pr %d open %d merged %d, want 3/3/0 (draft in B counts)", ctx.FeaturePRCount, ctx.FeatureOpenCount, ctx.FeatureMergedCount)
	}
	if !reflect.DeepEqual(ctx.Prs, []string{backend7002, backend7003}) {
		t.Errorf("Prs = %v, want universe A [7002 7003]", ctx.Prs)
	}

	// Snapshot: global (modeless) + feature absent-mode + explicit
	// mode:feature, in order; nothing else.
	if got := scopesOf(feat.Runs); !reflect.DeepEqual(got, []string{"global", "feature", "feature"}) {
		t.Fatalf("feature run scopes = %v, want [global feature feature] (%+v)", got, feat.Runs)
	}
	wantCmds := []string{c3Marker("global"), c3Marker("feat-absent"), c3Marker("feat-explicit")}
	if got := commandsOf(feat.Runs); !reflect.DeepEqual(got, wantCmds) {
		t.Fatalf("feature run commands = %v, want %v", got, wantCmds)
	}
	for i, run := range feat.Runs {
		if run.Context.FeaturePRCount != 3 || len(run.Context.Prs) != 2 || run.Context.PRURL != "" {
			t.Errorf("run %d context = %+v, want DetectFeatures context unchanged", i, run.Context)
		}
		// D4 feature context: G+F only, never P.
		if got := varValue(t, run, "shared"); got != "F" {
			t.Errorf("run %d vars.shared = %q, want F", i, got)
		}
		if got := varValue(t, run, "g_only"); got != "G" {
			t.Errorf("run %d vars.g_only = %q, want G", i, got)
		}
		if got := varValue(t, run, "f_only"); got != "F" {
			t.Errorf("run %d vars.f_only = %q, want F", i, got)
		}
		if _, ok := run.Vars["p_only"]; ok {
			t.Errorf("run %d vars carry p_only, want G+F only", i)
		}
	}
	// Skip+record, exactly once per poll each: global mode,
	// per_pr on feature event, invalid mode. The hand-written
	// PR-scope all_ci_passed hook is refused by the static scan
	// (PRURL set) and never resolves.
	for _, want := range []string{
		`global hook with mode "x"`,
		`per_pr is not valid on feature-event hooks`,
		`invalid hook mode "bogus"`,
	} {
		if n := countSkipsContaining(res.Skipped, want); n != 1 {
			t.Errorf("skips containing %q = %d, want exactly 1 (skips=%v)", want, n, res.Skipped)
		}
	}
	prScanSkips := 0
	for _, u := range res.Skipped {
		if u.Item == "all_ci_passed" && u.PRURL == backend7002 {
			prScanSkips++
		}
	}
	if prScanSkips != 1 {
		t.Errorf("PR-scope all_ci_passed scan skips = %d, want 1 (skips=%v)", prScanSkips, res.Skipped)
	}

	// Execute the snapshot end-to-end.
	results := runSnapshot(t, st, res)
	featResult := results[len(results)-1]
	if featResult.NoHooks || len(featResult.Commands) != 3 {
		t.Fatalf("feature result = %+v, want 3 commands", featResult)
	}
	for _, cr := range featResult.Commands {
		if cr.ExitCode != 0 {
			t.Errorf("command scope=%s exit=%d, want 0 (stderr %q)", cr.Scope, cr.ExitCode, cr.StderrTail)
		}
	}
	text := string(readOrderBytes(t, st))
	prsJoined := backend7002 + "," + backend7003
	for _, want := range []string{
		"global|Feature|3|3|0|" + prsJoined + "||global\n",
		"feat-absent|Feature|3|3|0|" + prsJoined + "||feature\n",
		"feat-explicit|Feature|3|3|0|" + prsJoined + "||feature\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("order.txt missing %q\n%s", want, text)
		}
	}
	for _, banned := range []string{"global-mode", "feat-perpr", "feat-invalid", "pr-feat-event", "pr-ci-failed"} {
		if strings.Contains(text, banned) {
			t.Errorf("order.txt contains banned %q (must never run for the feature event)\n%s", banned, text)
		}
	}

	// actions.log: scope=global|feature records for the feature
	// event, feature name set, PR url empty.
	entries, err := hooks.ReadTail(hooks.LogPath(st.Dir), "", 50)
	if err != nil {
		t.Fatalf("ReadTail: %v", err)
	}
	var featScopes []string
	for _, e := range entries {
		if e.Event != "all_ci_passed" {
			continue
		}
		featScopes = append(featScopes, e.Scope)
		if e.Feature != "Feature" || e.PRURL != "" {
			t.Errorf("feature log entry = %+v, want Feature with empty PRURL", e)
		}
	}
	if !reflect.DeepEqual(featScopes, []string{"global", "feature", "feature"}) {
		t.Errorf("actions.log all_ci_passed scopes = %v, want [global feature feature]", featScopes)
	}

	// Parity: `hooks test --feature` resolution on the same
	// fixture matches the poll snapshot runs and skip count.
	svc := core.NewService(st)
	out, err := svc.HookTestRunsForFeature("Feature", "all_ci_passed", "all")
	if err != nil {
		t.Fatalf("HookTestRunsForFeature: %v", err)
	}
	if len(out.Runs) != len(feat.Runs) {
		t.Fatalf("test runs = %d, want poll runs %d (%+v)", len(out.Runs), len(feat.Runs), out.Runs)
	}
	for i, run := range out.Runs {
		if string(feat.Runs[i].Scope) != run.Scope || feat.Runs[i].Command != run.Hook.Command {
			t.Errorf("run %d parity = poll (%s,%q) vs test (%s,%q)", i, feat.Runs[i].Scope, feat.Runs[i].Command, run.Scope, run.Hook.Command)
		}
	}
	if len(out.Skipped) != 3 {
		t.Errorf("test skipped = %+v, want 3 (global mode, per_pr, invalid) matching poll", out.Skipped)
	}
	if out.Context.FeaturePRCount != 3 || out.Context.FeatureOpenCount != 3 || len(out.Context.Prs) != 2 {
		t.Errorf("test context = %+v, want counts 3/3 and universe-A prs", out.Context)
	}
}

func TestPollPREventHooksRenderFeatureCounts(t *testing.T) {
	// FIX-A (SPEC section 7 unconditional): a PR-event hook
	// (global ci_failed) renders {{feature_pr_count}}/{{prs}}
	// with real values on the daemon snapshot path, and the
	// `hooks test --pr` form resolves the same context values.
	configYAML := "config_version: 1\n" +
		"poll_interval_seconds: 90\n" +
		"repos:\n  - name: " + backendRepo + "\n" +
		"hooks:\n  ci_failed:\n" +
		"    - " + hookBlock(c3Marker("pr-global"), "") + "\n"
	trackingYAML := "tracking_version: 1\nfeatures:\n" +
		"  - name: Feature\n" +
		"    prs:\n" +
		"      - url: " + backend7002 + "\n        stack: 1\n" +
		"      - url: " + backend7003 + "\n        stack: 2\n" +
		"      - url: " + backend7004 + "\n        stack: 3\n"
	draftPending := prSpec{repo: backendRepo, number: 7004, isDraft: true, checks: pendingCI()}
	responses := writeScenario(t,
		chunkPayload([]prSpec{pendingSpecN(7002, backendRepo), pendingSpecN(7003, backendRepo), draftPending}),
		chunkPayload([]prSpec{failedSpec(7002), pendingSpecN(7003, backendRepo), draftPending}),
	)
	st, now, poller, _ := newEventEnv(t, responses, configYAML, trackingYAML)

	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added", "pr_added", "pr_added")
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "ci_failed", "status_changed", "any_ci_failed")

	ciFailed := res.Events[0]
	ctx := ciFailed.Context
	if ctx.PRURL != backend7002 || ctx.FeaturePRCount != 3 || ctx.FeatureOpenCount != 3 || ctx.FeatureMergedCount != 0 {
		t.Fatalf("ci_failed context = %+v, want %s with counts 3/3/0", ctx, backend7002)
	}
	if !reflect.DeepEqual(ctx.Prs, []string{backend7002, backend7003}) {
		t.Fatalf("ci_failed Prs = %v, want universe A [7002 7003]", ctx.Prs)
	}
	if len(ciFailed.Runs) != 1 || ciFailed.Runs[0].Context.FeaturePRCount != 3 {
		t.Fatalf("ci_failed runs = %+v, want one global run with stamped context", ciFailed.Runs)
	}

	// Daemon snapshot execution renders the real counts.
	runSnapshot(t, st, res)
	text := string(readOrderBytes(t, st))
	prsJoined := backend7002 + "," + backend7003
	want := "pr-global|Feature|3|3|0|" + prsJoined + "|" + backend7002 + "|global\n"
	if !strings.Contains(text, want) {
		t.Errorf("order.txt missing %q\n%s", want, text)
	}

	// Parity: hooks test PR form resolves the same stamped values.
	svc := core.NewService(st)
	built, err := svc.HookContextForTest(core.PRRef{Raw: backend7002}, "ci_failed")
	if err != nil {
		t.Fatalf("HookContextForTest: %v", err)
	}
	if built.Context.FeaturePRCount != 3 || built.Context.FeatureOpenCount != 3 || built.Context.FeatureMergedCount != 0 || !reflect.DeepEqual(built.Context.Prs, []string{backend7002, backend7003}) {
		t.Errorf("test context counts/prs = %+v, want 3/3/0 [7002 7003]", built.Context)
	}
	out, err := svc.HookTestRunsForPR(core.PRRef{Raw: backend7002}, "ci_failed", "all")
	if err != nil {
		t.Fatalf("HookTestRunsForPR: %v", err)
	}
	if len(out.Runs) != 1 {
		t.Fatalf("test runs = %+v, want the single global ci_failed run", out.Runs)
	}
	rendered, err := hooks.Render(out.Runs[0].Hook.Command, out.Runs[0].Context, out.Runs[0].Vars)
	if err != nil {
		t.Fatalf("Render test run: %v", err)
	}
	if !strings.Contains(rendered, "'3' '3' '0' '"+prsJoined+"'") {
		t.Errorf("rendered test command = %q, want real counts/prs %q", rendered, prsJoined)
	}
}

func readOrderBytes(t *testing.T, st *store.Store) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(st.Dir, "order.txt"))
	if err != nil {
		t.Fatalf("read order.txt: %v", err)
	}
	return data
}

func TestPollUntrackFlipFiresFeatureHooksEndToEnd(t *testing.T) {
	responses := writeScenario(t,
		chunkPayload([]prSpec{greenSpec(7002, backendRepo), failedSpec(7003)}),
		chunkPayload([]prSpec{greenSpec(7002, backendRepo)}),
	)
	st, now, poller, _ := newEventEnv(t, responses, c3ConfigYAML(), c3TrackingYAML(backend7002, backend7003))

	res := mustPoll(t, &poller)
	wantPollEvents(t, res, "pr_added", "pr_added")

	// D22: untrack the red PR (hooks stay); the tracking-caused
	// flip is the only event and still fires feature hooks.
	if err := os.WriteFile(st.TrackingPath(), []byte(c3TrackingYAML(backend7002)), 0o644); err != nil {
		t.Fatalf("rewrite tracking: %v", err)
	}
	*now = now.Add(time.Hour)
	res = mustPoll(t, &poller)
	wantPollEvents(t, res, "all_ci_passed")
	feat := res.Events[0]
	if got := scopesOf(feat.Runs); !reflect.DeepEqual(got, []string{"global", "feature", "feature"}) {
		t.Fatalf("untrack flip run scopes = %v, want [global feature feature]", got)
	}
	if ctx := feat.Context; ctx.FeaturePRCount != 1 || ctx.FeatureOpenCount != 1 || len(ctx.Prs) != 1 {
		t.Fatalf("untrack flip context = %+v, want counts 1/1 and Prs [7002]", ctx)
	}

	results := runSnapshot(t, st, res)
	if len(results) != 1 || len(results[0].Commands) != 3 {
		t.Fatalf("results = %+v, want the single feature event with 3 commands", results)
	}
	text := string(readOrderBytes(t, st))
	want := "global|Feature|1|1|0|" + backend7002 + "||global\n"
	if !strings.Contains(text, want) {
		t.Errorf("order.txt missing %q\n%s", want, text)
	}
}
