package config

import (
	"fmt"
	"strings"
)

// Hook/keybinding command validation (SPEC section 8.2): the known
// placeholder and environment-variable names, and the shell quote-state
// scanner that rejects placeholders anywhere inside single or double
// quotes while accepting bare tokens and $PR_MANAGER_* env vars inside quotes.

// KnownPlaceholders are the {{name}} tokens of SPEC section 8.2, in spec
// order.
var KnownPlaceholders = []string{
	"event", "pr_url", "pr_number", "title", "repo", "feature",
	"reviewer", "reviewers", "failing_checks", "unresolved_count",
	"waiting", "status", "stack_position", "blocked_by", "config_dir",
}

// KnownEnvVars are the PR_MANAGER_* environment variables mirroring the
// placeholders (SPEC section 8.2).
var KnownEnvVars = []string{
	"PR_MANAGER_EVENT", "PR_MANAGER_PR_URL", "PR_MANAGER_PR_NUMBER", "PR_MANAGER_TITLE",
	"PR_MANAGER_REPO", "PR_MANAGER_FEATURE", "PR_MANAGER_REVIEWER", "PR_MANAGER_REVIEWERS",
	"PR_MANAGER_FAILING_CHECKS", "PR_MANAGER_UNRESOLVED_COUNT", "PR_MANAGER_WAITING_HOURS",
	"PR_MANAGER_STATUS", "PR_MANAGER_STACK_POSITION", "PR_MANAGER_BLOCKED_BY",
	"PR_MANAGER_CONFIG_DIR",
}

// KnownEvents are the daemon-detected events of SPEC section 7.2.
var KnownEvents = []string{
	"review_approved", "review_changes_requested", "new_unresolved_comment",
	"ci_passed", "ci_failed", "pr_conflicted", "pr_merged", "pr_closed",
	"ready_to_merge", "stack_unblocked", "reminder_due",
}

var knownPlaceholders = stringSet(KnownPlaceholders)
var knownEnvVars = stringSet(KnownEnvVars)
var knownEvents = stringSet(KnownEvents)

func stringSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, it := range items {
		m[it] = true
	}
	return m
}

// IsKnownPlaceholder reports whether name is a known {{name}} placeholder.
func IsKnownPlaceholder(name string) bool { return knownPlaceholders[name] }

// IsKnownEvent reports whether name is a known hook event.
func IsKnownEvent(name string) bool { return knownEvents[name] }

// CommandProblem is one problem found by ScanCommand. Offset is the byte
// offset of the offending token in the command.
type CommandProblem struct {
	Token   string
	Message string
	Offset  int
}

// ScanCommand runs the SPEC section 8.2 quote-state scanner over a hook or
// keybinding command. It reports, per problem found:
//   - a {{placeholder}} encountered while single- or double-quoted
//     (anywhere in the quoted span, not just adjacent to the quote char),
//   - an unknown {{placeholder}} or unknown $PR_MANAGER_* env var where the
//     shell would expand it (unquoted or double-quoted context),
//   - an unterminated placeholder or quote.
//
// Bare {{placeholders}} and env vars such as "$PR_MANAGER_TITLE" inside double
// quotes are accepted. Backslash escapes the next character in unquoted
// and double-quoted states and is literal in single-quoted state.
func ScanCommand(command string) []CommandProblem {
	var problems []CommandProblem
	state := quoteUnquoted

	for i := 0; i < len(command); {
		// Placeholder tokens are recognised in every state so quoted ones
		// can be rejected.
		if strings.HasPrefix(command[i:], "{{") {
			closeIdx := strings.Index(command[i+2:], "}}")
			if closeIdx < 0 {
				problems = append(problems, CommandProblem{
					Token:   command[i:],
					Offset:  i,
					Message: fmt.Sprintf("unterminated placeholder %q in command %q", command[i:], command),
				})
				break
			}
			tokenEnd := i + 2 + closeIdx + 2
			token := command[i:tokenEnd]
			inner := strings.TrimSpace(command[i+2 : i+2+closeIdx])
			switch {
			case state != quoteUnquoted:
				problems = append(problems, CommandProblem{
					Token:   token,
					Offset:  i,
					Message: fmt.Sprintf("placeholder %s must not be quoted (in %s quotes) in command %q; use it bare or use the matching $PR_MANAGER_* environment variable inside quotes", token, quoteName(state), command),
				})
			case inner == "":
				problems = append(problems, CommandProblem{
					Token:   token,
					Offset:  i,
					Message: fmt.Sprintf("empty placeholder %s in command %q", token, command),
				})
			case !knownPlaceholders[inner]:
				problems = append(problems, CommandProblem{
					Token:   token,
					Offset:  i,
					Message: fmt.Sprintf("unknown placeholder %s in command %q (known placeholders: %s)", token, command, strings.Join(knownPlaceholderTokens(), ", ")),
				})
			}
			i = tokenEnd
			continue
		}

		// Env vars expand in unquoted and double-quoted contexts only.
		if command[i] == '$' && state != quoteSingle {
			if name, length, isPRManager := parsePRManagerEnvVar(command[i:]); isPRManager {
				if !knownEnvVars[name] {
					problems = append(problems, CommandProblem{
						Token:   command[i : i+length],
						Offset:  i,
						Message: fmt.Sprintf("unknown environment variable $%s in command %q (known variables: %s)", name, command, strings.Join(KnownEnvVars, ", ")),
					})
				}
				i += length
				continue
			}
		}

		switch state {
		case quoteUnquoted:
			switch command[i] {
			case '\\':
				i += 2 // escaped char is literal (may run past the end; loop guards)
				continue
			case '\'':
				state = quoteSingle
			case '"':
				state = quoteDouble
			}
		case quoteSingle:
			if command[i] == '\'' {
				state = quoteUnquoted
			}
			// Backslash is literal in single quotes.
		case quoteDouble:
			switch command[i] {
			case '\\':
				i += 2
				continue
			case '"':
				state = quoteUnquoted
			}
		}
		i++
	}

	if state != quoteUnquoted {
		problems = append(problems, CommandProblem{
			Message: fmt.Sprintf("unterminated %s quote in command %q", quoteName(state), command),
		})
	}
	return problems
}

type quoteState int

const (
	quoteUnquoted quoteState = iota
	quoteSingle
	quoteDouble
)

func quoteName(s quoteState) string {
	switch s {
	case quoteSingle:
		return "single"
	case quoteDouble:
		return "double"
	default:
		return "unquoted"
	}
}

func knownPlaceholderTokens() []string {
	tokens := make([]string, len(KnownPlaceholders))
	for i, name := range KnownPlaceholders {
		tokens[i] = "{{" + name + "}}"
	}
	return tokens
}

// parsePRManagerEnvVar parses $PR_MANAGER_NAME or ${PR_MANAGER_NAME} at the start of s.
// It reports false for any other $ construct ($HOME, $$, $1, ...), which
// this validator does not police.
func parsePRManagerEnvVar(s string) (name string, length int, ok bool) {
	if strings.HasPrefix(s, "${PR_MANAGER_") {
		end := strings.IndexByte(s, '}')
		if end < 0 {
			return "", 0, false
		}
		return s[2:end], end + 1, true
	}
	if !strings.HasPrefix(s, "$PR_MANAGER_") {
		return "", 0, false
	}
	end := 1
	for end < len(s) && isEnvVarChar(s[end]) {
		end++
	}
	return s[1:end], end, true
}

func isEnvVarChar(c byte) bool {
	return c == '_' || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}
