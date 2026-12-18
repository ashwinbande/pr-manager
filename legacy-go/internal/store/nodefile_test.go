package store

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// completedSample is trackingSample after CompleteTracking: every user
// comment/value preserved byte-for-byte, template keys added active or
// commented. ts is the toggled self_reviewed_at for PR 7002.
func completedSample(ts string) string {
	return `# tracking.yaml - hand-edited, keep my comments
tracking_version: 1 # schema version
features:
  # the big one
  - name: Entity resolution
    archived: false
    # on_merged: keep  # optional: keep (default) or remove; remove deletes the PR entry after its pr_merged hooks run
    # icon: 🚀  # optional: single emoji shown before the feature name in the TUI
    # color: red  # optional: preset TUI row background (red, orange, yellow, green, cyan, blue, magenta, gray)
    # vars:  # optional: custom variables passed to hook actions (PR > feature > global)
    # hooks:  # optional: per-entry actions (command or notify) per event (run after global+feature scopes)
    # schedules:  # optional: cron schedules owned by this entry; actions are command or notify (see SPEC section 8.7)
    # actions:  # optional: named custom actions fired by hand from the TUI/CLI (on: pr|feature; see SPEC section 8.8)
    # reminder:  # optional: reminder override for this feature
    #   timeout_hours: 48  # hours waiting before reminder_due
    #   repeat_hours: 24  # hours between reminder_due repeats
    prs:
      - url: https://github.com/owner/my-app/pull/7002 # email/meeting APIs
        stack: 1
        # vars:  # optional: custom variables passed to hook actions (PR > feature > global)
        # hooks:  # optional: per-entry actions (command or notify) per event (run after global+feature scopes)
        # schedules:  # optional: cron schedules owned by this entry; actions are command or notify (see SPEC section 8.7)
        # actions:  # optional: named custom actions fired by hand from the TUI/CLI (on: pr|feature; see SPEC section 8.8)
        self_reviewed_at: ` + ts + ` # when I looked at it
        # team_asked_at: 2026-01-01T00:00:00Z  # optional: when you asked/re-asked reviewers
        # snoozed_until: 2026-01-01T00:00:00Z  # optional: suppress reminder_due until this time
        # reminder:  # optional: reminder override for this PR
        #   timeout_hours: 48  # hours waiting before reminder_due
        #   repeat_hours: 24  # hours between reminder_due repeats
      - url: https://github.com/owner/my-app/pull/7003
        stack: 2
        # vars:  # optional: custom variables passed to hook actions (PR > feature > global)
        # hooks:  # optional: per-entry actions (command or notify) per event (run after global+feature scopes)
        # schedules:  # optional: cron schedules owned by this entry; actions are command or notify (see SPEC section 8.7)
        # actions:  # optional: named custom actions fired by hand from the TUI/CLI (on: pr|feature; see SPEC section 8.8)
        # self_reviewed_at: 2026-01-01T00:00:00Z  # optional: when you finished self-review
        # team_asked_at: 2026-01-01T00:00:00Z  # optional: when you asked/re-asked reviewers
        # snoozed_until: 2026-01-01T00:00:00Z  # optional: suppress reminder_due until this time
        # reminder:  # optional: reminder override for this PR
        #   timeout_hours: 48  # hours waiting before reminder_due
        #   repeat_hours: 24  # hours between reminder_due repeats
`
}

// Acceptance (SPEC section 4 / todo Task 1): a hand-commented tracking.yaml
// survives a flag toggle: user lines byte-for-byte, template keys added.
func TestTrackingFlagTogglePreservesCommentsByteForByte(t *testing.T) {
	s := newTestStore(t)
	writeTestFile(t, s.TrackingPath(), trackingSample)

	loaded, err := s.LoadTracking()
	if err != nil {
		t.Fatalf("LoadTracking: %v", err)
	}

	newTS := time.Date(2026, 12, 12, 9, 30, 0, 0, time.UTC)
	if err := s.UpdateTracking(loaded, setSelfReviewedAt(pr7002URL, newTS)); err != nil {
		t.Fatalf("UpdateTracking: %v", err)
	}

	want := completedSample("2026-12-12T09:30:00Z")
	if got := readTestFile(t, s.TrackingPath()); got != want {
		t.Errorf("tracking.yaml after toggle differs outside the edited node\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}

	// The loaded handle is refreshed to the written content.
	if loaded.Hash() == "" || loaded.Hash() == hashBytes([]byte(trackingSample)) {
		t.Errorf("loaded handle was not refreshed after update: hash=%q", loaded.Hash())
	}

	// No lock or temp files are left behind.
	assertNoLeftovers(t, s.Dir)
}

// The same byte-for-byte guarantee through the direct mutate-then-save path.
func TestTrackingDirectSavePreservesCommentsByteForByte(t *testing.T) {
	s := newTestStore(t)
	writeTestFile(t, s.TrackingPath(), trackingSample)

	loaded, err := s.LoadTracking()
	if err != nil {
		t.Fatalf("LoadTracking: %v", err)
	}
	newTS := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	if err := setSelfReviewedAt(pr7002URL, newTS)(loaded.Doc()); err != nil {
		t.Fatalf("mutate loaded doc: %v", err)
	}
	if err := s.SaveTracking(loaded); err != nil {
		t.Fatalf("SaveTracking: %v", err)
	}

	want := completedSample("2026-12-13T08:00:00Z")
	if got := readTestFile(t, s.TrackingPath()); got != want {
		t.Errorf("tracking.yaml after direct save differs outside the edited node\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
	assertNoLeftovers(t, s.Dir)
}

func TestTrackingReloadAndReapplyOnHandEdit(t *testing.T) {
	s := newTestStore(t)
	writeTestFile(t, s.TrackingPath(), trackingSample)

	loaded, err := s.LoadTracking()
	if err != nil {
		t.Fatalf("LoadTracking: %v", err)
	}

	// Owner hand-edits the file (in a text editor, no lock involved) after
	// we loaded it: a new comment and a changed stack value.
	handEdited := strings.Replace(trackingSample, "# email/meeting APIs", "# email/meeting APIs (hand note)", 1)
	handEdited = strings.Replace(handEdited, "        stack: 2\n", "        stack: 2 # hand-tweaked\n", 1)
	writeTestFile(t, s.TrackingPath(), handEdited)

	newTS := time.Date(2026, 12, 12, 9, 30, 0, 0, time.UTC)
	if err := s.UpdateTracking(loaded, setSelfReviewedAt(pr7002URL, newTS)); err != nil {
		t.Fatalf("UpdateTracking should re-apply on the hand-edited content: %v", err)
	}

	got := readTestFile(t, s.TrackingPath())
	for _, wantSub := range []string{
		"# email/meeting APIs (hand note)",           // hand edit preserved
		"stack: 2 # hand-tweaked",                    // hand edit preserved
		"2026-12-12T09:30:00Z # when I looked at it", // our toggle applied, comment kept
	} {
		if !strings.Contains(got, wantSub) {
			t.Errorf("result missing %q\n--- got ---\n%s", wantSub, got)
		}
	}
	if strings.Contains(got, "2026-12-11T10:00:00Z") {
		t.Errorf("stale timestamp survived; mutation was applied to the stale loaded copy\n--- got ---\n%s", got)
	}
}

func TestTrackingUpdateFailsCleanlyWhenReapplyImpossible(t *testing.T) {
	s := newTestStore(t)
	writeTestFile(t, s.TrackingPath(), trackingSample)

	loaded, err := s.LoadTracking()
	if err != nil {
		t.Fatalf("LoadTracking: %v", err)
	}

	// Owner hand-deletes the PR we are about to toggle.
	handEdited := `# tracking.yaml - hand-edited, keep my comments
tracking_version: 1 # schema version
features:
  # the big one
  - name: Entity resolution
    archived: false
    prs:
      - url: https://github.com/owner/my-app/pull/7003
        stack: 2
`
	writeTestFile(t, s.TrackingPath(), handEdited)

	newTS := time.Date(2026, 12, 12, 9, 30, 0, 0, time.UTC)
	err = s.UpdateTracking(loaded, setSelfReviewedAt(pr7002URL, newTS))
	if err == nil {
		t.Fatal("UpdateTracking succeeded, want a clean failure (PR deleted by hand)")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error = %v, want it to explain the PR is gone", err)
	}
	if got := readTestFile(t, s.TrackingPath()); got != handEdited {
		t.Errorf("file changed despite failed re-apply\n--- got ---\n%s\n--- want (hand-edited, untouched) ---\n%s", got, handEdited)
	}
	assertNoLeftovers(t, s.Dir)
}

func TestDirectSaveFailsOnStaleHandle(t *testing.T) {
	s := newTestStore(t)
	writeTestFile(t, s.TrackingPath(), trackingSample)

	loaded, err := s.LoadTracking()
	if err != nil {
		t.Fatalf("LoadTracking: %v", err)
	}
	if err := setSelfReviewedAt(pr7002URL, time.Date(2026, 12, 12, 9, 30, 0, 0, time.UTC))(loaded.Doc()); err != nil {
		t.Fatalf("mutate loaded doc: %v", err)
	}

	// Hand edit lands after our load; a blind save must refuse.
	handEdited := strings.Replace(trackingSample, "# schema version", "# schema version (hand-edited)", 1)
	writeTestFile(t, s.TrackingPath(), handEdited)

	err = s.SaveTracking(loaded)
	if !errors.Is(err, ErrStaleFile) {
		t.Fatalf("SaveTracking on stale handle: err = %v, want ErrStaleFile", err)
	}
	if got := readTestFile(t, s.TrackingPath()); got != handEdited {
		t.Errorf("stale save overwrote the hand edit\n--- got ---\n%s", got)
	}
	assertNoLeftovers(t, s.Dir)
}

// Acceptance: malformed YAML yields a precise parse error and modifies
// nothing (SPEC section 4).
func TestMalformedTrackingYAMLErrorsPreciselyAndModifiesNothing(t *testing.T) {
	s := newTestStore(t)
	malformed := "tracking_version: 1\nfeatures:\n  - name: Entity resolution\n    prs: [unclosed\n"
	writeTestFile(t, s.TrackingPath(), malformed)

	_, err := s.LoadTracking()
	if err == nil {
		t.Fatal("LoadTracking succeeded on malformed YAML")
	}
	var parseErr *ParseError
	if !errors.As(err, &parseErr) {
		t.Fatalf("err = %T %v, want *ParseError", err, err)
	}
	if !strings.Contains(err.Error(), "tracking.yaml") {
		t.Errorf("error %q does not name the file", err)
	}
	if !strings.Contains(err.Error(), "line") {
		t.Errorf("error %q does not carry line information", err)
	}

	// A one-shot mutate must fail the same way and touch nothing.
	err = s.MutateTracking(setSelfReviewedAt(pr7002URL, time.Now()))
	if err == nil {
		t.Fatal("MutateTracking succeeded on malformed YAML")
	}
	if got := readTestFile(t, s.TrackingPath()); got != malformed {
		t.Errorf("malformed file was modified\n--- got ---\n%s\n--- want ---\n%s", got, malformed)
	}
	assertNoLeftovers(t, s.Dir)
}

func TestMalformedConfigYAMLErrorsPreciselyAndModifiesNothing(t *testing.T) {
	s := newTestStore(t)
	malformed := "config_version: 1\nrepos:\n  - name: \"owner/my-app\n"
	writeTestFile(t, s.ConfigPath(), malformed)

	_, err := s.LoadConfig()
	if err == nil {
		t.Fatal("LoadConfig succeeded on malformed YAML")
	}
	var parseErr *ParseError
	if !errors.As(err, &parseErr) {
		t.Fatalf("err = %T %v, want *ParseError", err, err)
	}
	if !strings.Contains(err.Error(), "config.yaml") || !strings.Contains(err.Error(), "line") {
		t.Errorf("error %q is not a precise file:line error", err)
	}
	if got := readTestFile(t, s.ConfigPath()); got != malformed {
		t.Errorf("malformed config was modified")
	}
}

// config.yaml round-trips through node edits the same way tracking.yaml
// does, including the commented-out hook examples (SPEC section 4).
func TestConfigNodeEditPreservesComments(t *testing.T) {
	s := newTestStore(t)
	// The commented hook example precedes a real hook key, which is how
	// yaml.v3 attaches the comment so it round-trips byte-for-byte.
	configSample := `config_version: 1
poll_interval_seconds: 90 # daemon poll period
repos:
  - name: owner/my-app
    require_ci: true
hooks:
  # review_approved:
  #   - command: "terminal-notifier -title \"$PR_MANAGER_PR_NUMBER approved\""
  ci_failed:
    - command: "echo ci happened"
`
	writeTestFile(t, s.ConfigPath(), configSample)

	loaded, err := s.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	err = s.UpdateConfig(loaded, func(doc *yaml.Node) error {
		root, err := DocumentRootMapping(doc)
		if err != nil {
			return err
		}
		MappingSet(root, "poll_interval_seconds", IntNode(60))
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	want := strings.Replace(configSample, "poll_interval_seconds: 90", "poll_interval_seconds: 60", 1)
	if got := readTestFile(t, s.ConfigPath()); got != want {
		t.Errorf("config.yaml differs outside the edited node\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}

	cfg, err := DecodeConfig(loaded)
	if err != nil {
		t.Fatalf("DecodeConfig: %v", err)
	}
	if cfg.PollIntervalSeconds != 60 {
		t.Errorf("decoded poll_interval_seconds = %d, want 60", cfg.PollIntervalSeconds)
	}
	if cfg.Repos[0].RequireCIValue() != true {
		t.Error("decoded require_ci = false, want true")
	}
}

// Comments in a trailing empty block (the stock-config shape: `hooks:`
// with only commented examples and nothing after it) survive a node edit
// as comments, but yaml.v3 cannot retain their indentation: with no real
// key to attach to, they are document foot comments and re-encode at
// column 0 with a preceding blank line. This test pins the survival
// guarantee; the indentation normalisation is recorded as a SPEC section 4
// limitation in the Task 1 report (Task 2's stock config should keep a
// real key after commented examples where byte-for-byte matters).
func TestConfigEmptyHooksCommentsSurviveAsComments(t *testing.T) {
	s := newTestStore(t)
	configSample := `config_version: 1
poll_interval_seconds: 90
hooks:
  # review_approved:
  #   - command: "terminal-notifier -title \"$PR_MANAGER_PR_NUMBER approved\""
`
	writeTestFile(t, s.ConfigPath(), configSample)

	loaded, err := s.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	err = s.UpdateConfig(loaded, func(doc *yaml.Node) error {
		root, err := DocumentRootMapping(doc)
		if err != nil {
			return err
		}
		MappingSet(root, "poll_interval_seconds", IntNode(60))
		return nil
	})
	if err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}

	got := readTestFile(t, s.ConfigPath())
	for _, wantSub := range []string{
		"poll_interval_seconds: 60",
		"# review_approved:",
		`#   - command: "terminal-notifier -title \"$PR_MANAGER_PR_NUMBER approved\""`,
	} {
		if !strings.Contains(got, wantSub) {
			t.Errorf("result missing %q\n--- got ---\n%s", wantSub, got)
		}
	}
	// The edited file still parses to the same config.
	reloaded, err := s.LoadConfig()
	if err != nil {
		t.Fatalf("reload edited config: %v", err)
	}
	cfg, err := DecodeConfig(reloaded)
	if err != nil {
		t.Fatalf("DecodeConfig: %v", err)
	}
	if cfg.PollIntervalSeconds != 60 {
		t.Errorf("poll_interval_seconds = %d, want 60", cfg.PollIntervalSeconds)
	}
}

func TestLoadMissingTrackingErrors(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.LoadTracking(); err == nil {
		t.Fatal("LoadTracking succeeded on a missing file")
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("err = %v, want it to wrap fs.ErrNotExist", err)
	}
}

func TestTrackingDecodeView(t *testing.T) {
	s := newTestStore(t)
	writeTestFile(t, s.TrackingPath(), trackingSample)
	loaded, err := s.LoadTracking()
	if err != nil {
		t.Fatalf("LoadTracking: %v", err)
	}
	tr, err := DecodeTracking(loaded)
	if err != nil {
		t.Fatalf("DecodeTracking: %v", err)
	}
	if tr.TrackingVersion != 1 || len(tr.Features) != 1 || len(tr.Features[0].PRs) != 2 {
		t.Fatalf("decoded tracking = %+v", tr)
	}
	pr := tr.Features[0].PRs[0]
	if pr.URL != pr7002URL || pr.Stack != 1 {
		t.Errorf("first PR = %+v", pr)
	}
	if pr.SelfReviewedAt == nil || !pr.SelfReviewedAt.Equal(time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("self_reviewed_at = %v", pr.SelfReviewedAt)
	}
	if tr.Features[0].PRs[1].SelfReviewedAt != nil {
		t.Errorf("second PR should have no self_reviewed_at, got %v", tr.Features[0].PRs[1].SelfReviewedAt)
	}
}

func assertNoLeftovers(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".lock") || strings.Contains(name, ".tmp-") {
			t.Errorf("leftover file %q in %s", name, dir)
		}
	}
}
