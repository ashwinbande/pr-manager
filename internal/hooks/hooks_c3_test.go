package hooks

import (
	"strings"
	"testing"

	"pr-manager/internal/engine"
)

// C3 (SPEC-HOOKS-V2 section 7): {{feature_pr_count}},
// {{feature_open_count}}, {{feature_merged_count}} and {{prs}}
// render from the feature context DetectFeatures built, with
// PR_MANAGER_* env mirrors; outside feature events the counts
// render 0 and prs empty.

func featureContext(dir string) engine.EventContext {
	ectx := testContext(dir)
	ectx.Event = engine.EventAllCIPassed
	ectx.PRURL = ""
	ectx.FeaturePRCount = 3
	ectx.FeatureOpenCount = 2
	ectx.FeatureMergedCount = 1
	ectx.Prs = []string{"https://github.com/o/backend/pull/2", "https://github.com/o/backend/pull/3"}
	return ectx
}

func TestC3FeatureCountAndPrsPlaceholdersRender(t *testing.T) {
	dir := t.TempDir()
	ectx := featureContext(dir)

	got, err := Render("echo {{feature}} {{feature_pr_count}} {{feature_open_count}} {{feature_merged_count}} {{prs}}", ectx)
	if err != nil {
		t.Fatalf("Render feature placeholders: %v", err)
	}
	want := "echo 'Entity resolution' '3' '2' '1' 'https://github.com/o/backend/pull/2,https://github.com/o/backend/pull/3'"
	if got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}

	values := PlaceholderValues(ectx)
	for key, wantVal := range map[string]string{
		"feature_pr_count":     "3",
		"feature_open_count":   "2",
		"feature_merged_count": "1",
		"prs":                  "https://github.com/o/backend/pull/2,https://github.com/o/backend/pull/3",
	} {
		if values[key] != wantVal {
			t.Errorf("PlaceholderValues[%q] = %q, want %q", key, values[key], wantVal)
		}
	}

	joined := "\n" + strings.Join(EnvFor(ectx), "\n") + "\n"
	for _, pair := range []string{
		"\nPR_MANAGER_FEATURE_PR_COUNT=3\n",
		"\nPR_MANAGER_FEATURE_OPEN_COUNT=2\n",
		"\nPR_MANAGER_FEATURE_MERGED_COUNT=1\n",
		"\nPR_MANAGER_PRS=https://github.com/o/backend/pull/2,https://github.com/o/backend/pull/3\n",
	} {
		if !strings.Contains(joined, pair) {
			t.Errorf("EnvFor missing %q:\n%s", pair, joined)
		}
	}
}

func TestC3FeaturePlaceholdersRenderOnStampedPREventContext(t *testing.T) {
	// FIX-A (SPEC section 7 unconditional): PR-event contexts are
	// stamped with the same shared counts as feature events, so
	// the placeholders render real values there too (poll snapshot
	// + core test contexts stamp via engine.FeatureCountsFor).
	dir := t.TempDir()
	counts := engine.FeatureCountsFor([]engine.FeaturePRSnapshot{
		{URL: "https://github.com/o/backend/pull/2", State: "OPEN"},
		{URL: "https://github.com/o/backend/pull/3", State: "OPEN", IsDraft: true},
		{URL: "https://github.com/o/backend/pull/4", State: "MERGED"},
	})
	ectx := counts.Stamp(testContext(dir)) // PR event context (ci_failed)

	got, err := Render("echo {{feature_pr_count}} {{feature_open_count}} {{feature_merged_count}} {{prs}}", ectx)
	if err != nil {
		t.Fatalf("Render on stamped PR context: %v", err)
	}
	want := "echo '3' '2' '1' 'https://github.com/o/backend/pull/2'"
	if got != want {
		t.Errorf("Render = %q, want %q", got, want)
	}

	// An unstamped legacy/hand-built context still renders zero.
	unstamped := testContext(dir)
	got, err = Render("echo {{feature_pr_count}} {{prs}}", unstamped)
	if err != nil {
		t.Fatalf("Render on unstamped context: %v", err)
	}
	if want := "echo '0' ''"; got != want {
		t.Errorf("unstamped Render = %q, want %q", got, want)
	}
}

func TestC3QuotedFeaturePlaceholderRejected(t *testing.T) {
	// LOW-3: the new placeholders obey the same bare-token rule
	// as every fixed placeholder (scanner via Render).
	dir := t.TempDir()
	ectx := featureContext(dir)
	for _, cmd := range []string{
		`echo "{{feature_pr_count}}"`,
		`echo "{{prs}}"`,
		`echo '{{feature_open_count}}'`,
	} {
		if _, err := Render(cmd, ectx); err == nil {
			t.Errorf("Render(%q) succeeded, want quoted-placeholder rejection", cmd)
		}
	}
}
