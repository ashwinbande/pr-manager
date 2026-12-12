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
//
// SPEC-HOOKS-V2 vars (A5/A6): {{vars.<key>}} placeholders and
// $PR_MANAGER_VAR_<KEY> env vars get the same syntax and quote checks
// (bare placeholders only; env vars expand in unquoted/double-quoted
// context and are literal text in single quotes). Whether a referenced
// var key is KNOWN is not a scan-time rejection in A5: any syntactically
// valid vars.* key is accepted here, and known-key checks against a
// concrete var set live in the runner (unset ⇒ skip+log, D13) and in A6
// validation. Unknown FIXED placeholders/env vars are still rejected.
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
			case strings.HasPrefix(inner, "vars."):
				if !IsValidVarKey(inner[len("vars."):]) {
					problems = append(problems, CommandProblem{
						Token:   token,
						Offset:  i,
						Message: fmt.Sprintf("invalid vars placeholder %s in command %q (want {{vars.<key>}} with key characters [A-Za-z0-9_-])", token, command),
					})
				}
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
				if IsVarEnvVar(name) {
					// User var env var: accepted at scan time for any
					// syntactically valid key (A5); known-key checks
					// happen against a run's resolved vars in the runner.
				} else if strings.HasPrefix(name, varEnvPrefix) {
					problems = append(problems, CommandProblem{
						Token:   command[i : i+length],
						Offset:  i,
						Message: fmt.Sprintf("invalid environment variable $%s in command %q (want $PR_MANAGER_VAR_<KEY> with KEY upper-case letters, digits and underscores)", name, command),
					})
				} else if !knownEnvVars[name] {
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

// varEnvPrefix prefixes every user-var environment variable
// (SPEC-HOOKS-V2 D5): PR_MANAGER_VAR_<KEY>.
const varEnvPrefix = "PR_MANAGER_VAR_"

// IsValidVarKey reports whether key uses the vars key charset
// [A-Za-z0-9_-]+ (SPEC-HOOKS-V2 section 2.2).
func IsValidVarKey(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		if !(c == '_' || c == '-' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

// VarPlaceholderKey extracts the key from a {{vars.<key>}} placeholder
// inner text (already trimmed). It reports false for any other inner
// text, including a syntactically invalid vars.* token.
func VarPlaceholderKey(inner string) (string, bool) {
	if !strings.HasPrefix(inner, "vars.") {
		return "", false
	}
	key := inner[len("vars."):]
	if !IsValidVarKey(key) {
		return "", false
	}
	return key, true
}

// VarEnvName returns the environment variable name for a var key:
// PR_MANAGER_VAR_<KEY> with the key upper-cased and '-' replaced by '_'
// (SPEC-HOOKS-V2 D5). Fixed PR_MANAGER_* names never carry the VAR_
// prefix, so var-derived names cannot collide with them.
func VarEnvName(key string) string {
	return varEnvPrefix + strings.ToUpper(strings.ReplaceAll(key, "-", "_"))
}

// IsVarEnvVar reports whether name (a PR_MANAGER_* env var name without
// the leading $) is a syntactically valid user-var env var:
// PR_MANAGER_VAR_<KEY> with a non-empty KEY of [A-Z0-9_].
func IsVarEnvVar(name string) bool {
	suffix, ok := VarEnvSuffix(name)
	if !ok {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		c := suffix[i]
		if !(c == '_' || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

// VarEnvSuffix returns the <KEY> part of a PR_MANAGER_VAR_<KEY> env var
// name (the key upper-cased, '-'→'_' form). It reports false when name
// does not carry the PR_MANAGER_VAR_ prefix.
func VarEnvSuffix(name string) (string, bool) {
	if !strings.HasPrefix(name, varEnvPrefix) {
		return "", false
	}
	suffix := name[len(varEnvPrefix):]
	if suffix == "" {
		return "", false
	}
	return suffix, true
}

// VarReference is one user-var reference found in a command by
// ReferencedVars, in command order (duplicates kept).
type VarReference struct {
	// Key is the referenced var key: for a {{vars.<key>}} placeholder
	// the key exactly as written; for a $PR_MANAGER_VAR_<KEY> env var
	// the <KEY> suffix exactly as written (upper-case, '-'→'_' form).
	Key string
	// Env is true for a $PR_MANAGER_VAR_<KEY>/${...} reference, false
	// for a {{vars.<key>}} placeholder.
	Env bool
	// Token is the full reference text as it appears in the command.
	Token  string
	Offset int
}

// ReferencedVars extracts every user-var reference the shell/runner
// would see in command, using the same quote-state scanner as
// ScanCommand: {{vars.<key>}} placeholders count only bare (unquoted);
// $PR_MANAGER_VAR_<KEY>/${PR_MANAGER_VAR_<KEY>} count only in
// expandable context (unquoted or double-quoted, not single-quoted and
// not backslash-escaped). Syntactically invalid vars tokens are not
// references (ScanCommand rejects them separately). Known-var checks
// against a concrete var set are the caller's job (see hooks.FirstMissingVar).
func ReferencedVars(command string) []VarReference {
	var refs []VarReference
	state := quoteUnquoted
	for i := 0; i < len(command); {
		if strings.HasPrefix(command[i:], "{{") {
			closeIdx := strings.Index(command[i+2:], "}}")
			if closeIdx < 0 {
				break
			}
			tokenEnd := i + 2 + closeIdx + 2
			inner := strings.TrimSpace(command[i+2 : i+2+closeIdx])
			if state == quoteUnquoted {
				if key, ok := VarPlaceholderKey(inner); ok {
					refs = append(refs, VarReference{Key: key, Token: command[i:tokenEnd], Offset: i})
				}
			}
			i = tokenEnd
			continue
		}
		if command[i] == '$' && state != quoteSingle {
			if name, length, isPRManager := parsePRManagerEnvVar(command[i:]); isPRManager {
				if suffix, ok := VarEnvSuffix(name); ok && IsVarEnvVar(name) {
					refs = append(refs, VarReference{Key: suffix, Env: true, Token: command[i : i+length], Offset: i})
				}
				i += length
				continue
			}
		}
		switch state {
		case quoteUnquoted:
			switch command[i] {
			case '\\':
				i += 2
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
	return refs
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
