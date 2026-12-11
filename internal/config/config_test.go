package config

import (
	"errors"
	"os"
	"testing"

	"pr-manager/internal/store"
)

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.New(t.TempDir())
	if err != nil {
		t.Fatalf("store.New: %v", err)
	}
	return s
}

// Byte-stability pin (Task 2): the stock config must survive
// init -> load -> save -> load unchanged, comments included. This is the
// property rendered non-trivial by yaml.v3's handling of blank lines and
// comments in trailing empty blocks (see StockConfigText).
func TestStockConfigRoundTripsByteForByte(t *testing.T) {
	s := newTestStore(t)
	res, err := Init(s, false)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if res.Path != s.ConfigPath() || res.Overwritten {
		t.Fatalf("Init result = %+v, want fresh path %s", res, s.ConfigPath())
	}
	original, err := os.ReadFile(s.ConfigPath())
	if err != nil {
		t.Fatalf("read stock config: %v", err)
	}
	if string(original) != StockConfigText {
		t.Fatal("written stock config differs from StockConfigText")
	}

	for cycle := 1; cycle <= 2; cycle++ {
		loaded, err := s.LoadConfig()
		if err != nil {
			t.Fatalf("cycle %d load: %v", cycle, err)
		}
		if err := s.SaveConfig(loaded); err != nil {
			t.Fatalf("cycle %d save: %v", cycle, err)
		}
		got, err := os.ReadFile(s.ConfigPath())
		if err != nil {
			t.Fatalf("cycle %d read: %v", cycle, err)
		}
		if string(got) != string(original) {
			t.Fatalf("cycle %d: stock config not byte-stable\n--- got ---\n%s\n--- want ---\n%s", cycle, got, original)
		}
	}

	// And it validates clean, even under --strict.
	loaded, err := s.LoadConfig()
	if err != nil {
		t.Fatalf("load for validate: %v", err)
	}
	result := Validate(loaded, true)
	if result.HasErrors() || len(result.Warnings) > 0 {
		t.Fatalf("stock config should validate clean under --strict, got %+v", result)
	}
}

func TestInitRefusesToOverwriteWithoutForce(t *testing.T) {
	s := newTestStore(t)
	if _, err := Init(s, false); err != nil {
		t.Fatalf("first Init: %v", err)
	}
	before, err := os.ReadFile(s.ConfigPath())
	if err != nil {
		t.Fatalf("read: %v", err)
	}

	if _, err := Init(s, false); !errors.Is(err, ErrConfigExists) {
		t.Fatalf("second Init err = %v, want ErrConfigExists", err)
	}
	after, err := os.ReadFile(s.ConfigPath())
	if err != nil {
		t.Fatalf("read after refused init: %v", err)
	}
	if string(after) != string(before) {
		t.Fatal("refused Init modified the existing config")
	}

	// With force it overwrites (same stock content) and reports it.
	res, err := Init(s, true)
	if err != nil {
		t.Fatalf("Init --force: %v", err)
	}
	if !res.Overwritten {
		t.Errorf("forced Init Overwritten = false, want true")
	}

	// No lockfiles are left behind by any of this.
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	for _, e := range entries {
		if len(e.Name()) > 5 && e.Name()[len(e.Name())-5:] == ".lock" {
			t.Errorf("leftover lockfile %q", e.Name())
		}
	}
}
