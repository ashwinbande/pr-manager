package core

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pr-manager/internal/store"
)

var baseTime = time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

const (
	backend7002  = "https://github.com/delightiq/diq-backend/pull/7002"
	backend7003  = "https://github.com/delightiq/diq-backend/pull/7003"
	backend7004  = "https://github.com/delightiq/diq-backend/pull/7004"
	frontend7002 = "https://github.com/delightiq/diq-frontend/pull/7002"
	frontend8000 = "https://github.com/delightiq/diq-frontend/pull/8000"
	newRepo9001  = "https://github.com/acme/widgets/pull/9001"
)

// newTestService returns a service on a temp store whose clock reads
// *now, so tests can advance time explicitly.
func newTestService(t *testing.T, initial time.Time) (*Service, *store.Store, *time.Time) {
	t.Helper()
	s, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	now := initial
	svc := &Service{Store: s, Now: func() time.Time { return now }}
	return svc, s, &now
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func mustCreate(t *testing.T, svc *Service, name string, urls ...string) FeatureResult {
	t.Helper()
	// Adds now default to determined/independent stacks; these
	// helpers keep the historical fixture shape (stacks 1..N in
	// URL order) by adding each PR at its explicit position.
	res, err := svc.CreateFeature(name, nil)
	if err != nil {
		t.Fatalf("CreateFeature(%q): %v", name, err)
	}
	for _, u := range urls {
		view, verr := svc.ShowFeature(name)
		if verr != nil {
			t.Fatalf("ShowFeature(%q): %v", name, verr)
		}
		repo, _, _, perr := ParsePRURL(u)
		if perr != nil {
			t.Fatalf("ParsePRURL(%q): %v", u, perr)
		}
		pos := 1
		for _, pr := range view.PRs {
			if pr.Repo == repo && pr.Stack > 0 {
				pos++
			}
		}
		if _, err := svc.AddPRsWithOptions(name, []string{u}, AddPRsOptions{Stack: &pos}); err != nil {
			t.Fatalf("AddPRs(%q, %v @%d): %v", name, u, pos, err)
		}
	}
	if len(urls) > 0 {
		view, err := svc.ShowFeature(name)
		if err != nil {
			t.Fatalf("ShowFeature(%q): %v", name, err)
		}
		res.Feature = view
	}
	return res
}

func mustAdd(t *testing.T, svc *Service, feature string, urls ...string) AddPRResult {
	t.Helper()
	// Historical fixture shape: each URL numbered at the end of its
	// feature+repo group (adds default to determined/0 now).
	var out AddPRResult
	out.Feature = feature
	for _, u := range urls {
		view, err := svc.ShowFeature(feature)
		if err != nil {
			t.Fatalf("ShowFeature(%q): %v", feature, err)
		}
		repo, _, _, perr := ParsePRURL(u)
		if perr != nil {
			t.Fatalf("ParsePRURL(%q): %v", u, perr)
		}
		pos := 1
		for _, pr := range view.PRs {
			if pr.Repo == repo && pr.Stack > 0 {
				pos++
			}
		}
		res, err := svc.AddPRsWithOptions(feature, []string{u}, AddPRsOptions{Stack: &pos})
		if err != nil {
			t.Fatalf("AddPRs(%q, %v @%d): %v", feature, u, pos, err)
		}
		out.Added = append(out.Added, res.Added...)
		out.Warnings = append(out.Warnings, res.Warnings...)
	}
	return out
}

func stacksOf(t *testing.T, svc *Service, feature string) map[string]int {
	t.Helper()
	view, err := svc.ShowFeature(feature)
	if err != nil {
		t.Fatalf("ShowFeature(%q): %v", feature, err)
	}
	out := map[string]int{}
	for _, pr := range view.PRs {
		out[pr.URL] = pr.Stack
	}
	return out
}

func prOf(t *testing.T, svc *Service, feature, url string) PR {
	t.Helper()
	view, err := svc.ShowFeature(feature)
	if err != nil {
		t.Fatalf("ShowFeature(%q): %v", feature, err)
	}
	for _, pr := range view.PRs {
		if pr.URL == url {
			return pr
		}
	}
	t.Fatalf("PR %s not in feature %q (have %+v)", url, feature, view.PRs)
	return PR{}
}

func errCode(t *testing.T, err error) string {
	t.Helper()
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatalf("error %v (%T) is not a core *Error", err, err)
	}
	return ce.Code
}

func errExit(t *testing.T, err error) int {
	t.Helper()
	var ce *Error
	if !errors.As(err, &ce) {
		t.Fatalf("error %v (%T) is not a core *Error", err, err)
	}
	return ce.ExitCode
}

// The agent sequence from the task: create feature -> add PR -> mark
// self-reviewed -> show, non-interactively, in a bare temp dir (no
// config.yaml yet: repos auto-append creates a minimal one).
func TestAgentSequenceBareDir(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)

	created := mustCreate(t, svc, "Entity resolution")
	if created.Feature.Name != "Entity resolution" || created.Feature.Archived || created.Noop {
		t.Fatalf("created = %+v", created)
	}

	added := mustAdd(t, svc, "Entity resolution", backend7002, backend7003, frontend8000)
	if len(added.Added) != 3 {
		t.Fatalf("added = %+v", added.Added)
	}
	if len(added.Warnings) != 2 {
		t.Errorf("warnings = %v, want 2 repo auto-add warnings (backend + frontend)", added.Warnings)
	}
	stacks := stacksOf(t, svc, "Entity resolution")
	if stacks[backend7002] != 1 || stacks[backend7003] != 2 || stacks[frontend8000] != 1 {
		t.Errorf("stacks = %v, want backend 1,2 and frontend 1 (per feature+repo)", stacks)
	}

	marked, err := svc.MarkSelfReviewed(PRRef{Raw: backend7002}, false)
	if err != nil {
		t.Fatalf("MarkSelfReviewed: %v", err)
	}
	if marked.PR.SelfReviewedAt == nil || !marked.PR.SelfReviewedAt.Equal(baseTime) {
		t.Errorf("self_reviewed_at = %v, want %v", marked.PR.SelfReviewedAt, baseTime)
	}

	shown, err := svc.ShowFeature("Entity resolution")
	if err != nil {
		t.Fatalf("ShowFeature: %v", err)
	}
	if shown.PRCount != 3 {
		t.Errorf("show pr_count = %d, want 3", shown.PRCount)
	}
	if got := prOf(t, svc, "Entity resolution", backend7002); got.SelfReviewedAt == nil {
		t.Errorf("shown %s lost self_reviewed_at: %+v", backend7002, got)
	}

	// Minimal config was created with both repos, require_ci true.
	cfgFile, err := s.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig after auto-append: %v", err)
	}
	cfg, err := store.DecodeConfig(cfgFile)
	if err != nil {
		t.Fatalf("DecodeConfig: %v", err)
	}
	if len(cfg.Repos) != 2 {
		t.Fatalf("config repos = %+v, want 2 auto-added", cfg.Repos)
	}
	for _, rc := range cfg.Repos {
		if rc.Name != "delightiq/diq-backend" && rc.Name != "delightiq/diq-frontend" {
			t.Errorf("unexpected repo %q", rc.Name)
		}
		if !rc.RequireCIValue() {
			t.Errorf("repo %s require_ci = false, want default true", rc.Name)
		}
	}
}

func TestCreateFeatureAtomicURLs(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "Base")
	before, err := os.ReadFile(s.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking: %v", err)
	}

	// One bad URL (non-github host) poisons the whole set.
	_, err = svc.CreateFeature("NewFeat", []string{backend7002, "https://gitlab.com/a/b/pull/1"})
	if err == nil {
		t.Fatal("create with gitlab URL succeeded, want exit-2 validation error")
	}
	if errExit(t, err) != 2 {
		t.Errorf("exit = %d, want 2", errExit(t, err))
	}
	// Duplicate within the set.
	if _, err := svc.CreateFeature("NewFeat", []string{backend7002, backend7002}); err == nil {
		t.Error("create with repeated URL succeeded, want error")
	}
	got, err := os.ReadFile(s.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking: %v", err)
	}
	if string(got) != string(before) {
		t.Errorf("tracking.yaml changed after failed atomic creates\nbefore:\n%s\nafter:\n%s", before, got)
	}
	if _, err := svc.ShowFeature("NewFeat"); err == nil {
		t.Error("NewFeat exists after failed atomic create")
	}
}

func TestAddAtomicFailureLeavesTrackingUntouched(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "Alpha", backend7002)
	mustCreate(t, svc, "Beta")
	before, _ := os.ReadFile(s.TrackingPath())
	configBefore, _ := os.ReadFile(s.ConfigPath())

	// backend7003 is fine, backend7002 already lives in Alpha: the
	// whole add must fail naming Alpha, writing nothing.
	_, err := svc.AddPRs("Beta", []string{backend7003, backend7002})
	if err == nil {
		t.Fatal("add with duplicate succeeded, want error")
	}
	if code := errCode(t, err); code != "duplicate_pr_url" {
		t.Errorf("code = %q, want duplicate_pr_url (err=%v)", code, err)
	}
	if !strings.Contains(err.Error(), "Alpha") || !strings.Contains(err.Error(), backend7002) {
		t.Errorf("error %q must name the URL and owning feature Alpha", err)
	}
	if got, _ := os.ReadFile(s.TrackingPath()); string(got) != string(before) {
		t.Errorf("tracking.yaml changed after failed atomic add\nbefore:\n%s\nafter:\n%s", before, got)
	}
	if got, _ := os.ReadFile(s.ConfigPath()); string(got) != string(configBefore) {
		t.Errorf("config.yaml changed after failed atomic add\nbefore:\n%s\nafter:\n%s", configBefore, got)
	}
	if stacks := stacksOf(t, svc, "Beta"); len(stacks) != 0 {
		t.Errorf("Beta gained PRs from a failed atomic add: %v", stacks)
	}
}

func TestDuplicateSameFeatureRejected(t *testing.T) {
	// Task 6 decision: a duplicate URL is exit 2 even when the owning
	// feature is the add target (documented in AddPRs).
	svc, _, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "Alpha", backend7002)
	_, err := svc.AddPRs("Alpha", []string{backend7002})
	if err == nil {
		t.Fatal("re-adding a tracked URL to its own feature succeeded, want exit 2")
	}
	if code := errCode(t, err); code != "duplicate_pr_url" {
		t.Errorf("code = %q, want duplicate_pr_url", code)
	}
	if !strings.Contains(err.Error(), "Alpha") {
		t.Errorf("error %q does not name owning feature", err)
	}
}

func TestArchivedNameCollision(t *testing.T) {
	svc, _, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "Canon timezone")
	if _, err := svc.ArchiveFeature("Canon timezone", true); err != nil {
		t.Fatalf("ArchiveFeature: %v", err)
	}
	_, err := svc.CreateFeature("Canon timezone", nil)
	if err == nil {
		t.Fatal("create colliding with archived feature succeeded, want exit 2")
	}
	if errExit(t, err) != 2 || errCode(t, err) != "feature_exists" {
		t.Errorf("err = %v, want feature_exists exit 2", err)
	}
	var ce *Error
	errors.As(err, &ce)
	if !strings.Contains(ce.Hint, "unarchive") {
		t.Errorf("hint %q must point at unarchive", ce.Hint)
	}
	// After unarchive the name is still taken (active collision):
	// create is an upsert (issue #4, C1) — a bare re-create of an
	// active feature is a no-op success, not an error.
	if _, err := svc.UnarchiveFeature("Canon timezone"); err != nil {
		t.Fatalf("UnarchiveFeature: %v", err)
	}
	res, err := svc.CreateFeature("Canon timezone", nil)
	if err != nil {
		t.Errorf("create colliding with active feature (upsert): %v, want no-op success", err)
	}
	if !res.Noop {
		t.Errorf("active-collision upsert Noop = false, want true (%+v)", res)
	}
}

func TestRepoAutoAppendPreservesComments(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.ConfigPath(), `# my precious config comment
config_version: 1 # keep
repos: # repo list comment
  - name: delightiq/diq-backend # existing
    require_ci: false
# trailing comment block
hooks: {}
`)
	mustCreate(t, svc, "F")
	res := mustAdd(t, svc, "F", newRepo9001)
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "acme/widgets") {
		t.Fatalf("warnings = %v, want acme/widgets auto-add warning", res.Warnings)
	}
	got := readFile(t, s.ConfigPath())
	for _, want := range []string{"# my precious config comment", "# repo list comment", "# existing", "# trailing comment block", "name: acme/widgets", "require_ci: true"} {
		if !strings.Contains(got, want) {
			t.Errorf("config.yaml lost %q after auto-append:\n%s", want, got)
		}
	}
	// Adding another PR from the same repo adds no second entry/warning.
	res2 := mustAdd(t, svc, "F", "https://github.com/acme/widgets/pull/9002")
	if len(res2.Warnings) != 0 {
		t.Errorf("second add warnings = %v, want none (repo now known)", res2.Warnings)
	}
	if n := strings.Count(readFile(t, s.ConfigPath()), "acme/widgets"); n != 1 {
		t.Errorf("acme/widgets appears %d times in config, want 1", n)
	}
}

func TestMoveFeaturePreservesFlagsAndRenumbers(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	tracking := `tracking_version: 1
features:
  - name: Source
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7001
        stack: 1
      - url: https://github.com/delightiq/diq-backend/pull/7002 # the mover
        stack: 2
        self_reviewed_at: 2026-12-11T09:00:00Z
        team_asked_at: 2026-12-11T09:30:00Z
        snoozed_until: 2026-12-13T09:00:00Z
        reminder:
          timeout_hours: 5
      - url: https://github.com/delightiq/diq-backend/pull/7003
        stack: 3
  - name: Dest
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7009
        stack: 1
`
	writeFile(t, s.TrackingPath(), tracking)
	moverURL := "https://github.com/delightiq/diq-backend/pull/7002"
	stateBefore := "state_version: 1\nprs:\n  \"https://github.com/delightiq/diq-backend/pull/7002\":\n    snapshot: {number: 7002}\n"
	writeFile(t, s.StatePath(), stateBefore)

	res, err := svc.MovePR(PRRef{Raw: moverURL}, "Dest")
	if err != nil {
		t.Fatalf("MovePR: %v", err)
	}
	if res.FromFeature != "Source" || res.ToFeature != "Dest" || res.Noop {
		t.Fatalf("move result = %+v", res)
	}
	src := stacksOf(t, svc, "Source")
	if src["https://github.com/delightiq/diq-backend/pull/7001"] != 1 || src["https://github.com/delightiq/diq-backend/pull/7003"] != 2 {
		t.Errorf("source stacks = %v, want renumbered 1,2", src)
	}
	dst := stacksOf(t, svc, "Dest")
	if dst["https://github.com/delightiq/diq-backend/pull/7009"] != 1 || dst[moverURL] != 2 {
		t.Errorf("dest stacks = %v, want existing 1, mover appended 2", dst)
	}
	moved := prOf(t, svc, "Dest", moverURL)
	if moved.SelfReviewedAt == nil || !moved.SelfReviewedAt.Equal(time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("self_reviewed_at not preserved: %+v", moved)
	}
	if moved.TeamAskedAt == nil || !moved.TeamAskedAt.Equal(time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)) {
		t.Errorf("team_asked_at not preserved: %+v", moved)
	}
	if moved.SnoozedUntil == nil || !moved.SnoozedUntil.Equal(time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("snoozed_until not preserved: %+v", moved)
	}
	if moved.Reminder == nil || moved.Reminder.TimeoutHours != 5 {
		t.Errorf("per-PR reminder not preserved: %+v", moved.Reminder)
	}
	if got := readFile(t, s.TrackingPath()); !strings.Contains(got, "# the mover") {
		t.Errorf("moved PR lost its line comment:\n%s", got)
	}
	// state.yaml snapshot carries over by URL: move writes nothing there.
	if got := readFile(t, s.StatePath()); got != stateBefore {
		t.Errorf("state.yaml changed on move:\n%s", got)
	}
	// Moving to the same feature is a no-op.
	again, err := svc.MovePR(PRRef{Raw: moverURL}, "Dest")
	if err != nil || !again.Noop {
		t.Fatalf("move to same feature = %+v err=%v, want noop", again, err)
	}
}

func TestUntrackRenumbersAndConfirmGate(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "F", backend7002, backend7003, backend7004)
	before := readFile(t, s.TrackingPath())

	_, err := svc.UntrackPR(PRRef{Raw: backend7003}, false)
	if err == nil || !IsConfirmationRequired(err) {
		t.Fatalf("unconfirmed untrack err = %v, want confirmation_required", err)
	}
	if errExit(t, err) != 4 {
		t.Errorf("exit = %d, want 4", errExit(t, err))
	}
	if got := readFile(t, s.TrackingPath()); got != before {
		t.Error("tracking.yaml changed on unconfirmed untrack")
	}

	res, err := svc.UntrackPR(PRRef{Raw: "delightiq/diq-backend#7003"}, true)
	if err != nil {
		t.Fatalf("UntrackPR: %v", err)
	}
	if res.PR.URL != backend7003 || res.Noop {
		t.Fatalf("untrack result = %+v", res)
	}
	stacks := stacksOf(t, svc, "F")
	if stacks[backend7002] != 1 || stacks[backend7004] != 2 || len(stacks) != 2 {
		t.Errorf("stacks after untrack = %v, want contiguous 1,2", stacks)
	}
	// Untracking again: unknown PRREF now.
	if _, err := svc.UntrackPR(PRRef{Raw: backend7003}, true); err == nil || errExit(t, err) != 2 {
		t.Errorf("re-untrack err = %v, want exit 2", err)
	}
}

func TestArchiveUnarchiveConfirmAndNoop(t *testing.T) {
	svc, _, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "F", backend7002)

	if _, err := svc.ArchiveFeature("F", false); !IsConfirmationRequired(err) {
		t.Fatalf("unconfirmed archive err = %v, want confirmation_required", err)
	}
	res, err := svc.ArchiveFeature("F", true)
	if err != nil || res.Noop || !res.Feature.Archived {
		t.Fatalf("archive = %+v err=%v", res, err)
	}
	// Already archived: noop, and (documented choice) needs no confirmation.
	res, err = svc.ArchiveFeature("F", false)
	if err != nil || !res.Noop {
		t.Fatalf("re-archive = %+v err=%v, want noop", res, err)
	}
	res, err = svc.UnarchiveFeature("F")
	if err != nil || res.Noop || res.Feature.Archived {
		t.Fatalf("unarchive = %+v err=%v", res, err)
	}
	res, err = svc.UnarchiveFeature("F")
	if err != nil || !res.Noop {
		t.Fatalf("re-unarchive = %+v err=%v, want noop", res, err)
	}
	// Unknown feature names the known candidates.
	_, err = svc.ArchiveFeature("Nope", true)
	if err == nil || !strings.Contains(err.Error(), "F") {
		t.Errorf("unknown archive err = %v, want candidates incl F", err)
	}
}

func TestSetStackRenumbers(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "F", backend7002, backend7003, backend7004)

	res, err := svc.SetStack(PRRef{Raw: backend7004}, 1)
	if err != nil {
		t.Fatalf("SetStack: %v", err)
	}
	if res.Noop {
		t.Fatalf("stack move reported noop: %+v", res)
	}
	stacks := stacksOf(t, svc, "F")
	want := map[string]int{backend7004: 1, backend7002: 2, backend7003: 3}
	for u, w := range want {
		if stacks[u] != w {
			t.Errorf("stacks = %v, want %v", stacks, want)
			break
		}
	}
	// File order within the group follows stack order now.
	if got := readFile(t, s.TrackingPath()); strings.Index(got, backend7004) > strings.Index(got, backend7002) {
		t.Errorf("tracking file order does not follow new stack order:\n%s", got)
	}
	// Same position: noop, file untouched.
	before := readFile(t, s.TrackingPath())
	res, err = svc.SetStack(PRRef{Raw: "7004", Repo: "delightiq/diq-backend"}, 1)
	if err != nil || !res.Noop {
		t.Fatalf("same-position stack = %+v err=%v, want noop", res, err)
	}
	if got := readFile(t, s.TrackingPath()); got != before {
		t.Error("file changed on noop stack set")
	}
	// Out of range. (0 is valid: unstack — see TestSetStackZeroIndependent.)
	for _, pos := range []int{4, -1} {
		if _, err := svc.SetStack(PRRef{Raw: backend7002}, pos); err == nil || errExit(t, err) != 2 {
			t.Errorf("position %d err = %v, want exit 2", pos, err)
		}
	}
}

func TestSnoozeDurationTable(t *testing.T) {
	valid := map[string]time.Duration{
		"30m":    30 * time.Minute,
		"24h":    24 * time.Hour,
		"2d":     48 * time.Hour,
		"1w":     7 * 24 * time.Hour,
		"1h30m":  90 * time.Minute,
		"1w2d3h": 9*24*time.Hour + 3*time.Hour,
		"45m":    45 * time.Minute,
	}
	for in, want := range valid {
		got, err := ParseDuration(in)
		if err != nil {
			t.Errorf("ParseDuration(%q): %v", in, err)
		} else if got != want {
			t.Errorf("ParseDuration(%q) = %v, want %v", in, got, want)
		}
	}
	invalid := []string{"", "30", "0m", "-1h", "1x", "1h30", "1.5h", "1h2h", "90s", "h", "1 h", "999999999999999999h"}
	for _, in := range invalid {
		if got, err := ParseDuration(in); err == nil {
			t.Errorf("ParseDuration(%q) = %v, want error", in, got)
		}
	}
}

func TestSnoozeUnsnoozeAndNoops(t *testing.T) {
	svc, _, now := newTestService(t, baseTime)
	mustCreate(t, svc, "F", backend7002)
	ref := PRRef{Raw: backend7002}

	res, err := svc.SnoozeFor(ref, 24*time.Hour)
	if err != nil {
		t.Fatalf("SnoozeFor: %v", err)
	}
	wantUntil := baseTime.Add(24 * time.Hour)
	if res.PR.SnoozedUntil == nil || !res.PR.SnoozedUntil.Equal(wantUntil) {
		t.Fatalf("snoozed_until = %v, want %v", res.PR.SnoozedUntil, wantUntil)
	}
	// Reapply at the same pinned now: identical instant -> noop.
	res, err = svc.SnoozeFor(ref, 24*time.Hour)
	if err != nil || !res.Noop {
		t.Fatalf("snooze reapply = %+v err=%v, want noop", res, err)
	}
	// A different --until replaces it.
	res, err = svc.SnoozeUntil(ref, baseTime.Add(2*time.Hour))
	if err != nil || res.Noop || !res.PR.SnoozedUntil.Equal(baseTime.Add(2*time.Hour)) {
		t.Fatalf("SnoozeUntil replace = %+v err=%v", res, err)
	}
	// Past instant rejected.
	if _, err := svc.SnoozeUntil(ref, baseTime.Add(-time.Hour)); err == nil || errExit(t, err) != 2 {
		t.Errorf("past snooze err = %v, want exit 2", err)
	}
	// Unsnooze clears; second unsnooze is a noop.
	res, err = svc.Unsnooze(ref)
	if err != nil || res.Noop || res.PR.SnoozedUntil != nil {
		t.Fatalf("unsnooze = %+v err=%v", res, err)
	}
	res, err = svc.Unsnooze(ref)
	if err != nil || !res.Noop {
		t.Fatalf("re-unsnooze = %+v err=%v, want noop", res, err)
	}
	_ = now
}

func TestMarkIdempotencyChoices(t *testing.T) {
	svc, _, now := newTestService(t, baseTime)
	mustCreate(t, svc, "F", backend7002)
	ref := PRRef{Raw: backend7002}

	res, err := svc.MarkSelfReviewed(ref, false)
	if err != nil || res.Noop || res.PR.SelfReviewedAt == nil {
		t.Fatalf("mark self-reviewed = %+v err=%v", res, err)
	}
	*now = baseTime.Add(2 * time.Hour)
	res, err = svc.MarkSelfReviewed(ref, false)
	if err != nil || !res.Noop {
		t.Fatalf("re-mark self-reviewed = %+v err=%v, want noop", res, err)
	}
	if !res.PR.SelfReviewedAt.Equal(baseTime) {
		t.Errorf("self_reviewed_at moved on noop: %v, want original %v", res.PR.SelfReviewedAt, baseTime)
	}
	res, err = svc.MarkSelfReviewed(ref, true)
	if err != nil || res.Noop || res.PR.SelfReviewedAt != nil {
		t.Fatalf("unset self-reviewed = %+v err=%v", res, err)
	}
	res, err = svc.MarkSelfReviewed(ref, true)
	if err != nil || !res.Noop {
		t.Fatalf("re-unset self-reviewed = %+v err=%v, want noop", res, err)
	}

	// team-asked: within a minute is a noop; later updates.
	*now = baseTime
	res, err = svc.MarkTeamAsked(ref)
	if err != nil || res.Noop || res.PR.TeamAskedAt == nil || !res.PR.TeamAskedAt.Equal(baseTime) {
		t.Fatalf("mark team-asked = %+v err=%v", res, err)
	}
	*now = baseTime.Add(30 * time.Second)
	res, err = svc.MarkTeamAsked(ref)
	if err != nil || !res.Noop || !res.PR.TeamAskedAt.Equal(baseTime) {
		t.Fatalf("re-mark team-asked within minute = %+v err=%v, want noop at %v", res, err, baseTime)
	}
	*now = baseTime.Add(2 * time.Minute)
	res, err = svc.MarkTeamAsked(ref)
	if err != nil || res.Noop || !res.PR.TeamAskedAt.Equal(baseTime.Add(2*time.Minute)) {
		t.Fatalf("re-mark team-asked after minute = %+v err=%v, want updated timestamp", res, err)
	}
}

func TestPRREFResolution(t *testing.T) {
	svc, _, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "Alpha", backend7002)
	mustCreate(t, svc, "Beta", frontend7002, backend7003)

	cases := []struct {
		name string
		ref  PRRef
		want string // canonical URL
	}{
		{"full URL", PRRef{Raw: backend7002}, backend7002},
		{"owner/repo#number", PRRef{Raw: "delightiq/diq-backend#7002"}, backend7002},
		{"number with --repo", PRRef{Raw: "7002", Repo: "delightiq/diq-frontend"}, frontend7002},
		{"number with --repo backend 7003", PRRef{Raw: "7003", Repo: "delightiq/diq-backend"}, backend7003},
	}
	for _, tc := range cases {
		got, err := svc.Resolve(tc.ref)
		if err != nil {
			t.Errorf("%s: Resolve(%+v): %v", tc.name, tc.ref, err)
			continue
		}
		if got.PR.URL != tc.want {
			t.Errorf("%s: resolved %s, want %s", tc.name, got.PR.URL, tc.want)
		}
	}

	// Bare number without --repo: exit 2, candidates named.
	_, err := svc.Resolve(PRRef{Raw: "7002"})
	if err == nil || errExit(t, err) != 2 {
		t.Fatalf("bare number err = %v, want exit 2", err)
	}
	for _, want := range []string{"diq-backend#7002", "diq-frontend#7002", "--repo"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("bare-number error %q missing %q", err, want)
		}
	}

	// Unknown: exit 2 with repo candidates.
	_, err = svc.Resolve(PRRef{Raw: "delightiq/diq-backend#9999"})
	if err == nil || errCode(t, err) != "pr_not_found" {
		t.Fatalf("unknown err = %v, want pr_not_found", err)
	}
	if !strings.Contains(err.Error(), "7002") || !strings.Contains(err.Error(), "candidates") {
		t.Errorf("unknown error %q should list repo candidates", err)
	}

	// Malformed shapes.
	for _, raw := range []string{"diq-backend#7002", "7002x", "https://gitlab.com/a/b/pull/1", "http://github.com/a/b/pull/1", "a/b/c#1", "#7002"} {
		if _, err := svc.Resolve(PRRef{Raw: raw}); err == nil || errExit(t, err) != 2 {
			t.Errorf("Resolve(%q) err = %v, want exit 2", raw, err)
		}
	}

	// Hand-edited duplicate URL in two features: ambiguous, both named.
	dup := store.Tracking{Features: []store.TrackingFeature{
		{Name: "One", PRs: []store.TrackedPR{{URL: backend7002, Stack: 1}}},
		{Name: "Two", PRs: []store.TrackedPR{{URL: backend7002, Stack: 1}}},
	}}
	_, err = ResolvePRRef(dup, PRRef{Raw: backend7002})
	if err == nil || errCode(t, err) != "ambiguous_prref" {
		t.Fatalf("duplicate-url resolve err = %v, want ambiguous_prref", err)
	}
	if !strings.Contains(err.Error(), "One") || !strings.Contains(err.Error(), "Two") {
		t.Errorf("ambiguous error %q must name both candidate features", err)
	}
}

func TestFeatureListArchivedFiltering(t *testing.T) {
	svc, _, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "Active")
	mustCreate(t, svc, "Old")
	if _, err := svc.ArchiveFeature("Old", true); err != nil {
		t.Fatalf("archive: %v", err)
	}
	active, err := svc.ListFeatures(false)
	if err != nil || len(active) != 1 || active[0].Name != "Active" {
		t.Fatalf("list active = %+v err=%v", active, err)
	}
	archived, err := svc.ListFeatures(true)
	if err != nil || len(archived) != 1 || archived[0].Name != "Old" || !archived[0].Archived {
		t.Fatalf("list archived = %+v err=%v", archived, err)
	}
}

func TestHandEditedTrackingPreservedOnWrite(t *testing.T) {
	svc, s, _ := newTestService(t, baseTime)
	writeFile(t, s.TrackingPath(), `# tracking.yaml - hand-edited, keep my comments
tracking_version: 1 # schema version
features:
  # the big one
  - name: Entity resolution
    archived: false
    prs:
      - url: https://github.com/delightiq/diq-backend/pull/7002 # email/meeting APIs
        stack: 1
`)
	if _, err := svc.MarkSelfReviewed(PRRef{Raw: backend7002}, false); err != nil {
		t.Fatalf("MarkSelfReviewed on hand-edited file: %v", err)
	}
	got := readFile(t, s.TrackingPath())
	for _, want := range []string{"# tracking.yaml - hand-edited, keep my comments", "# the big one", "# email/meeting APIs", "2026-12-11T10:00:00Z"} {
		if !strings.Contains(got, want) {
			t.Errorf("hand-edited tracking lost %q after write:\n%s", want, got)
		}
	}
}

func TestAddAndMoveToArchivedRejected(t *testing.T) {
	svc, _, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "Live", backend7002)
	mustCreate(t, svc, "Gone")
	if _, err := svc.ArchiveFeature("Gone", true); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if _, err := svc.AddPRs("Gone", []string{backend7003}); err == nil || errCode(t, err) != "feature_archived" {
		t.Errorf("add to archived err = %v, want feature_archived", err)
	}
	if _, err := svc.MovePR(PRRef{Raw: backend7002}, "Gone"); err == nil || errCode(t, err) != "feature_archived" {
		t.Errorf("move to archived err = %v, want feature_archived", err)
	}
	// Unknown destination feature names candidates.
	_, err := svc.MovePR(PRRef{Raw: backend7002}, "Nope")
	if err == nil || !strings.Contains(err.Error(), "Live") {
		t.Errorf("move to unknown err = %v, want candidates incl Live", err)
	}
	// Missing --feature (empty) is a usage error.
	if _, err := svc.AddPRs("", []string{backend7003}); err == nil || errExit(t, err) != 2 {
		t.Errorf("add without feature err = %v, want exit 2", err)
	}
}

func TestParsePRURLTable(t *testing.T) {
	valid := map[string]string{
		"https://github.com/a/b/pull/12":        "https://github.com/a/b/pull/12",
		"https://github.com/a/b/pull/007":       "https://github.com/a/b/pull/7",
		" https://github.com/a/b/pull/12 ":      "https://github.com/a/b/pull/12",
		"https://github.com/a-b.c_d/e.f/pull/3": "https://github.com/a-b.c_d/e.f/pull/3",
	}
	for in, want := range valid {
		_, _, canon, err := ParsePRURL(in)
		if err != nil {
			t.Errorf("ParsePRURL(%q): %v", in, err)
		} else if canon != want {
			t.Errorf("ParsePRURL(%q) = %q, want %q", in, canon, want)
		}
	}
	invalid := []string{
		"http://github.com/a/b/pull/12",
		"https://gitlab.com/a/b/pull/12",
		"https://github.com/a/b/pull/0",
		"https://github.com/a/b/pull/-1",
		"https://github.com/a/b/pull/12/files",
		"https://github.com/a/b/pull/12?diff=true",
		"https://github.com/a/b/issues/12",
		"https://github.com/a/pull/12",
		"https://github.com/a/b/pull/",
		"a/b/pull/12",
		"",
	}
	for _, in := range invalid {
		if _, _, _, err := ParsePRURL(in); err == nil {
			t.Errorf("ParsePRURL(%q) succeeded, want error", in)
		}
	}
}
