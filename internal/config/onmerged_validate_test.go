package config

// Issue #9: on_merged validates as keep|remove at the tracking bar.

import (
	"strings"
	"testing"
)

func TestValidateOnMerged(t *testing.T) {
	cases := []struct {
		name    string
		extra   string
		wantErr bool
	}{
		{"absent is keep default", "", false},
		{"keep", "    on_merged: keep\n", false},
		{"remove", "    on_merged: remove\n", false},
		{"bad value", "    on_merged: delete\n", true},
		{"non-scalar", "    on_merged: [remove]\n", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgFile, trFile := loadPair(t, a6CleanConfig, trackingWithFeaturePR(tc.extra, ""))
			r := ValidateAll(cfgFile, trFile, false)
			errs := errorText(r)
			if tc.wantErr {
				if !r.HasErrors() || !strings.Contains(errs, "on_merged") {
					t.Fatalf("errors = %q (HasErrors=%v), want hard on_merged error (exit 2)", errs, r.HasErrors())
				}
			} else if r.HasErrors() || strings.Contains(errs, "on_merged") {
				t.Fatalf("errors = %q, want no on_merged error", errs)
			}
		})
	}
}
