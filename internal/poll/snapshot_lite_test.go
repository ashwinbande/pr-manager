package poll

import (
	"testing"

	"pr-manager/internal/github"
)

// snapshotLite must agree with SnapshotPR on the state/isDraft
// scalars for every snapshot shape PollOnce meets: PR values (in
// memory this poll), yaml-decoded maps (from state.yaml), and odd
// shapes that must fall back to the round-trip decode.
func TestSnapshotLiteMatchesSnapshotPR(t *testing.T) {
	cases := []struct {
		name     string
		snapshot any
	}{
		{"nil", nil},
		{"pr value", github.PR{State: "OPEN", IsDraft: true}},
		{"pr pointer", &github.PR{State: "MERGED"}},
		{"nil pr pointer", (*github.PR)(nil)},
		{"map draft open", map[string]any{"state": "OPEN", "isDraft": true}},
		{"map closed", map[string]any{"state": "CLOSED", "isDraft": false}},
		{"map no state", map[string]any{"title": "x"}},
		{"map state not string", map[string]any{"state": 42}},
		{"map isDraft not bool", map[string]any{"state": "OPEN", "isDraft": "yes"}},
		{"other type", "OPEN"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantPR, wantOK := SnapshotPR(tc.snapshot)
			gotState, gotDraft, handled := snapshotLite(tc.snapshot)
			if handled {
				if gotState != wantPR.State {
					t.Errorf("snapshotLite state = %q, SnapshotPR state = %q (ok=%v)", gotState, wantPR.State, wantOK)
				}
				if wantOK && gotDraft != wantPR.IsDraft {
					t.Errorf("snapshotLite isDraft = %v, SnapshotPR isDraft = %v", gotDraft, wantPR.IsDraft)
				}
				if !wantOK && gotState != "" {
					t.Errorf("snapshotLite state = %q for undecodable snapshot, want empty", gotState)
				}
			}
			// priorSnapshotState must agree either way.
			wantState, wantHas := "", false
			if wantOK {
				wantState, wantHas = wantPR.State, true
			}
			gotPriorState, gotHas := priorSnapshotState(tc.snapshot)
			if gotPriorState != wantState || gotHas != wantHas {
				t.Errorf("priorSnapshotState = (%q, %v), want (%q, %v)", gotPriorState, gotHas, wantState, wantHas)
			}
		})
	}
}
