package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Task 7 CLI read tests: pr list/show text + JSON goldens (the locked
// schema_version 1 contract), no-snapshot rendering, filters, the
// --status validation error, freshness/--require-fresh exit 5, and
// the additive freshness/snake_case adjustments to feature reads.
// The clock is pinned via runWithClock so golden output (ages,
// freshness) is deterministic.

var pinnedNow = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

func runPinned(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := runWithClock(args, &stdout, &stderr, func() time.Time { return pinnedNow })
	return code, stdout.String(), stderr.String()
}

func mustRunPinned(t *testing.T, dir string, rest ...string) (string, string) {
	t.Helper()
	code, stdout, stderr := runPinned(argsFor(dir, rest...)...)
	if code != 0 {
		t.Fatalf("args %v exit=%d stdout=%q stderr=%q, want 0", rest, code, stdout, stderr)
	}
	return stdout, stderr
}

func compareGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name)
	if os.Getenv("PR_MANAGER_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir golden dir: %v", err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatalf("write golden %s: %v", path, err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v (regenerate with PR_MANAGER_UPDATE_GOLDEN=1)", path, err)
	}
	if got != string(want) {
		t.Fatalf("golden %s mismatch\n--- got ---\n%s\n--- want ---\n%s", name, got, want)
	}
}

// writeCLIFixture writes hand-authored config/tracking/state files.
// generatedAt/pollError parameterise the freshness scenarios; the
// golden scenario uses a fresh generated_at 60s before pinnedNow.
func writeCLIFixture(t *testing.T, dir, generatedAt, pollError string) {
	t.Helper()
	configYAML := `config_version: 1
poll_interval_seconds: 90
repos:
  - name: delightiq/diq-backend
  - name: delightiq/diq-frontend
    require_ci: false
`
	trackingYAML := `tracking_version: 1
features:
  - name: Entity resolution
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
        self_reviewed_at: 2026-12-11T09:00:00Z
        team_asked_at: 2026-12-11T10:00:00Z
        snoozed_until: 2026-12-13T09:00:00Z
      - url: https://github.com/delightiq/diq-backend/pull/7003
        stack: 2
      - url: https://github.com/delightiq/diq-backend/pull/7004
        stack: 3
      - url: https://github.com/delightiq/diq-frontend/pull/8001
        stack: 1
  - name: Canon timezone
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7100
        stack: 1
      - url: https://github.com/delightiq/diq-backend/pull/7101
        stack: 2
  - name: Never polled
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7200
        stack: 1
  - name: Old stuff
    archived: true
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7300
        stack: 1
`
	stateYAML := `state_version: 1
generated_at: __GENERATED__
poll_error: "__POLL_ERROR__"
prs:
  "https://github.com/delightiq/diq-backend/pull/7002":
    snapshot:
      number: 7002
      title: "email/meeting APIs v2"
      url: "https://github.com/delightiq/diq-backend/pull/7002"
      state: OPEN
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: CHANGES_REQUESTED
      headRefOid: head7002
      baseRefOid: base7002
      baseRefName: main
      headRefName: feat/email-v2
      updatedAt: 2026-12-11T08:30:00Z
      additions: 120
      deletions: 30
      changedFiles: 6
      checks:
        - name: build
          kind: CheckRun
          status: COMPLETED
          conclusion: SUCCESS
          completedAt: 2026-12-11T08:00:00Z
        - name: lint
          kind: StatusContext
          state: SUCCESS
          completedAt: 2026-12-11T08:05:00Z
      latestReviews:
        - authorLogin: alice
          state: CHANGES_REQUESTED
          submittedAt: 2026-12-11T08:00:00Z
          commitOid: head7002
        - authorLogin: bob
          state: COMMENTED
          submittedAt: 2026-12-11T08:10:00Z
          commitOid: head7002
      reviewRequests:
        - kind: User
          login: carol
        - kind: Team
          slug: backend-reviewers
      unresolvedThreadCount: 3
    waiting_since: 2026-12-10T12:00:00Z
    cr_reviewers: ["alice"]
    unresolved_epoch: 0
  "https://github.com/delightiq/diq-backend/pull/7003":
    snapshot:
      number: 7003
      title: "models + migrations"
      url: "https://github.com/delightiq/diq-backend/pull/7003"
      state: OPEN
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: ""
      headRefOid: head7003
      baseRefOid: base7003
      baseRefName: main
      headRefName: feat/models
      updatedAt: 2026-12-11T07:00:00Z
      additions: 40
      deletions: 5
      changedFiles: 2
      checks:
        - name: build
          kind: CheckRun
          status: COMPLETED
          conclusion: SUCCESS
          completedAt: 2026-12-11T07:00:00Z
        - name: test
          kind: CheckRun
          status: COMPLETED
          conclusion: FAILURE
          completedAt: 2026-12-11T07:05:00Z
      latestReviews: []
      reviewRequests:
        - kind: User
          login: dave
      unresolvedThreadCount: 0
    unresolved_epoch: 0
  "https://github.com/delightiq/diq-backend/pull/7004":
    snapshot:
      number: 7004
      title: "handlers"
      url: "https://github.com/delightiq/diq-backend/pull/7004"
      state: OPEN
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: ""
      headRefOid: head7004
      baseRefOid: base7004
      baseRefName: main
      headRefName: feat/handlers
      updatedAt: 2026-12-11T07:30:00Z
      additions: 10
      deletions: 1
      changedFiles: 1
      checks:
        - name: build
          kind: CheckRun
          status: IN_PROGRESS
          conclusion: ""
      latestReviews: []
      reviewRequests: []
      unresolvedThreadCount: 0
    unresolved_epoch: 0
  "https://github.com/delightiq/diq-frontend/pull/8001":
    snapshot:
      number: 8001
      title: "timezone picker"
      url: "https://github.com/delightiq/diq-frontend/pull/8001"
      state: OPEN
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: APPROVED
      headRefOid: head8001
      baseRefOid: base8001
      baseRefName: main
      headRefName: feat/tz-picker
      updatedAt: 2026-12-11T06:00:00Z
      additions: 20
      deletions: 2
      changedFiles: 3
      checks: []
      latestReviews:
        - authorLogin: bob
          state: APPROVED
          submittedAt: 2026-12-11T06:00:00Z
          commitOid: head8001
      reviewRequests: []
      unresolvedThreadCount: 0
    unresolved_epoch: 0
  "https://github.com/delightiq/diq-backend/pull/7100":
    snapshot:
      number: 7100
      title: "canon base"
      url: "https://github.com/delightiq/diq-backend/pull/7100"
      state: MERGED
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: APPROVED
      headRefOid: head7100
      baseRefOid: base7100
      baseRefName: main
      headRefName: feat/canon-base
      updatedAt: 2026-12-10T00:00:00Z
      additions: 5
      deletions: 0
      changedFiles: 1
      checks:
        - name: build
          kind: CheckRun
          status: COMPLETED
          conclusion: SUCCESS
          completedAt: 2026-12-10T00:00:00Z
      latestReviews: []
      reviewRequests: []
      unresolvedThreadCount: 0
    unresolved_epoch: 0
  "https://github.com/delightiq/diq-backend/pull/7101":
    snapshot:
      number: 7101
      title: "canon top"
      url: "https://github.com/delightiq/diq-backend/pull/7101"
      state: MERGED
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: APPROVED
      headRefOid: head7101
      baseRefOid: base7101
      baseRefName: main
      headRefName: feat/canon-top
      updatedAt: 2026-12-10T01:00:00Z
      additions: 5
      deletions: 0
      changedFiles: 1
      checks:
        - name: build
          kind: CheckRun
          status: COMPLETED
          conclusion: SUCCESS
          completedAt: 2026-12-10T01:00:00Z
      latestReviews: []
      reviewRequests: []
      unresolvedThreadCount: 0
    unresolved_epoch: 0
  "https://github.com/delightiq/diq-backend/pull/7300":
    snapshot:
      number: 7300
      title: "archived merged"
      url: "https://github.com/delightiq/diq-backend/pull/7300"
      state: MERGED
      isDraft: false
      mergeable: MERGEABLE
      reviewDecision: APPROVED
      headRefOid: head7300
      baseRefOid: base7300
      baseRefName: main
      headRefName: feat/old
      updatedAt: 2026-12-01T00:00:00Z
      additions: 1
      deletions: 0
      changedFiles: 1
      checks: []
      latestReviews: []
      reviewRequests: []
      unresolvedThreadCount: 0
    unresolved_epoch: 0
`
	stateYAML = strings.NewReplacer("__GENERATED__", generatedAt, "__POLL_ERROR__", pollError).Replace(stateYAML)
	for name, content := range map[string]string{
		"config.yaml": configYAML, "tracking.yaml": trackingYAML, "state.yaml": stateYAML,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write fixture %s: %v", name, err)
		}
	}
}

const freshGeneratedAt = "2026-12-11T11:59:00Z" // 60s before pinnedNow; interval 90s

func TestPRListGoldens(t *testing.T) {
	dir := t.TempDir()
	writeCLIFixture(t, dir, freshGeneratedAt, "")

	stdout, stderr := mustRunPinned(t, dir, "pr", "list")
	if stderr != "" {
		t.Fatalf("pr list stderr = %q, want empty", stderr)
	}
	compareGolden(t, "pr_list_text.txt", stdout)
	for _, want := range []string{"Canon timezone ✓ Done — 2/2 merged", "[CHANGES REQ]", "[CI FAIL]", "[NO-SNAPSHOT]", "blocked-by #7002", "freshness:"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("text tree missing %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "Old stuff") || strings.Contains(stdout, "7300") {
		t.Errorf("text tree shows archived feature/PR:\n%s", stdout)
	}

	code, stdout, stderr := runPinned(argsFor(dir, "--json", "pr", "list")...)
	if code != 0 || stderr != "" {
		t.Fatalf("pr list --json exit=%d stderr=%q", code, stderr)
	}
	compareGolden(t, "pr_list_json.json", stdout)
	env := decodeJSONEnvelope(t, stdout)
	if !env.OK {
		t.Fatalf("envelope = %+v", env)
	}
	data := dataMap(t, env)
	fresh, _ := data["freshness"].(map[string]any)
	if fresh["stale"] != false || fresh["generated_at"] != freshGeneratedAt || fresh["poll_interval_seconds"] != float64(90) {
		t.Fatalf("freshness = %v", fresh)
	}
}

func TestPRShowGoldens(t *testing.T) {
	dir := t.TempDir()
	writeCLIFixture(t, dir, freshGeneratedAt, "")

	stdout, stderr := mustRunPinned(t, dir, "pr", "show", "delightiq/diq-backend#7002")
	if stderr != "" {
		t.Fatalf("pr show stderr = %q", stderr)
	}
	compareGolden(t, "pr_show_text.txt", stdout)
	for _, want := range []string{"[changes requested]", "team backend-reviewers", "user carol", "effective_changes_requested: true", "higher: #7003"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("show text missing %q:\n%s", want, stdout)
		}
	}

	code, stdout, stderr := runPinned(argsFor(dir, "--json", "pr", "show", "delightiq/diq-backend#7002")...)
	if code != 0 || stderr != "" {
		t.Fatalf("pr show --json exit=%d stderr=%q", code, stderr)
	}
	compareGolden(t, "pr_show_json.json", stdout)
	env := decodeJSONEnvelope(t, stdout)
	data := dataMap(t, env)
	if data["status"] != "changes_requested" || data["snapshot_present"] != true {
		t.Fatalf("show data status/snapshot = %v/%v", data["status"], data["snapshot_present"])
	}
	snap, _ := data["snapshot"].(map[string]any)
	reqs, _ := snap["review_requests"].([]any)
	if len(reqs) != 2 {
		t.Fatalf("review_requests = %v, want user + team distinct", snap["review_requests"])
	}
	first := reqs[0].(map[string]any)
	second := reqs[1].(map[string]any)
	if first["login"] != "carol" || first["kind"] != "User" || second["slug"] != "backend-reviewers" || second["kind"] != "Team" {
		t.Fatalf("review_requests = %v / %v", first, second)
	}
}

func TestPRShowNoSnapshotBothModes(t *testing.T) {
	dir := t.TempDir()
	writeCLIFixture(t, dir, freshGeneratedAt, "")

	stdout, _ := mustRunPinned(t, dir, "pr", "show", "delightiq/diq-backend#7200")
	for _, want := range []string{"[NO-SNAPSHOT]", "status: unknown", "snapshot: none (no snapshot — never polled)"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("no-snapshot text missing %q:\n%s", want, stdout)
		}
	}
	code, stdout, stderr := runPinned(argsFor(dir, "--json", "pr", "show", "7200", "--repo", "delightiq/diq-backend")...)
	if code != 0 {
		t.Fatalf("bare-number show exit=%d stderr=%q", code, stderr)
	}
	env := decodeJSONEnvelope(t, stdout)
	data := dataMap(t, env)
	if data["status"] != "unknown" || data["snapshot_present"] != false || data["snapshot"] != nil || data["title"] != "" {
		t.Fatalf("no-snapshot JSON = %v", data)
	}
	der, _ := data["derivation"].(map[string]any)
	if der["ci_category"] != "unknown" || der["status"] != "unknown" {
		t.Fatalf("no-snapshot derivation = %v", der)
	}
}

func TestPRListFiltersAndValidation(t *testing.T) {
	dir := t.TempDir()
	writeCLIFixture(t, dir, freshGeneratedAt, "")

	// --feature, --repo, --status, --open-only each narrow the tree.
	stdout, _ := mustRunPinned(t, dir, "pr", "list", "--feature", "Canon timezone")
	if !strings.Contains(stdout, "Done") || strings.Contains(stdout, "7002") {
		t.Errorf("feature filter output:\n%s", stdout)
	}
	stdout, _ = mustRunPinned(t, dir, "pr", "list", "--repo", "delightiq/diq-frontend")
	if !strings.Contains(stdout, "#8001") || strings.Contains(stdout, "#7002") {
		t.Errorf("repo filter output:\n%s", stdout)
	}
	stdout, _ = mustRunPinned(t, dir, "pr", "list", "--status", "unknown")
	if !strings.Contains(stdout, "#7200") || strings.Contains(stdout, "#7002") {
		t.Errorf("status unknown output:\n%s", stdout)
	}
	stdout, _ = mustRunPinned(t, dir, "pr", "list", "--open-only")
	if strings.Contains(stdout, "[MERGED]") || strings.Contains(stdout, "Canon timezone") {
		t.Errorf("open-only output keeps merged/Done:\n%s", stdout)
	}
	// Explicit --feature may name an archived feature (documented).
	stdout, _ = mustRunPinned(t, dir, "pr", "list", "--feature", "Old stuff")
	if !strings.Contains(stdout, "#7300") {
		t.Errorf("explicit archived feature output:\n%s", stdout)
	}

	// Unknown --status: exit 2 listing valid statuses (text + JSON).
	code, _, stderr := runPinned(argsFor(dir, "pr", "list", "--status", "bogus")...)
	if code != 2 {
		t.Fatalf("bogus status exit=%d, want 2", code)
	}
	for _, want := range []string{"merged", "changes_requested", "ready_to_merge", "self_review", "unknown"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("bogus status stderr %q missing valid status %q", stderr, want)
		}
	}
	code, stdout, stderr = runPinned(argsFor(dir, "--json", "pr", "list", "--status", "bogus")...)
	if code != 2 || stdout != "" {
		t.Fatalf("bogus status JSON exit=%d stdout=%q, want 2 empty stdout", code, stdout)
	}
	env := decodeJSONEnvelope(t, stderr)
	if env.OK || env.Error.Code != "invalid_status" {
		t.Fatalf("error envelope = %+v, want invalid_status", env.Error)
	}

	// Unknown feature / bad repo / stray positional: exit 2.
	for _, rest := range [][]string{
		{"pr", "list", "--feature", "Nope"},
		{"pr", "list", "--repo", "bogus"},
		{"pr", "list", "extra"},
		{"pr", "list", "--bogus"},
	} {
		if code, _, stderr := runPinned(argsFor(dir, rest...)...); code != 2 {
			t.Errorf("args %v exit=%d, want 2 (stderr=%q)", rest, code, stderr)
		}
	}
	// pr show bad refs: exit 2.
	for _, rest := range [][]string{
		{"pr", "show", "delightiq/diq-backend#9999"},
		{"pr", "show", "7200"}, // bare number without --repo
		{"pr", "show", "a", "b"},
		{"pr", "show", "--bogus"},
	} {
		if code, _, _ := runPinned(argsFor(dir, rest...)...); code != 2 {
			t.Errorf("args %v exit=%d, want 2", rest, code)
		}
	}
}

func TestPRReadFreshnessRequireFreshExit5(t *testing.T) {
	// Stale by age: generated 12h before pinned now, no poll error.
	dir := t.TempDir()
	writeCLIFixture(t, dir, "2026-12-11T00:00:00Z", "")

	// Without --require-fresh: exit 0, JSON asserts stale=true.
	code, stdout, stderr := runPinned(argsFor(dir, "--json", "pr", "list")...)
	if code != 0 {
		t.Fatalf("stale list exit=%d, want 0; stderr=%q", code, stderr)
	}
	env := decodeJSONEnvelope(t, stdout)
	if fresh := dataMap(t, env)["freshness"].(map[string]any); fresh["stale"] != true {
		t.Fatalf("freshness = %v, want stale true", fresh)
	}
	// Text mode without the flag also exits 0 and labels staleness.
	code, stdout, _ = runPinned(argsFor(dir, "pr", "list")...)
	if code != 0 || !strings.Contains(stdout, "daemon stale") || !strings.Contains(stdout, "stale=true") {
		t.Fatalf("stale text list exit=%d out=%q, want 0 labelled stale", code, stdout)
	}
	// With --require-fresh: exit 5, output still printed.
	code, stdout, stderr = runPinned(argsFor(dir, "--json", "pr", "list", "--require-fresh")...)
	if code != 5 {
		t.Fatalf("require-fresh stale list exit=%d, want 5", code)
	}
	env = decodeJSONEnvelope(t, stdout)
	if fresh := dataMap(t, env)["freshness"].(map[string]any); fresh["stale"] != true {
		t.Fatalf("require-fresh freshness = %v, want stale true", fresh)
	}
	// Task 16 hint audit + Task 17: stdout stays the success envelope,
	// but stderr now carries the standard error envelope (code
	// stale_state) naming the concrete next command for the stale
	// (exit 5) read.
	staleEnv := decodeJSONEnvelope(t, stderr)
	if staleEnv.OK || staleEnv.Error.Code != "stale_state" || staleEnv.Error.Message != "daemon state is stale" {
		t.Errorf("require-fresh stderr envelope = %+v, want stale_state/'daemon state is stale'", staleEnv.Error)
	}
	if !strings.Contains(staleEnv.Error.Hint, "daemon status") || !strings.Contains(staleEnv.Error.Hint, "doctor") {
		t.Errorf("require-fresh stderr hint = %q, want a hint naming 'daemon status'/'doctor'", staleEnv.Error.Hint)
	}
	// pr show shares the helper: same JSON stale envelope on stderr.
	code, stdout, stderr = runPinned(argsFor(dir, "--json", "pr", "show", "delightiq/diq-backend#7002", "--require-fresh")...)
	if code != 5 {
		t.Fatalf("require-fresh stale show --json exit=%d, want 5; stdout=%q stderr=%q", code, stdout, stderr)
	}
	env = decodeJSONEnvelope(t, stdout)
	if !env.OK {
		t.Errorf("require-fresh stale show stdout envelope = %+v, want success", env)
	}
	staleEnv = decodeJSONEnvelope(t, stderr)
	if staleEnv.OK || staleEnv.Error.Code != "stale_state" {
		t.Errorf("require-fresh stale show stderr envelope = %+v, want stale_state", staleEnv.Error)
	}
	code, stdout, stderr = runPinned(argsFor(dir, "pr", "show", "delightiq/diq-backend#7002", "--require-fresh")...)
	if code != 5 || !strings.Contains(stdout, "daemon stale") {
		t.Fatalf("require-fresh stale show exit=%d out=%q, want 5 labelled", code, stdout)
	}
	// Text mode keeps the plain hint line byte-identical.
	wantStaleLine := "hint: daemon state is stale; run 'pr-manager daemon status' (and 'pr-manager doctor' if needed) — do not present this data as current\n"
	if stderr != wantStaleLine {
		t.Errorf("require-fresh stale show text stderr = %q, want %q", stderr, wantStaleLine)
	}

	// Stale by poll_error even with a recent generated_at.
	dir2 := t.TempDir()
	writeCLIFixture(t, dir2, freshGeneratedAt, "gh boom")
	code, stdout, _ = runPinned(argsFor(dir2, "--json", "pr", "show", "delightiq/diq-backend#7002", "--require-fresh")...)
	if code != 5 {
		t.Fatalf("poll_error show exit=%d, want 5; stdout=%q", code, stdout)
	}
	env = decodeJSONEnvelope(t, stdout)
	fresh := dataMap(t, env)["freshness"].(map[string]any)
	if fresh["stale"] != true || fresh["poll_error"] != "gh boom" {
		t.Fatalf("poll_error freshness = %v", fresh)
	}

	// Fresh + --require-fresh: exit 0.
	dir3 := t.TempDir()
	writeCLIFixture(t, dir3, freshGeneratedAt, "")
	code, _, _ = runPinned(argsFor(dir3, "pr", "list", "--require-fresh")...)
	if code != 0 {
		t.Fatalf("fresh require-fresh exit=%d, want 0", code)
	}
}

func TestFeatureReadsCarryFreshnessAndSnakeCase(t *testing.T) {
	dir := t.TempDir()
	writeCLIFixture(t, dir, freshGeneratedAt, "")

	// feature list --json: additive data.freshness next to features.
	code, stdout, stderr := runPinned(argsFor(dir, "--json", "feature", "list")...)
	if code != 0 {
		t.Fatalf("feature list exit=%d stderr=%q", code, stderr)
	}
	env := decodeJSONEnvelope(t, stdout)
	data := dataMap(t, env)
	fresh, _ := data["freshness"].(map[string]any)
	if fresh == nil || fresh["stale"] != false || fresh["generated_at"] != freshGeneratedAt {
		t.Fatalf("feature list freshness = %v (data=%v)", fresh, data)
	}
	if _, ok := data["features"].([]any); !ok {
		t.Fatalf("feature list features = %v", data["features"])
	}

	// feature show --json: freshness on the feature object (additive;
	// Task 6 keys name/prs/reminder unchanged), reminder snake_case.
	dir2 := t.TempDir()
	for name, content := range map[string]string{
		"config.yaml": "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: delightiq/diq-backend\n",
		"tracking.yaml": `tracking_version: 1
features:
  - name: WithReminder
    archived: false
    reminder:
      timeout_hours: 72
      repeat_hours: 12
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002
        stack: 1
        reminder:
          timeout_hours: 5
`,
		"state.yaml": "state_version: 1\ngenerated_at: " + freshGeneratedAt + "\npoll_error: \"\"\nprs: {}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir2, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	code, stdout, stderr = runPinned(argsFor(dir2, "--json", "feature", "show", "WithReminder")...)
	if code != 0 {
		t.Fatalf("feature show exit=%d stderr=%q", code, stderr)
	}
	if strings.Contains(stdout, "TimeoutHours") || strings.Contains(stdout, "RepeatHours") {
		t.Fatalf("feature show JSON leaks PascalCase reminder keys:\n%s", stdout)
	}
	if !strings.Contains(stdout, `"timeout_hours":72`) || !strings.Contains(stdout, `"timeout_hours":5`) {
		t.Fatalf("feature show JSON missing snake_case reminder:\n%s", stdout)
	}
	env = decodeJSONEnvelope(t, stdout)
	data = dataMap(t, env)
	if data["name"] != "WithReminder" {
		t.Fatalf("feature show data = %v", data)
	}
	fresh, _ = data["freshness"].(map[string]any)
	if fresh == nil || fresh["stale"] != false {
		t.Fatalf("feature show freshness = %v", data["freshness"])
	}
	// Text mode keeps Task 6 behaviour (no freshness requirement).
	stdout, _ = mustRunPinned(t, dir2, "feature", "show", "WithReminder")
	if !strings.Contains(stdout, "WithReminder") {
		t.Fatalf("feature show text = %q", stdout)
	}
}
