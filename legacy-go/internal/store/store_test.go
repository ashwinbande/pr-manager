package store

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestPaths(t *testing.T) {
	s := &Store{Dir: "/tmp/some-config-dir"}
	cases := map[string]string{
		s.ConfigPath():   "/tmp/some-config-dir/config.yaml",
		s.TrackingPath(): "/tmp/some-config-dir/tracking.yaml",
		s.StatePath():    "/tmp/some-config-dir/state.yaml",
		s.UIPath():       "/tmp/some-config-dir/ui.yaml",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("path = %q, want %q", got, want)
		}
	}
}

func TestResolveDirPrecedence(t *testing.T) {
	t.Setenv("PR_MANAGER_CONFIG_DIR", "/from/env")

	got, err := ResolveDir("/explicit")
	if err != nil || got != "/explicit" {
		t.Errorf("explicit: got %q err %v, want /explicit", got, err)
	}

	got, err = ResolveDir("")
	if err != nil || got != "/from/env" {
		t.Errorf("env: got %q err %v, want /from/env", got, err)
	}

	t.Setenv("PR_MANAGER_CONFIG_DIR", "")
	got, err = DefaultDir()
	if err != nil {
		t.Fatalf("DefaultDir: %v", err)
	}
	// SPEC section 4: ~/.config/pr-manager (not macOS ~/Library/Application Support).
	if !strings.HasSuffix(got, filepath.Join(".config", "pr-manager")) {
		t.Errorf("DefaultDir = %q, want it to end in .config/pr-manager", got)
	}
	got, err = ResolveDir("")
	if err != nil || !strings.HasSuffix(got, filepath.Join(".config", "pr-manager")) {
		t.Errorf("ResolveDir with no override = %q err %v, want the default dir", got, err)
	}
}

func TestExpandHome(t *testing.T) {
	home, err := DefaultDir()
	if err != nil {
		t.Fatal(err)
	}
	home = filepath.Dir(filepath.Dir(home)) // strip .config/pr-manager

	got, err := ExpandHome("~/x/y")
	if err != nil || got != filepath.Join(home, "x", "y") {
		t.Errorf("ExpandHome(~/x/y) = %q err %v, want under %s", got, err, home)
	}
	got, err = ExpandHome("/absolute/path")
	if err != nil || got != "/absolute/path" {
		t.Errorf("ExpandHome(/absolute/path) = %q err %v", got, err)
	}
	got, err = ExpandHome("relative/path")
	if err != nil || got != "relative/path" {
		t.Errorf("ExpandHome(relative/path) = %q err %v", got, err)
	}
}

func TestNewUsesEnv(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PR_MANAGER_CONFIG_DIR", dir)
	s, err := New("")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if s.Dir != dir {
		t.Errorf("New(\"\").Dir = %q, want env dir %q", s.Dir, dir)
	}
	if s.LockTimeout != 0 {
		t.Errorf("LockTimeout = %v, want 0 (meaning DefaultLockTimeout=%v)", s.LockTimeout, DefaultLockTimeout)
	}
	if DefaultLockTimeout.String() != "30s" {
		t.Errorf("DefaultLockTimeout = %v, want 30s per SPEC section 4", DefaultLockTimeout)
	}
}
