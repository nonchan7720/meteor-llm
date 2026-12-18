// Package jsonvalue reads the loosely typed JSON bodies the translations work on (decoded with
// UseNumber).
package jsonvalue

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Helpers to read the loosely typed JSON bodies (decoded with UseNumber, so numbers are
// json.Number; float64 and Go integers are accepted too).

// Object is v as a JSON object, if it is one.
func Object(v any) (map[string]any, bool) {
	m, ok := v.(map[string]any)
	return m, ok
}

// Array is v as a JSON array, if it is one.
func Array(v any) ([]any, bool) {
	l, ok := v.([]any)
	return l, ok
}

// Text is v as a JSON string, if it is one.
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

// IsNumber reports whether v is a JSON number.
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

// CloneObject is a deep copy of a JSON object.
func CloneObject(m map[string]any) map[string]any {
	c, _ := Clone(m).(map[string]any)
	return c
}

// JSONType names the JSON type of a decoded value, for messages: null, boolean, string, number,
// array or object.
func JSONType(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	case json.Number, float64, float32, int, int64, int32, uint64:
		return "number"
	}
	return "unknown"
}

// SortedKeys are the keys of m, sorted.
func SortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
