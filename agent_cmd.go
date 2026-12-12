package main

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// `pr-manager skills ...` and `pr-manager agent setup` (Task 16): the
// PostHog-`hog`-style "Setup for agents" surface. Skills are embedded
// markdown (skillsdata/*.md) served read-only from the binary — agents
// use the CLI if told, discover it via `pr-manager commands --json`,
// read a skill on demand, and copy one into the folder their harness
// reads via `skills add`. `agent setup` installs a short AGENTS.md
// snippet (delimited by markers) saying exactly that. There is
// deliberately no MCP server: CLI+JSON is the agent interface.

//go:embed skillsdata/*.md
var skillsFS embed.FS

type builtinSkill struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

// builtinSkillSummary is the list/search shape: name+description only
// (no content, token-efficient) — the same struct serves both.
type builtinSkillSummary struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

func builtinSkills() []builtinSkill {
	entries, err := fs.ReadDir(skillsFS, "skillsdata")
	if err != nil {
		return nil // embedded FS always readable; tests pin the two skills
	}
	names := []string{}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	skills := make([]builtinSkill, 0, len(names))
	for _, file := range names {
		data, err := skillsFS.ReadFile("skillsdata/" + file)
		if err != nil {
			continue
		}
		skills = append(skills, parseBuiltinSkill(strings.TrimSuffix(file, ".md"), string(data)))
	}
	return skills
}

// parseBuiltinSkill extracts name/description from the leading YAML
// frontmatter block (`name:` / `description:` header lines) and the
// title from the first `# ` heading. Content is the file verbatim, so
// `skills add` writes exactly the embedded bytes.
func parseBuiltinSkill(fallbackName, content string) builtinSkill {
	skill := builtinSkill{Name: fallbackName, Title: fallbackName, Content: content}
	lines := strings.Split(content, "\n")
	inFrontmatter := false
	frontmatterDone := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !frontmatterDone && trimmed == "---" {
			inFrontmatter = !inFrontmatter
			if !inFrontmatter {
				frontmatterDone = true
			}
			continue
		}
		if inFrontmatter {
			switch {
			case strings.HasPrefix(trimmed, "name:"):
				if v := strings.TrimSpace(strings.TrimPrefix(trimmed, "name:")); v != "" {
					skill.Name = v
				}
			case strings.HasPrefix(trimmed, "description:"):
				skill.Description = strings.TrimSpace(strings.TrimPrefix(trimmed, "description:"))
			}
			continue
		}
		if strings.HasPrefix(trimmed, "# ") {
			skill.Title = strings.TrimSpace(strings.TrimPrefix(trimmed, "# "))
			break
		}
	}
	return skill
}

func findBuiltinSkill(name string) (builtinSkill, bool) {
	for _, s := range builtinSkills() {
		if s.Name == name {
			return s, true
		}
	}
	return builtinSkill{}, false
}

func skillSummaries(skills []builtinSkill) []builtinSkillSummary {
	out := make([]builtinSkillSummary, 0, len(skills))
	for _, s := range skills {
		out = append(out, builtinSkillSummary{Name: s.Name, Description: s.Description})
	}
	return out
}

const skillsUsage = `Usage: pr-manager skills <list|search|read|add> [options]

Commands:
  list [--json]                              List built-in skills (name, description)
  search <keywords...> [--json]              Search skills; ALL keywords must match (case-insensitive).
                                             No keywords is a usage error (exit 2); zero hits is an
                                             empty list with exit 0.
  read <name> [--json]                       Print one skill in full (markdown, or JSON with title/description/content)
  add <name> [--dir <skills-root>] [--force] Copy a skill to <skills-root>/<name>/SKILL.md.
                                             Default root: .claude/skills if ./.claude exists, else .agents/skills.

Global flags: --config-dir <path>, --json
`

func (c *cli) cmdSkills(args []string) int {
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager skills: missing subcommand (list, search, read, add)", "Run 'pr-manager skills --help' for usage")
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(c.stdout, skillsUsage)
		return 0
	case "list":
		return c.cmdSkillsList(args[1:])
	case "search":
		return c.cmdSkillsSearch(args[1:])
	case "read":
		return c.cmdSkillsRead(args[1:])
	case "add":
		return c.cmdSkillsAdd(args[1:])
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager skills: unknown subcommand %q", args[0]), "Run 'pr-manager skills --help' for usage")
	}
}

func printSkillSummariesText(c *cli, summaries []builtinSkillSummary) {
	if len(summaries) == 0 {
		fmt.Fprintln(c.stdout, "(no matching skills)")
		return
	}
	for _, s := range summaries {
		fmt.Fprintf(c.stdout, "%s\t%s\n", s.Name, s.Description)
	}
}

type skillsListData struct {
	Skills []builtinSkillSummary `json:"skills"`
}

func (c *cli) cmdSkillsList(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager skills list [--json]\n\nList built-in skills (name and description only; use 'skills read <name>' for the full guide).\n")
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager skills list: %v", err), "Run 'pr-manager skills list --help' for usage")
	}
	if len(positional) > 0 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager skills list: unexpected argument %q", positional[0]), "Run 'pr-manager skills list --help' for usage")
	}
	summaries := skillSummaries(builtinSkills())
	if c.opts.json {
		c.printJSONSuccess(skillsListData{Skills: summaries})
		return 0
	}
	printSkillSummariesText(c, summaries)
	return 0
}

func (c *cli) cmdSkillsSearch(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager skills search <keywords...> [--json]\n\nSearch built-in skills: case-insensitive, and ALL keywords must match somewhere in the skill name, description, or content. With no keywords this is a usage error (exit 2). With zero matching skills it prints an empty list and exits 0.\n")
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager skills search: %v", err), "Run 'pr-manager skills search --help' for usage")
	}
	if len(positional) == 0 {
		return c.fail("usage_error", "pr-manager skills search: at least one keyword is required", "Run 'pr-manager skills search --help' for usage")
	}
	keywords := make([]string, 0, len(positional))
	for _, kw := range positional {
		keywords = append(keywords, strings.ToLower(kw))
	}
	matched := []builtinSkill{}
	for _, s := range builtinSkills() {
		haystack := strings.ToLower(s.Name + "\n" + s.Description + "\n" + s.Content)
		all := true
		for _, kw := range keywords {
			if !strings.Contains(haystack, kw) {
				all = false
				break
			}
		}
		if all {
			matched = append(matched, s)
		}
	}
	summaries := skillSummaries(matched)
	if c.opts.json {
		c.printJSONSuccess(skillsListData{Skills: summaries})
		return 0
	}
	printSkillSummariesText(c, summaries)
	return 0
}

type skillReadData struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Content     string `json:"content"`
}

func (c *cli) unknownSkill(name string) int {
	return c.fail("usage_error", fmt.Sprintf("unknown skill %q", name), "List built-in skills with 'pr-manager skills list'")
}

func (c *cli) cmdSkillsRead(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager skills read <name> [--json]\n\nPrint one built-in skill in full. Text mode prints the markdown body exactly; --json returns {name, title, description, content}.\n")
		return 0
	}
	positional, err := parseBoolFlags(args, map[string]*bool{})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager skills read: %v", err), "Run 'pr-manager skills read --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager skills read: exactly one skill name is required", "Run 'pr-manager skills read --help' for usage")
	}
	skill, ok := findBuiltinSkill(positional[0])
	if !ok {
		return c.unknownSkill(positional[0])
	}
	if c.opts.json {
		c.printJSONSuccess(skillReadData{Name: skill.Name, Title: skill.Title, Description: skill.Description, Content: skill.Content})
		return 0
	}
	fmt.Fprint(c.stdout, skill.Content)
	return 0
}

type skillAddData struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	Overwritten bool   `json:"overwritten"`
}

// defaultSkillsRoot implements the detection rule: ./.claude/skills when
// ./.claude exists in the cwd, else ./.agents/skills.
func defaultSkillsRoot(cwd string) string {
	if _, err := os.Stat(filepath.Join(cwd, ".claude")); err == nil {
		return filepath.Join(cwd, ".claude", "skills")
	}
	return filepath.Join(cwd, ".agents", "skills")
}

func (c *cli) cmdSkillsAdd(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, "Usage: pr-manager skills add <name> [--dir <skills-root>] [--force] [--json]\n\nCopy a built-in skill to <skills-root>/<name>/SKILL.md (created 0644). Default root: .claude/skills if ./.claude exists, else .agents/skills. An existing file requires --force (otherwise error already_exists, exit 1).\n")
		return 0
	}
	force := false
	positional, values, err := parseCmdFlags(args, map[string]bool{"dir": false}, map[string]*bool{"force": &force})
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager skills add: %v", err), "Run 'pr-manager skills add --help' for usage")
	}
	if len(positional) != 1 {
		return c.fail("usage_error", "pr-manager skills add: exactly one skill name is required", "Run 'pr-manager skills add --help' for usage")
	}
	skill, ok := findBuiltinSkill(positional[0])
	if !ok {
		return c.unknownSkill(positional[0])
	}
	cwd, err := os.Getwd()
	if err != nil {
		return c.fail("usage_error", fmt.Sprintf("pr-manager skills add: %v", err), "")
	}
	root := singleValue(values, "dir")
	if root == "" {
		root = defaultSkillsRoot(cwd)
	} else if !filepath.IsAbs(root) {
		root = filepath.Join(cwd, root)
	}
	root = filepath.Clean(root)
	// Skill names come from the embedded set (validated above), never
	// from a path traversal, so Join is safe here.
	targetDir := filepath.Join(root, skill.Name)
	targetPath := filepath.Join(targetDir, "SKILL.md")

	overwritten := false
	if _, serr := os.Stat(targetPath); serr == nil {
		if !force {
			return c.failExit("already_exists", fmt.Sprintf("skill file already exists: %s", targetPath), "Re-run with --force to overwrite it", 1)
		}
		overwritten = true
	} else if !errors.Is(serr, fs.ErrNotExist) {
		return c.fail("skills_add_failed", fmt.Sprintf("pr-manager skills add: %v", serr), "")
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return c.fail("skills_add_failed", fmt.Sprintf("pr-manager skills add: %v", err), "")
	}
	if err := os.WriteFile(targetPath, []byte(skill.Content), 0o644); err != nil {
		return c.fail("skills_add_failed", fmt.Sprintf("pr-manager skills add: %v", err), "")
	}
	if c.opts.json {
		c.printJSONSuccess(skillAddData{Name: skill.Name, Path: targetPath, Overwritten: overwritten})
		return 0
	}
	if overwritten {
		fmt.Fprintf(c.stdout, "Overwrote skill %s at %s\n", skill.Name, targetPath)
	} else {
		fmt.Fprintf(c.stdout, "Added skill %s at %s\n", skill.Name, targetPath)
	}
	return 0
}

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
	"- NEVER run `add-hook`/`add-schedule`/`add-schedule-action` or `set-var`/`unset-var` (`pr`/`feature`/`config` forms, `--var` on add/create) without the owner explicitly asking for that specific action in the current conversation: `add-hook`/`add-schedule`/`add-schedule-action` (including `--notify-*` forms) plant daemon-executed actions — notify-only adds are NOT exempt from this owner-confirmation rule — and var commands change hook runtime inputs.\n" +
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
