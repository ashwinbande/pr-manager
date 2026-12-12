package daemoncmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// Lean argv forms (issue #1): bare / `daemon run` / --config-dir in
// both spellings / no-op globals accepted; everything else is a
// typed usage error. The main binary's `daemon run` forms reduce
// to the same ParseArgs shape via splitGlobalFlags + this parser's
// positional rules.
func TestParseArgsForms(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		wantDir string
		help    bool
		version bool
		wantErr bool
	}{
		{name: "bare", args: nil},
		{name: "daemon run", args: []string{"daemon", "run"}},
		{name: "config-dir space before", args: []string{"--config-dir", "/cfg", "daemon", "run"}, wantDir: "/cfg"},
		{name: "config-dir space after", args: []string{"daemon", "run", "--config-dir", "/cfg"}, wantDir: "/cfg"},
		{name: "config-dir equals", args: []string{"daemon", "run", "--config-dir=/cfg"}, wantDir: "/cfg"},
		{name: "config-dir equals bare", args: []string{"--config-dir=/cfg"}, wantDir: "/cfg"},
		{name: "json no-op", args: []string{"--json", "daemon", "run"}},
		{name: "yes no-op", args: []string{"--yes", "daemon", "run"}},
		{name: "override-stack no-op", args: []string{"daemon", "run", "--override-stack"}},
		{name: "help flag", args: []string{"--help"}, help: true},
		{name: "help flag after run", args: []string{"daemon", "run", "--help"}, help: true},
		{name: "help positional", args: []string{"help"}, help: true},
		{name: "version flag", args: []string{"--version"}, version: true},
		{name: "version positional", args: []string{"version"}, version: true},
		{name: "unexpected positional", args: []string{"frobnicate"}, wantErr: true},
		{name: "daemon alone", args: []string{"daemon"}, wantErr: true},
		{name: "run alone", args: []string{"run"}, wantErr: true},
		{name: "daemon install not lean form", args: []string{"daemon", "install"}, wantErr: true},
		{name: "unknown flag", args: []string{"--nope"}, wantErr: true},
		{name: "config-dir missing value", args: []string{"daemon", "run", "--config-dir"}, wantErr: true},
		{name: "config-dir empty equals", args: []string{"--config-dir="}, wantErr: true},
		{name: "version with run", args: []string{"--version", "daemon", "run"}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := ParseArgs(tc.args)
			if tc.wantErr {
				if !errors.Is(err, ErrUsage) {
					t.Fatalf("ParseArgs(%v) err=%v, want ErrUsage", tc.args, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseArgs(%v): %v", tc.args, err)
			}
			if p.ConfigDir != tc.wantDir || p.Help != tc.help || p.Version != tc.version {
				t.Errorf("ParseArgs(%v) = %+v, want dir=%q help=%v version=%v", tc.args, p, tc.wantDir, tc.help, tc.version)
			}
		})
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// The shared entrypoint refuses a second instance before any poll:
// seeded pidfile holding this (live) test process's PID.
func TestRunDaemonForegroundAlreadyRunning(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "config.yaml"), "config_version: 1\npoll_interval_seconds: 90\n")
	writeFile(t, filepath.Join(dir, "daemon.pid"), strconv.Itoa(os.Getpid())+"\n")

	parsed, err := ParseArgs([]string{"daemon", "run", "--config-dir=" + dir})
	if err != nil {
		t.Fatalf("ParseArgs: %v", err)
	}
	err = RunDaemonForeground(context.Background(), Options{ConfigDir: parsed.ConfigDir})
	if !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("RunDaemonForeground err=%v, want ErrAlreadyRunning", err)
	}
}

// Invalid config at startup is the other typed refusal.
func TestRunDaemonForegroundInvalidConfig(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "config.yaml"), "config_version: [unclosed\n")
	err := RunDaemonForeground(context.Background(), Options{ConfigDir: dir})
	if !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("RunDaemonForeground err=%v, want ErrInvalidConfig", err)
	}
}

func TestVersionString(t *testing.T) {
	if got := VersionString("1.2.3"); got != "1.2.3" {
		t.Errorf("VersionString(ldflag) = %q, want ldflag value", got)
	}
	// Unset: VCS revision when built from a checkout, else "dev".
	// Either is well-formed; assert no panic and a sane shape.
	got := VersionString("dev")
	if got != "dev" && got[:4] != "dev(" {
		t.Errorf("VersionString(dev) = %q, want dev or dev (<rev>)", got)
	}
	if got := VersionString(""); got == "" {
		t.Error("VersionString(empty) = empty")
	}
}
