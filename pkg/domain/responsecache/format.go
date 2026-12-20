package responsecache

import (
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// str is Python's str() of a decoded value: a str as it is, anything else as repr() writes it.
func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	var b strings.Builder
	writeRepr(&b, v)
	return b.String()
}

// writeRepr writes Python's repr() of a decoded value: a dict's keys in insertion order, ", "
// between items and ": " after a key.
func writeRepr(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("None")
	case bool:
		if x {
			b.WriteString("True")
		} else {
			b.WriteString("False")
		}
	case pyInt:
		b.WriteString(string(x))
	case float64:
		b.WriteString(pytext.FloatRepr(x))
	case string:
		b.WriteString(pytext.StrRepr(x))
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			writeRepr(b, e)
		}
		b.WriteByte(']')
	case *object:
		b.WriteByte('{')
		for i, k := range x.keys {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(pytext.StrRepr(k))
			b.WriteString(": ")
			writeRepr(b, x.vals[i])
		}
		b.WriteByte('}')
	}
}

// truthy is Python's bool() of a decoded value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case pyInt:
		return x != "0"
	case float64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case *object:
		return x.len() > 0
	}
	return false
}

// or is Python's a or b or ...: the first truthy value, else the last.
func or(values ...any) any {
	for _, v := range values[:len(values)-1] {
		if truthy(v) {
			return v
		}
	}
	return values[len(values)-1]
}
