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
	// from_status / to_status (SPEC-HOOKS-V2 section 7, B6): the
	// previous / current derived status, populated only for
	// status_changed events and empty otherwise.
	"from_status", "to_status",
	// feature_pr_count / feature_open_count / feature_merged_count /
	// prs (SPEC-HOOKS-V2 section 7, C3/FIX-A unconditional): counts
	// and universe-A URLs stamped on PR and feature contexts.
	"feature_pr_count", "feature_open_count", "feature_merged_count", "prs",
	// schedule_name (SPEC-HOOKS-V2 section 7, D4): the owning
	// schedule's name on schedule_due contexts, empty elsewhere.
	"schedule_name",
}

// KnownEnvVars are the PR_MANAGER_* environment variables mirroring the
// placeholders (SPEC section 8.2).
var KnownEnvVars = []string{
	"PR_MANAGER_EVENT", "PR_MANAGER_PR_URL", "PR_MANAGER_PR_NUMBER", "PR_MANAGER_TITLE",
	"PR_MANAGER_REPO", "PR_MANAGER_FEATURE", "PR_MANAGER_REVIEWER", "PR_MANAGER_REVIEWERS",
	"PR_MANAGER_FAILING_CHECKS", "PR_MANAGER_UNRESOLVED_COUNT", "PR_MANAGER_WAITING_HOURS",
	"PR_MANAGER_STATUS", "PR_MANAGER_STACK_POSITION", "PR_MANAGER_BLOCKED_BY",
	"PR_MANAGER_CONFIG_DIR", "PR_MANAGER_FROM_STATUS", "PR_MANAGER_TO_STATUS",
	"PR_MANAGER_FEATURE_PR_COUNT", "PR_MANAGER_FEATURE_OPEN_COUNT",
	"PR_MANAGER_FEATURE_MERGED_COUNT", "PR_MANAGER_PRS",
	"PR_MANAGER_SCHEDULE_NAME",
	// PR_MANAGER_SCOPE (SPEC-HOOKS-V2 section 7, D26) is env-only: there
	// is deliberately no {{scope}} placeholder. The runner sets it per
	// run ("global"/"feature"/"pr" for hook runs, "keybinding" for TUI
	// keybindings), so commands may reference $PR_MANAGER_SCOPE.
	"PR_MANAGER_SCOPE",
}

// KnownEvents are the daemon-detected PR events, in SPEC-HOOKS-V2
// section 3 normative poll order (B7; reminder_due second-last,
// status_changed last). Kept in sync with the engine event constants
// and eventDimensions by a sync test in internal/engine.
var KnownEvents = []string{
	"pr_added", "pr_merged", "pr_closed", "draft_entered",
	"ready_for_review", "new_commits", "pr_conflicted",
	"conflict_resolved", "ci_failed", "ci_pending", "ci_passed",
	"review_approved", "review_changes_requested", "review_commented",
	"review_dismissed", "reviewer_requested", "reviewer_removed",
	"new_unresolved_comment", "threads_resolved",
	"became_stack_blocked", "stack_unblocked", "ready_to_merge",
	"title_changed", "base_retargeted", "self_reviewed", "team_asked",
	"reminder_due", "status_changed",
}

// FeatureEvents are the feature aggregate events of SPEC-HOOKS-V2
// section 5.3. Detection lands in stage (c); the names are known to
// validation now so the bindable matrix (feature events bind at
// global+feature scope only, never on PR hooks) can be checked in A6.
var FeatureEvents = []string{
	"all_ci_passed", "all_approved", "all_ready_to_merge",
	"all_self_reviewed", "all_team_asked", "feature_completed",
	"any_ci_failed", "any_changes_requested", "any_conflict",
}

// ScheduleDueEvent is the pseudo-event schedules run under
// (SPEC-HOOKS-V2 D21): it is never a hook-bindable event at any scope.
const ScheduleDueEvent = "schedule_due"

var knownPlaceholders = stringSet(KnownPlaceholders)
var knownEnvVars = stringSet(KnownEnvVars)
var knownEvents = stringSet(KnownEvents)
var featureEvents = stringSet(FeatureEvents)

func stringSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, it := range items {
		m[it] = true
	}
	return m
}

// IsKnownPlaceholder reports whether name is a known {{name}} placeholder.
func IsKnownPlaceholder(name string) bool { return knownPlaceholders[name] }

// IsKnownEvent reports whether name is a known PR hook event.
func IsKnownEvent(name string) bool { return knownEvents[name] }

// IsFeatureEvent reports whether name is a feature aggregate event
// (SPEC-HOOKS-V2 section 5.3).
func IsFeatureEvent(name string) bool { return featureEvents[name] }

// IsKnownHookEvent reports whether name is any recognised hook event
// name: a PR event or a feature event. schedule_due is deliberately
// excluded — it is not bindable anywhere (D21).
func IsKnownHookEvent(name string) bool {
	return knownEvents[name] || featureEvents[name]
}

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
	heredocs := heredocRanges(command)
	for i := 0; i < len(command); {
		// References inside heredoc bodies are rejected by
		// ScanCommand; never extract them here.
		if _, inside := heredocAt(heredocs, i); inside {
			i++
			continue
		}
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

// heredocRange is one heredoc body: the byte range [start, end) of
// the lines after the opener line, up to (not including) the
// delimiter line.
type heredocRange struct {
	start int
	end   int
	delim string
}

// heredocAt returns the heredoc body containing byte offset i.
func heredocAt(ranges []heredocRange, i int) (heredocRange, bool) {
	for _, r := range ranges {
		if i >= r.start && i < r.end {
			return r, true
		}
		if r.start > i {
			break
		}
	}
	return heredocRange{}, false
}

type pendingHeredoc struct {
	delim     string
	stripTabs bool
}

// heredocRanges finds every heredoc body in command with a pragmatic
// line scan (not a shell parser): a `<<` token outside quotes —
// optionally `<<-`, with optional spaces and an optionally quoted
// delimiter word — queues a heredoc whose body is the following
// lines until the delimiter line (exact match, leading tabs allowed
// for `<<-`). Multiple openers on one line queue in order, as in
// shell. `$(( ... ))` arithmetic content is skipped, so the shift
// operator there never triggers detection. Quote state is tracked
// across non-body lines only; body lines carry no quote state.
func heredocRanges(command string) []heredocRange {
	var ranges []heredocRange
	var pending []pendingHeredoc
	bodyStart := -1
	state := quoteUnquoted

	for pos := 0; pos <= len(command); {
		lineEnd := strings.IndexByte(command[pos:], '\n')
		lineStop := len(command)
		nextPos := len(command) + 1
		if lineEnd >= 0 {
			lineStop = pos + lineEnd
			nextPos = lineStop + 1
		}
		line := command[pos:lineStop]

		if len(pending) > 0 {
			hd := pending[0]
			candidate := strings.TrimRight(line, " \t")
			if hd.stripTabs {
				candidate = strings.TrimLeft(candidate, "\t")
			}
			if candidate == hd.delim {
				ranges = append(ranges, heredocRange{start: bodyStart, end: pos, delim: hd.delim})
				pending = pending[1:]
				if len(pending) > 0 {
					bodyStart = nextPos
				} else {
					bodyStart = -1
				}
				pos = nextPos
				continue
			}
			pos = nextPos
			continue
		}

		// Normal line: scan for openers.
		for i := 0; i < len(line); {
			c := line[i]
			switch state {
			case quoteSingle:
				if c == '\'' {
					state = quoteUnquoted
				}
				i++
				continue
			case quoteDouble:
				if c == '\\' {
					i += 2
					continue
				}
				if c == '"' {
					state = quoteUnquoted
				}
				i++
				continue
			}
			// Unquoted.
			switch {
			case c == '\\':
				i += 2
				continue
			case c == '\'':
				state = quoteSingle
				i++
				continue
			case c == '"':
				state = quoteDouble
				i++
				continue
			case c == '$' && i+2 < len(line) && line[i+1] == '(' && line[i+2] == '(':
				// Arithmetic expansion: skip to the matching
				// `))` so `<<` shift never triggers heredoc
				// detection.
				depth := 0
				j := i
				for ; j < len(line); j++ {
					if line[j] == '(' {
						depth++
					} else if line[j] == ')' {
						depth--
						if depth == 0 {
							j++
							break
						}
					}
				}
				i = j
				continue
			case c == '<' && i+1 < len(line) && line[i+1] == '<':
				if delim, stripTabs, width, ok := parseHeredocOpener(line[i:]); ok {
					pending = append(pending, pendingHeredoc{delim: delim, stripTabs: stripTabs})
					i += width
					continue
				}
				i++
			default:
				i++
			}
		}
		if len(pending) > 0 {
			bodyStart = nextPos
		}
		pos = nextPos
	}
	if len(pending) > 0 && bodyStart >= 0 {
		ranges = append(ranges, heredocRange{start: bodyStart, end: len(command), delim: pending[0].delim})
	}
	return ranges
}

// parseHeredocOpener parses a heredoc opener at the start of s
// (`<<`, optional `-`, optional blanks, optional single/double
// quote, delimiter word, matching quote). It returns the delimiter,
// the `<<-` tab-strip flag, and the opener width in bytes.
func parseHeredocOpener(s string) (delim string, stripTabs bool, width int, ok bool) {
	if !strings.HasPrefix(s, "<<") {
		return "", false, 0, false
	}
	j := 2
	if j < len(s) && s[j] == '-' {
		stripTabs = true
		j++
	}
	for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
		j++
	}
	var quote byte
	if j < len(s) && (s[j] == '\'' || s[j] == '"') {
		quote = s[j]
		j++
	}
	if quote != 0 {
		// Quoted delimiter: the full quoted word, spaces included
		// (e.g. <<'E OF'); the delimiter line must match it exactly.
		closeIdx := strings.IndexByte(s[j:], quote)
		if closeIdx <= 0 {
			return "", false, 0, false
		}
		return s[j : j+closeIdx], stripTabs, j + closeIdx + 1, true
	}
	start := j
	for j < len(s) && isHeredocDelimChar(s[j]) {
		j++
	}
	if j == start {
		return "", false, 0, false
	}
	return s[start:j], stripTabs, j, true
}

func isHeredocDelimChar(c byte) bool {
	return c == '_' || c == '-' || c == '.' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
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
