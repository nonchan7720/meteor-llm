package messagesbridge

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The helpers below reproduce how LiteLLM's Python code reads JSON values: Python truthiness, str(), repr()
// and json.dumps(). Go maps keep no key order, so wherever Python would follow insertion order the keys are
// sorted instead.

// mbTruthy is Python's bool(v) for a decoded JSON value.
func mbTruthy(v any) bool {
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
	default:
		if f, ok := mbNumber(v); ok {
			return f != 0
		}
		return true
	}
}

// mbNumber is v as a float when it is a JSON number (Python int or float, never bool).
func mbNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			// A literal too large for a float is still a number to Python.
			if strings.HasPrefix(string(x), "-") {
				return math.Inf(-1), true
			}
			return math.Inf(1), true
		}
		return f, true
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case uint64:
		return float64(x), true
	default:
		return 0, false
	}
}

// mbIsInt reports whether v is a JSON number Python decodes as an int.
func mbIsInt(v any) bool {
	switch x := v.(type) {
	case json.Number:
		return !strings.ContainsAny(string(x), ".eE")
	case int, int64, int32, uint64:
		return true
	default:
		return false
	}
}

// mbInt is Python's int(v) for a JSON number, truncating a float toward zero.
func mbInt(v any) (int64, bool) {
	if n, ok := v.(json.Number); ok && mbIsInt(n) {
		if i, err := n.Int64(); err == nil {
			return i, true
		}
	}
	f, ok := mbNumber(v)
	if !ok || math.IsInf(f, 0) || math.IsNaN(f) {
		return 0, false
	}
	return int64(f), true
}

// mbPyTypeName is type(v).__name__ for a decoded JSON value.
func mbPyTypeName(v any) string {
	switch v.(type) {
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
	}
	if mbIsInt(v) {
		return "int"
	}
	if _, ok := mbNumber(v); ok {
		return "float"
	}
	return fmt.Sprintf("%T", v)
}

// mbPyNumber is a JSON number as Python prints it: an int as is, a float in its shortest repr.
func mbPyNumber(v any) string {
	if mbIsInt(v) {
		if n, ok := v.(json.Number); ok {
			return string(n)
		}
		i, _ := mbInt(v)
		return strconv.FormatInt(i, 10)
	}
	f, _ := mbNumber(v)
	return mbPyFloat(f)
}

// mbPyFloat is Python's repr of a float.
func mbPyFloat(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	exp := strconv.FormatFloat(f, 'e', -1, 64)
	e, _ := strconv.Atoi(exp[strings.IndexByte(exp, 'e')+1:])
	if e < -4 || e >= 16 {
		return exp
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// mbPyStr is Python's str(v).
func mbPyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return mbPyRepr(v)
}

// mbPyRepr is Python's repr(v), the !r conversion of an f-string.
func mbPyRepr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return mbPyReprString(x)
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			parts = append(parts, mbPyRepr(item))
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		parts := make([]string, 0, len(x))
		for _, k := range slices.Sorted(maps.Keys(x)) {
			parts = append(parts, mbPyReprString(k)+": "+mbPyRepr(x[k]))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	if _, ok := mbNumber(v); ok {
		return mbPyNumber(v)
	}
	return fmt.Sprint(v)
}

// mbPyReprString is Python's repr of a str: single quotes unless only double quotes avoid escaping.
func mbPyReprString(s string) string {
	quote := byte('\'')
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch {
		case r == rune(quote) || r == '\\':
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

// mbPyDumps is Python's json.dumps(v) with its defaults: ", " and ": " separators and ASCII-only output.
func mbPyDumps(v any) string {
	var b strings.Builder
	mbPyDumpsTo(&b, v)
	return b.String()
}

func mbPyDumpsTo(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case string:
		mbPyDumpsString(b, x)
	case []any:
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			mbPyDumpsTo(b, item)
		}
		b.WriteByte(']')
	case map[string]any:
		b.WriteByte('{')
		for i, k := range slices.Sorted(maps.Keys(x)) {
			if i > 0 {
				b.WriteString(", ")
			}
			mbPyDumpsString(b, k)
			b.WriteString(": ")
			mbPyDumpsTo(b, x[k])
		}
		b.WriteByte('}')
	default:
		if _, ok := mbNumber(v); ok {
			s := mbPyNumber(v)
			switch s {
			case "inf":
				s = "Infinity"
			case "-inf":
				s = "-Infinity"
			case "nan":
				s = "NaN"
			}
			b.WriteString(s)
			return
		}
		mbPyDumpsString(b, fmt.Sprint(v))
	}
}

func mbPyDumpsString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r >= 0x20 && r < 0x7f:
				b.WriteRune(r)
			case r > 0xffff:
				r -= 0x10000
				fmt.Fprintf(b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
			default:
				fmt.Fprintf(b, `\u%04x`, r)
			}
		}
	}
	b.WriteByte('"')
}

// mbDeepCopy copies a decoded JSON value, so the output never shares a map or slice with the input.
func mbDeepCopy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = mbDeepCopy(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = mbDeepCopy(val)
		}
		return out
	default:
		return v
	}
}

// mbGet is Python's mapping.get(key, fallback).
func mbGet(m map[string]any, key string, fallback any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return fallback
}

// mbMap is v as a JSON object, or nil.
func mbMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// mbList is v as a JSON array, or nil.
func mbList(v any) []any {
	l, _ := v.([]any)
	return l
}

// mbMaps is the JSON objects of a JSON array, others skipped.
func mbMaps(v any) []map[string]any {
	var out []map[string]any
	for _, item := range mbList(v) {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// mbFirstRunes is s[:n] in Python, which counts code points.
func mbFirstRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}
