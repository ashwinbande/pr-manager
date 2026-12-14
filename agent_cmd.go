package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// --- `pr-manager agent setup` ----------------------------------------------

const agentSetupStartMarker = "<!-- pr-manager:agent-setup:start -->"
const agentSetupEndMarker = "<!-- pr-manager:agent-setup:end -->"

const agentSetupBlockCore = agentSetupStartMarker + "\n\n" +
	"## PR Manager (pr-manager CLI)\n\n" +
	"Local CLI/TUI for tracking stacked PRs per feature+repo, via the owner's `gh` login and owner-configured hooks (no server, deliberately no MCP server — CLI+JSON is the interface).\n\n" +
	"- Run `pr-manager commands --json` to discover commands, flags, arguments, effects, and confirm-gating before using a command.\n" +
	"- Run `pr-manager skills read pr-manager` before first nontrivial use; `pr-manager skills list --json` lists the built-in guides.\n" +
	"- Always pass `--json` for machine reads, plus `--require-fresh` where supported; treat exit 5 as stale — check `pr-manager daemon status` / `pr-manager doctor` and never present stale state as current.\n" +
	"- NEVER run `pr-manager pr approve`, `pr comment`, `pr merge`, or `pr re-request`, or `hooks test --execute`, without the owner explicitly asking for that action on that PR in the current conversation. `--yes`/`--override-stack` only on explicit owner confirmation. Explore/read freely; ask before outside changes.\n" +
	"- NEVER run `add-hook`/`add-schedule`/`add-schedule-action`, `--hook`/`--schedule`/`--actions` JSON forms on add/create/upsert/add-schedule, or `set-var`/`unset-var` (`pr`/`feature`/`config` forms, `--var` on add/create) without the owner explicitly asking for that specific action in the current conversation: `add-hook`/`add-schedule`/`add-schedule-action`/`--hook`/`--schedule`/`--actions` (including `--notify-*` forms) plant daemon-executed actions — notify-only adds are NOT exempt from this owner-confirmation rule — and var commands change hook runtime inputs. The same rule covers every `config defaults ...` writer (`add-hook`/`add-hooks`/`add-schedule`/`add-schedules`/`add-schedule-action`/`set-var`/`set-vars`/`unset-var`), `pr apply-defaults` / `feature apply-defaults`, and plain CLI `pr add` / `feature create --add` while a non-empty `defaults:` template exists: without `--skip-global-defaults` they implicitly copy template hooks/schedules/vars/stamps onto new PR entries, planting daemon-executed actions. Use `--skip-global-defaults` for a plain add that must not copy.\n" +
	"- NEVER run `add-action` (`config`/`feature`/`pr` forms, including `--notify-*` forms) without the owner explicitly asking for that specific action in the current conversation: `add-action` plants a daemon-executed command — the same trust class as `add-hook` — and notify-only adds are NOT exempt.\n" +
	"- Errors carry a `hint` naming the next command to run; follow it instead of guessing.\n\n" +
	agentSetupEndMarker

const agentUsage = `Usage: pr-manager agent <setup> [options]

Commands:
  setup [--file <path>] [--dry-run] [--json]   Install the pr-manager agent-setup block into ./AGENTS.md (or --file)
`

const agentSetupUsage = `Usage: pr-manager agent setup [--file <path>] [--dry-run] [--json]

Install the short pr-manager agent-setup block (between the
<!-- pr-manager:agent-setup:start --> / <!-- pr-manager:agent-setup:end -->
markers) into ./AGENTS.md, creating the file if needed, appending if no
block exists, or replacing the existing block in place. Re-running with an
identical block reports unchanged and rewrites nothing. --dry-run writes
nothing and prints the target path, action, and block. Malformed markers
(start without end, or end before start) are an error and leave the file
untouched.
`

func (c *cli) cmdAgent(args []string) int {
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager agent: missing subcommand (setup)", "Run 'pr-manager agent --help' for usage")
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(c.stdout, agentUsage)
		return 0
	case "setup":
		return c.cmdAgentSetup(args[1:])
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager agent: unknown subcommand %q", args[0]), "Run 'pr-manager agent --help' for usage")
	}
}

type agentSetupData struct {
	File   string `json:"file"`
	Action string `json:"action"`
	DryRun bool   `json:"dry_run"`
	Block  string `json:"block,omitempty"`
}

// planAgentSetup computes (newContent, dryAction, normalAction) for
// existing file bytes (exists=false means a missing file). It is pure
// — the caller decides whether to write. Malformed markers error.
func planAgentSetup(content string, exists bool) (newContent, dryAction, normalAction string, err error) {
	if !exists {
		return agentSetupBlockCore + "\n", "create", "created", nil
	}
	startIdx := strings.Index(content, agentSetupStartMarker)
	endIdx := strings.Index(content, agentSetupEndMarker)
	switch {
	case startIdx == -1 && endIdx == -1:
		sep := "\n\n"
		switch {
		case strings.HasSuffix(content, "\n\n"):
			sep = ""
		case strings.HasSuffix(content, "\n"):
			sep = "\n"
		}
		return content + sep + agentSetupBlockCore + "\n", "append", "appended", nil
	case startIdx == -1 || endIdx == -1 || endIdx < startIdx:
		return "", "", "", fmt.Errorf("malformed pr-manager agent-setup markers (start/end markers missing or out of order)")
	}
	endOfBlock := endIdx + len(agentSetupEndMarker)
	// A second start marker inside the block is malformed too.
	if extra := strings.Index(content[startIdx+len(agentSetupStartMarker):endIdx], agentSetupStartMarker); extra >= 0 {
		return "", "", "", fmt.Errorf("malformed pr-manager agent-setup markers (duplicate start marker)")
	}
	if content[startIdx:endOfBlock] == agentSetupBlockCore {
		return content, "update", "unchanged", nil
	}
	replaced := content[:startIdx] + agentSetupBlockCore + content[endOfBlock:]
	return replaced, "update", "updated", nil
}

func (c *cli) cmdAgentSetup(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, agentSetupUsage)
		return 0
	}
	dryRun := false
	positional, values, err := parseCmdFlags(args, map[string]bool{"file": false}, map[string]*bool{"dry-run": &dryRun})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager agent setup: %v", err), "Run 'pr-manager agent setup --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager agent setup: unexpected argument %q", positional[0]), "Run 'pr-manager agent setup --help' for usage")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager agent setup: %v", err), "")
	}
	file := singleValue(values, "file")
	if file == "" {
		file = filepath.Join(cwd, "AGENTS.md")
	} else if !filepath.IsAbs(file) {
		file = filepath.Join(cwd, file)
	}
	file = filepath.Clean(file)
	blockForOutput := agentSetupBlockCore + "\n"

	existingBytes, readErr := os.ReadFile(file)
	exists := true
	if readErr != nil {
		if errors.Is(readErr, fs.ErrNotExist) {
			exists = false
			existingBytes = nil
		} else {
			return c.fail("agent_setup_failed", fmt.Sprintf("pr-manager agent setup: %v", readErr), "")
		}
	}
	newContent, dryAction, normalAction, perr := planAgentSetup(string(existingBytes), exists)
	if perr != nil {
		return c.fail("invalid_agent_setup", perr.Error(), "Fix the <!-- pr-manager:agent-setup:start --> / <!-- pr-manager:agent-setup:end --> markers in the file, or remove the broken block; the file was left untouched")
	}

	if dryRun {
		if c.opts.json {
			c.printJSONSuccess(agentSetupData{File: file, Action: dryAction, DryRun: true, Block: blockForOutput})
			return 0
		}
		fmt.Fprintf(c.stdout, "%s: %s\n", dryAction, file)
		fmt.Fprint(c.stdout, blockForOutput)
		return 0
	}

	unchanged := exists && newContent == string(existingBytes)
	if !unchanged {
		if dir := filepath.Dir(file); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return c.fail("agent_setup_failed", fmt.Sprintf("pr-manager agent setup: %v", err), "")
			}
		}
		if err := os.WriteFile(file, []byte(newContent), 0o644); err != nil {
			return c.fail("agent_setup_failed", fmt.Sprintf("pr-manager agent setup: %v", err), "")
		}
	}
	action := normalAction
	if unchanged {
		action = "unchanged"
	}
	if c.opts.json {
		c.printJSONSuccess(agentSetupData{File: file, Action: action, DryRun: false})
		return 0
	}
	fmt.Fprintf(c.stdout, "%s: %s\n", action, file)
	return 0
}
