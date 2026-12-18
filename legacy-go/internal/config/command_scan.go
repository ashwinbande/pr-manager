package config

import (
	"fmt"
	"strings"
)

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
// Heredoc bodies (A6, MED-1): any {{placeholder}} token or
// $PR_MANAGER_* / $PR_MANAGER_VAR_* reference inside a heredoc body
// (lines after a `<<DELIM`, `<<-DELIM`, `<<"DELIM"` or `<<'DELIM'`
// opener, up to the delimiter line) is rejected, quoted-delimiter
// forms included: our substitution happens before the shell sees the
// command, and the quote-state scanner cannot model heredoc quoting
// (in a quoted heredoc the shell would not expand $vars, but our
// renderer would still substitute bare {{...}} tokens there), so the
// only safe rule is to reject every reference in every heredoc body.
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
	heredocs := heredocRanges(command)

	for i := 0; i < len(command); {
		// Heredoc bodies: every placeholder / PR_MANAGER_* reference
		// is rejected (see the ScanCommand doc). Body text carries
		// no quote state.
		if hd, inside := heredocAt(heredocs, i); inside {
			if strings.HasPrefix(command[i:], "{{") {
				closeIdx := strings.Index(command[i+2:hd.end], "}}")
				tokenEnd := hd.end
				if closeIdx >= 0 {
					tokenEnd = i + 2 + closeIdx + 2
				}
				problems = append(problems, CommandProblem{
					Token:   command[i:tokenEnd],
					Offset:  i,
					Message: fmt.Sprintf("placeholder %s inside heredoc body (delimiter %q) in command %q is rejected: placeholders must not appear in heredoc bodies", command[i:tokenEnd], hd.delim, command),
				})
				i = tokenEnd
				continue
			}
			if command[i] == '$' {
				if name, length, isPRManager := parsePRManagerEnvVar(command[i:]); isPRManager && i+length <= hd.end {
					problems = append(problems, CommandProblem{
						Token:   command[i : i+length],
						Offset:  i,
						Message: fmt.Sprintf("environment variable $%s inside heredoc body (delimiter %q) in command %q is rejected: PR_MANAGER_* references must not appear in heredoc bodies", name, hd.delim, command),
					})
					i += length
					continue
				}
			}
			i++
			continue
		}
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
				if isVarEnvVar(name) {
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
