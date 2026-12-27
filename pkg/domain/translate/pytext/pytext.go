// Package pytext writes values as LiteLLM's Python code turns them into text: str(), repr(),
// json.dumps and pydantic's JSON. LiteLLM puts such text in what it sends (a tool result's content, a
// tool call's arguments, encoded reasoning), so meteor-llm writes the same bytes. It is for that
// content only; meteor-llm's own messages do not use it.
package pytext

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// Number renders a number as Python prints it.
func Number(v any) string {
	switch x := v.(type) {
	case json.Number:
		if jsonvalue.IsInt(x) {
			return string(x)
		}
		f, err := x.Float64()
		if err != nil {
			return x.String()
		}
		return FloatRepr(f)
	case float64:
		return FloatRepr(x)
	case float32:
		return FloatRepr(float64(x))
	}
	if i, ok := jsonvalue.Integer(v); ok {
		return strconv.FormatInt(i, 10)
	}
	return ""
}

// FloatRepr is repr() of a Python float: the shortest form that reads back, with ".0" on an
// integral value and an exponent outside 1e-4 to 1e16.
func FloatRepr(f float64) string {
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

// OrjsonFloat is how orjson writes a float, as LiteLLM's proxy serializes the events of a stream:
// the shortest form that reads back, with ".0" on an integral value, and an exponent (signed,
// unpadded: 1e-7, 1e+16) outside 1e-5 to 1e16.
func OrjsonFloat(f float64) string {
	abs := math.Abs(f)
	if abs != 0 && (abs >= 1e16 || abs < 1e-5) {
		s := strconv.FormatFloat(f, 'e', -1, 64)
		mant, exp, _ := strings.Cut(s, "e")
		return mant + "e" + exp[:1] + strings.TrimLeft(exp[1:], "0")
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

// Repr is Python's repr() of a JSON value, used where LiteLLM formats a value into a message;
// dict keys come out sorted.
func Repr(v any) string {
	return reprWith(v, jsonvalue.SortedKeys)
}

// ReprOrdered is Repr with the dict keys of order first, in that order.
func ReprOrdered(v any, order []string) string {
	return reprWith(v, func(m map[string]any) []string {
		keys := jsonvalue.SortedKeys(m)
		rank := func(k string) int {
			if i := slices.Index(order, k); i >= 0 {
				return i
			}
			return len(order)
		}
		slices.SortStableFunc(keys, func(a, b string) int { return rank(a) - rank(b) })
		return keys
	})
}

// reprWith is Repr with dict keys in the order keys gives (Python prints insertion order, which
// a decoded map no longer has).
func reprWith(v any, keys func(map[string]any) []string) string {
	switch x := v.(type) {
	case nil:
		return "None"
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return StrRepr(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = reprWith(e, keys)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		order := keys(x)
		parts := make([]string, len(order))
		for i, k := range order {
			parts[i] = StrRepr(k) + ": " + reprWith(x[k], keys)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	if jsonvalue.IsNumber(v) {
		return Number(v)
	}
	return ""
}

// StrRepr is repr() of a Python str: single quotes unless only double quotes are free, with the
// escapes of a character str.isprintable() refuses. What is printable is Python's table
// (printable_gen.go), not Go's: the two follow different Unicode versions.
func StrRepr(s string) string {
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
		case r < utf8.RuneSelf || unicode.Is(pythonPrintable, r):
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

// Str is Python's str() of a JSON value.
func Str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return Repr(v)
}

// Int reads a value Python holds as an int: an integral number written without a fraction or exponent.
// A float, even an integral one, is not an int.
func Int(v any) (int64, bool) {
	if _, ok := v.(float64); ok {
		return 0, false
	}
	return jsonvalue.Integer(v)
}

// isSpace is Python's str.isspace() for one character.
func isSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// Strip is Python's str.strip().
func Strip(s string) string {
	return strings.TrimFunc(s, isSpace)
}

// RStrip is Python's str.rstrip().
func RStrip(s string) string {
	return strings.TrimRightFunc(s, isSpace)
}
