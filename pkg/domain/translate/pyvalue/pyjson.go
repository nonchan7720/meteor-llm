package pyvalue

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

var thinkingKeyOrder = []string{"type", "thinking", "signature", "data"}

// PyDumps is json.dumps(v) (separators ", " and ": ", ensure_ascii).
func PyDumps(v any) string {
	var b strings.Builder
	WritePyJSON(&b, v, ", ", ": ", true)
	return b.String()
}

// PyDumpsCompact is json.dumps(v, separators=(",", ":")).
func PyDumpsCompact(v any) string {
	var b strings.Builder
	WritePyJSON(&b, v, ",", ":", true)
	return b.String()
}

// PydanticJSON is pydantic's model_dump_json: compact and UTF-8 (no ASCII escaping).
func PydanticJSON(v any) string {
	var b strings.Builder
	WritePyJSON(&b, v, ",", ":", false)
	return b.String()
}

func SortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func ObjectKeyOrder(m map[string]any) []string {
	t, _ := m["type"].(string)
	if t != "thinking" && t != "redacted_thinking" {
		return SortedKeys(m)
	}
	keys := make([]string, 0, len(m))
	for _, k := range thinkingKeyOrder {
		if _, ok := m[k]; ok {
			keys = append(keys, k)
		}
	}
	for _, k := range SortedKeys(m) {
		if !slices.Contains(thinkingKeyOrder, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

func WritePyJSON(b *strings.Builder, v any, itemSep, keySep string, ascii bool) {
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
		writePyJSONString(b, x, ascii)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(itemSep)
			}
			WritePyJSON(b, e, itemSep, keySep, ascii)
		}
		b.WriteByte(']')
	case []map[string]any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(itemSep)
			}
			WritePyJSON(b, e, itemSep, keySep, ascii)
		}
		b.WriteByte(']')
	case map[string]any:
		b.WriteByte('{')
		for i, k := range ObjectKeyOrder(x) {
			if i > 0 {
				b.WriteString(itemSep)
			}
			writePyJSONString(b, k, ascii)
			b.WriteString(keySep)
			WritePyJSON(b, x[k], itemSep, keySep, ascii)
		}
		b.WriteByte('}')
	case json.Number:
		// A number no float holds keeps its text, as LiteLLM's SourceNumber does.
		b.WriteString(PyNumber(x))
	default:
		if IsNumber(v) {
			if f, ok := v.(float64); ok {
				if i, ok := Integer(f); ok {
					b.WriteString(strconv.FormatInt(i, 10))
					return
				}
			}
			b.WriteString(PyNumber(v))
			return
		}
		b.WriteString("null")
	}
}

func writePyJSONString(b *strings.Builder, s string, ascii bool) {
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
				writeUnicodeEscape(b, r)
			case r > 0x7e && ascii:
				if r > 0xffff {
					hi, lo := utf16.EncodeRune(r)
					writeUnicodeEscape(b, hi)
					writeUnicodeEscape(b, lo)
				} else {
					writeUnicodeEscape(b, r)
				}
			default:
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

func writeUnicodeEscape(b *strings.Builder, r rune) {
	h := strconv.FormatInt(int64(r), 16)
	b.WriteString(`\u`)
	b.WriteString(strings.Repeat("0", 4-len(h)))
	b.WriteString(h)
}
