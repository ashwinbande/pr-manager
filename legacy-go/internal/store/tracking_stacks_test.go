package store

import (
	"strings"
	"testing"
)

// stackByURLForTest completes a tracking doc carrying the given
// url:stack lines and returns the completed doc's stack per PR
// number suffix (1, 2, 3... by URL pull number).
func stackLinesForTest(t *testing.T, prs string) string {
	t.Helper()
	doc := mustParseDocForComplete(t, "tracking_version: 1\nfeatures:\n  - name: F\n    prs:\n"+prs)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking: %v", err)
	}
	return encodeDocForComplete(t, doc)
}

func TestFixStacksExplicitZeroSurvives(t *testing.T) {
	got := stackLinesForTest(t, `      - url: https://github.com/a/b/pull/1
        stack: 0
      - url: https://github.com/a/b/pull/2
        stack: 1
      - url: https://github.com/a/b/pull/3
        stack: 2
`)
	// Pull 1 stays independent; numbered PRs stay contiguous 1..2.
	for _, want := range []string{"pull/1\n        stack: 0", "pull/2\n        stack: 1", "pull/3\n        stack: 2"} {
		if !strings.Contains(got, want) {
			t.Errorf("completed doc missing %q:\n%s", want, got)
		}
	}
	// Idempotent: a second completion keeps the 0.
	again := stackLinesForTest(t, got[strings.Index(got, "    prs:\n")+len("    prs:\n"):])
	if !strings.Contains(again, "pull/1\n        stack: 0") {
		t.Errorf("second completion lost explicit stack: 0:\n%s", again)
	}
}

func TestFixStacksMissingRenumberedNotIndependent(t *testing.T) {
	// Upgrade compat: a missing stack key renumbers into 1..N, it
	// does NOT become independent.
	got := stackLinesForTest(t, `      - url: https://github.com/a/b/pull/1
        stack: 2
      - url: https://github.com/a/b/pull/2
`)
	for _, want := range []string{"pull/1\n        stack: 1", "pull/2\n        stack: 2"} {
		if !strings.Contains(got, want) {
			t.Errorf("completed doc missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "stack: 0") {
		t.Errorf("missing stack became independent:\n%s", got)
	}
	// Invalid stack text behaves like missing.
	got = stackLinesForTest(t, `      - url: https://github.com/a/b/pull/1
        stack: soon
      - url: https://github.com/a/b/pull/2
        stack: 1
`)
	if !strings.Contains(got, "pull/2\n        stack: 1") || !strings.Contains(got, "pull/1\n        stack: 2") {
		t.Errorf("invalid stack did not sort last and renumber:\n%s", got)
	}
}

func TestFixStacksMixedGroupRenumbersPositivesOnly(t *testing.T) {
	// Mixed group (0, 2, 5): positives renumber contiguous 1..2,
	// the independent entry is excluded.
	got := stackLinesForTest(t, `      - url: https://github.com/a/b/pull/1
        stack: 0
      - url: https://github.com/a/b/pull/2
        stack: 2
      - url: https://github.com/a/b/pull/3
        stack: 5
`)
	for _, want := range []string{"pull/1\n        stack: 0", "pull/2\n        stack: 1", "pull/3\n        stack: 2"} {
		if !strings.Contains(got, want) {
			t.Errorf("completed doc missing %q:\n%s", want, got)
		}
	}
}
