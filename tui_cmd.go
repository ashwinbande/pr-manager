package main

import (
	"pr-manager/internal/tui"
)

// `pr-manager` with no subcommand launches the TUI (SPEC section 9;
// Task 12). Global flags (--config-dir) are stripped by
// splitGlobalFlags before dispatch, so they are honoured here by
// construction.
//
// launchTUI is a seam: production runs the BubbleTea program on
// the real terminal; tests substitute a recorder to prove the
// no-subcommand path launches (and honours --config-dir) without
// a TTY.
var launchTUI = func(c *cli) int {
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	if err := svc.Store.EnsureDir(); err != nil {
		return c.fail("usage_error", err.Error(), "Set --config-dir to a writable directory")
	}
	if err := tui.RunWithOptions(svc, svc.Store, tui.Options{Now: c.now}); err != nil {
		return c.fail("tui_error", err.Error(), "Run 'pr-manager --help' for usage")
	}
	return 0
}
