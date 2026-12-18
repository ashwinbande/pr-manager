package main

import (
	"fmt"
)

// notifications list (issue #29): global notification history from
// the live actions.log, retention-filtered by
// notifications_history_days (default 3).

const notificationsUsage = "Usage: pr-manager notifications list [--json]\n\nPrint successfully fired notifications (live actions.log only), newest first, within the notifications_history_days window (config.yaml, default 3).\n"

func (c *cli) cmdNotifications(args []string) int {
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager notifications: missing subcommand (list)", "Run 'pr-manager notifications --help' for usage")
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(c.stdout, notificationsUsage)
		return 0
	case "list":
		return c.cmdNotificationsList(args[1:])
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager notifications: unknown subcommand %q", args[0]), "Run 'pr-manager notifications --help' for usage")
	}
}

func (c *cli) cmdNotificationsList(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, notificationsUsage)
		return 0
	}
	positional, _, err := parseCmdFlags(args, map[string]bool{}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager notifications list: %v", err), "Run 'pr-manager notifications --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager notifications list: unexpected argument %q", positional[0]), "Run 'pr-manager notifications --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.NotificationHistory()
	if err != nil {
		return c.failCore(err)
	}
	if c.opts.json {
		c.printJSONSuccess(view)
		return 0
	}
	if len(view.Notifications) == 0 {
		fmt.Fprintf(c.stdout, "(no notifications in the last %d days)\n", view.HistoryDays)
		return 0
	}
	for _, n := range view.Notifications {
		loc := n.PRURL
		if loc == "" {
			loc = n.Feature
		}
		suffix := ""
		if loc != "" {
			suffix = " " + loc
		}
		fmt.Fprintf(c.stdout, "%s  %s — %s%s\n",
			n.Timestamp.Local().Format("02 Jan 15:04"), n.Title, n.Body, suffix)
	}
	return 0
}
