package complexityrouter

import (
	"strings"
	"unicode"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// trimPySpace is Python's str.strip().
func trimPySpace(s string) string { return pytext.Strip(s) }

// casefold approximates Python's str.casefold(): full case folding, which lowercases and expands
// the few runes that fold to several (ß to ss).
func casefold(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case 'ß', 'ẞ':
			b.WriteString("ss")
		case 'ς':
			b.WriteRune('σ')
		default:
			b.WriteRune(unicode.ToLower(unicode.ToUpper(r)))
		}
	}
	return b.String()
}

// truncationMarker sits where truncate cut the text.
const truncationMarker = "..."

// truncate caps text at limit characters by eliding its middle, keeping 30% of the limit from the
// head and the rest from the tail (_truncate): the result is limit + 3 characters long.
func truncate(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	head := max(int(float64(limit)*0.3), 0)
	tail := max(limit-head, 0)
	return string(runes[:head]) + truncationMarker + string(runes[len(runes)-tail:])
}

// runeLen is len(s) as Python counts it, in code points.
func runeLen(s string) int { return len([]rune(s)) }
