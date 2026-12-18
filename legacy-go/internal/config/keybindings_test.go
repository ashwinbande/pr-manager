package config

import (
	"strings"
	"testing"
)

func TestNormalizeKeybindingValid(t *testing.T) {
	cases := map[string]string{
		"G":      "G", // single chars are case-sensitive, never folded
		"g":      "g",
		"S":      "S",
		"5":      "5",
		"?":      "?",
		"[":      "[",
		"F5":     "f5", // named forms are lowercased
		"f5":     "f5",
		"F12":    "f12",
		"ctrl+X": "ctrl+x",
		"ctrl+x": "ctrl+x",
		"Ctrl+C": "ctrl+c",
		" ":      "space", // BubbleTea spelling for the space key
	}
	for in, want := range cases {
		got, err := NormalizeKeybinding(in)
		if err != nil {
			t.Errorf("NormalizeKeybinding(%q) err = %v, want %q", in, err, want)
			continue
		}
		if got != want {
			t.Errorf("NormalizeKeybinding(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNormalizeKeybindingInvalid(t *testing.T) {
	for _, in := range []string{
		"",
		"ab",
		"F13",
		"f0",
		"f01", // non-canonical spelling
		"ctrl+1",
		"ctrl+",
		"ctrl+xy",
		"ctrl+alt+x",
		"enter", // named keys other than f-keys/ctrl+letter are not valid custom keys
		"escape",
		"é",  // not ASCII
		"\t", // not printable
		"🙂",  // not a single ASCII char
	} {
		if got, err := NormalizeKeybinding(in); err == nil {
			t.Errorf("NormalizeKeybinding(%q) = %q, want an error", in, got)
		}
	}
}

func TestNormalizedKeybindingsReservedAndCollisions(t *testing.T) {
	reserved := []string{
		"j", "k", "h", "l", "q", "?", "o", "v", "d", "r", "a", "c", "m",
		"S", "T", "z", "n", "p", "f", "x", "A", "[", "]", "D", "L", ".", "N",
		"up", "down", "left", "right", "enter", "space", "esc",
		"ctrl+s", "ctrl+c", "CTRL+S", "Ctrl+C", " ",
	}
	for _, key := range reserved {
		if _, err := NormalizedKeybindings(map[string]string{key: "echo hi"}); err == nil {
			t.Errorf("NormalizedKeybindings{%q}: accepted a reserved key", key)
		}
	}

	// Lowercase s/t are free keys (only the capitals S/T are built-ins);
	// a/d/l are built-ins in both cases (approve/diff/expand), covered above.
	for _, key := range []string{"s", "t", "g", "G", "F5", "ctrl+x"} {
		out, err := NormalizedKeybindings(map[string]string{key: "echo hi"})
		if err != nil {
			t.Errorf("NormalizedKeybindings{%q}: err = %v, want accepted", key, err)
			continue
		}
		if _, ok := out[key]; !ok && key != "F5" {
			t.Errorf("NormalizedKeybindings{%q} = %v, want the key preserved", key, out)
		}
	}

	// Post-normalisation collisions.
	if _, err := NormalizedKeybindings(map[string]string{"F5": "echo a", "f5": "echo b"}); err == nil || !strings.Contains(err.Error(), "collides") {
		t.Errorf("F5/f5 collision: err = %v, want a collision error", err)
	}
	if _, err := NormalizedKeybindings(map[string]string{"ctrl+X": "echo a", "ctrl+x": "echo b"}); err == nil || !strings.Contains(err.Error(), "collides") {
		t.Errorf("ctrl+X/ctrl+x collision: err = %v, want a collision error", err)
	}

	// G and g are distinct bindings (no case-folding of single chars).
	out, err := NormalizedKeybindings(map[string]string{"G": "echo upper", "g": "echo lower"})
	if err != nil {
		t.Fatalf("G/g bindings: %v", err)
	}
	if out["G"] != "echo upper" || out["g"] != "echo lower" {
		t.Errorf("G/g bindings = %v", out)
	}
}
