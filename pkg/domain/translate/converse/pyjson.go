package converse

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

var cvThinkingKeyOrder = []string{"type", "thinking", "signature", "data"}

// cvPyDumps is json.dumps(v) (separators ", " and ": ", ensure_ascii).
func cvPyDumps(v any) string {
	var b strings.Builder
	cvWritePyJSON(&b, v, ", ", ": ", true)
	return b.String()
}

func cvSortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func cvObjectKeyOrder(m map[string]any) []string {
	t, _ := m["type"].(string)
	if t != "thinking" && t != "redacted_thinking" {
		return cvSortedKeys(m)
	}
	keys := make([]string, 0, len(m))
	for _, k := range cvThinkingKeyOrder {
		if _, ok := m[k]; ok {
			keys = append(keys, k)
		}
	}
	for _, k := range cvSortedKeys(m) {
		if !slices.Contains(cvThinkingKeyOrder, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

func cvWritePyJSON(b *strings.Builder, v any, itemSep, keySep string, ascii bool) {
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
		cvWritePyJSONString(b, x, ascii)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(itemSep)
			}
			cvWritePyJSON(b, e, itemSep, keySep, ascii)
		}
		b.WriteByte(']')
	case []map[string]any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(itemSep)
			}
			cvWritePyJSON(b, e, itemSep, keySep, ascii)
		}
		b.WriteByte(']')
	case map[string]any:
		b.WriteByte('{')
		for i, k := range cvObjectKeyOrder(x) {
			if i > 0 {
				b.WriteString(itemSep)
			}
			cvWritePyJSONString(b, k, ascii)
			b.WriteString(keySep)
			cvWritePyJSON(b, x[k], itemSep, keySep, ascii)
		}
		b.WriteByte('}')
	case json.Number:
		// A number no float holds keeps its text, as LiteLLM's SourceNumber does.
		b.WriteString(cvPyNumber(x))
	default:
		if cvIsNumber(v) {
			if f, ok := v.(float64); ok {
				if i, ok := cvInteger(f); ok {
					b.WriteString(strconv.FormatInt(i, 10))
					return
				}
			}
			b.WriteString(cvPyNumber(v))
			return
		}
		b.WriteString("null")
	}
}

func cvWritePyJSONString(b *strings.Builder, s string, ascii bool) {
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
				cvWriteUnicodeEscape(b, r)
			case r > 0x7e && ascii:
				if r > 0xffff {
					hi, lo := utf16.EncodeRune(r)
					cvWriteUnicodeEscape(b, hi)
					cvWriteUnicodeEscape(b, lo)
				} else {
					cvWriteUnicodeEscape(b, r)
				}
			default:
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

func cvWriteUnicodeEscape(b *strings.Builder, r rune) {
	h := strconv.FormatInt(int64(r), 16)
	b.WriteString(`\u`)
	b.WriteString(strings.Repeat("0", 4-len(h)))
	b.WriteString(h)
}
