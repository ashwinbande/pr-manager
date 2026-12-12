package core

import (
	"os"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"pr-manager/internal/store"
)

func mappingKeys(n *yaml.Node) []string {
	var out []string
	for i := 0; i+1 < len(n.Content); i += 2 {
		out = append(out, n.Content[i].Value)
	}
	return out
}

func activeFieldKeys(fields []store.TrackingField) []string {
	var out []string
	for _, f := range fields {
		if f.Mode == store.FieldActive {
			out = append(out, f.Key)
		}
	}
	return out
}

// Constructors emit every Active registry field for their level, in
// spec order. A future Active field without a caller value or Default
// fails here instead of vanishing from new entries.
func TestConstructorsEmitEveryActiveField(t *testing.T) {
	feat := newFeatureNode("X")
	if got, want := mappingKeys(feat), activeFieldKeys(store.TrackingFeatureFields); !equalStrings(got, want) {
		t.Errorf("feature keys = %v want %v", got, want)
	}
	pr := newPRNode("https://github.com/a/b/pull/1", 1)
	if got, want := mappingKeys(pr), activeFieldKeys(store.TrackingPRFields); !equalStrings(got, want) {
		t.Errorf("pr keys = %v want %v", got, want)
	}
	// A1 dynamic fields are Commented: constructors never emit them;
	// the completer adds their template lines on save.
	for _, k := range []string{"vars", "hooks", "schedules"} {
		for _, keys := range [][]string{mappingKeys(feat), mappingKeys(pr)} {
			for _, got := range keys {
				if got == k {
					t.Errorf("constructor emitted commented dynamic field %q in %v", k, keys)
				}
			}
		}
	}
}

// Set then unset a manual flag through real ops: active line appears,
// then returns commented, never duplicated.
func TestMarkUnsetLifecycleLeavesCommentedKey(t *testing.T) {
	svc, st, _ := newTestService(t, baseTime)
	mustCreate(t, svc, "Alpha")
	mustAdd(t, svc, "Alpha", backend7002)

	if _, err := svc.MarkSelfReviewed(PRRef{Raw: "delightiq/diq-backend#7002"}, false); err != nil {
		t.Fatalf("mark: %v", err)
	}
	data, err := os.ReadFile(st.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking: %v", err)
	}
	if n := strings.Count(string(data), "self_reviewed_at:"); n != 1 || strings.Contains(string(data), "# self_reviewed_at:") {
		t.Fatalf("after mark want one active line\n%s", data)
	}

	if _, err := svc.MarkSelfReviewed(PRRef{Raw: "delightiq/diq-backend#7002"}, true); err != nil {
		t.Fatalf("unset: %v", err)
	}
	data, err = os.ReadFile(st.TrackingPath())
	if err != nil {
		t.Fatalf("read tracking: %v", err)
	}
	if n := strings.Count(string(data), "self_reviewed_at:"); n != 1 || !strings.Contains(string(data), "# self_reviewed_at:") {
		t.Fatalf("after unset want one commented line\n%s", data)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	sa, sb := append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(sa)
	sort.Strings(sb)
	for i := range sa {
		if sa[i] != sb[i] {
			return false
		}
	}
	return true
}
