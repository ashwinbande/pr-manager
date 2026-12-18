package tui

import (
	"strings"
	"testing"

	"pr-manager/internal/core"
)

func TestStackZeroRendersDash(t *testing.T) {
	mk := func(stack, total, blockedBy int) *core.PRListEntry {
		return &core.PRListEntry{
			Number: 7002, Title: "Some PR", Status: "ready_to_merge",
			CICategory: "green", SnapshotPresent: true,
			Stack: stack, StackTotal: total, BlockedBy: blockedBy,
		}
	}
	// Independent: plain row shows "stack —", no blocked-by segment.
	ind := Model{}.prLine(row{kind: rowPR, pr: mk(0, 2, 0)}, 140, baseTime, false)
	plain := stripANSI([]byte(ind))
	if !strings.Contains(plain, "stack —") {
		t.Errorf("independent plain row = %q, want 'stack —'", plain)
	}
	if strings.Contains(plain, "blocked-by") || strings.Contains(plain, "0/2") {
		t.Errorf("independent plain row = %q, want no blocked-by and no 0/2", plain)
	}
	// Numbered: existing "pos/total" format preserved.
	num := Model{}.prLine(row{kind: rowPR, pr: mk(1, 2, 0)}, 140, baseTime, false)
	if plain := stripANSI([]byte(num)); !strings.Contains(plain, "stack 1/2") {
		t.Errorf("numbered plain row = %q, want 'stack 1/2'", plain)
	}
	// Table STACK cell: — for independent, 1/2 for numbered.
	m := tableTestModel(2)
	indEntry := mk(0, 3, 0)
	indEntry.Number = 6004
	m.rows[2].pr = indEntry
	out := stripANSI([]byte(m.renderTreeTable(140, 12)))
	if !strings.Contains(out, "—") {
		t.Errorf("table with independent PR missing —:\n%s", out)
	}
	if strings.Contains(out, "0/3") {
		t.Errorf("table shows 0/3 for independent PR:\n%s", out)
	}
}
