package store

import (
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

var commentKeyRe = regexp.MustCompile(`^\s*#\s*([A-Za-z0-9_]+)\s*:`)

// flattenFieldKeys returns every spec key at this level and below, used
// to recognise template comment lines inside nested commented blocks.
func flattenFieldKeys(fields []TrackingField, into map[string]bool) {
	for _, f := range fields {
		into[f.Key] = true
		flattenFieldKeys(f.Children, into)
	}
}

// stripTemplateLines decides, per line of one comment string, whether
// the line is a template line to drop (recording hand-written lines for
// absent fields into found) or owner prose to keep. See
// stripMappingTemplateLines for the rules.
func stripTemplateLines(comment string, drop func(key, trimmed string) bool, found map[string]string) string {
	if comment == "" {
		return ""
	}
	var kept []string
	for _, line := range strings.Split(comment, "\n") {
		if m := commentKeyRe.FindStringSubmatch(line); m != nil && drop(m[1], strings.TrimSpace(line)) {
			if _, ok := found[m[1]]; !ok {
				found[m[1]] = strings.TrimSpace(line)
			}
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n")
}

// stripExactTemplateLines walks one dynamic subtree (value node and
// descendants, never following alias targets) dropping lines for
// which dropExact reports true from head/foot comments. Dropped
// lines are discarded, not recorded as hand-written user lines: the
// completer regenerates canonical template lines at this level.
func stripExactTemplateLines(n *yaml.Node, dropExact func(key, trimmed string) bool, seen map[*yaml.Node]bool) {
	if n == nil || seen[n] {
		return
	}
	seen[n] = true
	discarded := map[string]string{}
	for _, c := range []*string{&n.HeadComment, &n.FootComment} {
		*c = stripTemplateLines(*c, dropExact, discarded)
	}
	for _, child := range n.Content {
		stripExactTemplateLines(child, dropExact, seen)
	}
}

func commentSuffix(c string) string {
	if c == "" {
		return ""
	}
	return "  # " + c
}

// commentedLinesFor renders the commented template lines for one absent
// field, reusing a hand-written commented line for the same key when
// present. Block fields render header plus indented child lines.
// Dynamic fields render exactly one literal template line (section
// 2.3): "# key:  # <Comment>".
func commentedLinesFor(f TrackingField, user map[string]string) []string {
	if f.Dynamic {
		if u, ok := user[f.Key]; ok {
			return []string{u}
		}
		return []string{"# " + f.Key + ":" + commentSuffix(f.Comment)}
	}
	if len(f.Children) == 0 {
		if u, ok := user[f.Key]; ok {
			return []string{u}
		}
		return []string{"# " + f.Key + ": " + f.Example + commentSuffix(f.Comment)}
	}
	header := "# " + f.Key + ":" + commentSuffix(f.Comment)
	if u, ok := user[f.Key]; ok {
		header = u
	}
	out := []string{header}
	for _, child := range f.Children {
		for _, l := range commentedLinesFor(child, user) {
			content := strings.TrimSpace(strings.TrimPrefix(l, "#"))
			out = append(out, "#   "+content)
		}
	}
	return out
}
