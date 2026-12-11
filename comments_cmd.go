package main

import (
	"context"
	"fmt"
	"strings"

	"pr-manager/internal/core"
)

// `pr comments` (live conversation list) and `pr reply` (thread reply):
// CLI parity for the TUI comments drawer.

func (c *cli) cmdPRComments(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr comments <PRREF> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nList the live PR conversation (comments, reviews, review threads) oldest first.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr comments: %v", err), "Run 'pr-manager pr comments --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr comments: exactly one PRREF is required", "Run 'pr-manager pr comments --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListPRComments(context.Background(), core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")})
	if err != nil {
		return c.failCore(err)
	}
	lines := []string{}
	for _, it := range view.Items {
		switch it.Kind {
		case "thread":
			state := "unresolved"
			if it.Resolved {
				state = "resolved"
			}
			lines = append(lines, fmt.Sprintf("[thread %s %s]", it.ThreadID, state))
			if it.Path != "" {
				loc := it.Path
				if it.Line > 0 {
					loc = fmt.Sprintf("%s:%d", it.Path, it.Line)
				}
				lines = append(lines, "  "+loc)
			}
			for _, r := range it.Replies {
				lines = append(lines, fmt.Sprintf("  @%s %s: %s", r.Author, r.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), r.Body))
			}
		case "review":
			lines = append(lines, fmt.Sprintf("[review %s] @%s %s: %s", it.State, it.Author, it.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), it.Body))
		default:
			lines = append(lines, fmt.Sprintf("@%s %s: %s", it.Author, it.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"), it.Body))
		}
	}
	if len(lines) == 0 {
		lines = append(lines, "no comments")
	}
	return c.printSuccess(view, nil, lines...)
}

func (c *cli) cmdPRReply(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr reply <PRREF> --thread <id> (--body <text>|--body-file <path>) [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nReply inside a review thread (thread ids from 'pr comments --json').\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false, "thread": false, "body": false, "body-file": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr reply: %v", err), "Run 'pr-manager pr reply --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr reply: exactly one PRREF is required", "Run 'pr-manager pr reply --help' for usage")
	}
	threadID := singleValue(values, "thread")
	if strings.TrimSpace(threadID) == "" {
		return c.fail("usage_error", "pr-manager pr reply: --thread <id> is required", "Run 'pr-manager pr comments --json' for thread ids")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.ReplyToThread(context.Background(), core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, threadID, bodyInputFromValues(values))
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, fmt.Sprintf("Replied in thread %s on %s", result.ThreadID, result.PR.URL))
}
