package config

import (
	"strings"
)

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

// isVarEnvVar reports whether name (a PR_MANAGER_* env var name without
// the leading $) is a syntactically valid user-var env var:
// PR_MANAGER_VAR_<KEY> with a non-empty KEY of [A-Z0-9_].
func isVarEnvVar(name string) bool {
	suffix, ok := varEnvSuffix(name)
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

// varEnvSuffix returns the <KEY> part of a PR_MANAGER_VAR_<KEY> env var
// name (the key upper-cased, '-'→'_' form). It reports false when name
// does not carry the PR_MANAGER_VAR_ prefix.
func varEnvSuffix(name string) (string, bool) {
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
				if suffix, ok := varEnvSuffix(name); ok && isVarEnvVar(name) {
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
