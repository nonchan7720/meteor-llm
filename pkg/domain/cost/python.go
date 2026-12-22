package cost

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// What get_model_info reads of a provider's server, it reads as Python does: a body with
// json.loads, a number in a string with int(). The values a body decodes to are those Python
// holds:
//   - nil (None), bool, string (a lone surrogate kept as WTF-8 encodes it);
//   - *big.Int, an int; float64, a float (inf or nan included);
//   - []any, a list; *pyDict, a dict.

// pyDict is a Python dict: its keys in insertion order. A JSON object's repeated key takes the
// last value at the first key's place, as a dict built pair by pair does.
type pyDict struct {
	keys []string
	vals map[string]any
}

func (d *pyDict) set(key string, v any) {
	if d.vals == nil {
		d.vals = map[string]any{}
	}
	if _, ok := d.vals[key]; !ok {
		d.keys = append(d.keys, key)
	}
	d.vals[key] = v
}

// get is dict.get.
func (d *pyDict) get(key string) (any, bool) {
	v, ok := d.vals[key]
	return v, ok
}

// maxIntDigits is sys.get_int_max_str_digits()'s default: int() and json.loads refuse an int
// written with more digits.
const maxIntDigits = 4300

var errPyJSON = errors.New("not JSON as json.loads reads it")

// pyLoads is json.loads(body) of a body as bytes: its encoding detected (UTF-8, with or without a
// BOM, UTF-16 or UTF-32), surrogates passed, and decoded with NaN, Infinity and -Infinity read as
// floats and every int exact. maxDepth is how deeply arrays and objects may nest before Python
// raises RecursionError, which depends on how deep the interpreter's stack already is.
func pyLoads(body []byte, maxDepth int) (any, error) {
	text, err := pyDecodeText(body)
	if err != nil {
		return nil, err
	}
	s := &pyScanner{s: text, maxDepth: maxDepth}
	s.space()
	v, err := s.value(0)
	if err != nil {
		return nil, err
	}
	if s.space(); s.i != len(s.s) {
		return nil, fmt.Errorf("%w: extra data at %d", errPyJSON, s.i)
	}
	return v, nil
}

// pyDecodeText is bytes.decode(json.detect_encoding(b), "surrogatepass").
func pyDecodeText(b []byte) ([]rune, error) {
	switch {
	case hasPrefix(b, 0, 0, 0xfe, 0xff):
		return decodeUTF32(b[4:], binary.BigEndian)
	case hasPrefix(b, 0xff, 0xfe, 0, 0):
		return decodeUTF32(b[4:], binary.LittleEndian)
	case hasPrefix(b, 0xfe, 0xff):
		return decodeUTF16(b[2:], binary.BigEndian)
	case hasPrefix(b, 0xff, 0xfe):
		return decodeUTF16(b[2:], binary.LittleEndian)
	case hasPrefix(b, 0xef, 0xbb, 0xbf):
		return decodeUTF8(b[3:])
	}
	switch {
	case len(b) >= 4 && b[0] == 0 && b[1] != 0:
		return decodeUTF16(b, binary.BigEndian)
	case len(b) >= 4 && b[0] == 0:
		return decodeUTF32(b, binary.BigEndian)
	case len(b) >= 4 && b[1] == 0 && (b[2] != 0 || b[3] != 0):
		return decodeUTF16(b, binary.LittleEndian)
	case len(b) >= 4 && b[1] == 0:
		return decodeUTF32(b, binary.LittleEndian)
	case len(b) == 2 && b[0] == 0:
		return decodeUTF16(b, binary.BigEndian)
	case len(b) == 2 && b[1] == 0:
		return decodeUTF16(b, binary.LittleEndian)
	}
	return decodeUTF8(b)
}

func hasPrefix(b []byte, prefix ...byte) bool {
	if len(b) < len(prefix) {
		return false
	}
	for i, c := range prefix {
		if b[i] != c {
			return false
		}
	}
	return true
}

var errDecode = errors.New("not text in the encoding detected")

// decodeUTF8 is the utf-8 codec with surrogatepass: an encoded surrogate is kept.
func decodeUTF8(b []byte) ([]rune, error) {
	out := make([]rune, 0, len(b))
	for i := 0; i < len(b); {
		if b[i] == 0xed && i+2 < len(b) && b[i+1] >= 0xa0 && b[i+1] <= 0xbf && b[i+2] >= 0x80 && b[i+2] <= 0xbf {
			out = append(out, 0xd000|rune(b[i+1]&0x3f)<<6|rune(b[i+2]&0x3f))
			i += 3
			continue
		}
		r, size := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && size <= 1 {
			return nil, errDecode
		}
		out = append(out, r)
		i += size
	}
	return out, nil
}

// decodeUTF16 is the utf-16 codec with surrogatepass: a pair is one character, a lone surrogate
// is kept.
func decodeUTF16(b []byte, order binary.ByteOrder) ([]rune, error) {
	if len(b)%2 != 0 {
		return nil, errDecode
	}
	units := make([]uint16, len(b)/2)
	for i := range units {
		units[i] = order.Uint16(b[2*i:])
	}
	out := make([]rune, 0, len(units))
	for i := 0; i < len(units); i++ {
		r := rune(units[i])
		if utf16.IsSurrogate(r) && r < 0xdc00 && i+1 < len(units) {
			if pair := utf16.DecodeRune(r, rune(units[i+1])); pair != utf8.RuneError {
				out = append(out, pair)
				i++
				continue
			}
		}
		out = append(out, r)
	}
	return out, nil
}

// decodeUTF32 is the utf-32 codec with surrogatepass.
func decodeUTF32(b []byte, order binary.ByteOrder) ([]rune, error) {
	if len(b)%4 != 0 {
		return nil, errDecode
	}
	out := make([]rune, 0, len(b)/4)
	for i := 0; i < len(b); i += 4 {
		r := order.Uint32(b[i:])
		if r > unicode.MaxRune {
			return nil, errDecode
		}
		out = append(out, rune(r))
	}
	return out, nil
}

// appendWTF8 is utf8.AppendRune that keeps a surrogate (as WTF-8 writes it).
func appendWTF8(b []byte, r rune) []byte {
	if utf16.IsSurrogate(r) {
		return append(b, 0xed, byte(0x80|(r>>6)&0x3f), byte(0x80|r&0x3f))
	}
	return utf8.AppendRune(b, r)
}

// pyScanner is json's scanner (its C speedups, strict): Python's JSON grammar, which reads NaN,
// Infinity and -Infinity, over text.
type pyScanner struct {
	s        []rune
	i        int
	maxDepth int
}

func (s *pyScanner) fail(what string) error {
	return fmt.Errorf("%w: %s at %d", errPyJSON, what, s.i)
}

func (s *pyScanner) space() {
	for s.i < len(s.s) {
		switch s.s[s.i] {
		case ' ', '\t', '\n', '\r':
			s.i++
		default:
			return
		}
	}
}

func (s *pyScanner) word(w string) bool {
	if len(s.s)-s.i < len(w) {
		return false
	}
	for j, c := range w {
		if s.s[s.i+j] != c {
			return false
		}
	}
	s.i += len(w)
	return true
}

func (s *pyScanner) value(depth int) (any, error) {
	if s.i == len(s.s) {
		return nil, s.fail("expecting value")
	}
	switch c := s.s[s.i]; {
	case c == '"':
		return s.str()
	case c == '{' || c == '[':
		// each array or object is a level of the interpreter's recursion
		if depth+1 > s.maxDepth {
			return nil, s.fail("maximum recursion depth exceeded")
		}
		if c == '{' {
			return s.object(depth + 1)
		}
		return s.array(depth + 1)
	case s.word("null"):
		return nil, nil
	case s.word("true"):
		return true, nil
	case s.word("false"):
		return false, nil
	case s.word("NaN"):
		return math.NaN(), nil
	case s.word("Infinity"):
		return math.Inf(1), nil
	case s.word("-Infinity"):
		return math.Inf(-1), nil
	case c == '-' || '0' <= c && c <= '9':
		return s.number()
	}
	return nil, s.fail("expecting value")
}

func (s *pyScanner) object(depth int) (any, error) {
	s.i++ // {
	d := &pyDict{}
	s.space()
	if s.i < len(s.s) && s.s[s.i] == '}' {
		s.i++
		return d, nil
	}
	for {
		if s.i == len(s.s) || s.s[s.i] != '"' {
			return nil, s.fail("expecting property name enclosed in double quotes")
		}
		key, err := s.str()
		if err != nil {
			return nil, err
		}
		s.space()
		if s.i == len(s.s) || s.s[s.i] != ':' {
			return nil, s.fail("expecting ':' delimiter")
		}
		s.i++
		s.space()
		v, err := s.value(depth)
		if err != nil {
			return nil, err
		}
		d.set(key.(string), v)
		s.space()
		if s.i == len(s.s) {
			return nil, s.fail("expecting ',' delimiter")
		}
		switch s.s[s.i] {
		case '}':
			s.i++
			return d, nil
		case ',':
			s.i++
			s.space()
		default:
			return nil, s.fail("expecting ',' delimiter")
		}
	}
}

func (s *pyScanner) array(depth int) (any, error) {
	s.i++ // [
	out := []any{}
	s.space()
	if s.i < len(s.s) && s.s[s.i] == ']' {
		s.i++
		return out, nil
	}
	for {
		v, err := s.value(depth)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		s.space()
		if s.i == len(s.s) {
			return nil, s.fail("expecting ',' delimiter")
		}
		switch s.s[s.i] {
		case ']':
			s.i++
			return out, nil
		case ',':
			s.i++
			s.space()
		default:
			return nil, s.fail("expecting ',' delimiter")
		}
	}
}

// str is scanstring (strict): no control character unescaped; a \u escape of a high surrogate
// followed by one of a low surrogate is one character, any other surrogate is kept.
func (s *pyScanner) str() (any, error) {
	s.i++ // "
	var b []byte
	for {
		if s.i == len(s.s) {
			return nil, s.fail("unterminated string")
		}
		c := s.s[s.i]
		switch {
		case c == '"':
			s.i++
			return string(b), nil
		case c < 0x20:
			return nil, s.fail("invalid control character")
		case c != '\\':
			b = appendWTF8(b, c)
			s.i++
			continue
		}
		if s.i+1 == len(s.s) {
			return nil, s.fail("unterminated string")
		}
		e := s.s[s.i+1]
		s.i += 2
		switch e {
		case '"', '\\', '/':
			b = append(b, byte(e))
		case 'b':
			b = append(b, '\b')
		case 'f':
			b = append(b, '\f')
		case 'n':
			b = append(b, '\n')
		case 'r':
			b = append(b, '\r')
		case 't':
			b = append(b, '\t')
		case 'u':
			r, ok := s.hex4()
			if !ok {
				return nil, s.fail("invalid \\uXXXX escape")
			}
			if r >= 0xd800 && r < 0xdc00 && s.i+1 < len(s.s) && s.s[s.i] == '\\' && s.s[s.i+1] == 'u' {
				save := s.i
				s.i += 2
				low, ok := s.hex4()
				if !ok {
					return nil, s.fail("invalid \\uXXXX escape")
				}
				if low >= 0xdc00 && low < 0xe000 {
					r = utf16.DecodeRune(r, low)
				} else {
					s.i = save
				}
			}
			b = appendWTF8(b, r)
		default:
			return nil, s.fail("invalid \\escape")
		}
	}
}

func (s *pyScanner) hex4() (rune, bool) {
	if len(s.s)-s.i < 4 {
		return 0, false
	}
	var r rune
	for _, c := range s.s[s.i : s.i+4] {
		var d rune
		switch {
		case '0' <= c && c <= '9':
			d = c - '0'
		case 'a' <= c && c <= 'f':
			d = c - 'a' + 10
		case 'A' <= c && c <= 'F':
			d = c - 'A' + 10
		default:
			return 0, false
		}
		r = r<<4 | d
	}
	s.i += 4
	return r, true
}

// number is _match_number: an int when it has neither a fraction nor an exponent (of at most
// maxIntDigits digits), else a float (inf past a float's range).
func (s *pyScanner) number() (any, error) {
	start := s.i
	if s.s[s.i] == '-' {
		s.i++
	}
	switch {
	case s.i < len(s.s) && s.s[s.i] == '0':
		s.i++
	case s.i < len(s.s) && '1' <= s.s[s.i] && s.s[s.i] <= '9':
		s.digits()
	default:
		s.i = start
		return nil, s.fail("expecting value")
	}
	isFloat := false
	if s.i+1 < len(s.s) && s.s[s.i] == '.' && isASCIIDigit(s.s[s.i+1]) {
		s.i++
		s.digits()
		isFloat = true
	}
	if s.i < len(s.s) && (s.s[s.i] == 'e' || s.s[s.i] == 'E') {
		save := s.i
		s.i++
		if s.i < len(s.s) && (s.s[s.i] == '+' || s.s[s.i] == '-') {
			s.i++
		}
		if s.digits() == 0 {
			// the number ends before the e
			s.i = save
		} else {
			isFloat = true
		}
	}
	text := string(s.s[start:s.i])
	if !isFloat {
		if len(strings.TrimPrefix(text, "-")) > maxIntDigits {
			return nil, s.fail("exceeds the limit of digits for integer string conversion")
		}
		n, _ := new(big.Int).SetString(text, 10)
		return n, nil
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return nil, s.fail("invalid number")
	}
	return f, nil
}

func (s *pyScanner) digits() int {
	n := 0
	for s.i < len(s.s) && isASCIIDigit(s.s[s.i]) {
		s.i++
		n++
	}
	return n
}

func isASCIIDigit(c rune) bool { return '0' <= c && c <= '9' }

// pyWhitespace are the characters str.isspace() is true of.
const pyWhitespace = "\t\n\v\f\r\x1c\x1d\x1e\x1f \u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"

func pyIsSpace(r rune) bool { return strings.ContainsRune(pyWhitespace, r) }

// pyStrip is str.strip().
func pyStrip(s string) string { return strings.TrimFunc(s, pyIsSpace) }

// pyParseInt is int(s) of a str: surrounding whitespace (the ASCII whitespace of C's isspace, or
// any character str.isspace() is true of past ASCII), a sign and decimal digits (of any script),
// which single underscores may separate, at most maxIntDigits of them.
func pyParseInt(s string) (*big.Int, bool) {
	ascii, ok := pyDecimalToASCII(s)
	if !ok {
		return nil, false
	}
	// PyLong_FromString(ascii, base 10)
	t := strings.TrimLeft(ascii, " \t\n\v\f\r")
	sign := ""
	if t != "" && (t[0] == '+' || t[0] == '-') {
		if t[0] == '-' {
			sign = "-"
		}
		t = t[1:]
	}
	end := 0
	digits := 0
	prev := byte(0)
	for end < len(t) && (isASCIIDigit(rune(t[end])) || t[end] == '_') {
		if t[end] == '_' {
			if prev == '_' || prev == 0 {
				return nil, false
			}
		} else {
			digits++
		}
		prev = t[end]
		end++
	}
	if digits == 0 || prev == '_' || digits > maxIntDigits {
		return nil, false
	}
	if strings.TrimLeft(t[end:], " \t\n\v\f\r") != "" {
		return nil, false
	}
	n, ok := new(big.Int).SetString(sign+strings.ReplaceAll(t[:end], "_", ""), 10)
	return n, ok
}

// decimalValue is unicodedata.decimal(r): the digit a decimal digit (category Nd, which Unicode
// encodes in runs from 0 to 9) stands for.
func decimalValue(r rune) (int, bool) {
	for _, rg := range unicode.Nd.R16 {
		if lo, hi := rune(rg.Lo), rune(rg.Hi); lo <= r && r <= hi && (r-lo)%rune(rg.Stride) == 0 {
			return int((r - lo) % 10), true
		}
	}
	for _, rg := range unicode.Nd.R32 {
		if lo, hi := rune(rg.Lo), rune(rg.Hi); lo <= r && r <= hi && (r-lo)%rune(rg.Stride) == 0 {
			return int((r - lo) % 10), true
		}
	}
	return 0, false
}

// pyFloatToInt is int(f) of a float: nil for nan and the infinities (which raise).
func pyFloatToInt(f float64) *big.Int {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	n, _ := big.NewFloat(math.Trunc(f)).Int(nil)
	return n
}

// pyTokenLimit is coerce_token_limit as Python runs it on what get_model_info answers: an int as
// it is (a bool is none), a float or a str by int(); nil for anything else, or what int() raises
// for.
func pyTokenLimit(v any) *big.Int {
	switch x := v.(type) {
	case *big.Int:
		return x
	case int:
		return big.NewInt(int64(x))
	case int64:
		return big.NewInt(x)
	case uint64:
		return new(big.Int).SetUint64(x)
	case float64:
		return pyFloatToInt(x)
	case json.Number:
		// a number of the cost map, which json.load read as an int or a float by how it is written
		s := x.String()
		if !strings.ContainsAny(s, ".eE") {
			n, ok := new(big.Int).SetString(s, 10)
			if !ok {
				return nil
			}
			return n
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return nil
		}
		return pyFloatToInt(f)
	case string:
		n, ok := pyParseInt(x)
		if !ok {
			return nil
		}
		return n
	}
	return nil
}

// pyJSONString is a str as json.dumps(ensure_ascii=False) writes it.
func pyJSONString(s string) string {
	var b strings.Builder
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
			if r < 0x20 {
				fmt.Fprintf(&b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// PythonInt is Python's int(s) of a str (pyParseInt), for what LiteLLM reads with it.
func PythonInt(s string) (*big.Int, bool) { return pyParseInt(s) }

// pyDecimalToASCII is _PyUnicode_TransformDecimalAndSpaceToASCII: past ASCII, whitespace is a space
// and a decimal digit its ASCII digit; anything else makes the text invalid.
func pyDecimalToASCII(s string) (string, bool) {
	ascii := make([]byte, 0, len(s))
	for _, r := range s {
		switch {
		case r < 127:
			ascii = append(ascii, byte(r))
		case pyIsSpace(r):
			ascii = append(ascii, ' ')
		default:
			d, ok := decimalValue(r)
			if !ok {
				return "", false
			}
			ascii = append(ascii, byte('0'+d))
		}
	}
	return string(ascii), true
}

var pyFloatSyntax = regexp.MustCompile(`\A[+-]?(?:[0-9]+\.?[0-9]*|\.[0-9]+)(?:[eE][+-]?[0-9]+)?\z`)

// PythonFloat is Python's float(s) of a str: surrounding whitespace, a sign and a decimal number (of
// any script's digits, which single underscores may separate) with an exponent, or inf, infinity or
// nan in any case. A number past a float's range is an infinity.
func PythonFloat(s string) (float64, bool) {
	ascii, ok := pyDecimalToASCII(s)
	if !ok {
		return 0, false
	}
	t := strings.Trim(ascii, " \t\n\v\f\r")
	if strings.Contains(t, "_") {
		// _Py_string_to_number_with_underscores: an underscore only between two digits
		for i := 0; i < len(t); i++ {
			if t[i] == '_' && (i == 0 || i == len(t)-1 || !isASCIIDigit(rune(t[i-1])) || !isASCIIDigit(rune(t[i+1]))) {
				return 0, false
			}
		}
		t = strings.ReplaceAll(t, "_", "")
	}
	body := strings.TrimLeft(t, "+-")
	if len(t)-len(body) > 1 {
		return 0, false
	}
	switch strings.ToLower(body) {
	case "nan":
		return math.NaN(), true
	case "inf", "infinity":
		if strings.HasPrefix(t, "-") {
			return math.Inf(-1), true
		}
		return math.Inf(1), true
	}
	if !pyFloatSyntax.MatchString(t) {
		return 0, false
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0, false
	}
	return f, true
}

// PythonStrip is str.strip(): s without the whitespace around it.
func PythonStrip(s string) string { return pyStrip(s) }

// PythonTokenLimit is coerce_token_limit of what get_model_info answered (pyTokenLimit).
func PythonTokenLimit(v any) *big.Int { return pyTokenLimit(v) }
