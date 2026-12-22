package complexityrouter

import (
	"golang.org/x/text/cases"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// trimPySpace is Python's str.strip().
func trimPySpace(s string) string { return pytext.Strip(s) }

// casefold is Python's str.casefold(): full Unicode case folding, which expands the runes that
// fold to several (ß to ss, ﬀ to ff, İ to i and a combining dot) and keeps the dotless ı.
func casefold(s string) string { return cases.Fold().String(s) }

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
