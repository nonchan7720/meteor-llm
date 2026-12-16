package messageschat

import (
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
)

// Helpers to read the loosely typed JSON bodies (decoded with UseNumber, so numbers are json.Number; float64 and Go
// integers are accepted too) the way LiteLLM's Python reads them.

func mcMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func mcList(v any) []any {
	l, _ := v.([]any)
	return l
}

func mcString(v any) string {
	s, _ := v.(string)
	return s
}

// mcGet is Python's dict.get(key, def).
func mcGet(m map[string]any, key string, def any) any {
	if v, ok := m[key]; ok {
		return v
	}
	return def
}

// mcOr is Python's `v or def`.
func mcOr(v, def any) any {
	if mcTruthy(v) {
		return v
	}
	return def
}

func mcFloat(v any) (float64, bool) {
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

// mcInt reads a Python int (an integral JSON number written without a fraction or exponent).
func mcInt(v any) (int64, bool) {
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

func mcIsNumber(v any) bool {
	_, ok := mcFloat(v)
	return ok
}

// mcTruthy is Python's truthiness of a JSON value.
func mcTruthy(v any) bool {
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
	if f, ok := mcFloat(v); ok {
		return f != 0
	}
	return true
}

// mcClone deep-copies maps and slices so the caller's input is never mutated.
func mcClone(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = mcClone(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = mcClone(val)
		}
		return out
	}
	return v
}

// mcCopy is Python's {**m}: a shallow copy.
func mcCopy(m map[string]any) map[string]any {
	out := make(map[string]any, len(m)+1)
	maps.Copy(out, m)
	return out
}

// mcWith is Python's {**m, key: value}.
func mcWith(m map[string]any, key string, value any) map[string]any {
	out := mcCopy(m)
	out[key] = value
	return out
}

// mcEqual compares two JSON values as Python's == does.
func mcEqual(a, b any) bool {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for k, v := range x {
			w, present := y[k]
			if !present || !mcEqual(v, w) {
				return false
			}
		}
		return true
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !mcEqual(x[i], y[i]) {
				return false
			}
		}
		return true
	}
	if mcIsNumber(a) && mcIsNumber(b) {
		fa, _ := mcFloat(a)
		fb, _ := mcFloat(b)
		return fa == fb
	}
	return a == b
}

// mcPyTypeName is Python's type(value).__name__ for a JSON value.
func mcPyTypeName(v any) string {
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
	case float64, float32:
		return "float"
	case int, int64, int32:
		return "int"
	}
	return "object"
}

// mcPyNumber renders a number as Python prints it.
func mcPyNumber(v any) string {
	if i, ok := mcInt(v); ok {
		return strconv.FormatInt(i, 10)
	}
	f, _ := mcFloat(v)
	switch {
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	case math.IsNaN(f):
		return "nan"
	}
	if abs := math.Abs(f); abs != 0 && (abs >= 1e16 || abs < 1e-4) {
		mant, exp, _ := strings.Cut(strconv.FormatFloat(f, 'e', -1, 64), "e")
		digits := strings.TrimLeft(exp[1:], "0")
		if len(digits) < 2 {
			digits = strings.Repeat("0", 2-len(digits)) + digits
		}
		return mant + "e" + exp[:1] + digits
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

func mcSortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// mcPyRepr is Python's repr() of a JSON value (object keys sorted).
func mcPyRepr(v any) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return mcPyStrRepr(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = mcPyRepr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		keys := mcSortedKeys(x)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = mcPyStrRepr(k) + ": " + mcPyRepr(x[k])
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	if mcIsNumber(v) {
		return mcPyNumber(v)
	}
	return ""
}

func mcPyStrRepr(s string) string {
	quote := '\''
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	var b strings.Builder
	b.WriteRune(quote)
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == quote:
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
	b.WriteRune(quote)
	return b.String()
}

// mcPyStr is Python's str() of a JSON value.
func mcPyStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return mcPyRepr(v)
}

// mcPyDumps is Python's json.dumps(v): separators ", " and ": ", ASCII only. Object keys come out sorted, since a
// decoded Go map keeps no order.
func mcPyDumps(v any) string {
	var b strings.Builder
	mcWritePyJSON(&b, v)
	return b.String()
}

func mcWritePyJSON(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case string:
		mcWritePyJSONString(b, x)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			mcWritePyJSON(b, e)
		}
		b.WriteByte(']')
	case map[string]any:
		b.WriteByte('{')
		for i, k := range mcSortedKeys(x) {
			if i > 0 {
				b.WriteString(", ")
			}
			mcWritePyJSONString(b, k)
			b.WriteString(": ")
			mcWritePyJSON(b, x[k])
		}
		b.WriteByte('}')
	default:
		if !mcIsNumber(v) {
			b.WriteString("null")
			return
		}
		if n, ok := v.(json.Number); ok {
			if f, err := n.Float64(); err != nil || math.IsInf(f, 0) {
				// A number no float holds keeps its text.
				b.WriteString(n.String())
				return
			}
		}
		switch s := mcPyNumber(v); s {
		case "inf":
			b.WriteString("Infinity")
		case "-inf":
			b.WriteString("-Infinity")
		case "nan":
			b.WriteString("NaN")
		default:
			b.WriteString(s)
		}
	}
}

func mcWritePyJSONString(b *strings.Builder, s string) {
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
			case r < 0x20, r > 0x7e && r <= 0xffff:
				mcWriteUnicodeEscape(b, r)
			case r > 0xffff:
				hi, lo := utf16.EncodeRune(r)
				mcWriteUnicodeEscape(b, hi)
				mcWriteUnicodeEscape(b, lo)
			default:
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

func mcWriteUnicodeEscape(b *strings.Builder, r rune) {
	h := strconv.FormatInt(int64(r), 16)
	b.WriteString(`\u`)
	b.WriteString(strings.Repeat("0", 4-len(h)))
	b.WriteString(h)
}

// mcPyIsSpace is Python's str.isspace() for one character.
func mcPyIsSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// mcPyStrip is Python's str.strip().
func mcPyStrip(s string) string {
	return strings.TrimFunc(s, mcPyIsSpace)
}

// mcPyRStrip is Python's str.rstrip().
func mcPyRStrip(s string) string {
	return strings.TrimRightFunc(s, mcPyIsSpace)
}

// mcIter is Python's iteration over a JSON value: a list's items, a str's characters, a dict's keys. Anything else
// raises TypeError.
func mcIter(value any) ([]any, error) {
	switch v := value.(type) {
	case []any:
		return v, nil
	case string:
		out := make([]any, 0, len(v))
		for _, r := range v {
			out = append(out, string(r))
		}
		return out, nil
	case map[string]any:
		keys := mcSortedKeys(v)
		out := make([]any, len(keys))
		for i, k := range keys {
			out[i] = k
		}
		return out, nil
	}
	return nil, mcNotIterable(value)
}
