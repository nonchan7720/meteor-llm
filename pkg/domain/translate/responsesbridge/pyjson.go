package responsesbridge

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

// Python json.dumps, which LiteLLM uses to write tool-call arguments, encrypted reasoning and schema
// notes. Object keys come out sorted (a decoded Go map has no order), except that the fields of a
// thinking block keep Anthropic's order so encoded thinking matches what LiteLLM writes.

var rbThinkingKeyOrder = []string{"type", "thinking", "signature", "data"}

// rbPyDumps is json.dumps(v) (separators ", " and ": ", ensure_ascii).
func rbPyDumps(v any) string {
	var b strings.Builder
	rbWritePyJSON(&b, v, ", ", ": ", true)
	return b.String()
}

// rbPyDumpsCompact is json.dumps(v, separators=(",", ":")).
func rbPyDumpsCompact(v any) string {
	var b strings.Builder
	rbWritePyJSON(&b, v, ",", ":", true)
	return b.String()
}

// rbPydanticJSON is pydantic's model_dump_json: compact and UTF-8 (no ASCII escaping).
func rbPydanticJSON(v any) string {
	var b strings.Builder
	rbWritePyJSON(&b, v, ",", ":", false)
	return b.String()
}

func rbSortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func rbObjectKeyOrder(m map[string]any) []string {
	t, _ := m["type"].(string)
	if t != "thinking" && t != "redacted_thinking" {
		return rbSortedKeys(m)
	}
	keys := make([]string, 0, len(m))
	for _, k := range rbThinkingKeyOrder {
		if _, ok := m[k]; ok {
			keys = append(keys, k)
		}
	}
	for _, k := range rbSortedKeys(m) {
		if !slices.Contains(rbThinkingKeyOrder, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

func rbWritePyJSON(b *strings.Builder, v any, itemSep, keySep string, ascii bool) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		rbWritePyJSONString(b, x, ascii)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(itemSep)
			}
			rbWritePyJSON(b, e, itemSep, keySep, ascii)
		}
		b.WriteByte(']')
	case []map[string]any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(itemSep)
			}
			rbWritePyJSON(b, e, itemSep, keySep, ascii)
		}
		b.WriteByte(']')
	case map[string]any:
		b.WriteByte('{')
		for i, k := range rbObjectKeyOrder(x) {
			if i > 0 {
				b.WriteString(itemSep)
			}
			rbWritePyJSONString(b, k, ascii)
			b.WriteString(keySep)
			rbWritePyJSON(b, x[k], itemSep, keySep, ascii)
		}
		b.WriteByte('}')
	case json.Number:
		// A number no float holds keeps its text, as LiteLLM's SourceNumber does.
		b.WriteString(rbPyNumber(x))
	default:
		if rbIsNumber(v) {
			if f, ok := v.(float64); ok {
				if i, ok := rbInteger(f); ok {
					b.WriteString(strconv.FormatInt(i, 10))
					return
				}
			}
			b.WriteString(rbPyNumber(v))
			return
		}
		b.WriteString("null")
	}
}

func rbWritePyJSONString(b *strings.Builder, s string, ascii bool) {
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
			case r < 0x20:
				rbWriteUnicodeEscape(b, r)
			case r > 0x7e && ascii:
				if r > 0xffff {
					hi, lo := utf16.EncodeRune(r)
					rbWriteUnicodeEscape(b, hi)
					rbWriteUnicodeEscape(b, lo)
				} else {
					rbWriteUnicodeEscape(b, r)
				}
			default:
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

func rbWriteUnicodeEscape(b *strings.Builder, r rune) {
	h := strconv.FormatInt(int64(r), 16)
	b.WriteString(`\u`)
	b.WriteString(strings.Repeat("0", 4-len(h)))
	b.WriteString(h)
}
