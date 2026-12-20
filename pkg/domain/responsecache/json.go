package responsecache

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
)

// The values a body decodes to, as Python holds them once the proxy has read the body:
//   - nil (None), bool, string;
//   - pyInt, an int, written in decimal;
//   - float64, a float;
//   - []any, a list;
//   - *object, a dict, which keeps its keys in insertion order.

// pyInt is a Python int, in its canonical decimal form (str(int)).
type pyInt string

// object is a Python dict: its keys in insertion order. Setting a key it has replaces the value and
// keeps the key where it was, as a dict does (a JSON object's repeated key takes the last value at
// the first key's place).
type object struct {
	keys  []string
	vals  []any
	index map[string]int
}

func (o *object) set(key string, v any) {
	if i, ok := o.index[key]; ok {
		o.vals[i] = v
		return
	}
	if o.index == nil {
		o.index = map[string]int{}
	}
	o.index[key] = len(o.keys)
	o.keys = append(o.keys, key)
	o.vals = append(o.vals, v)
}

func (o *object) get(key string) (any, bool) {
	if o == nil {
		return nil, false
	}
	i, ok := o.index[key]
	if !ok {
		return nil, false
	}
	return o.vals[i], true
}

func (o *object) len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

// maxDepth is how deeply a body may nest (encoding/json's limit): Python gives up sooner, at its
// recursion limit.
const maxDepth = 10000

// errFallback is raised by the orjson reading of a body orjson refuses and json.loads reads.
var errFallback = errors.New("orjson refuses the body")

// decodeBody reads a request body as the proxy's _read_request_body does
// (litellm/proxy/common_utils/http_parsing_utils.py): orjson.loads, and json.loads when orjson
// refuses the body. The two read numbers differently: orjson keeps an int that fits in 64 bits
// (signed or unsigned) and reads a larger one as a float, and refuses a float out of range, which
// json.loads reads as inf with every int exact. The body must be a JSON object.
//
// What both refuse, or the proxy refuses after json.loads (a lone surrogate escape, which no UTF-8
// encodes), is an error; so are NaN and Infinity, which json.loads reads but meteor-llm's decoder
// refuses before a body gets here.
func decodeBody(body []byte) (*object, error) {
	v, err := decode(body, false)
	if errors.Is(err, errFallback) {
		v, err = decode(body, true)
	}
	if err != nil {
		return nil, err
	}
	o, ok := v.(*object)
	if !ok {
		return nil, errors.New("responsecache: the body is not a JSON object")
	}
	return o, nil
}

func decode(data []byte, pythonJSON bool) (any, error) {
	d := &decoder{data: data, pythonJSON: pythonJSON}
	d.space()
	v, err := d.value(0)
	if err != nil {
		return nil, err
	}
	if d.space(); d.i != len(d.data) {
		return nil, d.errorf("unexpected data after the value")
	}
	return v, nil
}

type decoder struct {
	data []byte
	i    int
	// pythonJSON reads numbers as json.loads does, not as orjson does.
	pythonJSON bool
}

func (d *decoder) errorf(format string, args ...any) error {
	return fmt.Errorf("responsecache: invalid JSON at offset %d: %s", d.i, fmt.Sprintf(format, args...))
}

func (d *decoder) space() {
	for d.i < len(d.data) {
		switch d.data[d.i] {
		case ' ', '\t', '\n', '\r':
			d.i++
		default:
			return
		}
	}
}

func (d *decoder) value(depth int) (any, error) {
	if depth > maxDepth {
		return nil, d.errorf("nested too deeply")
	}
	if d.i == len(d.data) {
		return nil, d.errorf("unexpected end")
	}
	switch c := d.data[d.i]; {
	case c == '{':
		return d.object(depth)
	case c == '[':
		return d.array(depth)
	case c == '"':
		return d.string()
	case c == '-' || '0' <= c && c <= '9':
		return d.number()
	}
	for _, lit := range literals {
		if bytes.HasPrefix(d.data[d.i:], lit.word) {
			d.i += len(lit.word)
			return lit.value, nil
		}
	}
	return nil, d.errorf("unexpected %q", d.data[d.i])
}

var literals = []struct {
	word  []byte
	value any
}{{[]byte("true"), true}, {[]byte("false"), false}, {[]byte("null"), nil}}

func (d *decoder) object(depth int) (any, error) {
	d.i++ // {
	o := &object{}
	d.space()
	if d.i < len(d.data) && d.data[d.i] == '}' {
		d.i++
		return o, nil
	}
	for {
		d.space()
		if d.i == len(d.data) || d.data[d.i] != '"' {
			return nil, d.errorf("want a key")
		}
		key, err := d.string()
		if err != nil {
			return nil, err
		}
		d.space()
		if d.i == len(d.data) || d.data[d.i] != ':' {
			return nil, d.errorf("want ':'")
		}
		d.i++
		d.space()
		v, err := d.value(depth + 1)
		if err != nil {
			return nil, err
		}
		o.set(key, v)
		d.space()
		if d.i == len(d.data) {
			return nil, d.errorf("unexpected end")
		}
		switch d.data[d.i] {
		case ',':
			d.i++
		case '}':
			d.i++
			return o, nil
		default:
			return nil, d.errorf("want ',' or '}'")
		}
	}
}

func (d *decoder) array(depth int) (any, error) {
	d.i++ // [
	out := []any{}
	d.space()
	if d.i < len(d.data) && d.data[d.i] == ']' {
		d.i++
		return out, nil
	}
	for {
		d.space()
		v, err := d.value(depth + 1)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		d.space()
		if d.i == len(d.data) {
			return nil, d.errorf("unexpected end")
		}
		switch d.data[d.i] {
		case ',':
			d.i++
		case ']':
			d.i++
			return out, nil
		default:
			return nil, d.errorf("want ',' or ']'")
		}
	}
}

func (d *decoder) string() (string, error) {
	d.i++ // "
	var b []byte
	for {
		if d.i == len(d.data) {
			return "", d.errorf("unterminated string")
		}
		c := d.data[d.i]
		switch {
		case c == '"':
			d.i++
			return string(b), nil
		case c < 0x20:
			return "", d.errorf("a control character in a string")
		case c == '\\':
			r, err := d.escape()
			if err != nil {
				return "", err
			}
			b = utf8.AppendRune(b, r)
		case c < utf8.RuneSelf:
			b = append(b, c)
			d.i++
		default:
			r, size := utf8.DecodeRune(d.data[d.i:])
			if r == utf8.RuneError && size <= 1 {
				return "", d.errorf("invalid UTF-8")
			}
			b = append(b, d.data[d.i:d.i+size]...)
			d.i += size
		}
	}
}

// escape reads the escape at d.i; a surrogate pair is one character, a lone surrogate an error.
func (d *decoder) escape() (rune, error) {
	if d.i+1 == len(d.data) {
		return 0, d.errorf("unterminated escape")
	}
	e := d.data[d.i+1]
	d.i += 2
	switch e {
	case '"', '\\', '/':
		return rune(e), nil
	case 'b':
		return '\b', nil
	case 'f':
		return '\f', nil
	case 'n':
		return '\n', nil
	case 'r':
		return '\r', nil
	case 't':
		return '\t', nil
	case 'u':
	default:
		return 0, d.errorf("invalid escape \\%c", e)
	}
	r, err := d.hex4()
	if err != nil {
		return 0, err
	}
	if !utf16.IsSurrogate(r) {
		return r, nil
	}
	if r < 0xdc00 && d.i+1 < len(d.data) && d.data[d.i] == '\\' && d.data[d.i+1] == 'u' {
		d.i += 2
		low, err := d.hex4()
		if err != nil {
			return 0, err
		}
		if pair := utf16.DecodeRune(r, low); pair != utf8.RuneError {
			return pair, nil
		}
	}
	return 0, d.errorf("a lone surrogate escape")
}

func (d *decoder) hex4() (rune, error) {
	if len(d.data)-d.i < 4 {
		return 0, d.errorf("short \\u escape")
	}
	// four hex digits: at most 0xffff, which a uint16 holds
	n, err := strconv.ParseUint(string(d.data[d.i:d.i+4]), 16, 16)
	if err != nil {
		return 0, d.errorf("invalid \\u escape")
	}
	d.i += 4
	return rune(uint16(n)), nil
}

// number reads a JSON number: an int when it has neither a fraction nor an exponent, else a float.
func (d *decoder) number() (any, error) {
	start := d.i
	if d.data[d.i] == '-' {
		d.i++
	}
	switch {
	case d.i < len(d.data) && d.data[d.i] == '0':
		d.i++
	case d.i < len(d.data) && '1' <= d.data[d.i] && d.data[d.i] <= '9':
		d.digits()
	default:
		return nil, d.errorf("invalid number")
	}
	isFloat := false
	if d.i < len(d.data) && d.data[d.i] == '.' {
		d.i++
		if d.digits() == 0 {
			return nil, d.errorf("invalid number")
		}
		isFloat = true
	}
	if d.i < len(d.data) && (d.data[d.i] == 'e' || d.data[d.i] == 'E') {
		d.i++
		if d.i < len(d.data) && (d.data[d.i] == '+' || d.data[d.i] == '-') {
			d.i++
		}
		if d.digits() == 0 {
			return nil, d.errorf("invalid number")
		}
		isFloat = true
	}
	text := string(d.data[start:d.i])
	if !isFloat {
		n, _ := new(big.Int).SetString(text, 10)
		if d.pythonJSON || n.IsInt64() || n.IsUint64() {
			return pyInt(n.String()), nil
		}
		// orjson reads an int that does not fit in 64 bits as a float
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return nil, d.errorf("invalid number %q", text)
	}
	if math.IsInf(f, 0) && !d.pythonJSON {
		return nil, errFallback
	}
	return f, nil
}

func (d *decoder) digits() int {
	n := 0
	for d.i < len(d.data) && '0' <= d.data[d.i] && d.data[d.i] <= '9' {
		d.i++
		n++
	}
	return n
}
