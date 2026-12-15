package config

import (
	"fmt"
	"strconv"
	"strings"
)

// Keybinding validation and normalisation (SPEC section 9.4).

// ReservedKeybindings are the built-in keys (SPEC section 9.2 plus arrows,
// enter, space, esc, ctrl+s and ctrl+c) that cannot be rebound in v1.
// Single printable characters are case-sensitive here: "S" is reserved,
// "s" is not.
var ReservedKeybindings = map[string]bool{
	// Built-ins from section 9.2.
	"j": true, "k": true, "h": true, "l": true, "q": true, "?": true, "/": true,
	"o": true, "v": true, "d": true, "r": true, "a": true, "c": true,
	"m": true, "S": true, "T": true, "z": true, "n": true, "p": true,
	"f": true, "x": true, "A": true, "[": true, "]": true, "D": true,
	"L": true, ".": true, "J": true, "K": true, "u": true, "N": true,
	// Named navigation / special keys.
	"up": true, "down": true, "left": true, "right": true,
	"enter": true, "space": true, "esc": true,
	// Composer submit and quit.
	"ctrl+s": true, "ctrl+c": true,
}

// IsReservedKeybinding reports whether a normalised key is reserved.
func IsReservedKeybinding(normalised string) bool {
	return ReservedKeybindings[normalised]
}

// NormalizeKeybinding validates a config keybinding key string and returns
// its normalised form. Named forms (f1-f12, ctrl+<letter>) are lowercased
// ("F5" -> "f5", "ctrl+X" -> "ctrl+x"); a single printable ASCII character
// is returned unchanged (case-sensitive). Anything else is an error.
func NormalizeKeybinding(key string) (string, error) {
	runes := []rune(key)
	if len(runes) == 1 {
		r := runes[0]
		if r < 0x20 || r > 0x7e {
			return "", fmt.Errorf("invalid keybinding %q: a single-character key must be printable ASCII", key)
		}
		if key == " " {
			// BubbleTea reports the space key as "space", never " "; a
			// literal space key could never match at runtime. Normalise
			// it to the BubbleTea spelling, which validation then
			// rejects as reserved.
			return "space", nil
		}
		return key, nil
	}

	lower := strings.ToLower(key)

	if strings.HasPrefix(lower, "ctrl+") {
		rest := lower[len("ctrl+"):]
		if len(rest) == 1 && rest[0] >= 'a' && rest[0] <= 'z' {
			return lower, nil
		}
		return "", fmt.Errorf("invalid keybinding %q: ctrl combinations must have the form ctrl+<letter>", key)
	}

	if strings.HasPrefix(lower, "f") {
		numText := lower[1:]
		if n, err := strconv.Atoi(numText); err == nil && n >= 1 && n <= 12 && strconv.Itoa(n) == numText {
			return lower, nil
		}
	}

	return "", fmt.Errorf("invalid keybinding %q: use a single printable ASCII character, f1-f12, or ctrl+<letter>", key)
}

// NormalizedKeybindings validates and normalises a whole keybindings map
// (as decoded from config.yaml). It returns a new map keyed by normalised
// keys; the input is not modified. Reserved keys and post-normalisation
// collisions (e.g. "F5" and "f5") are errors.
func NormalizedKeybindings(bindings map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(bindings))
	originals := make(map[string]string, len(bindings))
	for original, command := range bindings {
		normalised, err := NormalizeKeybinding(original)
		if err != nil {
			return nil, err
		}
		if IsReservedKeybinding(normalised) {
			return nil, fmt.Errorf("keybinding %q is reserved: built-in keys cannot be rebound", original)
		}
		if prev, exists := originals[normalised]; exists {
			return nil, fmt.Errorf("keybinding %q collides with %q after normalisation (both normalise to %q)", original, prev, normalised)
		}
		originals[normalised] = original
		out[normalised] = command
	}
	return out, nil
}
