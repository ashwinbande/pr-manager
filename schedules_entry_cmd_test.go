package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Ticket D5 CLI tests (SPEC-HOOKS-V2 §9 schedules block): add-schedule
// validations + duplicate exit 2, remove absent + block deletion,
// list-schedules next-due/last-slot/error field, feature mode
// storage, `hooks test schedule` PR/feature/per_pr forms, --scope
// rejection, and daemon status soonest slot.

func scheduleList(t *testing.T, data map[string]any) []map[string]any {
	t.Helper()
	raw, _ := data["schedules"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, s := range raw {
		m, _ := s.(map[string]any)
		if m == nil {
			t.Fatalf("schedules entry not a map: %v", s)
		}
		out = append(out, m)
	}
	return out
}

func scheduleActions(t *testing.T, entry map[string]any) []map[string]any {
	t.Helper()
	raw, _ := entry["actions"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, a := range raw {
		m, _ := a.(map[string]any)
		if m == nil {
			t.Fatalf("schedule action not a map: %v (entry %v)", a, entry)
		}
		out = append(out, m)
	}
	return out
}

func scheduleByName(t *testing.T, data map[string]any, name string) map[string]any {
	t.Helper()
	for _, s := range scheduleList(t, data) {
		if s["name"] == name {
			return s
		}
	}
	t.Fatalf("schedule %q not in %v", name, data["schedules"])
	return nil
}

func TestPRAddScheduleValidations(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")

	data := runHookJSON(t, dir, "pr", "add-schedule", cliBackend7002, "daily", "--cron", "0 9 * * *", "--tz", "UTC", "--expiry", "1h", "--timeout", "5", "--command", "echo hi {{schedule_name}}")
	if data["name"] != "daily" || data["cron"] != "0 9 * * *" || data["timezone"] != "UTC" || data["expiry"] != "1h" || data["timeout_seconds"].(float64) != 5 || data["scope"] != "pr" {
		t.Errorf("add-schedule data = %v", data)
	}
	// Existing name = exit 2 (no overwrite), even for an identical request.
	env := runHookExpect2(t, dir, "pr", "add-schedule", cliBackend7002, "daily", "--cron", "0 10 * * *", "--command", "echo other")
	if env.Error.Code != "schedule_exists" {
		t.Errorf("duplicate code = %q, want schedule_exists", env.Error.Code)
	}
	runHookExpect2(t, dir, "pr", "add-schedule", cliBackend7002, "daily", "--cron", "0 9 * * *", "--tz", "UTC", "--expiry", "1h", "--timeout", "5", "--command", "echo hi {{schedule_name}}")

	cases := []struct {
		what string
		rest []string
	}{
		{"bad cron", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "bogus", "--command", "echo x"}},
		{"6-field cron", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "0 0 9 * * *", "--command", "echo x"}},
		{"bad tz", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "0 9 * * *", "--tz", "Nope/Zone", "--command", "echo x"}},
		{"@every", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "@every 1h", "--command", "echo x"}},
		{"embedded TZ", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "TZ=UTC 0 9 * * *", "--command", "echo x"}},
		{"embedded CRON_TZ", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "CRON_TZ=UTC 0 9 * * *", "--command", "echo x"}},
		{"bad expiry", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "0 9 * * *", "--expiry", "bogus", "--command", "echo x"}},
		{"negative expiry", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "0 9 * * *", "--expiry", "-1h", "--command", "echo x"}},
		{"zero timeout", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "0 9 * * *", "--timeout", "0", "--command", "echo x"}},
		{"negative timeout", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "0 9 * * *", "--timeout", "-2", "--command", "echo x"}},
		{"empty command", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "0 9 * * *", "--command", ""}},
		{"quoted placeholder", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "0 9 * * *", "--command", "echo '{{title}}'"}},
		// LOW-1: placeholders inside heredoc bodies are rejected at
		// scan time (A6), including quoted-delimiter forms.
		{"heredoc placeholder", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "0 9 * * *", "--command", "cat <<EOF\n{{vars.x}}\nEOF"}},
		{"heredoc quoted placeholder", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "0 9 * * *", "--command", "cat <<'EOF'\n{{vars.x}}\nEOF"}},
		{"missing cron", []string{"pr", "add-schedule", cliBackend7002, "s1", "--command", "echo x"}},
		{"missing command", []string{"pr", "add-schedule", cliBackend7002, "s1", "--cron", "0 9 * * *"}},
	}
	for _, tc := range cases {
		runHookExpect2(t, dir, tc.rest...)
	}
	runHookExpect2(t, dir, "pr", "add-schedule", cliBackend7002, "s1", "--cron", "0 9 * * *", "--timeout", "abc", "--command", "echo x")
	// PR schedules have no --mode flag: parser rejects it (unknown flag).
	env = runHookExpect2(t, dir, "pr", "add-schedule", cliBackend7002, "s1", "--cron", "0 9 * * *", "--mode", "per_pr", "--command", "echo x")
	if !strings.Contains(env.Error.Message, "unknown flag --mode") {
		t.Errorf("pr add-schedule --mode: message = %q, want unknown flag", env.Error.Message)
	}
	// No rejected schedule landed: only "daily" is listed.
	view := runHookJSON(t, dir, "pr", "list-schedules", cliBackend7002)
	if got := scheduleList(t, view); len(got) != 1 || got[0]["name"] != "daily" {
		t.Errorf("list after rejections = %v, want only daily", got)
	}
	// --expiry 0 = unset: field omitted from the file and the listing.
	runHookJSON(t, dir, "pr", "add-schedule", cliBackend7002, "noexpiry", "--cron", "0 9 * * *", "--expiry", "0", "--command", "echo y")
	content, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	if strings.Contains(string(content), "expiry: 0") {
		t.Errorf("expiry 0 stored in file:\n%s", content)
	}
	view = runHookJSON(t, dir, "pr", "list-schedules", cliBackend7002)
	if _, has := scheduleByName(t, view, "noexpiry")["expiry"]; has {
		t.Errorf("expiry 0 listed: %v", scheduleByName(t, view, "noexpiry"))
	}
	// LOW-1: expiry is stored trimmed (" 1h30m " -> "1h30m").
	data = runHookJSON(t, dir, "pr", "add-schedule", cliBackend7002, "trimmedexpiry", "--cron", "0 9 * * *", "--expiry", " 1h30m ", "--command", "echo z")
	if data["expiry"] != "1h30m" {
		t.Errorf("trimmed expiry data = %v, want 1h30m", data["expiry"])
	}
	content, _ = os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	if !strings.Contains(string(content), "expiry: 1h30m") {
		t.Errorf("trimmed expiry not stored trimmed:\n%s", content)
	}
	view = runHookJSON(t, dir, "pr", "list-schedules", cliBackend7002)
	if got := scheduleByName(t, view, "trimmedexpiry")["expiry"]; got != "1h30m" {
		t.Errorf("trimmed expiry listed = %v, want 1h30m", got)
	}
}

func TestPRRemoveScheduleBlockDeletion(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")
	runHookJSON(t, dir, "pr", "add-schedule", cliBackend7002, "one", "--cron", "0 9 * * *", "--command", "echo one")
	runHookJSON(t, dir, "pr", "add-schedule", cliBackend7002, "two", "--cron", "0 10 * * *", "--command", "echo two")

	env := runHookExpect2(t, dir, "pr", "remove-schedule", cliBackend7002, "nope")
	if env.Error.Code != "schedule_not_found" || !strings.Contains(env.Error.Message, "one") || !strings.Contains(env.Error.Message, "two") {
		t.Errorf("remove absent: code=%q msg=%q, want schedule_not_found listing names", env.Error.Code, env.Error.Message)
	}
	data := runHookJSON(t, dir, "pr", "remove-schedule", cliBackend7002, "one")
	if data["name"] != "one" || data["command"] != "echo one" {
		t.Errorf("remove data = %v", data)
	}
	runHookJSON(t, dir, "pr", "remove-schedule", cliBackend7002, "two")
	content, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	for _, line := range strings.Split(string(content), "\n") {
		if strings.TrimSpace(line) == "schedules:" {
			t.Errorf("active schedules: block left after last removal:\n%s", content)
		}
	}
	runHookExpect2(t, dir, "pr", "remove-schedule", cliBackend7002, "one")
	runHookExpect2(t, dir, "pr", "remove-schedule", cliBackend7003, "one")
}

func TestListSchedulesNextDueLastSlotAndError(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\n")
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    prs:
      - url: `+cliBackend7002+`
        stack: 1
        schedules:
          daily: {cron: "0 9 * * *", timezone: UTC, actions: [{command: "echo daily"}]}
          future: {cron: "0 9 * * *", timezone: UTC, actions: [{command: "echo future"}]}
          hourlybad: {cron: "bogus", actions: [{command: "echo bad"}]}
          noslot: {cron: "0 12 * * *", timezone: UTC, actions: [{command: "echo noslot"}]}
`)
	writeTextFile(t, filepath.Join(dir, "state.yaml"), `state_version: 1
generated_at: 2026-12-11T11:59:00Z
prs:
  "`+cliBackend7002+`":
    schedules:
      daily: {last_fired_slot: 2026-12-11T09:00:00Z, cron: "0 9 * * *", timezone: UTC}
      future: {last_fired_slot: 2026-12-13T09:00:00Z, cron: "0 9 * * *", timezone: UTC}
`)
	// Pinned now 2026-12-11T12:00Z (runPinned / hooksTestJSON).
	data := hooksTestJSON(t, dir, "pr", "list-schedules", cliBackend7002)
	daily := scheduleByName(t, data, "daily")
	if daily["last_fired_slot"] != "2026-12-11T09:00:00Z" || daily["next_due"] != "2026-12-12T09:00:00Z" {
		t.Errorf("daily = %v, want last 12-11T09 next 12-12T09", daily)
	}
	// Future last slot (clock skew): next computed from the slot.
	future := scheduleByName(t, data, "future")
	if future["next_due"] != "2026-12-14T09:00:00Z" {
		t.Errorf("future next_due = %v, want 2026-12-14T09:00Z", future["next_due"])
	}
	// No state entry: null last slot, next from now (12:00 slot is
	// strictly-after, so tomorrow 12:00).
	noslot := scheduleByName(t, data, "noslot")
	if noslot["last_fired_slot"] != nil || noslot["next_due"] != "2026-12-12T12:00:00Z" {
		t.Errorf("noslot = %v, want null last + next 12-12T12", noslot)
	}
	// Hand-edited bad cron: per-entry error, non-fatal listing.
	bad := scheduleByName(t, data, "hourlybad")
	if bad["error"] == nil || bad["error"] == "" || bad["next_due"] != nil {
		t.Errorf("hourlybad = %v, want error string + null next_due", bad)
	}
	// Sorted by name.
	got := scheduleList(t, data)
	names := []string{}
	for _, s := range got {
		names = append(names, s["name"].(string))
	}
	if strings.Join(names, ",") != "daily,future,hourlybad,noslot" {
		t.Errorf("names order = %v", names)
	}
	// Text mode carries next_due/last slot/error lines.
	stdout, _ := mustRunPinned(t, dir, "pr", "list-schedules", cliBackend7002)
	for _, want := range []string{"next_due: 2026-12-12T09:00:00Z", "last_fired_slot: 2026-12-11T09:00:00Z", "error:"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("text list-schedules missing %q:\n%s", want, stdout)
		}
	}
}

// MED-1: a bad-shaped schedule unit (timeout_seconds: "abc") must
// not fail list-schedules or daemon status wholesale (poll's
// tolerant decode already drops it). The bad unit is omitted;
// siblings list / count normally. Both PR and feature lists.
func TestListSchedulesBadShapedEntryOmittedSiblingsListed(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\n")
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    schedules:
      featgood: {cron: "0 9 * * *", timezone: UTC, actions: [{command: "echo featgood"}]}
      featbad: {cron: "0 0 * * *", timezone: UTC, actions: [{command: "echo featbad", timeout_seconds: "abc"}]}
    prs:
      - url: `+cliBackend7002+`
        stack: 1
        schedules:
          good: {cron: "0 9 * * *", timezone: UTC, actions: [{command: "echo good", timeout_seconds: 5}]}
          badshape: {cron: "0 0 * * *", timezone: UTC, actions: [{command: "echo bad", timeout_seconds: "abc"}]}
`)
	// PR list: exit 0 (hooksTestJSON/runHookJSON fatal otherwise),
	// valid sibling listed, bad-shaped unit omitted.
	data := hooksTestJSON(t, dir, "pr", "list-schedules", cliBackend7002)
	if got := scheduleList(t, data); len(got) != 1 || got[0]["name"] != "good" {
		t.Fatalf("pr list with bad-shaped sibling = %v, want only [good]", got)
	}
	if got := scheduleByName(t, data, "good"); len(scheduleActions(t, got)) != 1 || scheduleActions(t, got)[0]["command"] != "echo good" || scheduleActions(t, got)[0]["timeout_seconds"].(float64) != 5 {
		t.Errorf("good entry = %v", got)
	}
	// Feature list: same tolerant behaviour at feature scope.
	fdata := hooksTestJSON(t, dir, "feature", "list-schedules", "Alpha")
	if got := scheduleList(t, fdata); len(got) != 1 || got[0]["name"] != "featgood" {
		t.Fatalf("feature list with bad-shaped sibling = %v, want only [featgood]", got)
	}
	// Daemon status soonest: both bad-shaped units carry cron
	// "0 0 * * *" (earlier than 09:00) — soonest must still be a
	// valid sibling, not absent wholesale. Feature schedules sort
	// before PR schedules; both valid siblings are 09:00 next day
	// from pinned now, so featgood wins the tie (tracking order).
	code, stdout, stderr := runDaemonStatusPinned(t, dir, true)
	if code != 0 {
		t.Fatalf("daemon status exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	ns, _ := dataMap(t, decodeJSONEnvelope(t, stdout))["next_schedule"].(map[string]any)
	if ns == nil {
		t.Fatalf("next_schedule missing (bad-shaped unit killed it): %v", stdout)
	}
	if ns["name"] != "featgood" || ns["scope"] != "feature" || ns["next_due"] != "2026-12-12T09:00:00Z" {
		t.Errorf("next_schedule = %v, want featgood feature 2026-12-12T09:00:00Z", ns)
	}
}

func TestFeatureScheduleModeStorage(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")

	// Default feature mode: omitted from the file.
	runHookJSON(t, dir, "feature", "add-schedule", "Alpha", "sched_a", "--cron", "0 9 * * *", "--command", "echo a")
	// Explicit feature mode: also omitted (default).
	runHookJSON(t, dir, "feature", "add-schedule", "Alpha", "sched_c", "--cron", "0 9 * * *", "--command", "echo c", "--mode", "feature")
	// per_pr: stored.
	runHookJSON(t, dir, "feature", "add-schedule", "Alpha", "sched_b", "--cron", "0 9 * * *", "--command", "echo b", "--mode", "per_pr")

	content, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	s := string(content)
	if strings.Count(s, "mode: per_pr") != 1 || strings.Count(s, "mode:") != 1 {
		t.Errorf("mode storage wrong (want only one per_pr):\n%s", s)
	}
	// Duplicate name = exit 2; invalid mode = exit 2.
	env := runHookExpect2(t, dir, "feature", "add-schedule", "Alpha", "sched_a", "--cron", "0 9 * * *", "--command", "echo x")
	if env.Error.Code != "schedule_exists" {
		t.Errorf("dup code = %q, want schedule_exists", env.Error.Code)
	}
	runHookExpect2(t, dir, "feature", "add-schedule", "Alpha", "sched_x", "--cron", "0 9 * * *", "--command", "echo x", "--mode", "bogus")
	runHookExpect2(t, dir, "feature", "add-schedule", "Nope", "sched_x", "--cron", "0 9 * * *", "--command", "echo x")

	// Effective modes in the listing: feature default shown.
	data := hooksTestJSON(t, dir, "feature", "list-schedules", "Alpha")
	if got := scheduleByName(t, data, "sched_a")["mode"]; got != "feature" {
		t.Errorf("sched_a mode = %v, want feature", got)
	}
	if got := scheduleByName(t, data, "sched_b")["mode"]; got != "per_pr" {
		t.Errorf("sched_b mode = %v, want per_pr", got)
	}
	if got := scheduleByName(t, data, "sched_c")["mode"]; got != "feature" {
		t.Errorf("sched_c mode = %v, want feature", got)
	}
	// Last slot comes from StateFeature.Schedules.
	writeTextFile(t, filepath.Join(dir, "state.yaml"), `state_version: 1
generated_at: 2026-12-11T11:59:00Z
features:
  Alpha:
    schedules:
      sched_b: {last_fired_slot: 2026-12-10T09:00:00Z, cron: "0 9 * * *"}
`)
	data = hooksTestJSON(t, dir, "feature", "list-schedules", "Alpha")
	if got := scheduleByName(t, data, "sched_b")["last_fired_slot"]; got != "2026-12-10T09:00:00Z" {
		t.Errorf("sched_b last_fired_slot = %v, want 2026-12-10T09:00:00Z", got)
	}
	if got := scheduleByName(t, data, "sched_a")["last_fired_slot"]; got != nil {
		t.Errorf("sched_a last_fired_slot = %v, want null", got)
	}
	// Remove absent = exit 2; remove works; last removal deletes block.
	runHookExpect2(t, dir, "feature", "remove-schedule", "Alpha", "nope")
	runHookJSON(t, dir, "feature", "remove-schedule", "Alpha", "sched_a")
	runHookJSON(t, dir, "feature", "remove-schedule", "Alpha", "sched_b")
	runHookJSON(t, dir, "feature", "remove-schedule", "Alpha", "sched_c")
	content, _ = os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	for _, line := range strings.Split(string(content), "\n") {
		if strings.TrimSpace(line) == "schedules:" {
			t.Errorf("active feature schedules: block left:\n%s", content)
		}
	}
}

// --- hooks test schedule --------------------------------------------------------

func writeScheduleHooksFixture(t *testing.T, dir string) {
	t.Helper()
	writeHooksFixture(t, dir, `config_version: 1
repos:
  - name: delightiq/diq-backend
`)
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    vars:
      greeting: featval
    schedules:
      feat_mode: {cron: "0 9 * * *", actions: [{command: "printf %s {{schedule_name}}:{{feature}}:{{feature_pr_count}} > feat-sched.txt"}]}
      perpr:
        cron: "0 9 * * *"
        mode: per_pr
        actions:
          - command: "printf %s {{schedule_name}}:{{pr_number}} > perpr.txt"
    prs:
      - url: `+cliBackend7002+`
        stack: 1
        vars: {greeting: prval}
        schedules:
          daily_nudge:
            cron: "0 9 * * *"
            actions:
              - command: "printf %s {{schedule_name}}:{{pr_number}}:{{vars.greeting}} > sched.txt"
                timeout_seconds: 5
          unset_one: {cron: "0 9 * * *", actions: [{command: "touch marker-{{vars.missing}}.txt"}]}
      - url: `+cliBackend7003+`
        stack: 2
      - url: https://github.com/delightiq/diq-backend/pull/7004
        stack: 3
`)
	// 7003 snapshot (both needed for per_pr fan-out); 7004 has none.
	statePath := filepath.Join(dir, "state.yaml")
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	writeTextFile(t, statePath, string(raw)+`  "`+cliBackend7003+`":
    snapshot:
      number: 7003
      title: "second PR"
      url: "`+cliBackend7003+`"
      state: OPEN
      isDraft: false
      mergeable: MERGEABLE
      headRefOid: head7003
      baseRefOid: base7003
      baseRefName: main
      headRefName: feat/two
      updatedAt: 2026-12-11T08:30:00Z
      latestReviews: []
      reviewRequests: []
`)
}

func TestHooksTestSchedulePRDryRunAndExecute(t *testing.T) {
	dir := t.TempDir()
	writeScheduleHooksFixture(t, dir)

	data := hooksTestJSON(t, dir, "hooks", "test", "schedule", "daily_nudge", "--pr", "delightiq/diq-backend#7002")
	if data["schedule"] != "daily_nudge" || data["event"] != "schedule_due" || data["scope"] != "pr" || data["executed"] != false {
		t.Fatalf("schedule test data = %v", data)
	}
	if data["pr_url"] != cliBackend7002 || data["feature"] != "Alpha" {
		t.Errorf("identity = pr_url %v feature %v", data["pr_url"], data["feature"])
	}
	cmds := testCommands(t, data)
	if len(cmds) != 1 {
		t.Fatalf("commands = %v, want 1", cmds)
	}
	c0 := cmds[0]
	if c0["scope"] != "pr" || c0["schedule"] != "daily_nudge" || c0["timeout_seconds"].(float64) != 5 {
		t.Errorf("cmd = %v, want scope pr schedule daily_nudge timeout 5", c0)
	}
	if want := "printf %s 'daily_nudge':'7002':'prval' > sched.txt"; c0["rendered_command"] != want {
		t.Errorf("rendered = %v, want %q", c0["rendered_command"], want)
	}
	if _, err := os.Stat(filepath.Join(dir, "sched.txt")); !os.IsNotExist(err) {
		t.Errorf("dry-run created sched.txt")
	}
	// <number> + --repo PRREF form resolves identically.
	data = hooksTestJSON(t, dir, "hooks", "test", "schedule", "daily_nudge", "--pr", "7002", "--repo", "delightiq/diq-backend")
	if data["pr_url"] != cliBackend7002 {
		t.Errorf("--repo form pr_url = %v, want %s", data["pr_url"], cliBackend7002)
	}

	// Execute: marker file + actions.log scope/schedule/via.
	stdout, _ := mustRunPinned(t, dir, "hooks", "test", "schedule", "daily_nudge", "--pr", "delightiq/diq-backend#7002", "--execute")
	if !strings.Contains(stdout, "schedule: daily_nudge") {
		t.Errorf("execute text missing schedule line:\n%s", stdout)
	}
	got, err := os.ReadFile(filepath.Join(dir, "sched.txt"))
	if err != nil || string(got) != "daily_nudge:7002:prval" {
		t.Fatalf("sched.txt = %q err=%v", got, err)
	}
	logData, err := os.ReadFile(filepath.Join(dir, "actions.log"))
	if err != nil {
		t.Fatalf("read actions.log: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(logData), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("actions.log lines = %d, want 1\n%s", len(lines), logData)
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &entry); err != nil {
		t.Fatalf("log JSON: %v", err)
	}
	if entry["scope"] != "pr" || entry["schedule"] != "daily_nudge" || entry["via"] != "hooks-test" || entry["event"] != "schedule_due" {
		t.Errorf("log entry = %v, want scope pr schedule daily_nudge via hooks-test event schedule_due", entry)
	}

	// Unset var: dry-run warns, execute skips+logs, no marker.
	stdout, _ = mustRunPinned(t, dir, "hooks", "test", "schedule", "unset_one", "--pr", "delightiq/diq-backend#7002")
	if !strings.Contains(stdout, "unset var: missing") || !strings.Contains(stdout, "would skip") {
		t.Errorf("dry unset text:\n%s", stdout)
	}
	stdout, _ = mustRunPinned(t, dir, "hooks", "test", "schedule", "unset_one", "--pr", "delightiq/diq-backend#7002", "--execute")
	if !strings.Contains(stdout, "unset_var=missing") {
		t.Errorf("execute unset text:\n%s", stdout)
	}
	if _, err := os.Stat(filepath.Join(dir, "marker-.txt")); !os.IsNotExist(err) {
		t.Errorf("unset-var schedule executed (marker exists)")
	}
}

func TestHooksTestScheduleErrors(t *testing.T) {
	dir := t.TempDir()
	writeScheduleHooksFixture(t, dir)

	// Missing schedule: exit 2 listing available names.
	env := runHookExpect2(t, dir, "hooks", "test", "schedule", "nope", "--pr", "delightiq/diq-backend#7002")
	if env.Error.Code != "schedule_not_found" || !strings.Contains(env.Error.Message, "daily_nudge") || !strings.Contains(env.Error.Message, "unset_one") {
		t.Errorf("missing schedule: code=%q msg=%q", env.Error.Code, env.Error.Message)
	}
	env = runHookExpect2(t, dir, "hooks", "test", "schedule", "nope", "--feature", "Alpha")
	if env.Error.Code != "schedule_not_found" || !strings.Contains(env.Error.Message, "feat_mode") || !strings.Contains(env.Error.Message, "perpr") {
		t.Errorf("missing feature schedule: code=%q msg=%q", env.Error.Code, env.Error.Message)
	}
	// --pr + --feature = exit 2; neither = exit 2; --scope = exit 2.
	runHookExpect2(t, dir, "hooks", "test", "schedule", "daily_nudge", "--pr", "delightiq/diq-backend#7002", "--feature", "Alpha")
	runHookExpect2(t, dir, "hooks", "test", "schedule", "daily_nudge")
	env = runHookExpect2(t, dir, "hooks", "test", "schedule", "daily_nudge", "--pr", "delightiq/diq-backend#7002", "--scope", "pr")
	if !strings.Contains(env.Error.Message, "--scope") {
		t.Errorf("--scope rejection msg = %q", env.Error.Message)
	}
	runHookExpect2(t, dir, "hooks", "test", "schedule", "daily_nudge", "--pr", "delightiq/diq-backend#7002", "--scope", "all")
	// Missing name positional = exit 2.
	runHookExpect2(t, dir, "hooks", "test", "schedule", "--pr", "delightiq/diq-backend#7002")
}

func TestHooksTestScheduleFeatureForms(t *testing.T) {
	dir := t.TempDir()
	writeScheduleHooksFixture(t, dir)

	// Mode feature (default): one feature-context run.
	data := hooksTestJSON(t, dir, "hooks", "test", "schedule", "feat_mode", "--feature", "Alpha")
	cmds := testCommands(t, data)
	if len(cmds) != 1 || cmds[0]["scope"] != "feature" || cmds[0]["schedule"] != "feat_mode" {
		t.Fatalf("feat_mode cmds = %v, want 1 feature run", cmds)
	}
	if data["pr_url"] != "" || data["feature"] != "Alpha" || data["scope"] != "feature" {
		t.Errorf("feat_mode identity = %v", data)
	}
	// 7004 never polled: counts include it in total+degraded.
	if data["feature_pr_count"].(float64) != 3 {
		t.Errorf("feature_pr_count = %v, want 3", data["feature_pr_count"])
	}
	if want := "printf %s 'feat_mode':'Alpha':'3' > feat-sched.txt"; cmds[0]["rendered_command"] != want {
		t.Errorf("feat_mode rendered = %v, want %q", cmds[0]["rendered_command"], want)
	}

	// Mode per_pr: fan-out over universe A (7002+7003 snapshots OPEN
	// non-draft; 7004 never polled excluded).
	data = hooksTestJSON(t, dir, "hooks", "test", "schedule", "perpr", "--feature", "Alpha")
	cmds = testCommands(t, data)
	if len(cmds) != 2 {
		t.Fatalf("perpr cmds = %d, want 2 (%v)", len(cmds), cmds)
	}
	if cmds[0]["pr_url"] != cliBackend7002 || cmds[1]["pr_url"] != cliBackend7003 {
		t.Errorf("fan-out pr_urls = %v / %v", cmds[0]["pr_url"], cmds[1]["pr_url"])
	}
	if cmds[0]["scope"] != "feature" || cmds[0]["schedule"] != "perpr" {
		t.Errorf("fan-out cmd0 = %v, want scope feature schedule perpr", cmds[0])
	}
	if want := "printf %s 'perpr':'7002' > perpr.txt"; cmds[0]["rendered_command"] != want {
		t.Errorf("fan-out rendered0 = %v, want %q", cmds[0]["rendered_command"], want)
	}
	if want := "printf %s 'perpr':'7003' > perpr.txt"; cmds[1]["rendered_command"] != want {
		t.Errorf("fan-out rendered1 = %v, want %q", cmds[1]["rendered_command"], want)
	}
	// Text dry-run prints per-PR headers.
	stdout, _ := mustRunPinned(t, dir, "hooks", "test", "schedule", "perpr", "--feature", "Alpha")
	for _, want := range []string{"pr: " + cliBackend7002, "pr: " + cliBackend7003} {
		if !strings.Contains(stdout, want) {
			t.Errorf("fan-out text missing %q:\n%s", want, stdout)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "perpr.txt")); !os.IsNotExist(err) {
		t.Errorf("fan-out dry-run executed")
	}
	// Execute fan-out: both runs log with scope feature + schedule.
	mustRunPinned(t, dir, "hooks", "test", "schedule", "perpr", "--feature", "Alpha", "--execute")
	if got, err := os.ReadFile(filepath.Join(dir, "perpr.txt")); err != nil || string(got) != "perpr:7003" {
		t.Errorf("perpr.txt = %q err=%v, want perpr:7003 (second run last)", got, err)
	}
	logData, _ := os.ReadFile(filepath.Join(dir, "actions.log"))
	lines := strings.Split(strings.TrimRight(string(logData), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("fan-out log lines = %d, want 2\n%s", len(lines), logData)
	}
	for _, line := range lines {
		var e map[string]any
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("log JSON %v: %v", line, err)
		}
		if e["scope"] != "feature" || e["schedule"] != "perpr" || e["via"] != "hooks-test" {
			t.Errorf("fan-out log entry = %v", e)
		}
	}
}

func TestHooksTestScheduleDegradedPR(t *testing.T) {
	dir := t.TempDir()
	writeScheduleHooksFixture(t, dir)
	// Schedule-bearing never-polled PR (7004 has no snapshot).
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7004
        stack: 1
        schedules:
          lonely: {cron: "0 9 * * *", actions: [{command: "echo {{schedule_name}} {{title}}"}]}
`)
	data := hooksTestJSON(t, dir, "hooks", "test", "schedule", "lonely", "--pr", "delightiq/diq-backend#7004")
	if data["degraded"] != true {
		t.Fatalf("degraded = %v, want true (never polled)", data["degraded"])
	}
	emptyFields, _ := data["empty_fields"].([]any)
	foundTitle, foundSchedule := false, false
	for _, f := range emptyFields {
		if f == "title" {
			foundTitle = true
		}
		if f == "schedule_name" {
			foundSchedule = true
		}
	}
	if !foundTitle {
		t.Errorf("empty_fields = %v, want title", emptyFields)
	}
	if foundSchedule {
		t.Errorf("empty_fields = %v, schedule_name must not appear (always set in schedule form)", emptyFields)
	}
	cmds := testCommands(t, data)
	if len(cmds) == 1 && cmds[0]["rendered_command"] != "echo 'lonely' ''" {
		t.Errorf("degraded rendered = %v, want schedule_name rendered + empty title", cmds[0]["rendered_command"])
	}
}

// writeMultiActionScheduleFixture builds on the D5 fixture
// (snapshots: 7002 + 7003 OPEN) with multi-action schedules and a
// draft 7005 snapshot, so per_pr fan-out must include exactly
// 7002 and 7003 (7004 never polled, 7005 draft) with every action
// expanded per context (SPEC-ACTIONS section 5).
func writeMultiActionScheduleFixture(t *testing.T, dir string) {
	t.Helper()
	writeScheduleHooksFixture(t, dir)
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    schedules:
      feat_multi:
        cron: "0 9 * * *"
        actions:
          - command: "echo first"
          - notify:
              title: "FT"
              body: "feat notify"
      perpr_multi:
        cron: "0 9 * * *"
        mode: per_pr
        actions:
          - command: "echo {{pr_number}} a"
          - notify:
              body: "perpr {{pr_number}}"
    prs:
      - url: `+cliBackend7002+`
        stack: 1
        schedules:
          multi:
            cron: "0 9 * * *"
            actions:
              - notify:
                  title: "T {{pr_number}}"
                  body: "hi {{pr_number}}"
              - command: "echo second {{schedule_name}}"
      - url: `+cliBackend7003+`
        stack: 2
      - url: https://github.com/delightiq/diq-backend/pull/7004
        stack: 3
      - url: https://github.com/delightiq/diq-backend/pull/7005
        stack: 4
`)
	statePath := filepath.Join(dir, "state.yaml")
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read state: %v", err)
	}
	writeTextFile(t, statePath, string(raw)+`  "https://github.com/delightiq/diq-backend/pull/7005":
    snapshot:
      number: 7005
      title: "draft PR"
      url: "https://github.com/delightiq/diq-backend/pull/7005"
      state: OPEN
      isDraft: true
      mergeable: MERGEABLE
      headRefOid: head7005
      baseRefOid: base7005
      baseRefName: main
      headRefName: feat/five
      updatedAt: 2026-12-11T08:30:00Z
      latestReviews: []
      reviewRequests: []
`)
}

func TestHooksTestScheduleMultiActionExpansionOrder(t *testing.T) {
	dir := t.TempDir()
	writeMultiActionScheduleFixture(t, dir)

	// PR form: every action, list order, notify timeout 0.
	data := hooksTestJSON(t, dir, "hooks", "test", "schedule", "multi", "--pr", "delightiq/diq-backend#7002")
	cmds := testCommands(t, data)
	if len(cmds) != 2 {
		t.Fatalf("PR multi commands = %v, want 2", cmds)
	}
	if cmds[0]["kind"] != "notify" || cmds[0]["timeout_seconds"].(float64) != 0 || cmds[0]["rendered_command"] != "hi 7002" || cmds[0]["rendered_notify_title"] != "T 7002" {
		t.Errorf("cmd0 = %v, want notify hi 7002 timeout 0", cmds[0])
	}
	if _, ok := cmds[1]["kind"]; ok {
		t.Errorf("cmd1 carries kind key: %v, want command kind omitted", cmds[1])
	}
	if cmds[1]["rendered_command"] != "echo second 'multi'" {
		t.Errorf("cmd1 rendered = %v, want echo second multi", cmds[1]["rendered_command"])
	}

	// Feature form, mode feature: one context, actions in order.
	data = hooksTestJSON(t, dir, "hooks", "test", "schedule", "feat_multi", "--feature", "Alpha")
	cmds = testCommands(t, data)
	if len(cmds) != 2 {
		t.Fatalf("feat_multi commands = %v, want 2", cmds)
	}
	if _, ok := cmds[0]["kind"]; ok || cmds[1]["kind"] != "notify" || cmds[1]["timeout_seconds"].(float64) != 0 {
		t.Errorf("feat_multi kinds = %v / %v, want command then notify(timeout 0)", cmds[0]["kind"], cmds[1]["kind"])
	}
	for _, c := range cmds {
		if c["pr_url"] != "" || c["scope"] != "feature" || c["schedule"] != "feat_multi" {
			t.Errorf("feat_multi cmd = %v, want feature-scope pure context", c)
		}
	}

	// Feature form, mode per_pr: contexts (tracking order, universe
	// A only — 7004 never-polled and 7005 draft excluded silently)
	// x actions (list order inside each).
	data = hooksTestJSON(t, dir, "hooks", "test", "schedule", "perpr_multi", "--feature", "Alpha")
	cmds = testCommands(t, data)
	if len(cmds) != 4 {
		t.Fatalf("perpr_multi commands = %d, want 4 (2 contexts x 2 actions): %v", len(cmds), cmds)
	}
	wantSeq := []struct {
		prURL, kind string
	}{
		{cliBackend7002, ""}, {cliBackend7002, "notify"},
		{cliBackend7003, ""}, {cliBackend7003, "notify"},
	}
	for i, want := range wantSeq {
		kind, _ := cmds[i]["kind"].(string) // command kind omits the key
		if cmds[i]["pr_url"] != want.prURL || kind != want.kind {
			t.Errorf("cmd%d = pr_url %v kind %v, want %v/%q", i, cmds[i]["pr_url"], cmds[i]["kind"], want.prURL, want.kind)
		}
		if cmds[i]["scope"] != "feature" || cmds[i]["schedule"] != "perpr_multi" {
			t.Errorf("cmd%d = %v, want scope feature schedule perpr_multi", i, cmds[i])
		}
	}
	if cmds[1]["rendered_command"] != "perpr 7002" || cmds[3]["rendered_command"] != "perpr 7003" {
		t.Errorf("perpr rendered bodies = %v / %v, want perpr 7002 / perpr 7003", cmds[1]["rendered_command"], cmds[3]["rendered_command"])
	}
}

func TestHooksTestScheduleDegradedPRMultiActionExecute(t *testing.T) {
	dir := t.TempDir()
	writeScheduleHooksFixture(t, dir)
	// Never-polled PR (7004 has no snapshot) with a notify+command
	// schedule: PR-form degraded rendering lists empty_fields and
	// --execute executes the degraded actions (fake notifier only).
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7004
        stack: 1
        schedules:
          lonely:
            cron: "0 9 * * *"
            actions:
              - notify:
                  body: "degraded {{schedule_name}} {{title}}"
              - command: "echo {{schedule_name}}"
`)
	data := hooksTestJSON(t, dir, "hooks", "test", "schedule", "lonely", "--pr", "delightiq/diq-backend#7004")
	if data["degraded"] != true {
		t.Fatalf("degraded = %v, want true", data["degraded"])
	}
	emptyFields, _ := data["empty_fields"].([]any)
	foundTitle := false
	for _, f := range emptyFields {
		if f == "title" {
			foundTitle = true
		}
	}
	if !foundTitle {
		t.Errorf("empty_fields = %v, want title", emptyFields)
	}
	cmds := testCommands(t, data)
	if len(cmds) != 2 {
		t.Fatalf("degraded commands = %v, want 2 actions", cmds)
	}
	if cmds[0]["kind"] != "notify" || cmds[0]["timeout_seconds"].(float64) != 0 || cmds[0]["rendered_command"] != "degraded lonely " {
		t.Errorf("degraded notify = %v, want rendered with empty title field", cmds[0])
	}
	if cmds[1]["rendered_command"] != "echo 'lonely'" {
		t.Errorf("degraded command rendered = %v, want echo 'lonely'", cmds[1]["rendered_command"])
	}
	if _, err := os.Stat(filepath.Join(dir, "notify-calls.txt")); !os.IsNotExist(err) {
		t.Errorf("dry-run reached a notifier")
	}

	out := installFakeNotifier(t, dir)
	stdout, _ := mustRunPinned(t, dir, "hooks", "test", "schedule", "lonely", "--pr", "delightiq/diq-backend#7004", "--execute")
	if !strings.Contains(stdout, "timeout=0s") || !strings.Contains(stdout, "notify: pr-manager — degraded lonely ") {
		t.Errorf("execute text:\n%s", stdout)
	}
	calls, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("fake notifier calls: %v\nstdout:\n%s", err, stdout)
	}
	if !strings.Contains(string(calls), "body=degraded lonely ") {
		t.Errorf("fake notifier calls = %q, want degraded body with empty title", calls)
	}
}

func TestScheduleHelpSurfaces(t *testing.T) {
	dir := t.TempDir()
	for _, rest := range [][]string{
		{"pr", "add-schedule", "--help"}, {"pr", "remove-schedule", "--help"}, {"pr", "list-schedules", "--help"},
		{"feature", "add-schedule", "--help"}, {"feature", "remove-schedule", "--help"}, {"feature", "list-schedules", "--help"},
		{"pr", "--help"}, {"feature", "--help"}, {"hooks", "test", "--help"},
	} {
		code, stdout, _ := runCapture(argsFor(dir, rest...)...)
		if code != 0 || !strings.Contains(stdout, "Usage:") {
			t.Errorf("args %v exit=%d stdout=%q, want help", rest, code, stdout)
		}
	}
	// Group help lists the new subcommands; hooks test help documents
	// the schedule form and the --scope rejection.
	code, stdout, _ := runCapture(argsFor(dir, "pr", "--help")...)
	if code != 0 || !strings.Contains(stdout, "add-schedule") || !strings.Contains(stdout, "list-schedules") {
		t.Errorf("pr --help missing schedule commands:\n%s", stdout)
	}
	_, stdout, _ = runCapture(argsFor(dir, "hooks", "test", "--help")...)
	if !strings.Contains(stdout, "hooks test schedule") || !strings.Contains(stdout, "--scope is rejected") {
		t.Errorf("hooks test --help missing schedule form:\n%s", stdout)
	}
}

// LOW-3: a hand-edited non-canonical stored URL (leading-zero PR
// number) must still match canonically in HookTestScheduleForPR so
// PR vars are not lost (resolved via owner/repo#7002).
func TestHooksTestScheduleNonCanonicalStoredURLKeepsPRVars(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\n")
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    vars: {greeting: featval}
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/07002
        stack: 1
        vars: {greeting: variantval}
        schedules:
          daily: {cron: "0 9 * * *", actions: [{command: "echo {{vars.greeting}} {{schedule_name}}"}]}
`)
	data := hooksTestJSON(t, dir, "hooks", "test", "schedule", "daily", "--pr", "delightiq/diq-backend#7002")
	cmds := testCommands(t, data)
	if len(cmds) != 1 {
		t.Fatalf("commands = %v, want 1", cmds)
	}
	if want := "echo 'variantval' 'daily'"; cmds[0]["rendered_command"] != want {
		t.Errorf("rendered = %v, want %q (PR var from non-canonical stored URL)", cmds[0]["rendered_command"], want)
	}
}

// --- daemon status soonest -------------------------------------------------------

func runDaemonStatusPinned(t *testing.T, dir string, jsonMode bool) (int, string, string) {
	t.Helper()
	fake := &fakeCLIKendctl{}
	var stdout, stderr bytes.Buffer
	c := &cli{
		stdout: &stdout, stderr: &stderr,
		opts:         globalOptions{configDir: dir, json: jsonMode},
		stdin:        strings.NewReader(""),
		now:          func() time.Time { return pinnedNow },
		daemonRunner: fake.run,
		daemonUID:    501,
		daemonBinary: "/tmp/pr-manager-under-test",
	}
	code := c.cmdDaemon([]string{"status"})
	return code, stdout.String(), stderr.String()
}

func TestDaemonStatusSoonestSchedule(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\npoll_interval_seconds: 90\n")
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    schedules:
      featdaily: {cron: "0 9 * * *", timezone: UTC, actions: [{command: "echo f"}]}
    prs:
      - url: `+cliBackend7002+`
        stack: 1
        schedules:
          prdaily: {cron: "0 8 * * *", timezone: UTC, actions: [{command: "echo p"}]}
          badshape: {cron: "0 0 * * *", timezone: UTC, actions: [{command: "echo badshape", timeout_seconds: "abc"}]}
          brokencron: {cron: "bogus", actions: [{command: "echo b"}]}
  - name: ArchivedOne
    archived: true
    schedules:
      archdaily: {cron: "0 0 * * *", timezone: UTC, actions: [{command: "echo a"}]}
    prs: []
`)
	writeTextFile(t, filepath.Join(dir, "state.yaml"), `state_version: 1
generated_at: 2026-12-11T11:59:00Z
prs:
  "`+cliBackend7002+`":
    schedules:
      prdaily: {last_fired_slot: 2026-12-11T08:00:00Z, cron: "0 8 * * *", timezone: UTC}
features:
  Alpha:
    schedules:
      featdaily: {last_fired_slot: 2026-12-10T09:00:00Z, cron: "0 9 * * *", timezone: UTC}
`)
	// Pinned now 2026-12-11T12:00Z: prdaily next 12-12T08 (soonest),
	// featdaily 12-12T09, archived 00:00 excluded, bogus skipped,
	// badshape (00:00, timeout_seconds: "abc") omitted tolerantly
	// (MED-1) — strict decode would have killed the whole field.
	code, stdout, stderr := runDaemonStatusPinned(t, dir, true)
	if code != 0 {
		t.Fatalf("daemon status exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	data := dataMap(t, decodeJSONEnvelope(t, stdout))
	ns, _ := data["next_schedule"].(map[string]any)
	if ns == nil {
		t.Fatalf("next_schedule missing: %v", data)
	}
	if ns["name"] != "prdaily" || ns["scope"] != "pr" || ns["pr_url"] != cliBackend7002 || ns["feature"] != "Alpha" || ns["next_due"] != "2026-12-12T08:00:00Z" {
		t.Errorf("next_schedule = %v, want prdaily pr 7002 2026-12-12T08:00Z", ns)
	}
	// Text mode.
	_, stdout, _ = runDaemonStatusPinned(t, dir, false)
	if !strings.Contains(stdout, "next schedule: prdaily") || !strings.Contains(stdout, "2026-12-12T08:00:00Z") {
		t.Errorf("text status missing next schedule:\n%s", stdout)
	}

	// No schedules: field absent.
	dir2 := t.TempDir()
	writeTextFile(t, filepath.Join(dir2, "config.yaml"), "config_version: 1\n")
	code, stdout, _ = runDaemonStatusPinned(t, dir2, true)
	if code != 0 {
		t.Fatalf("empty daemon status exit=%d", code)
	}
	data2 := dataMap(t, decodeJSONEnvelope(t, stdout))
	if _, present := data2["next_schedule"]; present {
		t.Errorf("next_schedule present with no schedules: %v", data2["next_schedule"])
	}
}

// --- SPEC-ACTIONS T5: schedule actions ----------------------------------------

func TestScheduleActionsRoundTripPR(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")

	// create: one initial command action, timeout on the action.
	data := runHookJSON(t, dir, "pr", "add-schedule", cliBackend7002, "daily", "--cron", "0 9 * * *", "--timeout", "5", "--command", "echo one")
	if data["command"] != "echo one" || data["timeout_seconds"].(float64) != 5 {
		t.Errorf("add-schedule data = %v, want affected command+timeout 5", data)
	}
	assertNoKey(t, data, "kind")
	assertNoKey(t, data, "notify_title")
	assertNoKey(t, data, "notify_body")

	// append: notify action (affected-action view of the added one).
	data = runHookJSON(t, dir, "pr", "add-schedule-action", cliBackend7002, "daily", "--notify-body", "hi {{pr_number}}", "--notify-title", "T")
	if data["kind"] != "notify" || data["notify_title"] != "T" || data["notify_body"] != "hi {{pr_number}}" {
		t.Errorf("add-schedule-action notify data = %v", data)
	}
	assertNoKey(t, data, "command")
	assertNoKey(t, data, "timeout_seconds")
	if _, has := data["noop"]; has {
		t.Errorf("non-noop add carries noop key: %v", data)
	}
	// append: title-less notify, then command without timeout.
	runHookJSON(t, dir, "pr", "add-schedule-action", cliBackend7002, "daily", "--notify-body", "plain body")
	data = runHookJSON(t, dir, "pr", "add-schedule-action", cliBackend7002, "daily", "--command", "echo two")
	if data["command"] != "echo two" {
		t.Errorf("add command data = %v", data)
	}
	assertNoKey(t, data, "timeout_seconds")

	// list: every action, timeout_seconds always present (0 notify/unset).
	view := runHookJSON(t, dir, "pr", "list-schedules", cliBackend7002)
	acts := scheduleActions(t, scheduleByName(t, view, "daily"))
	if len(acts) != 4 {
		t.Fatalf("list actions = %v, want 4", acts)
	}
	if _, ok := acts[0]["kind"]; ok || acts[0]["command"] != "echo one" || acts[0]["timeout_seconds"].(float64) != 5 {
		t.Errorf("action0 = %v, want command echo one timeout 5, no kind", acts[0])
	}
	if acts[1]["kind"] != "notify" || acts[1]["notify_title"] != "T" || acts[1]["notify_body"] != "hi {{pr_number}}" || acts[1]["timeout_seconds"].(float64) != 0 {
		t.Errorf("action1 = %v, want notify T timeout_seconds 0 present", acts[1])
	}
	assertNoKey(t, acts[1], "command")
	if acts[2]["kind"] != "notify" || acts[2]["timeout_seconds"].(float64) != 0 {
		t.Errorf("action2 = %v, want title-less notify timeout 0", acts[2])
	}
	assertNoKey(t, acts[2], "notify_title")
	if acts[3]["command"] != "echo two" || acts[3]["timeout_seconds"].(float64) != 0 {
		t.Errorf("action3 = %v, want command timeout_seconds 0 present", acts[3])
	}
	// Text list shows the notify form, never an empty command.
	stdout, _ := mustRun(t, dir, "pr", "list-schedules", cliBackend7002)
	if !strings.Contains(stdout, "notify: T — hi {{pr_number}}") || !strings.Contains(stdout, "notify: pr-manager — plain body") {
		t.Errorf("text list-schedules missing notify lines:\n%s", stdout)
	}

	// identical action = noop exit 0 (incl. title normalization
	// "" ≡ "pr-manager" and command+timeout identity).
	data = runHookJSON(t, dir, "pr", "add-schedule-action", cliBackend7002, "daily", "--notify-body", "plain body", "--notify-title", "pr-manager")
	if data["noop"] != true {
		t.Errorf("title-normalized identical add data = %v, want noop true", data)
	}
	data = runHookJSON(t, dir, "pr", "add-schedule-action", cliBackend7002, "daily", "--command", "echo one", "--timeout", "5")
	if data["noop"] != true {
		t.Errorf("identical command add data = %v, want noop true", data)
	}
	if got := scheduleActions(t, scheduleByName(t, runHookJSON(t, dir, "pr", "list-schedules", cliBackend7002), "daily")); len(got) != 4 {
		t.Fatalf("actions after noops = %v, want still 4", got)
	}
	// Same payload, different timeout = a new action.
	runHookJSON(t, dir, "pr", "add-schedule-action", cliBackend7002, "daily", "--command", "echo one", "--timeout", "9")
	if got := scheduleActions(t, scheduleByName(t, runHookJSON(t, dir, "pr", "list-schedules", cliBackend7002), "daily")); len(got) != 5 {
		t.Fatalf("actions after diff-timeout add = %v, want 5", got)
	}
	runHookJSON(t, dir, "pr", "remove-schedule-action", cliBackend7002, "daily", "--index", "4")

	// unknown schedule = exit 2 for add and remove.
	env := runHookExpect2(t, dir, "pr", "add-schedule-action", cliBackend7002, "nope", "--command", "echo x")
	if env.Error.Code != "schedule_not_found" {
		t.Errorf("add-action unknown code = %q, want schedule_not_found", env.Error.Code)
	}
	runHookExpect2(t, dir, "pr", "remove-schedule-action", cliBackend7002, "nope", "--index", "0")

	// --index mirroring remove-hook: required when >1, out-of-range 2.
	env = runHookExpect2(t, dir, "pr", "remove-schedule-action", cliBackend7002, "daily")
	if env.Error.Code != "schedule_action_index_required" {
		t.Errorf("missing --index code = %q, want schedule_action_index_required", env.Error.Code)
	}
	env = runHookExpect2(t, dir, "pr", "remove-schedule-action", cliBackend7002, "daily", "--index", "9")
	if env.Error.Code != "schedule_action_not_found" {
		t.Errorf("out-of-range code = %q, want schedule_action_not_found", env.Error.Code)
	}
	runHookExpect2(t, dir, "pr", "remove-schedule-action", cliBackend7002, "daily", "--index", "-1")
	runHookExpect2(t, dir, "pr", "remove-schedule-action", cliBackend7002, "daily", "--index", "abc")

	// remove reports the removed (affected) action.
	data = runHookJSON(t, dir, "pr", "remove-schedule-action", cliBackend7002, "daily", "--index", "1")
	if data["kind"] != "notify" || data["notify_body"] != "hi {{pr_number}}" {
		t.Errorf("remove-action data = %v, want removed notify", data)
	}
	data = runHookJSON(t, dir, "pr", "remove-schedule-action", cliBackend7002, "daily", "--index", "0")
	if data["command"] != "echo one" || data["timeout_seconds"].(float64) != 5 {
		t.Errorf("remove-action0 data = %v, want removed echo one timeout 5", data)
	}
	// Down to 2 actions, then 1: last-action removal rejected both ways.
	runHookJSON(t, dir, "pr", "remove-schedule-action", cliBackend7002, "daily", "--index", "1")
	env = runHookExpect2(t, dir, "pr", "remove-schedule-action", cliBackend7002, "daily")
	if env.Error.Code != "last_schedule_action" || !strings.Contains(env.Error.Hint, "remove-schedule") {
		t.Errorf("last-action (no index) code=%q hint=%q, want last_schedule_action hinting remove-schedule", env.Error.Code, env.Error.Hint)
	}
	env = runHookExpect2(t, dir, "pr", "remove-schedule-action", cliBackend7002, "daily", "--index", "0")
	if env.Error.Code != "last_schedule_action" {
		t.Errorf("last-action (--index 0) code = %q, want last_schedule_action", env.Error.Code)
	}
	if got := scheduleActions(t, scheduleByName(t, runHookJSON(t, dir, "pr", "list-schedules", cliBackend7002), "daily")); len(got) != 1 {
		t.Fatalf("actions after last-removal rejections = %v, want 1", got)
	}

	// remove-schedule reports the first action as it stood (the
	// title-less notify is the sole remaining action).
	data = runHookJSON(t, dir, "pr", "remove-schedule", cliBackend7002, "daily")
	if data["kind"] != "notify" || data["notify_body"] != "plain body" {
		t.Errorf("remove-schedule data = %v, want first action plain notify", data)
	}
	assertNoKey(t, data, "command")
}

func TestScheduleActionsRoundTripFeature(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")

	// Notify initial action at feature scope.
	data := runHookJSON(t, dir, "feature", "add-schedule", "Alpha", "nudge", "--cron", "0 9 * * *", "--mode", "per_pr", "--notify-body", "wait {{feature}}")
	if data["kind"] != "notify" || data["notify_body"] != "wait {{feature}}" || data["mode"] != "per_pr" {
		t.Errorf("feature add-schedule notify data = %v", data)
	}
	assertNoKey(t, data, "command")
	assertNoKey(t, data, "timeout_seconds")
	// Explicit stored-title form: no title key in the file.
	content, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
	if strings.Contains(string(content), "title:") {
		t.Errorf("title-less notify stored a title:\n%s", content)
	}
	runHookJSON(t, dir, "feature", "add-schedule-action", "Alpha", "nudge", "--command", "echo f", "--timeout", "3")
	view := runHookJSON(t, dir, "feature", "list-schedules", "Alpha")
	acts := scheduleActions(t, scheduleByName(t, view, "nudge"))
	if len(acts) != 2 || acts[0]["kind"] != "notify" || acts[1]["command"] != "echo f" || acts[1]["timeout_seconds"].(float64) != 3 {
		t.Fatalf("feature list actions = %v, want [notify, echo f timeout 3]", acts)
	}
	if got := scheduleByName(t, view, "nudge")["mode"]; got != "per_pr" {
		t.Errorf("feature schedule mode = %v, want per_pr", got)
	}
	// Unknown schedule + index rules at feature scope.
	runHookExpect2(t, dir, "feature", "add-schedule-action", "Alpha", "nope", "--command", "echo x")
	runHookExpect2(t, dir, "feature", "remove-schedule-action", "Alpha", "nudge")
	runHookExpect2(t, dir, "feature", "remove-schedule-action", "Alpha", "nudge", "--index", "5")
	data = runHookJSON(t, dir, "feature", "remove-schedule-action", "Alpha", "nudge", "--index", "1")
	if data["command"] != "echo f" || data["timeout_seconds"].(float64) != 3 {
		t.Errorf("feature remove-action data = %v, want removed echo f", data)
	}
	runHookExpect2(t, dir, "feature", "remove-schedule-action", "Alpha", "nudge")
	// remove-schedule reports the remaining first (notify) action.
	data = runHookJSON(t, dir, "feature", "remove-schedule", "Alpha", "nudge")
	if data["kind"] != "notify" || data["notify_body"] != "wait {{feature}}" {
		t.Errorf("feature remove-schedule data = %v, want notify first action", data)
	}
}

func TestScheduleActionFlagMatrix(t *testing.T) {
	dir := t.TempDir()
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	mustRun(t, dir, "pr", "add", cliBackend7002, "--feature", "Alpha")
	runHookJSON(t, dir, "pr", "add-schedule", cliBackend7002, "base", "--cron", "0 9 * * *", "--command", "echo base")

	reject := func(rest ...string) {
		t.Helper()
		before, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
		runHookExpect2(t, dir, rest...)
		after, _ := os.ReadFile(filepath.Join(dir, "tracking.yaml"))
		if string(before) != string(after) {
			t.Errorf("args %v wrote the file on rejection", rest)
		}
	}
	// add-schedule matrix cells.
	reject("pr", "add-schedule", cliBackend7002, "m1", "--cron", "0 9 * * *", "--command", "echo x", "--notify-body", "hi")
	reject("pr", "add-schedule", cliBackend7002, "m1", "--cron", "0 9 * * *", "--command", "echo x", "--notify-title", "T")
	reject("pr", "add-schedule", cliBackend7002, "m1", "--cron", "0 9 * * *", "--notify-title", "T")
	reject("pr", "add-schedule", cliBackend7002, "m1", "--cron", "0 9 * * *", "--notify-body", "")
	reject("pr", "add-schedule", cliBackend7002, "m1", "--cron", "0 9 * * *", "--notify-body", "   ")
	reject("pr", "add-schedule", cliBackend7002, "m1", "--cron", "0 9 * * *", "--notify-body", "hi", "--timeout", "5")
	reject("pr", "add-schedule", cliBackend7002, "m1", "--cron", "0 9 * * *", "--notify-body", "hi", "--timeout", "0")
	reject("pr", "add-schedule", cliBackend7002, "m1", "--cron", "0 9 * * *")
	reject("pr", "add-schedule", cliBackend7002, "m1", "--cron", "0 9 * * *", "--command", "echo x", "--timeout", "0")
	reject("feature", "add-schedule", "Alpha", "m1", "--cron", "0 9 * * *", "--command", "echo x", "--notify-body", "hi")
	// --notify-title "" is treated as absent (ok with command or body).
	data := runHookJSON(t, dir, "pr", "add-schedule", cliBackend7002, "m2", "--cron", "0 9 * * *", "--command", "echo x", "--notify-title", "", "--timeout", "5")
	if data["command"] != "echo x" || data["timeout_seconds"].(float64) != 5 {
		t.Errorf("empty-title command add = %v", data)
	}
	data = runHookJSON(t, dir, "pr", "add-schedule", cliBackend7002, "m3", "--cron", "0 9 * * *", "--notify-body", "hi '{{pr_number}}'", "--notify-title", "")
	if data["kind"] != "notify" || data["notify_body"] != "hi '{{pr_number}}'" {
		t.Errorf("quoted-placeholder notify add = %v, want ok (plain grammar)", data)
	}
	assertNoKey(t, data, "notify_title")
	// add-schedule-action matrix cells.
	reject("pr", "add-schedule-action", cliBackend7002, "base", "--command", "echo x", "--notify-body", "hi")
	reject("pr", "add-schedule-action", cliBackend7002, "base", "--notify-title", "T")
	reject("pr", "add-schedule-action", cliBackend7002, "base", "--notify-body", "")
	reject("pr", "add-schedule-action", cliBackend7002, "base", "--notify-body", "hi", "--timeout", "5")
	reject("pr", "add-schedule-action", cliBackend7002, "base")
	reject("feature", "add-schedule-action", "Alpha", "nope", "--command", "echo x", "--notify-body", "hi")
	// Unterminated plain token in notify body = exit 2.
	reject("pr", "add-schedule-action", cliBackend7002, "base", "--notify-body", "hi {{pr_number}")
	// timeout lands on the appended command action only.
	data = runHookJSON(t, dir, "pr", "add-schedule-action", cliBackend7002, "base", "--command", "echo t", "--timeout", "7")
	if data["timeout_seconds"].(float64) != 7 {
		t.Errorf("appended command data = %v, want timeout 7 on the action", data)
	}
}

func TestScheduleActionsOldShapeAndMalformed(t *testing.T) {
	dir := t.TempDir()
	writeTextFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\n")
	writeTextFile(t, filepath.Join(dir, "tracking.yaml"), `tracking_version: 1
features:
  - name: Alpha
    archived: false
    prs:
      - url: `+cliBackend7002+`
        stack: 1
        schedules:
          good: {cron: "0 9 * * *", timezone: UTC, actions: [{command: "echo good"}]}
          oldshape: {cron: "0 9 * * *", timeout_seconds: 3, command: "echo old"}
          modein: {cron: "0 9 * * *", actions: [{command: "echo x", mode: feature}]}
          notifyto: {cron: "0 9 * * *", actions: [{notify: {body: "hi"}, timeout_seconds: 5}]}
          bothkinds: {cron: "0 9 * * *", actions: [{command: "echo x", notify: {body: "hi"}}]}
`)
	trackingPath := filepath.Join(dir, "tracking.yaml")
	before, _ := os.ReadFile(trackingPath)
	unchanged := func(what string) {
		t.Helper()
		after, _ := os.ReadFile(trackingPath)
		if string(before) != string(after) {
			t.Errorf("%s rewrote tracking.yaml:\n%s", what, after)
		}
	}
	// add-schedule-action on old-shape / malformed nodes: exit 2,
	// file byte-identical, no orphaned command: left behind.
	for _, name := range []string{"oldshape", "modein", "notifyto", "bothkinds"} {
		env := runHookExpect2(t, dir, "pr", "add-schedule-action", cliBackend7002, name, "--command", "echo new")
		if env.Error.Code != "tracking_invalid" {
			t.Errorf("add-action on %s code = %q, want tracking_invalid (%q)", name, env.Error.Code, env.Error.Message)
		}
		unchanged("add-schedule-action on " + name)
	}
	// remove-schedule-action on the old-shape node: also exit 2.
	runHookExpect2(t, dir, "pr", "remove-schedule-action", cliBackend7002, "oldshape", "--index", "0")
	unchanged("remove-schedule-action on oldshape")

	// list-schedules omits the actions-less old-shape unit (the
	// §6 tolerant list decode). Structurally readable items
	// (mode-in-action, timeout-on-notify, both kinds) survive the
	// tolerant walk per §5 — poll's §4 guard / validate own those;
	// the targeted core reader above is the strict one.
	view := runHookJSON(t, dir, "pr", "list-schedules", cliBackend7002)
	names := []string{}
	for _, s := range scheduleList(t, view) {
		names = append(names, s["name"].(string))
	}
	if strings.Join(names, ",") != "bothkinds,good,modein,notifyto" {
		t.Fatalf("list names = %v, want bothkinds,good,modein,notifyto (oldshape omitted)", names)
	}

	// remove-schedule succeeds on the old-shape node (recovery
	// path); zero-action removal leaves affected fields empty.
	data := runHookJSON(t, dir, "pr", "remove-schedule", cliBackend7002, "oldshape")
	if data["name"] != "oldshape" || data["cron"] != "0 9 * * *" {
		t.Errorf("remove oldshape data = %v", data)
	}
	for _, key := range []string{"kind", "command", "notify_title", "notify_body", "timeout_seconds"} {
		assertNoKey(t, data, key)
	}
	// and on a malformed (mode-in-action) node: first action read
	// tolerantly.
	data = runHookJSON(t, dir, "pr", "remove-schedule", cliBackend7002, "modein")
	if data["command"] != "echo x" {
		t.Errorf("remove modein data = %v, want tolerant first action echo x", data)
	}
	runHookJSON(t, dir, "pr", "remove-schedule", cliBackend7002, "notifyto")
	runHookJSON(t, dir, "pr", "remove-schedule", cliBackend7002, "bothkinds")
	if got := scheduleList(t, runHookJSON(t, dir, "pr", "list-schedules", cliBackend7002)); len(got) != 1 || got[0]["name"] != "good" {
		t.Fatalf("list after removals = %v, want only [good]", got)
	}
}

func TestScheduleActionsCatalogCompletionHelp(t *testing.T) {
	for _, path := range []string{"pr add-schedule", "pr add-schedule-action", "pr remove-schedule-action", "feature add-schedule", "feature add-schedule-action", "feature remove-schedule-action"} {
		node := completionNodeFor(path)
		if node == nil {
			t.Fatalf("completionSpec missing %q", path)
		}
		if node.effect != "local-write" || node.desc == "" {
			t.Errorf("node %q effect/desc = %q/%q", path, node.effect, node.desc)
		}
	}
	for _, path := range []string{"pr add-schedule", "pr add-schedule-action", "feature add-schedule", "feature add-schedule-action"} {
		node := completionNodeFor(path)
		for _, f := range []string{"--notify-body", "--notify-title", "--command", "--timeout"} {
			found := false
			for _, have := range node.flags {
				if have == f {
					found = true
				}
			}
			if !found {
				t.Errorf("%s flags missing %s: %v", path, f, node.flags)
			}
		}
	}
	for _, path := range []string{"pr remove-schedule-action", "feature remove-schedule-action"} {
		found := false
		for _, have := range completionNodeFor(path).flags {
			if have == "--index" {
				found = true
			}
		}
		if !found {
			t.Errorf("%s flags missing --index", path)
		}
	}
	// Catalog derives from completionSpec: new commands + flags list.
	catalogPaths := map[string][]string{}
	for _, cmd := range buildCommandsCatalog().Commands {
		names := []string{}
		for _, f := range cmd.Flags {
			names = append(names, f.Name)
		}
		catalogPaths[cmd.Path] = names
	}
	for _, want := range []string{"pr add-schedule-action", "pr remove-schedule-action", "feature add-schedule-action", "feature remove-schedule-action"} {
		if _, ok := catalogPaths[want]; !ok {
			t.Errorf("catalog missing %q", want)
		}
	}
	if script := bashCompletionScript(); !strings.Contains(script, "add-schedule-action") || !strings.Contains(script, "remove-schedule-action") {
		t.Errorf("bash completion missing schedule-action commands")
	}
	if !strings.Contains(prUsage, "add-schedule-action") || !strings.Contains(featureUsage, "remove-schedule-action") || !strings.Contains(usage, "add-schedule-action") {
		t.Errorf("group usage missing schedule-action commands")
	}
	dir := t.TempDir()
	for _, rest := range [][]string{
		{"pr", "add-schedule-action", "--help"}, {"pr", "remove-schedule-action", "--help"},
		{"feature", "add-schedule-action", "--help"}, {"feature", "remove-schedule-action", "--help"},
	} {
		code, stdout, _ := runCapture(argsFor(dir, rest...)...)
		if code != 0 || !strings.Contains(stdout, "Usage:") || !strings.Contains(stdout, "--notify-body") && rest[1] == "add-schedule-action" {
			t.Errorf("args %v exit=%d stdout=%q, want help naming --notify-body on add", rest, code, stdout)
		}
	}
	// Dispatch: unknown schedule via the new commands exits 2, not
	// "unknown subcommand".
	initViaCLI(t, dir)
	mustRun(t, dir, "feature", "create", "Alpha")
	env := runHookExpect2(t, dir, "feature", "add-schedule-action", "Alpha", "nope", "--command", "echo x")
	if env.Error.Code != "schedule_not_found" {
		t.Errorf("feature add-schedule-action dispatch code = %q, want schedule_not_found", env.Error.Code)
	}
}
