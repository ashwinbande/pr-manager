package store

import (
	"strings"

	"github.com/rivo/uniseg"
)

// Feature decoration (issue #17): an optional single-emoji icon and
// an optional preset row background color per feature, stored on the
// tracking entry (`icon:` / `color:`). Both are hand-editable in
// tracking.yaml; CLI creation validates them here and `config
// validate` re-checks hand edits against the same rules. Empty ("")
// always means "unset" and is valid.

// FeatureColorNames is the starter preset background color list
// (issue #17): preset names only, no hex. The TUI maps each name to
// an adaptive (light/dark) background; see internal/tui.
var FeatureColorNames = []string{
	"red", "orange", "yellow", "green", "cyan", "blue", "magenta", "gray",
}

// FeatureIconPool is the curated single-grapheme emoji pool for
// random icon assignment on new-feature create (issue #28). Every
// entry must pass ValidIcon.
var FeatureIconPool = []string{
	"🚀", "🐢", "🦊", "🐙", "🦄", "🔥", "⭐", "🌈",
	"🍀", "🎯", "💡", "🔑", "📦", "🧪", "🎈", "🏔️",
}

// RandomFeatureIcon picks one pool icon via pick(n) -> [0,n), the
// seam that keeps the pick deterministic in tests.
func RandomFeatureIcon(pick func(int) int) string {
	return FeatureIconPool[pick(len(FeatureIconPool))]
}

// RandomFeatureColor picks one preset color not in excluded via
// pick(n) -> [0,n) over the filtered pool. The filtered pool is
// never empty for issue #28's use (8 presets, at most 2 excluded);
// an empty pool (all excluded) returns "" so the caller can leave
// the color unset instead of indexing an empty slice.
func RandomFeatureColor(excluded map[string]bool, pick func(int) int) string {
	pool := make([]string, 0, len(FeatureColorNames))
	for _, name := range FeatureColorNames {
		if !excluded[name] {
			pool = append(pool, name)
		}
	}
	if len(pool) == 0 {
		return ""
	}
	return pool[pick(len(pool))]
}

// TopTwoFeatureColors returns the distinct colors set on the first
// two non-archived features in tracking order (issue #28): a
// feature with no color excludes nothing; two features sharing a
// color exclude only that color. Archived features never count.
func TopTwoFeatureColors(features []TrackingFeature) map[string]bool {
	excluded := map[string]bool{}
	seen := 0
	for _, f := range features {
		if f.Archived || seen >= 2 {
			continue
		}
		seen++
		if f.Color != "" {
			excluded[f.Color] = true
		}
	}
	return excluded
}

// ValidColor reports whether name is a legal feature color value
// ("" is legal and means the default row background).
func ValidColor(name string) bool {
	if name == "" {
		return true
	}
	for _, n := range FeatureColorNames {
		if name == n {
			return true
		}
	}
	return false
}

// ValidIcon reports whether icon is a legal feature icon: unset ("")
// or exactly one grapheme cluster containing an emoji rune (covers
// ZWJ sequences, skin-tone modifiers, flags, keycaps and
// variation-selector forms).
func ValidIcon(icon string) bool {
	s := strings.TrimSpace(icon)
	if s == "" {
		return icon == ""
	}
	g := uniseg.NewGraphemes(s)
	var cluster []rune
	count := 0
	for g.Next() {
		count++
		if count > 1 {
			return false
		}
		cluster = g.Runes()
	}
	if count != 1 {
		return false
	}
	// A lone skin-tone modifier or single regional indicator is not
	// a standalone emoji; a regional-indicator PAIR (flag) is.
	regional := 0
	for _, r := range cluster {
		if r >= 0x1F1E6 && r <= 0x1F1FF {
			regional++
			continue
		}
		if isEmojiRune(r) {
			return true
		}
	}
	if regional == 2 {
		return true
	}
	// Text-presentation bases become emoji only with their trigger:
	// #, *, 0-9 need the combining enclosing keycap (U+20E3, VS16
	// optional); ©/® need the variation selector (U+FE0F). The
	// wrong trigger alone (digit+VS16, ©+keycap) stays text.
	hasVS16, hasKeycap := false, false
	for _, r := range cluster {
		if r == 0xFE0F {
			hasVS16 = true
		}
		if r == 0x20E3 {
			hasKeycap = true
		}
	}
	if hasKeycap {
		for _, b := range cluster {
			if b == '#' || b == '*' || (b >= '0' && b <= '9') {
				return true
			}
		}
	}
	if hasVS16 {
		for _, b := range cluster {
			if b == 0x00A9 || b == 0x00AE {
				return true
			}
		}
	}
	return false
}

// isEmojiRune reports whether r is in an emoji-bearing block. The
// ranges are deliberately broad (pictographs, misc symbols/dingbats,
// misc technical, arrows with emoji presentation, enclosed marks):
// the grapheme count is the strict half of the check, this only
// excludes plain text like letters, digits and punctuation.
func isEmojiRune(r rune) bool {
	switch {
	case r >= 0x1F3FB && r <= 0x1F3FF: // skin-tone modifiers: valid only inside a cluster with a base (handled by the base rune)
		return false
	case r >= 0x1F000 && r <= 0x1FAFF: // pictographs, emoticons, transport, flags
		return true
	case r >= 0x2600 && r <= 0x27BF: // misc symbols + dingbats
		return true
	case r >= 0x2300 && r <= 0x23FF: // misc technical (⌚ ⏰ ⌛ ...)
		return true
	case r >= 0x2194 && r <= 0x2199, r == 0x21A9, r == 0x21AA:
		return true
	case r >= 0x25AA && r <= 0x25AB, r == 0x25B6, r == 0x25C0:
		return true
	case r >= 0x25FB && r <= 0x25FE:
		return true
	case r >= 0x2B05 && r <= 0x2B07, r == 0x2B1B, r == 0x2B1C, r == 0x2B50, r == 0x2B55:
		return true
	case r == 0x203C, r == 0x2049, r == 0x2122, r == 0x2139,
		r == 0x3030, r == 0x303D, r == 0x3297, r == 0x3299:
		return true
	}
	return false
}
