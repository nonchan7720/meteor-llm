package decisions

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// A decoded JSON value keeps the order of its objects' members, as the Python dicts LiteLLM works
// on do: a value is an object, a []any, a string, a json.Number, a bool or nil.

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

// value is the member key's value, nil when there is none (Python's dict.get).
func (o object) value(key string) any {
	v, _ := o.get(key)
	return v
}

// with is o with key set to val: in its place when o has it, last otherwise (a Python dict's
// item assignment).
func (o object) with(key string, val any) object {
	for i, m := range o {
		if m.key == key {
			out := make(object, len(o))
			copy(out, o)
			out[i].val = val
			return out
		}
	}
	return append(slices.Clip(o), member{key, val})
}

// decode decodes one JSON value, keeping the order of the members of its objects. A key given
// twice keeps its first place and its last value, as Python's JSON parsers build a dict. The text
// must be UTF-8 and its escapes whole characters: a lone surrogate (\ud800) fails, as it does in
// pydantic's parser.
func decode(data []byte) (any, error) { return parseJSON(data, false) }

// decodeLax is decode that also reads NaN, Infinity and -Infinity, as pydantic's JSON parser
// does (a pyNumber).
func decodeLax(data []byte) (any, error) { return parseJSON(data, true) }

var errSyntax = errors.New("invalid JSON")

func parseJSON(data []byte, nonFinite bool) (any, error) {
	if !utf8.Valid(data) {
		return nil, errSyntax
	}
	p := &parser{data: data, nonFinite: nonFinite}
	v, err := p.value(0)
	if err != nil {
		return nil, err
	}
	if p.skipSpace(); p.pos != len(p.data) {
		return nil, errSyntax
	}
	return v, nil
}

// maxDepth bounds the nesting of a JSON value, as encoding/json does.
const maxDepth = 10000

type parser struct {
	data      []byte
	pos       int
	nonFinite bool
}

func (p *parser) skipSpace() {
	for p.pos < len(p.data) {
		switch p.data[p.pos] {
		case ' ', '\t', '\n', '\r':
			p.pos++
		default:
			return
		}
	}
}

func (p *parser) literal(text string) bool {
	if bytes.HasPrefix(p.data[p.pos:], []byte(text)) {
		p.pos += len(text)
		return true
	}
	return false
}

// value reads a JSON value whose containers are depth deep: an object or an array opens one more,
// and at most maxDepth may be open.
func (p *parser) value(depth int) (any, error) {
	p.skipSpace()
	if p.pos == len(p.data) {
		return nil, errSyntax
	}
	switch c := p.data[p.pos]; {
	case (c == '{' || c == '[') && depth >= maxDepth:
		return nil, errSyntax
	case c == '{':
		return p.object(depth)
	case c == '[':
		return p.array(depth)
	case c == '"':
		return p.string()
	case p.literal("true"):
		return true, nil
	case p.literal("false"):
		return false, nil
	case p.literal("null"):
		return nil, nil
	case p.nonFinite && p.literal("NaN"):
		return pyNumber(math.NaN()), nil
	case p.nonFinite && p.literal("Infinity"):
		return pyNumber(math.Inf(1)), nil
	case p.nonFinite && p.literal("-Infinity"):
		return pyNumber(math.Inf(-1)), nil
	case c == '-' || c >= '0' && c <= '9':
		return p.number()
	}
	return nil, errSyntax
}

func (p *parser) object(depth int) (any, error) {
	p.pos++
	o := object{}
	p.skipSpace()
	if p.literal("}") {
		return o, nil
	}
	index := map[string]int{} // a member's place in o, so that a large object takes linear time
	for {
		p.skipSpace()
		if p.pos == len(p.data) || p.data[p.pos] != '"' {
			return nil, errSyntax
		}
		key, err := p.string()
		if err != nil {
			return nil, err
		}
		if p.skipSpace(); !p.literal(":") {
			return nil, errSyntax
		}
		v, err := p.value(depth + 1)
		if err != nil {
			return nil, err
		}
		if i, ok := index[key]; ok {
			o[i].val = v
		} else {
			index[key] = len(o)
			o = append(o, member{key, v})
		}
		p.skipSpace()
		switch {
		case p.literal(","):
		case p.literal("}"):
			return o, nil
		default:
			return nil, errSyntax
		}
	}
}

func (p *parser) array(depth int) (any, error) {
	p.pos++
	a := []any{}
	p.skipSpace()
	if p.literal("]") {
		return a, nil
	}
	for {
		v, err := p.value(depth + 1)
		if err != nil {
			return nil, err
		}
		a = append(a, v)
		p.skipSpace()
		switch {
		case p.literal(","):
		case p.literal("]"):
			return a, nil
		default:
			return nil, errSyntax
		}
	}
}

// string reads a string; its \u escapes must be whole characters (a surrogate pair, not half of
// one).
func (p *parser) string() (string, error) {
	p.pos++
	var b strings.Builder
	for p.pos < len(p.data) {
		c := p.data[p.pos]
		switch {
		case c == '"':
			p.pos++
			return b.String(), nil
		case c < 0x20:
			return "", errSyntax
		case c != '\\':
			b.WriteByte(c)
			p.pos++
			continue
		}
		p.pos++
		if p.pos == len(p.data) {
			return "", errSyntax
		}
		e := p.data[p.pos]
		p.pos++
		switch e {
		case '"', '\\', '/':
			b.WriteByte(e)
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'u':
			r, ok := p.hex()
			if !ok {
				return "", errSyntax
			}
			if utf16.IsSurrogate(r) {
				if r >= 0xdc00 || !p.literal("\\u") {
					return "", errSyntax
				}
				lo, ok := p.hex()
				if !ok || lo < 0xdc00 || lo > 0xdfff {
					return "", errSyntax
				}
				r = utf16.DecodeRune(r, lo)
			}
			b.WriteRune(r)
		default:
			return "", errSyntax
		}
	}
	return "", errSyntax
}

func (p *parser) hex() (rune, bool) {
	if p.pos+4 > len(p.data) {
		return 0, false
	}
	n, err := strconv.ParseUint(string(p.data[p.pos:p.pos+4]), 16, 16)
	if err != nil {
		return 0, false
	}
	p.pos += 4
	return rune(n), true
}

// number reads a number as JSON writes one: -?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?
func (p *parser) number() (any, error) {
	start := p.pos
	digits := func() int {
		n := 0
		for p.pos < len(p.data) && p.data[p.pos] >= '0' && p.data[p.pos] <= '9' {
			p.pos++
			n++
		}
		return n
	}
	p.literal("-")
	switch n := digits(); {
	case n == 0:
		return nil, errSyntax
	case n > 1 && p.data[p.pos-n] == '0':
		return nil, errSyntax
	}
	if p.literal(".") && digits() == 0 {
		return nil, errSyntax
	}
	if p.pos < len(p.data) && (p.data[p.pos] == 'e' || p.data[p.pos] == 'E') {
		p.pos++
		if !p.literal("+") {
			p.literal("-")
		}
		if digits() == 0 {
			return nil, errSyntax
		}
	}
	return json.Number(p.data[start:p.pos]), nil
}

// fromGo is v, a value decoded by encoding/json (maps, []any, json.Number or float64), as a value
// of this package; the members of a map come out sorted, as it has lost their order.
func fromGo(v any) any {
	switch x := v.(type) {
	case object:
		return x
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		o := make(object, 0, len(x))
		for _, k := range keys {
			o = append(o, member{k, fromGo(x[k])})
		}
		return o
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = fromGo(e)
		}
		return out
	case float64:
		return json.Number(strconv.FormatFloat(x, 'g', -1, 64))
	case int:
		return json.Number(strconv.Itoa(x))
	case int64:
		return json.Number(strconv.FormatInt(x, 10))
	}
	return v
}

// isInt reports whether n is a number Python's JSON parsers read as an int (no fraction, no
// exponent).
func isInt(n json.Number) bool { return !strings.ContainsAny(string(n), ".eE") }

// pyFloat is the float Python reads n as; a literal too large for a float is an infinity.
func pyFloat(n json.Number) float64 {
	f, err := strconv.ParseFloat(string(n), 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return math.NaN()
	}
	return f
}

// intText is the text of the int n as Python writes it back: "-0" is 0.
func intText(n json.Number) string {
	var b big.Int
	if _, ok := b.SetString(string(n), 10); !ok {
		return string(n)
	}
	return b.String()
}

// pyNumber is a float value this package made (a pydantic float field), written as a float
// whatever its value.
type pyNumber float64

// infinite is the first number of v too large for a float.
func infinite(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		if !isInt(x) {
			f := pyFloat(x)
			return f, math.IsInf(f, 0)
		}
	case []any:
		for _, el := range x {
			if f, ok := infinite(el); ok {
				return f, true
			}
		}
	case object:
		for _, m := range x {
			if f, ok := infinite(m.val); ok {
				return f, true
			}
		}
	}
	return 0, false
}

// Unwritable reports whether v, a client's body or a value of it, has an integer beyond 64 bits (below int64
// or above uint64): orjson fails to write it, so LiteLLM's proxy, which logged and billed the call by then,
// answers 500.
func Unwritable(v any) bool {
	switch x := v.(type) {
	case json.Number:
		if !isInt(x) {
			return false
		}
		_, signed := strconv.ParseInt(string(x), 10, 64)
		_, unsigned := strconv.ParseUint(string(x), 10, 64)
		return signed != nil && unsigned != nil
	case []any:
		return slices.ContainsFunc(x, Unwritable)
	case object:
		return slices.ContainsFunc(x, func(m member) bool { return Unwritable(m.val) })
	case map[string]any:
		for _, m := range x {
			if Unwritable(m) {
				return true
			}
		}
	}
	return false
}

// style is how a value is written.
type style struct {
	// itemSep and keySep separate the items of a container and a key from its value
	itemSep, keySep string
	// ascii escapes every character outside ASCII (json.dumps' ensure_ascii)
	ascii bool
	// float writes a finite float
	float func(float64) string
	// nonFinite writes an infinity or NaN
	nonFinite func(float64) string
}

func pythonNonFinite(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case f > 0:
		return "Infinity"
	}
	return "-Infinity"
}

// jsonNonFinite writes an infinity as a JSON number that overflows a float to it; NaN as null.
func jsonNonFinite(f float64) string {
	switch {
	case math.IsNaN(f):
		return "null"
	case f > 0:
		return "1e999"
	}
	return "-1e999"
}

var (
	// pyDumps is Python's json.dumps(v): ", " and ": ", ASCII only.
	pyDumps = style{itemSep: ", ", keySep: ": ", ascii: true, float: pytext.FloatRepr, nonFinite: pythonNonFinite}
	// httpxJSON is how httpx writes a json= body: json.dumps(v, ensure_ascii=False,
	// separators=(",", ":"), allow_nan=False); see infinite.
	httpxJSON = style{itemSep: ",", keySep: ":", float: pytext.FloatRepr, nonFinite: pythonNonFinite}
	// stateJSON is httpxJSON with an infinity written as a number JSON can hold, too large for a
	// float (a state comes from JSON, so it holds no NaN; one is written as null).
	stateJSON = style{itemSep: ",", keySep: ":", float: pytext.FloatRepr, nonFinite: jsonNonFinite}
	// orjsonStyle is how LiteLLM's proxy writes the response (ORJSONResponse): compact, UTF-8,
	// floats in orjson's shortest form, an infinity or NaN as null.
	orjsonStyle = style{itemSep: ",", keySep: ":", float: pytext.OrjsonFloat,
		nonFinite: func(float64) string { return "null" }}
)

func (s style) encode(v any) []byte {
	var b strings.Builder
	s.write(&b, v)
	return []byte(b.String())
}

func (s style) writeFloat(b *strings.Builder, f float64) {
	if math.IsInf(f, 0) || math.IsNaN(f) {
		b.WriteString(s.nonFinite(f))
		return
	}
	b.WriteString(s.float(f))
}

func (s style) write(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case string:
		s.writeString(b, x)
	case json.Number:
		if isInt(x) {
			b.WriteString(intText(x))
		} else {
			s.writeFloat(b, pyFloat(x))
		}
	case pyNumber:
		s.writeFloat(b, float64(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case []any:
		b.WriteByte('[')
		for i, el := range x {
			if i > 0 {
				b.WriteString(s.itemSep)
			}
			s.write(b, el)
		}
		b.WriteByte(']')
	case object:
		b.WriteByte('{')
		for i, m := range x {
			if i > 0 {
				b.WriteString(s.itemSep)
			}
			s.writeString(b, m.key)
			b.WriteString(s.keySep)
			s.write(b, m.val)
		}
		b.WriteByte('}')
	default:
		b.WriteString("null")
	}
}

func (s style) writeString(b *strings.Builder, str string) {
	b.WriteByte('"')
	for _, r := range str {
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
			case s.ascii && r > 0x7e:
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
