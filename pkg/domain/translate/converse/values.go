package converse

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// Helpers to read the loosely typed JSON bodies (decoded with UseNumber, so numbers are
// json.Number; float64 and Go integers are accepted too).

// cvParseInt reads an integer field sent as a string, as LiteLLM does: surrounding space and
// underscores between digits are allowed.
func cvParseInt(s string) (int64, bool) {
	i, err := strconv.ParseInt(strings.ReplaceAll(strings.TrimSpace(s), "_", ""), 10, 64)
	return i, err == nil
}

// cvEqualsOne is whether a JSON value is 1 as LiteLLM compares it (true counting as 1).
func cvEqualsOne(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	f, ok := pyvalue.Float(v)
	return ok && f == 1
}

// cvGetOr is m[key], or def when the key is absent (a null is kept).
func cvGetOr(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

// cvValue renders a JSON value for a message.
func cvValue(v any) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSuffix(b.String(), "\n")
}
