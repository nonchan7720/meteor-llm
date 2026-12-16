package converse

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
)

// Helpers to read the loosely typed JSON bodies (decoded with UseNumber, so numbers are
// json.Number; float64 and Go integers are accepted too).

func cvObject(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func cvArray(v any) ([]any, bool) {
	l, ok := v.([]any)
	return l, ok
}

func cvText(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

// cvTextOr returns v when it is a non-empty string, else def (Python's `v or def` on strings).
func cvTextOr(v any, def string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return def
}

func cvFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case float64:
		return n, true
	case float32:
		return float64(n), true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case int32:
		return float64(n), true
	}
	return 0, false
}

// cvInteger reads an integral number (Python int).
func cvInteger(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, true
		}
		return 0, false
	case int:
		return int64(n), true
	case int64:
		return n, true
	case int32:
		return int64(n), true
	case float64:
		if n == math.Trunc(n) && !math.IsInf(n, 0) {
			return int64(n), true
		}
	}
	return 0, false
}

func cvIsNumber(v any) bool {
	_, ok := cvFloat(v)
	return ok
}

// cvTruthy is Python's truthiness of a JSON value.
func cvTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	if f, ok := cvFloat(v); ok {
		return f != 0
	}
	return true
}

// cvClone deep-copies maps and slices so the caller's input is never mutated.
func cvClone(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = cvClone(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = cvClone(val)
		}
		return out
	case []map[string]any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = cvClone(val)
		}
		return out
	}
	return v
}

func cvCloneObject(m map[string]any) map[string]any {
	c, _ := cvClone(m).(map[string]any)
	return c
}

// cvPyTypeName is Python's type(value).__name__ for a JSON value.
func cvPyTypeName(v any) string {
	switch x := v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case []any:
		return "list"
	case map[string]any:
		return "dict"
	case json.Number:
		if _, err := x.Int64(); err == nil {
			return "int"
		}
		return "float"
	case float64:
		return "float"
	case int, int64, int32:
		return "int"
	}
	return "object"
}

// cvPyNumber renders a number as Python prints it.
func cvPyNumber(v any) string {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return strconv.FormatInt(i, 10)
		}
		f, err := x.Float64()
		if err != nil {
			return x.String()
		}
		return cvPyFloat(f)
	case float64:
		return cvPyFloat(x)
	case float32:
		return cvPyFloat(float64(x))
	}
	if i, ok := cvInteger(v); ok {
		return strconv.FormatInt(i, 10)
	}
	return ""
}

func cvPyFloat(f float64) string {
	if math.IsInf(f, 1) {
		return "inf"
	}
	if math.IsInf(f, -1) {
		return "-inf"
	}
	if math.IsNaN(f) {
		return "nan"
	}
	abs := math.Abs(f)
	if abs != 0 && (abs >= 1e16 || abs < 1e-4) {
		s := strconv.FormatFloat(f, 'e', -1, 64)
		mant, exp, _ := strings.Cut(s, "e")
		sign := exp[0]
		digits := strings.TrimLeft(exp[1:], "0")
		if len(digits) < 2 {
			digits = strings.Repeat("0", 2-len(digits)) + digits
		}
		return mant + "e" + string(sign) + digits
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// cvPyRepr is Python's repr() of a JSON value, used where LiteLLM formats a value into a message.
func cvPyRepr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return cvPyStrRepr(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = cvPyRepr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		keys := cvReprKeys(x)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = cvPyStrRepr(k) + ": " + cvPyRepr(x[k])
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	if cvIsNumber(v) {
		return cvPyNumber(v)
	}
	return ""
}

// cvReprKeys orders a dict's keys for cvPyRepr. Python prints insertion order, which a decoded
// map[string]any no longer has: "role" and "type" (which OpenAI messages and content parts put
// first) come first, the rest sorted.
func cvReprKeys(m map[string]any) []string {
	var keys []string
	for _, first := range []string{"role", "type"} {
		if _, ok := m[first]; ok {
			keys = append(keys, first)
		}
	}
	for _, k := range cvSortedKeys(m) {
		if k != "role" && k != "type" {
			keys = append(keys, k)
		}
	}
	return keys
}

func cvPyStrRepr(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, "\"") {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			b.WriteString(`\x`)
			b.WriteString(strconv.FormatInt(int64(r)+0x100, 16)[1:])
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

// cvPyStr is Python's str() of a JSON value.
func cvPyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return cvPyRepr(v)
}

// cvPyInt reads a Python int: an integral JSON number written without a fraction or exponent (or a
// Go integer), not a bool.
func cvPyInt(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case int:
		return int64(n), true
	case int64:
		return n, true
	case int32:
		return int64(n), true
	}
	return 0, false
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
	f, ok := cvFloat(v)
	return ok && f == 1
}

// cvGetOr is Python's m.get(key, def).
func cvGetOr(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}
