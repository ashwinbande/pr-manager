package main

import (
	"context"
	"fmt"
	"strings"

	"pr-manager/internal/core"
)

// `pr-manager pr open|diff|re-request|approve|comment|merge` (SPEC
// sections 10.2, 10.6, 11, 12; Task 11). Thin CLI adapters over
// internal/core: flag parsing here, every GitHub write mechanism and
// safeguard in core + internal/github. Writes are verified in tests
// against the fake-gh stub (exact argv); the only real-GitHub call
// this layer ever makes outside tests is the owner's own command.
//
// Confirm-gating: merge is confirm-gated (SPEC section 10.6) via the
// global --yes (or an interactive prompt here); core re-checks and
// reports blocks before confirmation_required (see core.MergePR).
// Re-request/approve/comment are NOT confirm-gated: the explicit
// command/flags are the intent.

func (c *cli) cmdPROpen(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr open <PRREF> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nOpen the PR in the browser (gh pr view --web).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr open: %v", err), "Run 'pr-manager pr open --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr open: exactly one PRREF is required", "Run 'pr-manager pr open --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.OpenPR(context.Background(), core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")})
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, fmt.Sprintf("Opened %s", result.URL))
}

func (c *cli) cmdPRDiff(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr diff <PRREF> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nPrint the PR diff (gh pr diff). Text mode prints the raw patch; --json prints {patch, additions, deletions, files}.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr diff: %v", err), "Run 'pr-manager pr diff --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr diff: exactly one PRREF is required", "Run 'pr-manager pr diff --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.DiffPR(context.Background(), core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")})
	if err != nil {
		return c.failCore(err)
	}
	if c.opts.json {
		c.printJSONSuccess(result)
		return 0
	}
	fmt.Fprint(c.stdout, result.Patch)
	return 0
}

func (c *cli) cmdPRReRequest(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr re-request <PRREF> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nRe-request review from the PR's current reviewers (no --yes needed: the command is the confirmation). Falls back to past reviewers when nobody is currently requested.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr re-request: %v", err), "Run 'pr-manager pr re-request --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr re-request: exactly one PRREF is required", "Run 'pr-manager pr re-request --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.ReRequestReview(context.Background(), core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")})
	if err != nil {
		return c.failCore(err)
	}
	who := append(append([]string{}, result.Users...), result.Teams...)
	line := fmt.Sprintf("Re-requested review on %s from %s", result.PR.URL, strings.Join(who, ", "))
	if result.Fallback {
		line += " (past reviewers)"
	}
	return c.printSuccess(result, nil, line)
}

// bodyInputFromValues builds a core.BodyInput from --body/--body-file
// flags, preserving whether --body was given at all.
func bodyInputFromValues(values map[string][]string) core.BodyInput {
	body := core.BodyInput{File: singleValue(values, "body-file")}
	if vs, ok := values["body"]; ok && len(vs) > 0 {
		text := vs[0]
		body.Text = &text
	}
	return body
}

func (c *cli) cmdPRApprove(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr approve <PRREF> [--body <text>|--body-file <path>] [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nApprove the PR (gh pr review --approve). Body is optional and travels by temp --body-file, never in argv.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false, "body": false, "body-file": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr approve: %v", err), "Run 'pr-manager pr approve --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr approve: exactly one PRREF is required", "Run 'pr-manager pr approve --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.ApprovePR(context.Background(), core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, bodyInputFromValues(values))
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, fmt.Sprintf("Approved %s", result.PR.URL))
}

func (c *cli) cmdPRComment(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr comment <PRREF> (--body <text>|--body-file <path>) [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nComment on the PR (gh pr review --comment). A body is required and travels by --body-file, never in argv.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false, "body": false, "body-file": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr comment: %v", err), "Run 'pr-manager pr comment --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr comment: exactly one PRREF is required", "Run 'pr-manager pr comment --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.CommentPR(context.Background(), core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, bodyInputFromValues(values))
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, fmt.Sprintf("Commented on %s", result.PR.URL))
}

func (c *cli) cmdPRMerge(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr merge <PRREF> [--method merge|squash|rebase] [--delete-branch] [--yes] [--override-stack] [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nMerge the PR after a live preflight (SPEC section 12): CI must be green, no conflicts, no unresolved threads — those exit 4 and gh pr merge is never called. A stack-blocked PR also needs --override-stack. Confirm-gated: non-interactive runs need --yes.\n")
		return 0
	}
	deleteBranch := false
	positional, values, err := parseCmdFlags(args,
		map[string]bool{"repo": false, "method": false},
		map[string]*bool{"delete-branch": &deleteBranch})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr merge: %v", err), "Run 'pr-manager pr merge --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr merge: exactly one PRREF is required", "Run 'pr-manager pr merge --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	ref := core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}
	confirmed := c.opts.yes
	if !confirmed && c.interactive {
		if peek, perr := svc.Resolve(ref); perr == nil {
			confirmed = c.promptConfirm(fmt.Sprintf("Merge %s#%d?", peek.PR.Repo, peek.PR.Number))
		}
	}
	result, err := svc.MergePR(context.Background(), ref, core.MergeOptions{
		Method:        singleValue(values, "method"),
		DeleteBranch:  deleteBranch,
		Confirmed:     confirmed,
		OverrideStack: c.opts.overrideStack,
	})
	if err != nil {
		return c.failCore(err)
	}
	line := fmt.Sprintf("Merged %s (%s)", result.PR.URL, result.Method)
	if result.DeleteBranch {
		line += " delete-branch"
	}
	if result.StackBlocked && result.BlockedBy > 0 {
		line += fmt.Sprintf(" (stack-blocked by #%d, overridden)", result.BlockedBy)
	}
	return c.printSuccess(result, nil, line)
}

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
