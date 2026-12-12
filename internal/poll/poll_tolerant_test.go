package poll_test

import (
	"context"
	"strings"
	"testing"
)

// A3 (SPEC-HOOKS-V2 section 4a) at poll level: a bad schedule/hook
// unit in tracking no longer aborts the poll; the skip lands in
// Result.Skipped for the daemon to log. Structural errors (missing
// url) still abort the poll with an error.

func TestPollBadUnitsSkippedNotAborted(t *testing.T) {
	spec := prSpec{repo: backendRepo, number: 7002, title: "w", checks: pendingCI()}
	responses := writeScenario(t, chunkPayload([]prSpec{spec}))
	configYAML := "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: " + backendRepo + "\n"
	trackingYAML := `tracking_version: 1
features:
  - name: Feature
    schedules:
      bad: {cron: "0 9 * * *", actions: [{command: "echo bad", timeout_seconds: soon}]}
      good: {cron: "0 9 * * *", actions: [{command: "echo good"}]}
    prs:
      - url: ` + backend7002 + `
        stack: 1
        hooks: "not-a-mapping"
`
	_, _, poller, _ := newEventEnv(t, responses, configYAML, trackingYAML)

	res := mustPoll(t, &poller)
	if res.Fetched != 1 {
		t.Fatalf("fetched = %d, want 1 (poll ran despite bad units): %+v", res.Fetched, res)
	}
	if len(res.Skipped) != 2 {
		t.Fatalf("skipped = %+v, want bad schedule + malformed hooks block", res.Skipped)
	}
	found := map[string]bool{}
	for _, s := range res.Skipped {
		found[s.Block] = true
		switch s.Block {
		case "schedules":
			if s.Item != "bad" || s.Feature != "Feature" || s.PRURL != "" {
				t.Errorf("schedule skip = %+v, want feature-scope item bad", s)
			}
		case "hooks":
			if s.Item != "" || s.PRURL != backend7002 {
				t.Errorf("hooks skip = %+v, want whole PR hooks block", s)
			}
		}
	}
	if !found["schedules"] || !found["hooks"] {
		t.Fatalf("skipped blocks = %v, want schedules+hooks (%+v)", found, res.Skipped)
	}
}

// M1: skips collected before a structural decode abort reach the
// caller in Result (daemon logs them), alongside the error.
func TestPollSkipsReturnedWithDecodeError(t *testing.T) {
	spec := prSpec{repo: backendRepo, number: 7002, title: "w", checks: pendingCI()}
	responses := writeScenario(t, chunkPayload([]prSpec{spec}))
	configYAML := "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: " + backendRepo + "\n"
	trackingYAML := `tracking_version: 1
features:
  - name: F1
    schedules:
      bad: {cron: "0 9 * * *", actions: [{command: "echo bad", timeout_seconds: soon}]}
    prs: []
  - name: F2
    prs:
      - stack: 1
`
	_, _, poller, _ := newEventEnv(t, responses, configYAML, trackingYAML)

	res, err := poller.PollOnce(context.Background())
	if err == nil || !strings.Contains(err.Error(), "missing url") {
		t.Fatalf("PollOnce err = %v, want missing-url structural abort", err)
	}
	if len(res.Skipped) != 1 {
		t.Fatalf("Result.Skipped = %+v, want exactly the F1 bad schedule", res.Skipped)
	}
	s := res.Skipped[0]
	if s.Block != "schedules" || s.Item != "bad" || s.Feature != "F1" {
		t.Fatalf("skip = %+v, want F1 schedule bad", s)
	}
}

func TestPollMissingURLStillAborts(t *testing.T) {
	spec := prSpec{repo: backendRepo, number: 7002, title: "w", checks: pendingCI()}
	responses := writeScenario(t, chunkPayload([]prSpec{spec}))
	configYAML := "config_version: 1\npoll_interval_seconds: 90\nrepos:\n  - name: " + backendRepo + "\n"
	trackingYAML := "tracking_version: 1\nfeatures:\n  - name: Feature\n    prs:\n      - stack: 1\n"
	_, _, poller, _ := newEventEnv(t, responses, configYAML, trackingYAML)

	if _, err := poller.PollOnce(context.Background()); err == nil || !strings.Contains(err.Error(), "missing url") {
		t.Fatalf("PollOnce err = %v, want missing-url structural abort", err)
	}
}
