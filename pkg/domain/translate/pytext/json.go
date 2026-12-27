package pytext

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// Python json.dumps, which LiteLLM uses to write tool-call arguments, encrypted reasoning and schema
// notes. Object keys come out sorted (a decoded Go map has no order), except that the fields of a
// thinking block keep Anthropic's order so encoded thinking matches what LiteLLM writes.

var thinkingKeyOrder = []string{"type", "thinking", "signature", "data"}

// Dumps is json.dumps(v) (separators ", " and ": ", ensure_ascii).
func Dumps(v any) string {
	var b strings.Builder
	EncodeJSON(&b, v, ", ", ": ", true)
	return b.String()
}

// DumpsInOrder is Dumps(v) with the keys of its objects in the order the value at path in the JSON object raw
// has them, as Python's dicts keep them; the keys raw does not have come after.
func DumpsInOrder(v any, raw []byte, path ...string) string {
	var b strings.Builder
	encodeJSON(&b, v, orderAt(raw, path), ", ", ": ", true)
	return b.String()
}

// DumpsCompact is json.dumps(v, separators=(",", ":")).
func DumpsCompact(v any) string {
	var b strings.Builder
	EncodeJSON(&b, v, ",", ":", true)
	return b.String()
}

// PydanticJSON is pydantic's model_dump_json: compact and UTF-8 (no ASCII escaping).
func PydanticJSON(v any) string {
	var b strings.Builder
	EncodeJSON(&b, v, ",", ":", false)
	return b.String()
}

func objectKeyOrder(m map[string]any) []string {
	t, _ := m["type"].(string)
	if t != "thinking" && t != "redacted_thinking" {
		return jsonvalue.SortedKeys(m)
	}
	keys := make([]string, 0, len(m))
	for _, k := range thinkingKeyOrder {
		if _, ok := m[k]; ok {
			keys = append(keys, k)
		}
	}
	for _, k := range jsonvalue.SortedKeys(m) {
		if !slices.Contains(thinkingKeyOrder, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

// EncodeJSON writes v as json.dumps does, with the separators given; ascii escapes every
// character outside ASCII (ensure_ascii).
func EncodeJSON(b *strings.Builder, v any, itemSep, keySep string, ascii bool) {
	encodeJSON(b, v, nil, itemSep, keySep, ascii)
}

// encodeJSON is EncodeJSON with the keys of objects in the order given.
func encodeJSON(b *strings.Builder, v any, order *keyOrder, itemSep, keySep string, ascii bool) {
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
		writeString(b, x, ascii)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(itemSep)
			}
			encodeJSON(b, e, order.item(i), itemSep, keySep, ascii)
		}
		b.WriteByte(']')
	case []map[string]any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(itemSep)
			}
			encodeJSON(b, e, order.item(i), itemSep, keySep, ascii)
		}
		b.WriteByte(']')
	case map[string]any:
		b.WriteByte('{')
		for i, k := range order.of(x) {
			if i > 0 {
				b.WriteString(itemSep)
			}
			writeString(b, k, ascii)
			b.WriteString(keySep)
			encodeJSON(b, x[k], order.member(k), itemSep, keySep, ascii)
		}
		b.WriteByte('}')
	case json.Number:
		// A number no float holds keeps its text, as LiteLLM's SourceNumber does.
		b.WriteString(Number(x))
	default:
		if jsonvalue.IsNumber(v) {
			if f, ok := v.(float64); ok {
				if i, ok := jsonvalue.Integer(f); ok {
					b.WriteString(strconv.FormatInt(i, 10))
					return
				}
			}
			b.WriteString(Number(v))
			return
		}
		b.WriteString("null")
	}
}

func writeString(b *strings.Builder, s string, ascii bool) {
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
