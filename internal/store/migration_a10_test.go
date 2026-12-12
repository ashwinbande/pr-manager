package store

import (
	"strings"
	"testing"
)

// A10 migration test: pre-v2 files (no vars/hooks/schedules keys
// anywhere, the v1 shape) load, decode, and poll-decode (tolerant)
// with zero new behaviour — the decoded structs are equal, no
// active dynamic keys appear, and the completer adds only the
// commented template lines for the new blocks.

const preV2TrackingText = `tracking_version: 1
features:
  - name: Alpha
    archived: false
    prs:
      - url: https://github.com/a/b/pull/1
        stack: 1
        self_reviewed_at: 2026-01-01T00:00:00Z
`

const preV2ConfigText = `config_version: 1
poll_interval_seconds: 90
repos:
  - name: a/b
    require_ci: true
hooks: {}
`

func TestPreV2FilesDecodeWithZeroNewBehaviour(t *testing.T) {
	// Tracking: strict decode.
	f := &NodeFile{doc: mustParseDocForComplete(t, preV2TrackingText)}
	tr, err := DecodeTracking(f)
	if err != nil {
		t.Fatalf("DecodeTracking(pre-v2): %v", err)
	}
	if len(tr.Features) != 1 || tr.Features[0].Name != "Alpha" || len(tr.Features[0].PRs) != 1 {
		t.Fatalf("decoded tracking = %+v, want one Alpha feature with one PR", tr)
	}
	feat := tr.Features[0]
	pr := feat.PRs[0]
	if pr.URL != "https://github.com/a/b/pull/1" || pr.Stack != 1 || pr.SelfReviewedAt == nil {
		t.Errorf("decoded PR = %+v, want url/stack/self_reviewed_at preserved", pr)
	}
	if len(feat.Vars) != 0 || len(feat.Hooks) != 0 || len(feat.Schedules) != 0 ||
		len(pr.Vars) != 0 || len(pr.Hooks) != 0 || len(pr.Schedules) != 0 {
		t.Errorf("pre-v2 decode gained active dynamic blocks: feature=%+v pr=%+v", feat, pr)
	}

	// Tracking: tolerant (poll) decode — same result, nothing skipped.
	tr2, skipped := decodeTolerantForTest(t, preV2TrackingText)
	if len(skipped) != 0 {
		t.Errorf("tolerant decode skipped %v on a pre-v2 file, want none", skipped)
	}
	if len(tr2.Features) != 1 || tr2.Features[0].Name != feat.Name ||
		len(tr2.Features[0].PRs) != 1 || tr2.Features[0].PRs[0].URL != pr.URL {
		t.Errorf("tolerant decode differs from strict decode: %+v", tr2)
	}

	// Config: strict decode, no vars invented.
	cf := &NodeFile{doc: mustParseDocForComplete(t, preV2ConfigText)}
	cfg, err := DecodeConfig(cf)
	if err != nil {
		t.Fatalf("DecodeConfig(pre-v2): %v", err)
	}
	if len(cfg.Vars) != 0 {
		t.Errorf("pre-v2 config decoded Vars = %v, want empty", cfg.Vars)
	}

	// Schemas: pre-v2 files carry no unknown keys.
	if uk := FindUnknownKeys(mustParseDocForComplete(t, preV2TrackingText), TrackingSchema); len(uk) != 0 {
		t.Errorf("pre-v2 tracking unknown keys = %v, want none", uk)
	}
	if uk := FindUnknownKeys(mustParseDocForComplete(t, preV2ConfigText), ConfigSchema); len(uk) != 0 {
		t.Errorf("pre-v2 config unknown keys = %v, want none", uk)
	}

	// Completer: only commented templates for the new blocks appear;
	// no active vars:/hooks:/schedules: keys are created.
	doc := mustParseDocForComplete(t, preV2TrackingText)
	if err := CompleteTracking(doc); err != nil {
		t.Fatalf("CompleteTracking(pre-v2): %v", err)
	}
	got := encodeDocForComplete(t, doc)
	for _, want := range []string{
		"# vars:  # optional: custom variables passed to hook actions (PR > feature > global)",
		"# hooks:  # optional: per-entry actions (command or notify) per event (run after global+feature scopes)",
		"# schedules:  # optional: cron schedules owned by this entry; actions are command or notify (see SPEC section 8.7)",
	} {
		if n := strings.Count(got, want); n != 2 {
			t.Errorf("template %q count = %d, want 2 (feature+PR)\n%s", want, n, got)
		}
	}
	for _, line := range strings.Split(got, "\n") {
		trimmed := strings.TrimSpace(line)
		// Prefix-based: catches `vars: {}`, inline values, nested forms.
		// Commented template lines start with `#` and are allowed.
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.HasPrefix(trimmed, "vars:") || strings.HasPrefix(trimmed, "hooks:") || strings.HasPrefix(trimmed, "schedules:") {
			t.Errorf("completer created active key %q from a pre-v2 file\n%s", trimmed, got)
		}
	}
}
