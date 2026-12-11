package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func strPtr(s string) *string { return &s }

func TestStateRoundTrip(t *testing.T) {
	s := newTestStore(t)
	waiting := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	st := &State{
		StateVersion: 1,
		GeneratedAt:  &waiting,
		PRs: map[string]StatePR{
			pr7002URL: {
				Snapshot:        map[string]any{"number": 7002, "state": "OPEN"},
				WaitingSince:    &waiting,
				UnresolvedEpoch: 3,
				CRReviewers:     []string{"alice"},
				Fired:           map[string]string{"review_approved": "bob:2026-12-11T10:22:00Z"},
			},
		},
	}
	if err := s.SaveState(st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	assertNoLeftovers(t, s.Dir)

	got, err := s.LoadState()
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if got.StateVersion != 1 {
		t.Errorf("state_version = %d, want 1", got.StateVersion)
	}
	entry, ok := got.PRs[pr7002URL]
	if !ok {
		t.Fatalf("state missing PR %s: %+v", pr7002URL, got.PRs)
	}
	if entry.WaitingSince == nil || !entry.WaitingSince.Equal(waiting) {
		t.Errorf("waiting_since = %v, want %v", entry.WaitingSince, waiting)
	}
	if entry.UnresolvedEpoch != 3 || len(entry.CRReviewers) != 1 || entry.CRReviewers[0] != "alice" {
		t.Errorf("entry = %+v", entry)
	}
	if entry.Fired["review_approved"] != "bob:2026-12-11T10:22:00Z" {
		t.Errorf("fired = %v", entry.Fired)
	}
	snap, ok := entry.Snapshot.(map[string]any)
	if !ok {
		t.Fatalf("snapshot decoded as %T, want map[string]any", entry.Snapshot)
	}
	if snap["state"] != "OPEN" {
		t.Errorf("snapshot state = %v", snap["state"])
	}
}

func TestLoadStateMissingIsEmpty(t *testing.T) {
	s := newTestStore(t)
	st, err := s.LoadState()
	if err != nil {
		t.Fatalf("LoadState on missing file: %v", err)
	}
	if st.StateVersion != 1 || len(st.PRs) != 0 {
		t.Errorf("missing state decoded as %+v, want empty v1", st)
	}
}

func TestMalformedStateErrorsPreciselyAndModifiesNothing(t *testing.T) {
	s := newTestStore(t)
	malformed := "state_version: 1\nprs: [unclosed\n"
	writeTestFile(t, s.StatePath(), malformed)

	_, err := s.LoadState()
	if err == nil {
		t.Fatal("LoadState succeeded on malformed YAML")
	}
	var parseErr *ParseError
	if !errors.As(err, &parseErr) {
		t.Fatalf("err = %T %v, want *ParseError", err, err)
	}
	if !strings.Contains(err.Error(), "state.yaml") || !strings.Contains(err.Error(), "line") {
		t.Errorf("error %q is not a precise file:line error", err)
	}
	if got := readTestFile(t, s.StatePath()); got != malformed {
		t.Errorf("malformed state.yaml was modified")
	}
}

func TestUIRoundTrip(t *testing.T) {
	s := newTestStore(t)
	ui := &UI{Collapsed: []CollapsedEntry{
		{Feature: "Entity resolution", Repo: nil},
		{Feature: "Entity resolution", Repo: strPtr("delightiq/diq-backend")},
		{Feature: "a/b feature", Repo: strPtr("delightiq/diq-frontend")},
	}}
	if err := s.SaveUI(ui); err != nil {
		t.Fatalf("SaveUI: %v", err)
	}
	assertNoLeftovers(t, s.Dir)

	raw := readTestFile(t, s.UIPath())
	if !strings.Contains(raw, "repo: null") {
		t.Errorf("feature-level collapse should encode repo as null:\n%s", raw)
	}

	got, err := s.LoadUI()
	if err != nil {
		t.Fatalf("LoadUI: %v", err)
	}
	if len(got.Collapsed) != 3 {
		t.Fatalf("collapsed = %+v", got.Collapsed)
	}
	if got.Collapsed[0].Repo != nil {
		t.Errorf("first entry repo = %q, want nil (null)", *got.Collapsed[0].Repo)
	}
	if got.Collapsed[1].Repo == nil || *got.Collapsed[1].Repo != "delightiq/diq-backend" {
		t.Errorf("second entry repo = %v", got.Collapsed[1].Repo)
	}
	if got.Collapsed[2].Feature != "a/b feature" {
		t.Errorf("feature with slash decoded wrong: %q", got.Collapsed[2].Feature)
	}
}

func TestLoadUIMissingIsEmpty(t *testing.T) {
	s := newTestStore(t)
	ui, err := s.LoadUI()
	if err != nil {
		t.Fatalf("LoadUI on missing file: %v", err)
	}
	if len(ui.Collapsed) != 0 {
		t.Errorf("missing ui decoded as %+v, want empty", ui)
	}
}
