package store

// Issue #17: icon/color validation and omitempty round-trip.

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestValidIcon(t *testing.T) {
	cases := []struct {
		icon string
		want bool
	}{
		{"", true},
		{"🚀", true},
		{"👍🏽", true},            // skin-tone modifier, one grapheme
		{"❤️", true},            // heart + variation selector
		{"👨‍💻", true},           // ZWJ sequence
		{"🇬🇧", true},            // flag (regional indicator pair)
		{"1️⃣", true},           // keycap
		{"☀️", true},            // misc symbol + VS16
		{"a", false},            // letter
		{"1", false},            // bare digit is not an emoji
		{"ab", false},           // two graphemes
		{"🚀x", false},           // emoji + letter
		{"🚀🚀", false},           // two emojis
		{" ", false},            // whitespace only
		{"*", false},            // bare asterisk
		{"★", true},             // dingbat block counts as emoji-bearing
		{"🏽", false},            // lone skin-tone modifier
		{"🇬", false},            // lone regional indicator (unpaired)
		{"©️", true},            // © + VS16
		{"®️", true},            // ® + VS16
		{"©", false},            // bare © is text presentation
		{"1\uFE0F", false},      // digit + VS16 but no keycap: text
		{"\u00A9\u20E3", false}, // © + keycap (wrong trigger): text
		{"#\uFE0F\u20E3", true}, // keycap form with VS16
	}
	for _, tc := range cases {
		if got := ValidIcon(tc.icon); got != tc.want {
			t.Errorf("ValidIcon(%q) = %v, want %v", tc.icon, got, tc.want)
		}
	}
}

func TestValidColor(t *testing.T) {
	for _, name := range FeatureColorNames {
		if !ValidColor(name) {
			t.Errorf("ValidColor(%q) = false, want true (in preset list)", name)
		}
	}
	if !ValidColor("") {
		t.Errorf("ValidColor(\"\") = false, want true (unset)")
	}
	for _, bad := range []string{"Red", "RED", "pink", "#ff0000", "31", " red", "red "} {
		if ValidColor(bad) {
			t.Errorf("ValidColor(%q) = true, want false", bad)
		}
	}
}

func TestDecorationTolerantDecode(t *testing.T) {
	// Non-scalar icon/color: skipped units treated as unset, siblings decode.
	text := "tracking_version: 1\nfeatures:\n  - name: F\n    icon: [🚀]\n    color: [red]\n    prs: []\n"
	tr, skipped := decodeTolerantForTest(t, text)
	if len(tr.Features) != 1 || tr.Features[0].Icon != "" || tr.Features[0].Color != "" {
		t.Fatalf("non-scalar decoration decoded = %+v, want unset", tr.Features)
	}
	for _, block := range []string{"icon", "color"} {
		findSkip(t, skipped, block, "")
	}
	// Scalar icon is trimmed (a quoted hand edit with spaces renders clean).
	text = "tracking_version: 1\nfeatures:\n  - name: F\n    icon: \" 🚀 \"\n    color: blue\n    prs: []\n"
	tr, _ = decodeTolerantForTest(t, text)
	if tr.Features[0].Icon != "🚀" || tr.Features[0].Color != "blue" {
		t.Fatalf("trimmed decode = %+v, want 🚀/blue", tr.Features[0])
	}
}

func TestDecorationOmitEmptyRoundTrip(t *testing.T) {
	// Unset stays omitted.
	out, err := yaml.Marshal(TrackingFeature{Name: "F"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(out), "icon:") || strings.Contains(string(out), "color:") {
		t.Fatalf("unset icon/color should be omitted:\n%s", out)
	}
	// Set values round-trip.
	out, err = yaml.Marshal(TrackingFeature{Name: "F", Icon: "🚀", Color: "red"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back TrackingFeature
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.Icon != "🚀" || back.Color != "red" {
		t.Fatalf("round-trip = %+v, want icon 🚀 color red", back)
	}
	// A pre-#17 tracking.yaml without the fields decodes unchanged.
	legacy := "tracking_version: 1\nfeatures:\n  - name: F\n    prs: []\n"
	var tr Tracking
	if err := yaml.Unmarshal([]byte(legacy), &tr); err != nil {
		t.Fatalf("decode legacy: %v", err)
	}
	if len(tr.Features) != 1 || tr.Features[0].Icon != "" || tr.Features[0].Color != "" {
		t.Fatalf("legacy decode = %+v, want one feature, no decoration", tr)
	}
}
