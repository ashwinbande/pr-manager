package main

import (
	"fmt"
	"io"
	"os"
)

// version is the prtui build version. It can be overridden at build time:
//
//	go build -ldflags "-X main.version=1.2.3"
var version = "dev"

const usage = `prtui - Personal PR Tracker TUI/CLI

Usage:
  prtui <command> [options]
  prtui --help
  prtui --version

Commands:
  help        Show this help
  version     Show the prtui version

With no command, prtui will eventually launch the TUI; in this build it shows this help.
Feature commands (feature, pr, config, daemon, hooks, doctor) arrive in later tasks.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run dispatches top-level args and returns the process exit code.
// Task 1 is a skeleton: only help/version exist so far.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, usage)
		return 0
	}

	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	case "version", "--version":
		fmt.Fprintf(stdout, "prtui %s\n", version)
		return 0
	default:
		fmt.Fprintf(stderr, "prtui: unknown command %q\n", args[0])
		fmt.Fprint(stderr, "\nRun 'prtui --help' for usage.\n")
		return 2
	}
}
