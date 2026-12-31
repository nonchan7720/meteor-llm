package cachereplay

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// A decoded JSON value keeps the order of its objects' members, as the Python dicts and pydantic
// models LiteLLM writes its events from do: a value is an object, a []any, a string, a json.Number,
// a bool or nil.

// member is one member of an object.
type member struct {
	key string
	val any
}

// object is a JSON object in the order of its members.
type object []member

func (o object) get(key string) (any, bool) {
	for _, m := range o {
		if m.key == key {
			return m.val, true
		}
	}
	return nil, false
}

// value is the member key's value, nil when there is none.
func (o object) value(key string) any {
	v, _ := o.get(key)
	return v
}

func (o object) has(key string) bool {
	_, ok := o.get(key)
	return ok
}

// with is o with key set to val: in its place when o has it, last otherwise (a Python dict's update).
func (o object) with(key string, val any) object {
	out := make(object, len(o), len(o)+1)
	copy(out, o)
	for i, m := range out {
		if m.key == key {
			out[i].val = val
			return out
		}
	}
	return append(out, member{key, val})
}

// without is o without the members whose keys drop gives.
func (o object) without(drop func(string) bool) object {
	out := make(object, 0, len(o))
	for _, m := range o {
		if !drop(m.key) {
			out = append(out, m)
		}
	}
	return out
}

func asObject(v any) (object, bool) {
	o, ok := v.(object)
	return o, ok
}

func asArray(v any) ([]any, bool) {
	a, ok := v.([]any)
	return a, ok
}

// text is v when it is a string, "" otherwise: str(v or "") of a string value.
func text(v any) string {
	s, _ := v.(string)
	return s
}

// errNotObject is a stored response that is not a JSON object.
var errNotObject = errors.New("the stored response is not a JSON object")

// decodeObject decodes a JSON object, keeping the order of its members.
func decodeObject(data []byte) (object, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the stored response has data after its JSON value")
	}
	o, ok := v.(object)
	if !ok {
		return nil, errNotObject
	}
	return o, nil
}

// maxDepth is how deep a value may nest, as in encoding/json: Decoder.Token itself has no limit, and
// a stack that overflows ends the whole process.
const maxDepth = 10000

func decodeValue(dec *json.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errors.New("the JSON value nests too deeply")
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			o := object{}
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return nil, err
				}
				v, err := decodeValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				key, _ := k.(string)
				// a key given twice keeps its first place and its last value, as a Python dict does
				o = o.with(key, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return o, nil
		case '[':
			a := []any{}
			for dec.More() {
				v, err := decodeValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return a, nil
		}
		return nil, errors.New("unexpected JSON delimiter " + t.String())
	default:
		return t, nil
	}
}

// dropNulls is v without the null members of its objects, at every depth (pydantic's
// exclude_none on a model whose nested values are models); the members named by keep are left as
// they are (a dict field, which exclude_none does not enter).
func dropNulls(v any, keep func(string) bool) any {
	switch x := v.(type) {
	case object:
		out := make(object, 0, len(x))
		for _, m := range x {
			switch {
			case m.val == nil:
			case keep != nil && keep(m.key):
				out = append(out, m)
			default:
				out = append(out, member{m.key, dropNulls(m.val, keep)})
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = dropNulls(e, keep)
		}
		return out
	}
	return v
}

// dropTopNulls is o without its null members (exclude_none on a model whose nested values are
// dicts).
func dropTopNulls(o object) object {
	return o.without(func(k string) bool { return o.value(k) == nil })
}

// encoding is how a value is written.
type encoding struct {
	// ascii escapes every character outside ASCII (json.dumps' ensure_ascii)
	ascii bool
	// float writes a float
	float func(float64) string
}

// pydantic is how LiteLLM's proxy writes the chunks and events of a stream (pydantic's
// model_dump_json and orjson): compact, UTF-8, floats in their shortest form.
var pydantic = encoding{float: pytext.OrjsonFloat}

// pythonJSON is Python's json.dumps(v, separators=(",", ":")).
var pythonJSON = encoding{ascii: true, float: pytext.FloatRepr}

func (e encoding) encode(v any) []byte {
	var b strings.Builder
	e.write(&b, v)
	return []byte(b.String())
}

func (e encoding) write(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case string:
		e.writeString(b, x)
	case json.Number:
		b.WriteString(e.number(x))
	case int:
		b.WriteString(strconv.Itoa(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case float64:
		b.WriteString(e.float(x))
	case []any:
		b.WriteByte('[')
		for i, el := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			e.write(b, el)
		}
		b.WriteByte(']')
	case object:
		b.WriteByte('{')
		for i, m := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			e.writeString(b, m.key)
			b.WriteByte(':')
			e.write(b, m.val)
		}
		b.WriteByte('}')
	default:
		b.WriteString("null")
	}
}

// number is n as Python reads and writes it back: an integer keeps its digits, a float is
// written by e.float.
func (e encoding) number(n json.Number) string {
	s := n.String()
	if !strings.ContainsAny(s, ".eE") {
		return s
	}
	f, err := n.Float64()
	if err != nil {
		return s
	}
	return e.float(f)
}

func (e encoding) writeString(b *strings.Builder, s string) {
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
				writeEscape(b, r)
			case e.ascii && r > 0x7e:
				if r > 0xffff {
					hi, lo := utf16.EncodeRune(r)
					writeEscape(b, hi)
					writeEscape(b, lo)
				} else {
					writeEscape(b, r)
				}
			default:
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

func writeEscape(b *strings.Builder, r rune) {
	h := strconv.FormatInt(int64(r), 16)
	b.WriteString(`\u` + strings.Repeat("0", 4-len(h)) + h)
}
