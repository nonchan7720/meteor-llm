// Package pyvalue reads the loosely typed JSON bodies the translations work on, and writes values
// as Python (and so LiteLLM) writes them: repr(), str(), json.dumps.
package pyvalue

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Helpers to read the loosely typed JSON bodies (decoded with UseNumber, so numbers are
// json.Number; float64 and Go integers are accepted too).

func Object(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

func Array(v any) ([]any, bool) {
	l, ok := v.([]any)
	return l, ok
}

func Text(v any) (string, bool) {
	s, ok := v.(string)
	return s, ok
}

// Map is v as a JSON object, or nil.
func Map(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// List is v as a JSON array, or nil.
func List(v any) []any {
	l, _ := v.([]any)
	return l
}

// Maps is the JSON objects of a JSON array, others skipped.
func Maps(v any) []map[string]any {
	var out []map[string]any
	for _, item := range List(v) {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// Get is Python's mapping.get(key, fallback).
func Get(m map[string]any, key string, fallback any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return fallback
}

// FirstRunes is s[:n] in Python, which counts code points.
func FirstRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// TextOr returns v when it is a non-empty string, else def (Python's `v or def` on strings).
func TextOr(v any, def string) string {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return def
}

// Float is v as a float when it is a JSON number (Python int or float, never bool). A literal too
// large for a float is still a number to Python: it is an infinity here.
func Float(v any) (float64, bool) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		if err != nil {
			if _, bad := strconv.ParseFloat(string(n), 64); !errors.Is(bad, strconv.ErrRange) {
				return 0, false
			}
			if strings.HasPrefix(string(n), "-") {
				return math.Inf(-1), true
			}
			return math.Inf(1), true
		}
		return f, true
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
	case uint64:
		return float64(n), true
	}
	return 0, false
}

// IsInt reports whether v is a JSON number Python decodes as an int (written without a fraction or
// exponent, of any size).
func IsInt(v any) bool {
	switch x := v.(type) {
	case json.Number:
		return !strings.ContainsAny(string(x), ".eE")
	case int, int64, int32, uint64:
		return true
	}
	return false
}

// Trunc is Python's int(v) for a JSON number: a float is truncated toward zero.
func Trunc(v any) (int64, bool) {
	if n, ok := v.(json.Number); ok && IsInt(n) {
		if i, err := n.Int64(); err == nil {
			return i, true
		}
	}
	f, ok := Float(v)
	if !ok || math.IsInf(f, 0) || math.IsNaN(f) {
		return 0, false
	}
	return int64(f), true
}

// Integer reads an integral number (Python int).
func Integer(v any) (int64, bool) {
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

func IsNumber(v any) bool {
	_, ok := Float(v)
	return ok
}

// Truthy is Python's truthiness of a JSON value.
func Truthy(v any) bool {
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
	if f, ok := Float(v); ok {
		return f != 0
	}
	return true
}

// Clone deep-copies maps and slices so the caller's input is never mutated.
func Clone(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = Clone(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = Clone(val)
		}
		return out
	case []map[string]any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = Clone(val)
		}
		return out
	}
	return v
}

func CloneObject(m map[string]any) map[string]any {
	c, _ := Clone(m).(map[string]any)
	return c
}

// PyTypeName is Python's type(value).__name__ for a JSON value.
func PyTypeName(v any) string {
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
		if IsInt(x) {
			return "int"
		}
		return "float"
	case float64, float32:
		return "float"
	case int, int64, int32, uint64:
		return "int"
	}
	return "object"
}

// PyNumber renders a number as Python prints it.
func PyNumber(v any) string {
	switch x := v.(type) {
	case json.Number:
		if IsInt(x) {
			return string(x)
		}
		f, err := x.Float64()
		if err != nil {
			return x.String()
		}
		return PyFloat(f)
	case float64:
		return PyFloat(x)
	case float32:
		return PyFloat(float64(x))
	}
	if i, ok := Integer(v); ok {
		return strconv.FormatInt(i, 10)
	}
	return ""
}

func PyFloat(f float64) string {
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

// PyRepr is Python's repr() of a JSON value, used where LiteLLM formats a value into a message;
// dict keys come out sorted.
func PyRepr(v any) string {
	return PyReprWith(v, SortedKeys)
}

// PyReprWith is PyRepr with dict keys in the order keys gives (Python prints insertion order, which
// a decoded map no longer has).
func PyReprWith(v any, keys func(map[string]any) []string) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return PyStrRepr(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = PyReprWith(e, keys)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		order := keys(x)
		parts := make([]string, len(order))
		for i, k := range order {
			parts[i] = PyStrRepr(k) + ": " + PyReprWith(x[k], keys)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	if IsNumber(v) {
		return PyNumber(v)
	}
	return ""
}

func PyStrRepr(s string) string {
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
			fmt.Fprintf(&b, `\x%02x`, r)
		case r < utf8.RuneSelf || unicode.IsPrint(r):
			b.WriteRune(r)
		case r <= 0xff:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r <= 0xffff:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}

// PyStr is Python's str() of a JSON value.
func PyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return PyRepr(v)
}

// PyInt reads a value Python holds as an int: an integral number written without a fraction or exponent.
// A float, even an integral one, is not an int.
func PyInt(v any) (int64, bool) {
	if _, ok := v.(float64); ok {
		return 0, false
	}
	return Integer(v)
}

// pyIsSpace is Python's str.isspace() for one character.
func pyIsSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// PyStrip is Python's str.strip().
func PyStrip(s string) string {
	return strings.TrimFunc(s, pyIsSpace)
}

// PyRStrip is Python's str.rstrip().
func PyRStrip(s string) string {
	return strings.TrimRightFunc(s, pyIsSpace)
}
