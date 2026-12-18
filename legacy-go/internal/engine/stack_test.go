package engine

import (
	"reflect"
	"testing"
)

func TestAnalyzeStack(t *testing.T) {
	cases := []struct {
		name         string
		position     int
		siblings     []Sibling
		wantBlocked  bool
		wantBy       int
		wantLowest   int
		wantBlockers []int
	}{
		{
			name:     "no siblings",
			position: 1, siblings: nil,
			wantBlockers: []int{},
		},
		{
			name:     "open lower sibling blocks, lowest numbers reported",
			position: 3,
			siblings: []Sibling{
				{Number: 7009, Position: 1, State: "OPEN"},
				{Number: 7002, Position: 2, State: "OPEN"},
				{Number: 7010, Position: 3, State: "OPEN"},
			},
			wantBlocked: true, wantBy: 7002, wantLowest: 7009,
			wantBlockers: []int{7002, 7009},
		},
		{
			name:         "closed lower sibling does not block",
			position:     2,
			siblings:     []Sibling{{Number: 7001, Position: 1, State: "CLOSED"}},
			wantBlockers: []int{},
		},
		{
			name:         "merged lower sibling does not block",
			position:     2,
			siblings:     []Sibling{{Number: 7001, Position: 1, State: "MERGED"}},
			wantBlockers: []int{},
		},
		{
			name:         "open higher sibling does not block",
			position:     1,
			siblings:     []Sibling{{Number: 7002, Position: 2, State: "OPEN"}},
			wantBlockers: []int{},
		},
		{
			name:         "same position does not block (self)",
			position:     2,
			siblings:     []Sibling{{Number: 7002, Position: 2, State: "OPEN"}},
			wantBlockers: []int{},
		},
		{
			name:         "unknown state lower sibling does not block",
			position:     2,
			siblings:     []Sibling{{Number: 7001, Position: 1, State: ""}},
			wantBlockers: []int{},
		},
		{
			name:         "independent PR (position 0) is never blocked",
			position:     0,
			siblings:     []Sibling{{Number: 7001, Position: 1, State: "OPEN"}},
			wantBlockers: []int{},
		},
		{
			name:         "independent sibling (position 0) never blocks a numbered PR",
			position:     2,
			siblings:     []Sibling{{Number: 7001, Position: 0, State: "OPEN"}},
			wantBlockers: []int{},
		},
		{
			name:     "independent sibling does not hide a real lower blocker",
			position: 3,
			siblings: []Sibling{
				{Number: 7001, Position: 0, State: "OPEN"},
				{Number: 7002, Position: 1, State: "OPEN"},
			},
			wantBlocked: true, wantBy: 7002, wantLowest: 7002,
			wantBlockers: []int{7002},
		},
		{
			name:     "closed and merged lower mixed with open: only open blocks",
			position: 4,
			siblings: []Sibling{
				{Number: 7001, Position: 1, State: "CLOSED"},
				{Number: 7002, Position: 2, State: "MERGED"},
				{Number: 7003, Position: 3, State: "OPEN"},
			},
			wantBlocked: true, wantBy: 7003, wantLowest: 7003,
			wantBlockers: []int{7003},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := AnalyzeStack(tc.position, tc.siblings)
			if got.Blocked != tc.wantBlocked || got.BlockedBy != tc.wantBy || got.LowestPositionBlocker != tc.wantLowest {
				t.Errorf("AnalyzeStack = %+v, want blocked=%v by=%d lowestPos=%d", got, tc.wantBlocked, tc.wantBy, tc.wantLowest)
			}
			if !reflect.DeepEqual(got.BlockingPRs, tc.wantBlockers) {
				t.Errorf("BlockingPRs = %v, want %v", got.BlockingPRs, tc.wantBlockers)
			}
		})
	}
}

func TestDeriveStackBlockedByClosedLowerSibling(t *testing.T) {
	in := baseInput()
	in.Tracked.Stack = 2
	in.Siblings = []Sibling{{Number: 7001, Position: 1, State: "CLOSED"}}
	in.PR.ReviewDecision = "APPROVED"
	got := Derive(in, testNow)
	if got.StackBlocked || got.Status != StatusReadyToMerge {
		t.Errorf("closed lower sibling: status=%q blocked=%v, want ready_to_merge/false", got.Status, got.StackBlocked)
	}

	in.Siblings = []Sibling{{Number: 7001, Position: 1, State: "OPEN"}}
	got = Derive(in, testNow)
	if !got.StackBlocked || got.BlockedBy != 7001 || got.Status != StatusApproved {
		t.Errorf("open lower sibling: status=%q blocked=%v by=%d, want approved/true/7001", got.Status, got.StackBlocked, got.BlockedBy)
	}
}
