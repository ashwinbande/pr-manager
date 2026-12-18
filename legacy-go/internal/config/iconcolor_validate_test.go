package config

// Issue #17: icon/color in tracking.yaml validate at the tracking bar.

import (
	"strings"
	"testing"
)

func TestValidateIconColor(t *testing.T) {
	cases := []struct {
		name    string
		extra   string
		wantErr bool
		key     string
	}{
		{"absent", "", false, "icon"},
		{"good icon", "    icon: 🚀\n", false, "icon"},
		{"good color", "    color: blue\n", false, "color"},
		{"bad icon letters", "    icon: ab\n", true, "icon"},
		{"bad color hex", "    color: \"#ff0000\"\n", true, "color"},
		{"bad color name", "    color: pink\n", true, "color"},
		{"non-scalar color", "    color: [red]\n", true, "color"},
		{"non-scalar icon", "    icon: [🚀]\n", true, "icon"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgFile, trFile := loadPair(t, a6CleanConfig, trackingWithFeaturePR(tc.extra, ""))
			r := ValidateAll(cfgFile, trFile, false)
			errs := errorText(r)
			if tc.wantErr {
				if !r.HasErrors() || !strings.Contains(errs, tc.key) {
					t.Fatalf("errors = %q (HasErrors=%v), want hard %s error (exit 2)", errs, r.HasErrors(), tc.key)
				}
			} else if r.HasErrors() {
				t.Fatalf("errors = %q, want clean validate", errs)
			}
		})
	}
}
