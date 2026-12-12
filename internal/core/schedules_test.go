package core

import "testing"

// LOW-3: prURLMatches compares canonically, so a hand-edited
// non-canonical stored URL (leading-zero number, uppercase scheme)
// matches the canonical resolved URL where exact string equality
// would miss. Exact matches and unparseable-equal strings still hit.
func TestPRURLMatchesCanonical(t *testing.T) {
	cases := []struct {
		stored, url string
		want        bool
	}{
		{"https://github.com/delightiq/diq-backend/pull/7002", "https://github.com/delightiq/diq-backend/pull/7002", true},
		{"https://github.com/delightiq/diq-backend/pull/07002", "https://github.com/delightiq/diq-backend/pull/7002", true},
		{"HTTPS://github.com/delightiq/diq-backend/pull/7002", "https://github.com/delightiq/diq-backend/pull/7002", true},
		{"https://github.com/delightiq/diq-backend/pull/7002", "https://github.com/delightiq/diq-backend/pull/7003", false},
		{"https://github.com/delightiq/diq-backend/pull/7002", "https://github.com/delightiq/other/pull/7002", false},
		{"not-a-url", "not-a-url", true}, // exact fallback
		{"not-a-url", "also-not-a-url", false},
	}
	for _, tc := range cases {
		if got := prURLMatches(tc.stored, tc.url); got != tc.want {
			t.Errorf("prURLMatches(%q, %q) = %v, want %v", tc.stored, tc.url, got, tc.want)
		}
		// Symmetric: argument order must not matter.
		if got := prURLMatches(tc.url, tc.stored); got != tc.want {
			t.Errorf("prURLMatches(%q, %q) = %v, want %v (swapped)", tc.url, tc.stored, got, tc.want)
		}
	}
}
