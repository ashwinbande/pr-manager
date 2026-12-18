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

// Issue #28: every pool icon must be a legal icon, and the
// injected-pick seams must be exhaustive/deterministic.
func TestFeatureIconPoolAndRandomPicks(t *testing.T) {
	if len(FeatureIconPool) == 0 {
		t.Fatal("FeatureIconPool is empty")
	}
	for _, icon := range FeatureIconPool {
		if !ValidIcon(icon) {
			t.Errorf("pool icon %q does not pass ValidIcon", icon)
		}
	}
	for i, want := range FeatureIconPool {
		got := RandomFeatureIcon(func(n int) int {
			if n != len(FeatureIconPool) {
				t.Fatalf("RandomFeatureIcon pick n = %d, want %d", n, len(FeatureIconPool))
			}
			return i
		})
		if got != want {
			t.Errorf("RandomFeatureIcon(pick=%d) = %q, want %q", i, got, want)
		}
	}
	// Exhaustive over every pick index: excluded colors never come
	// back, and every non-excluded preset is reachable.
	excluded := map[string]bool{"red": true, "blue": true}
	poolN := 0
	RandomFeatureColor(excluded, func(n int) int { poolN = n; return 0 })
	if poolN != len(FeatureColorNames)-2 {
		t.Fatalf("filtered color pool size = %d, want %d", poolN, len(FeatureColorNames)-2)
	}
	reachable := map[string]bool{}
	for i := 0; i < poolN; i++ {
		idx := i
		got := RandomFeatureColor(excluded, func(n int) int { return idx })
		if got == "" {
			t.Fatalf("RandomFeatureColor(pick=%d) = \"\" with %d colors available", i, poolN)
		}
		if excluded[got] {
			t.Errorf("RandomFeatureColor picked excluded %q", got)
		}
		reachable[got] = true
	}
	for _, name := range FeatureColorNames {
		if !excluded[name] && !reachable[name] {
			t.Errorf("color %q never picked, want reachable", name)
		}
	}
	// All colors excluded: no pick, no panic.
	if got := RandomFeatureColor(map[string]bool{
		"red": true, "orange": true, "yellow": true, "green": true,
		"cyan": true, "blue": true, "magenta": true, "gray": true,
	}, func(n int) int { return 0 }); got != "" {
		t.Errorf("RandomFeatureColor(all excluded) = %q, want \"\"", got)
	}
}

func TestTopTwoFeatureColors(t *testing.T) {
	cases := []struct {
		name     string
		features []TrackingFeature
		want     map[string]bool
	}{
		{"none", nil, map[string]bool{}},
		{"first two distinct", []TrackingFeature{{Color: "red"}, {Color: "blue"}, {Color: "green"}}, map[string]bool{"red": true, "blue": true}},
		{"same color twice excludes one", []TrackingFeature{{Color: "red"}, {Color: "red"}}, map[string]bool{"red": true}},
		{"unset first excludes nothing, third not counted", []TrackingFeature{{}, {Color: "blue"}, {Color: "green"}}, map[string]bool{"blue": true}},
		{"archived skipped", []TrackingFeature{{Color: "red", Archived: true}, {Color: "green"}, {Color: "cyan"}, {Color: "blue"}}, map[string]bool{"green": true, "cyan": true}},
	}
	for _, tc := range cases {
		got := TopTwoFeatureColors(tc.features)
		if len(got) != len(tc.want) {
			t.Errorf("%s: TopTwoFeatureColors = %v, want %v", tc.name, got, tc.want)
			continue
		}
		for k := range tc.want {
			if !got[k] {
				t.Errorf("%s: TopTwoFeatureColors = %v, want %v", tc.name, got, tc.want)
			}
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
