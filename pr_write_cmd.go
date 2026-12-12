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

// --- pr set-var / unset-var / list-vars (SPEC-HOOKS-V2 §9, A8) ---------------

func (c *cli) cmdPRSetVar(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr set-var <PRREF> <key> <value> [--as-list] [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nSet one PR var (scalar string; --as-list comma-splits into a string list, keeping empty segments). Setting the same value again is a noop (exit 0).\n")
		return 0
	}
	asList := false
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{"as-list": &asList})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr set-var: %v", err), "Run 'pr-manager pr set-var --help' for usage")
	}
	if len(positional) != 3 {
		return c.fail("usage_error", "pr-manager pr set-var: a PRREF, a key, and a value are required", "Run 'pr-manager pr set-var --help' for usage")
	}
	assignment, err := core.NewVarAssignment(positional[1], positional[2], asList)
	if err != nil {
		return c.failCore(err)
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.SetPRVar(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, assignment)
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, setVarLine(result))
}

func (c *cli) cmdPRUnsetVar(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr unset-var <PRREF> <key> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nRemove one PR var. A missing key is a noop (exit 0).\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr unset-var: %v", err), "Run 'pr-manager pr unset-var --help' for usage")
	}
	if len(positional) != 2 {
		return c.fail("usage_error", "pr-manager pr unset-var: a PRREF and a key are required", "Run 'pr-manager pr unset-var --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	result, err := svc.UnsetPRVar(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")}, positional[1])
	if err != nil {
		return c.failCore(err)
	}
	return c.printSuccess(result, nil, unsetVarLine(result))
}

func (c *cli) cmdPRListVars(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager pr list-vars <PRREF> [--repo <owner/repo>] [--config-dir <path>] [--json]\n\nList vars for one PR per scope: global/feature/pr maps, effective G, G+F and G+F+P columns, and the winning scope per key.\n")
		return 0
	}
	positional, values, err := parseCmdFlags(args, map[string]bool{"repo": false}, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager pr list-vars: %v", err), "Run 'pr-manager pr list-vars --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager pr list-vars: exactly one PRREF is required", "Run 'pr-manager pr list-vars --help' for usage")
	}
	svc, ok := c.coreService()
	if !ok {
		return 2
	}
	view, err := svc.ListPRVars(core.PRRef{Raw: positional[0], Repo: singleValue(values, "repo")})
	if err != nil {
		return c.failCore(err)
	}
	if c.opts.json {
		c.printJSONSuccess(view)
		return 0
	}
	c.printVarsViewText(view)
	return 0
}
