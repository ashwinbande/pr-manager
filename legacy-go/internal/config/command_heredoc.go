package config

import (
	"strings"
)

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
