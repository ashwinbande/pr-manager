package hooks

import (
	"fmt"
	"strings"

	"pr-manager/internal/config"
	"pr-manager/internal/engine"
	"pr-manager/internal/store"
)

// Plain rendering for notify text (SPEC-ACTIONS section 3): the
// dedicated plain grammar (config.ScanPlainText /
// config.PlainReferencedVars) — quotes and $ are literal, backslash
// is a literal char, and values substitute raw unescaped.

// DefaultNotifyTitle is the effective title when a notify title is
// absent or renders trim-empty (SPEC-ACTIONS A2/A8).
const DefaultNotifyTitle = "pr-manager"

// EffectiveNotifyTitle returns the effective title for one rendered
// notify title: "pr-manager" when it trims empty, else as rendered.
func EffectiveNotifyTitle(renderedTitle string) string {
	if strings.TrimSpace(renderedTitle) == "" {
		return DefaultNotifyTitle
	}
	return renderedTitle
}

// RenderPlain substitutes every {{placeholder}} / {{vars.<key>}} in
// notify text with its raw unescaped value (SPEC-ACTIONS section 3).
// An unset referenced var yields *UnsetVarError; grammar violations
// (unknown/empty/unterminated tokens, invalid vars keys) and
// unrenderable referenced vars yield a plain render error.
func RenderPlain(text string, ctx engine.EventContext, vars store.VarMap) (string, error) {
	for _, ref := range config.PlainReferencedVars(text) {
		if _, ok := vars[ref.Key]; !ok {
			return "", &UnsetVarError{Var: ref.Key}
		}
	}
	return renderPlainText(text, ctx, vars)
}

// RenderPlainPair renders a notify title+body pair with the pinned
// precedence (SPEC-ACTIONS section 3): the all-missing check runs
// first across title+body (title refs before body refs, first
// missing wins as *UnsetVarError); only then render errors, title
// before body. Callers must use this pair form, never two
// sequential RenderPlain calls.
func RenderPlainPair(title, body string, ctx engine.EventContext, vars store.VarMap) (string, string, error) {
	refs := append(config.PlainReferencedVars(title), config.PlainReferencedVars(body)...)
	for _, ref := range refs {
		if _, ok := vars[ref.Key]; !ok {
			return "", "", &UnsetVarError{Var: ref.Key}
		}
	}
	renderedTitle, err := renderPlainText(title, ctx, vars)
	if err != nil {
		return "", "", err
	}
	renderedBody, err := renderPlainText(body, ctx, vars)
	if err != nil {
		return "", "", err
	}
	return renderedTitle, renderedBody, nil
}

// renderPlainText renders one notify text whose referenced vars are
// all present (checked by the caller).
func renderPlainText(text string, ctx engine.EventContext, vars store.VarMap) (string, error) {
	if problems := config.ScanPlainText(text); len(problems) > 0 {
		messages := make([]string, len(problems))
		for i, p := range problems {
			messages[i] = p.Message
		}
		return "", fmt.Errorf("cannot render notify text %q: %s", text, strings.Join(messages, "; "))
	}
	for _, ref := range config.PlainReferencedVars(text) {
		node, ok := vars[ref.Key]
		if !ok {
			return "", &UnsetVarError{Var: ref.Key}
		}
		if _, err := store.RenderVarValue(node); err != nil {
			return "", fmt.Errorf("cannot render notify text %q: var %q: %w", text, ref.Key, err)
		}
	}
	values := PlaceholderValues(ctx)
	var b strings.Builder
	for i := 0; i < len(text); {
		if !strings.HasPrefix(text[i:], "{{") {
			b.WriteByte(text[i])
			i++
			continue
		}
		closeIdx := strings.Index(text[i+2:], "}}")
		if closeIdx < 0 {
			return "", fmt.Errorf("cannot render notify text %q: unterminated placeholder at offset %d", text, i)
		}
		end := i + 2 + closeIdx + 2
		inner := strings.TrimSpace(text[i+2 : i+2+closeIdx])
		if key, isVar := config.VarPlaceholderKey(inner); isVar {
			v, err := store.RenderVarValue(vars[key])
			if err != nil {
				return "", fmt.Errorf("cannot render notify text %q: var %q: %w", text, key, err)
			}
			b.WriteString(v)
		} else if fixed, ok := values[inner]; ok {
			b.WriteString(fixed)
		} else {
			return "", fmt.Errorf("cannot render notify text %q: unknown placeholder %s", text, text[i:end])
		}
		i = end
	}
	return b.String(), nil
}
