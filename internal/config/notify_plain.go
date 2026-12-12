package config

import (
	"fmt"
	"strings"
)

// Plain grammar for notify text (SPEC-ACTIONS section 3.3, A11): a
// dedicated scanner/extractor. Unlike the shell scanners, quotes and
// $PR_MANAGER_* are literal text, backslash is a literal char (no
// escape semantics — a {{ after \ still opens a token), and quoted
// placeholders are allowed. {{ opens a token, the next }} closes it;
// inner text is TrimSpace'd. vars.<key> must pass IsValidVarKey; any
// other inner must be a known fixed placeholder.

// ScanPlainText scans notify title/body text with the plain grammar
// and returns one problem per grammar violation (unterminated token,
// empty inner, invalid vars key, unknown fixed placeholder).
func ScanPlainText(text string) []CommandProblem {
	var problems []CommandProblem
	for i := 0; i < len(text); {
		if !strings.HasPrefix(text[i:], "{{") {
			i++
			continue
		}
		closeIdx := strings.Index(text[i+2:], "}}")
		if closeIdx < 0 {
			problems = append(problems, CommandProblem{
				Token:   text[i:],
				Offset:  i,
				Message: fmt.Sprintf("unterminated placeholder %q in notify text %q", text[i:], text),
			})
			break
		}
		tokenEnd := i + 2 + closeIdx + 2
		token := text[i:tokenEnd]
		inner := strings.TrimSpace(text[i+2 : i+2+closeIdx])
		switch {
		case inner == "":
			problems = append(problems, CommandProblem{
				Token:   token,
				Offset:  i,
				Message: fmt.Sprintf("empty placeholder %s in notify text %q", token, text),
			})
		case strings.HasPrefix(inner, "vars."):
			if !IsValidVarKey(inner[len("vars."):]) {
				problems = append(problems, CommandProblem{
					Token:   token,
					Offset:  i,
					Message: fmt.Sprintf("invalid vars placeholder %s in notify text %q (want {{vars.<key>}} with key characters [A-Za-z0-9_-])", token, text),
				})
			}
		case !knownPlaceholders[inner]:
			problems = append(problems, CommandProblem{
				Token:   token,
				Offset:  i,
				Message: fmt.Sprintf("unknown placeholder %s in notify text %q (known placeholders: %s)", token, text, strings.Join(knownPlaceholderTokens(), ", ")),
			})
		}
		i = tokenEnd
	}
	return problems
}

// PlainReferencedVars extracts every syntactically valid
// {{vars.<key>}} reference in notify text, in text order (duplicates
// kept), using the plain grammar. Invalid vars tokens are not
// references (ScanPlainText rejects them separately); $PR_MANAGER_VAR_*
// env vars are literal text in notify and never references.
func PlainReferencedVars(text string) []VarReference {
	var refs []VarReference
	for i := 0; i < len(text); {
		if !strings.HasPrefix(text[i:], "{{") {
			i++
			continue
		}
		closeIdx := strings.Index(text[i+2:], "}}")
		if closeIdx < 0 {
			break
		}
		tokenEnd := i + 2 + closeIdx + 2
		inner := strings.TrimSpace(text[i+2 : i+2+closeIdx])
		if key, ok := VarPlaceholderKey(inner); ok {
			refs = append(refs, VarReference{Key: key, Token: text[i:tokenEnd], Offset: i})
		}
		i = tokenEnd
	}
	return refs
}
