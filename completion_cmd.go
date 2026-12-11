package main

import (
	"fmt"
	"sort"
	"strings"
)

// Shell completion (Task 15): `pr-manager completion <bash|zsh|fish>`
// prints a static script generated from the single command-spec table
// below. The table enumerates the real command surface (SPEC section
// 10.2 plus the `--help` texts): top-level commands, their subcommands
// (including `pr mark <self-reviewed|team-asked>`), and the principal
// flags each command actually accepts. No flag is offered for a
// command that does not parse it.

type completionNode struct {
	path  string   // space-separated command path; "" is the root
	words []string // subcommand words offered at this path
	flags []string // flags offered at this path (principal + common globals)
}

var completionGlobalFlags = []string{"--config-dir", "--json", "--help"}

func withGlobals(extra ...string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, f := range append(append([]string{}, extra...), completionGlobalFlags...) {
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

var completionSpec = []completionNode{
	{path: "", words: []string{"feature", "pr", "daemon", "config", "hooks", "doctor", "completion", "version", "help"},
		flags: []string{"--help", "--version", "--config-dir", "--json", "--yes"}},
	{path: "feature", words: []string{"create", "list", "show", "archive", "unarchive"}, flags: withGlobals()},
	{path: "feature create", flags: withGlobals("--add")},
	{path: "feature list", flags: withGlobals("--archived")},
	{path: "feature show", flags: withGlobals()},
	{path: "feature archive", flags: withGlobals("--yes")},
	{path: "feature unarchive", flags: withGlobals()},
	{path: "pr", words: []string{"list", "show", "add", "untrack", "move-feature", "stack", "mark", "snooze", "unsnooze", "open", "diff", "re-request", "approve", "comment", "merge"}, flags: withGlobals()},
	{path: "pr list", flags: withGlobals("--feature", "--repo", "--status", "--open-only", "--require-fresh")},
	{path: "pr show", flags: withGlobals("--repo", "--require-fresh")},
	{path: "pr add", flags: withGlobals("--feature")},
	{path: "pr untrack", flags: withGlobals("--repo", "--yes")},
	{path: "pr move-feature", flags: withGlobals("--feature", "--repo")},
	{path: "pr stack", flags: withGlobals("--repo")},
	{path: "pr mark", words: []string{"self-reviewed", "team-asked"}, flags: withGlobals("--repo")},
	{path: "pr mark self-reviewed", flags: withGlobals("--repo", "--unset")},
	{path: "pr mark team-asked", flags: withGlobals("--repo")},
	{path: "pr snooze", flags: withGlobals("--repo", "--for", "--until")},
	{path: "pr unsnooze", flags: withGlobals("--repo")},
	{path: "pr open", flags: withGlobals("--repo")},
	{path: "pr diff", flags: withGlobals("--repo")},
	{path: "pr re-request", flags: withGlobals("--repo")},
	{path: "pr approve", flags: withGlobals("--repo", "--body", "--body-file")},
	{path: "pr comment", flags: withGlobals("--repo", "--body", "--body-file")},
	{path: "pr merge", flags: withGlobals("--repo", "--method", "--delete-branch", "--yes", "--override-stack")},
	{path: "daemon", words: []string{"run", "install", "uninstall", "restart", "status"}, flags: withGlobals()},
	{path: "daemon run", flags: withGlobals()},
	{path: "daemon install", flags: withGlobals()},
	{path: "daemon uninstall", flags: withGlobals()},
	{path: "daemon restart", flags: withGlobals()},
	{path: "daemon status", flags: withGlobals()},
	{path: "config", words: []string{"init", "validate", "path"}, flags: withGlobals()},
	{path: "config init", flags: withGlobals("--force")},
	{path: "config validate", flags: withGlobals("--strict")},
	{path: "config path", flags: withGlobals()},
	{path: "hooks", words: []string{"list", "test", "log"}, flags: withGlobals()},
	{path: "hooks list", flags: withGlobals()},
	{path: "hooks test", flags: withGlobals("--pr", "--repo", "--execute")},
	{path: "hooks log", flags: withGlobals("--pr", "--repo", "--tail")},
	{path: "doctor", flags: withGlobals()},
	{path: "completion", words: []string{"bash", "zsh", "fish"}, flags: []string{"--help"}},
	{path: "version", flags: []string{"--help"}},
	{path: "help", flags: []string{"--help"}},
}

// completionNodeFor returns the spec node for path, or nil.
func completionNodeFor(path string) *completionNode {
	for i := range completionSpec {
		if completionSpec[i].path == path {
			return &completionSpec[i]
		}
	}
	return nil
}

func completionWordsFor(path string) []string {
	if n := completionNodeFor(path); n != nil {
		return n.words
	}
	return nil
}

func completionFlagsFor(path string) []string {
	if n := completionNodeFor(path); n != nil && len(n.flags) > 0 {
		return n.flags
	}
	if n := completionNodeFor(""); n != nil {
		return n.flags
	}
	return nil
}

// completionPaths returns every spec path in table order.
func completionPaths() []string {
	paths := make([]string, 0, len(completionSpec))
	for _, n := range completionSpec {
		paths = append(paths, n.path)
	}
	return paths
}

const completionUsage = `Usage: pr-manager completion <bash|zsh|fish>

Print a static shell completion script for pr-manager to stdout.
Install it with (one line, in your shell rc file or current session):
  bash:  source <(pr-manager completion bash)
  zsh:   source <(pr-manager completion zsh)
  fish:  pr-manager completion fish | source
`

func (c *cli) cmdCompletion(args []string) int {
	if hasHelpFlag(args) {
		fmt.Fprint(c.stdout, completionUsage)
		return 0
	}
	if len(args) == 0 {
		return c.fail("usage_error", "pr-manager completion: missing shell (bash, zsh, fish)", "Run 'pr-manager completion --help' for usage")
	}
	if len(args) > 1 {
		return c.fail("usage_error", fmt.Sprintf("pr-manager completion: unexpected argument %q", args[1]), "Run 'pr-manager completion --help' for usage")
	}
	var script string
	switch args[0] {
	case "bash":
		script = bashCompletionScript()
	case "zsh":
		script = zshCompletionScript()
	case "fish":
		script = fishCompletionScript()
	default:
		return c.fail("usage_error", fmt.Sprintf("pr-manager completion: unknown shell %q (bash, zsh, fish)", args[0]), "Run 'pr-manager completion --help' for usage")
	}
	fmt.Fprint(c.stdout, script)
	return 0
}

// valueFlags are flags taking a separate value token; the bash cursor
// logic skips their values when reconstructing the command path.
var completionValueFlags = []string{
	"--config-dir", "--feature", "--repo", "--status", "--body",
	"--body-file", "--for", "--until", "--method", "--tail", "--pr", "--add",
}

func bashCompletionScript() string {
	var b strings.Builder
	b.WriteString("# bash completion for pr-manager (generated by 'pr-manager completion bash')\n")
	b.WriteString("_pr_manager() {\n")
	b.WriteString("    local cur cmdpath=\"\" token i\n")
	b.WriteString("    COMPREPLY=()\n")
	b.WriteString("    cur=\"${COMP_WORDS[COMP_CWORD]}\"\n")
	b.WriteString("    for ((i=1; i<COMP_CWORD; i++)); do\n")
	b.WriteString("        token=\"${COMP_WORDS[i]}\"\n")
	b.WriteString("        case \"$token\" in\n")
	b.WriteString("            --config-dir|--feature|--repo|--status|--body|--body-file|--for|--until|--method|--tail|--pr|--add)\n")
	b.WriteString("                i=$((i+1)) ;;\n")
	b.WriteString("            -*)\n")
	b.WriteString("                ;;\n")
	b.WriteString("            *)\n")
	b.WriteString("                if [[ -z \"$cmdpath\" ]]; then cmdpath=\"$token\"; else cmdpath=\"$cmdpath $token\"; fi ;;\n")
	b.WriteString("        esac\n")
	b.WriteString("    done\n")
	b.WriteString("    local candidates=\"\"\n")
	b.WriteString("    if [[ \"$cur\" == -* ]]; then\n")
	b.WriteString("        case \"$cmdpath\" in\n")
	for _, path := range completionPaths() {
		flags := strings.Join(completionFlagsFor(path), " ")
		fmt.Fprintf(&b, "            %q) candidates=%q ;;\n", path, flags)
	}
	b.WriteString("            *) candidates=\"--help --config-dir --json\" ;;\n")
	b.WriteString("        esac\n")
	b.WriteString("    else\n")
	b.WriteString("        case \"$cmdpath\" in\n")
	for _, path := range completionPaths() {
		words := completionWordsFor(path)
		if len(words) == 0 {
			continue
		}
		fmt.Fprintf(&b, "            %q) candidates=%q ;;\n", path, strings.Join(words, " "))
	}
	b.WriteString("            *) candidates=\"\" ;;\n")
	b.WriteString("        esac\n")
	b.WriteString("    fi\n")
	b.WriteString("    COMPREPLY=( $(compgen -W \"$candidates\" -- \"$cur\") )\n")
	b.WriteString("    return 0\n")
	b.WriteString("}\n")
	b.WriteString("complete -F _pr_manager pr-manager\n")
	return b.String()
}

func zshCompletionScript() string {
	var b strings.Builder
	b.WriteString("#compdef pr-manager\n")
	b.WriteString("# zsh completion for pr-manager (generated by 'pr-manager completion zsh')\n")
	b.WriteString("_pr_manager() {\n")
	b.WriteString("    local cmdpath=\"\" cur\n")
	b.WriteString("    cur=\"${words[CURRENT]}\"\n")
	b.WriteString("    if (( CURRENT > 2 )); then\n")
	b.WriteString("        cmdpath=\"${words[2]}\"\n")
	b.WriteString("    fi\n")
	b.WriteString("    if (( CURRENT > 3 )) && [[ \"${words[2]}\" == \"pr\" && \"${words[3]}\" != -* ]]; then\n")
	b.WriteString("        cmdpath=\"pr ${words[3]}\"\n")
	b.WriteString("        if (( CURRENT > 4 )) && [[ \"${words[3]}\" == \"mark\" && \"${words[4]}\" != -* ]]; then\n")
	b.WriteString("            cmdpath=\"pr mark ${words[4]}\"\n")
	b.WriteString("        fi\n")
	b.WriteString("    fi\n")
	b.WriteString("    if [[ \"$cur\" == -* ]]; then\n")
	b.WriteString("        case \"$cmdpath\" in\n")
	for _, path := range completionPaths() {
		flags := strings.Join(completionFlagsFor(path), " ")
		fmt.Fprintf(&b, "            %q) compadd -- %s ;;\n", path, flags)
	}
	b.WriteString("            *) compadd -- --help --config-dir --json ;;\n")
	b.WriteString("        esac\n")
	b.WriteString("        return 0\n")
	b.WriteString("    fi\n")
	b.WriteString("    case \"$cmdpath\" in\n")
	for _, path := range completionPaths() {
		words := completionWordsFor(path)
		if len(words) == 0 {
			continue
		}
		fmt.Fprintf(&b, "        %q) compadd -- %s ;;\n", path, strings.Join(words, " "))
	}
	b.WriteString("    esac\n")
	b.WriteString("}\n")
	b.WriteString("_pr_manager \"$@\"\n")
	return b.String()
}

func fishCompletionScript() string {
	var b strings.Builder
	b.WriteString("# fish completion for pr-manager (generated by 'pr-manager completion fish')\n")
	b.WriteString("complete -c pr-manager -f\n")
	root := completionWordsFor("")
	fmt.Fprintf(&b, "complete -c pr-manager -n '__fish_use_subcommand' -a '%s'\n", strings.Join(root, " "))
	// Subcommand words, keyed by parent path tokens.
	for _, path := range completionPaths() {
		if path == "" {
			continue
		}
		words := completionWordsFor(path)
		if len(words) == 0 {
			continue
		}
		parent := strings.Fields(path)
		fmt.Fprintf(&b, "complete -c pr-manager -n '__fish_seen_subcommand_from %s' -a '%s'\n", strings.Join(parent, " "), strings.Join(words, " "))
	}
	// Flags per command path (sorted paths for stable output).
	paths := completionPaths()
	sort.Strings(paths)
	for _, path := range paths {
		flags := completionFlagsFor(path)
		if len(flags) == 0 {
			continue
		}
		var cond string
		if path == "" {
			cond = "__fish_use_subcommand"
		} else {
			cond = "__fish_seen_subcommand_from " + path
		}
		for _, f := range flags {
			long := strings.TrimPrefix(f, "--")
			fmt.Fprintf(&b, "complete -c pr-manager -n '%s' -l %s\n", cond, long)
		}
	}
	return b.String()
}
