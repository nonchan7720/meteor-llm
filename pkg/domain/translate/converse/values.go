package converse

import (
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// Helpers to read the loosely typed JSON bodies (decoded with UseNumber, so numbers are
// json.Number; float64 and Go integers are accepted too).

// cvReprKeys orders a dict's keys for pyvalue.PyRepr. Python prints insertion order, which a decoded
// map[string]any no longer has: "role" and "type" (which OpenAI messages and content parts put
// first) come first, the rest sorted.
func cvReprKeys(m map[string]any) []string {
	var keys []string
	for _, first := range []string{"role", "type"} {
		if _, ok := m[first]; ok {
			keys = append(keys, first)
		}
	}
	for _, k := range pyvalue.SortedKeys(m) {
		if k != "role" && k != "type" {
			keys = append(keys, k)
		}
	}
	return keys
}

// cvPyInt reads a Python int: an integral JSON number written without a fraction or exponent (or a
// Go integer), not a bool.
func cvPyInt(v any) (int64, bool) {
	if _, ok := v.(float64); ok {
		return 0, false
	}
	return pyvalue.Integer(v)
}

// cvParsePyInt is Python's int(s) for a string.
func cvParsePyInt(s string) (int64, bool) {
	i, err := strconv.ParseInt(strings.ReplaceAll(strings.TrimSpace(s), "_", ""), 10, 64)
	return i, err == nil
}

// cvPyEqualsOne is Python's value == 1 for a JSON value (True == 1 included).
func cvPyEqualsOne(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	f, ok := pyvalue.Float(v)
	return ok && f == 1
}

// cvGetOr is Python's m.get(key, def).
func cvGetOr(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

// cvPyRepr is repr() of a JSON value with "role" and "type" first (cvReprKeys).
func cvPyRepr(v any) string {
	return pyvalue.PyReprWith(v, cvReprKeys)
}
