// Command plistdiff prints the launchd plist that Go's daemon.Manager would
// write for the given inputs (Manager.ResolvedEnvironment + GeneratePlist).
// The Go side of the plist byte-comparison test in
// rust/crates/prm-daemon/tests.
//
// Usage: plistdiff <homeDir> <configDir> <binary> <capturedPATH> [KEY=VALUE ...]
//
// The KEY=VALUE pairs are the config environment block. A PATH entry is the
// override. Writes the plist to stdout. Never touches launchctl or the real home.
package main

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"pr-manager/internal/daemon"
)

func main() {
	if len(os.Args) < 5 {
		fail(errors.New("usage: plistdiff <homeDir> <configDir> <binary> <capturedPATH> [KEY=VALUE ...]"))
	}
	home, configDir, binary, captured := os.Args[1], os.Args[2], os.Args[3], os.Args[4]
	env := map[string]string{}
	for _, kv := range os.Args[5:] {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			fail(fmt.Errorf("bad environment entry %q", kv))
		}
		env[k] = v
	}
	m := &daemon.Manager{
		ConfigDir:    configDir,
		HomeDir:      home,
		BinaryPath:   binary,
		CapturedPATH: captured,
		Environment:  env,
	}
	data, err := daemon.GeneratePlist(daemon.PlistParams{
		BinaryPath:       binary,
		ConfigDir:        configDir,
		IncludeConfigDir: !daemon.IsDefaultConfigDir(configDir, home),
		Environment:      m.ResolvedEnvironment(),
	})
	if err != nil {
		fail(err)
	}
	os.Stdout.Write(data)
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "plistdiff:", err)
	os.Exit(2)
}
