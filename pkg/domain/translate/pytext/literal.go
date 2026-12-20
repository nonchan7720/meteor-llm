package pytext

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Literal reads a Python literal as CPython's repr() writes it (ast.literal_eval of a dict, list,
// tuple, str, int, float, bool or None), as encoding/json would read the same value written as
// JSON: a dict as map[string]any (its keys must be strings), a tuple or list as []any, a number as
// json.Number, None as nil.
func Literal(s string) (any, error) {
	p := &literalParser{s: s}
	v, err := p.value()
	if err != nil {
		return nil, err
	}
	if p.skipSpace(); p.i != len(p.s) {
		return nil, p.errorf("unexpected %q", p.s[p.i:])
	}
	return v, nil
}

type literalParser struct {
	s string
	i int
}

var errEnd = errors.New("unexpected end of the literal")

func (p *literalParser) errorf(format string, args ...any) error {
	return fmt.Errorf("python literal at %d: %s", p.i, fmt.Sprintf(format, args...))
}

func (p *literalParser) skipSpace() {
	for p.i < len(p.s) && strings.IndexByte(" \t\n\r", p.s[p.i]) >= 0 {
		p.i++
	}
}

func (p *literalParser) value() (any, error) {
	p.skipSpace()
	if p.i == len(p.s) {
		return nil, errEnd
	}
	switch c := p.s[p.i]; {
	case c == '{':
		return p.dict()
	case c == '[':
		return p.sequence(']')
	case c == '(':
		return p.sequence(')')
	case c == '\'' || c == '"':
		return p.str()
	case c == '-' || c == '+' || c == '.' || '0' <= c && c <= '9':
		return p.number()
	}
	for word, v := range map[string]any{"True": true, "False": false, "None": nil} {
		if strings.HasPrefix(p.s[p.i:], word) {
			p.i += len(word)
			return v, nil
		}
	}
	return nil, p.errorf("unexpected %q", p.s[p.i:])
}

func (p *literalParser) dict() (any, error) {
	p.i++ // {
	out := map[string]any{}
	for first := true; ; first = false {
		p.skipSpace()
		if p.i < len(p.s) && p.s[p.i] == '}' {
			p.i++
			return out, nil
		}
		if !first {
			if err := p.expect(','); err != nil {
				return nil, err
			}
			if p.skipSpace(); p.i < len(p.s) && p.s[p.i] == '}' {
				p.i++
				return out, nil
			}
		}
		k, err := p.value()
		if err != nil {
			return nil, err
		}
		key, ok := k.(string)
		if !ok {
			return nil, p.errorf("a dict key that is not a str: %v", k)
		}
		if err := p.expect(':'); err != nil {
			return nil, err
		}
		if out[key], err = p.value(); err != nil {
			return nil, err
		}
	}
}

func (p *literalParser) sequence(end byte) (any, error) {
	p.i++ // [ or (
	out := []any{}
	for first := true; ; first = false {
		p.skipSpace()
		if p.i < len(p.s) && p.s[p.i] == end {
			p.i++
			return out, nil
		}
		if !first {
			if err := p.expect(','); err != nil {
				return nil, err
			}
			if p.skipSpace(); p.i < len(p.s) && p.s[p.i] == end {
				p.i++
				return out, nil
			}
		}
		v, err := p.value()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
}

func (p *literalParser) expect(c byte) error {
	p.skipSpace()
	if p.i == len(p.s) {
		return errEnd
	}
	if p.s[p.i] != c {
		return p.errorf("want %q, found %q", c, p.s[p.i])
	}
	p.i++
	return nil
}

// number is an int or a float as repr() writes them: digits, a sign, a point and an exponent.
func (p *literalParser) number() (any, error) {
	start := p.i
	for p.i < len(p.s) && strings.IndexByte("+-.0123456789eE", p.s[p.i]) >= 0 {
		p.i++
	}
	text := p.s[start:p.i]
	text = strings.TrimPrefix(text, "+")
	if _, err := strconv.ParseFloat(text, 64); err != nil {
		return nil, p.errorf("not a number: %q", text)
	}
	return json.Number(text), nil
}

// str is a quoted string with repr()'s escapes.
func (p *literalParser) str() (any, error) {
	quote := p.s[p.i]
	p.i++
	var b strings.Builder
	for {
		if p.i == len(p.s) {
			return nil, errEnd
		}
		c := p.s[p.i]
		switch {
		case c == quote:
			p.i++
			return b.String(), nil
		case c != '\\':
			r, size := utf8.DecodeRuneInString(p.s[p.i:])
			b.WriteRune(r)
			p.i += size
			continue
		}
		p.i++ // the backslash
		if p.i == len(p.s) {
			return nil, errEnd
		}
		e := p.s[p.i]
		p.i++
		if simple, ok := map[byte]string{'\\': `\`, '\'': `'`, '"': `"`, 'n': "\n", 't': "\t", 'r': "\r",
			'a': "\a", 'b': "\b", 'f': "\f", 'v': "\v", '0': "\x00"}[e]; ok {
			b.WriteString(simple)
			continue
		}
		digits := map[byte]int{'x': 2, 'u': 4, 'U': 8}[e]
		if digits == 0 || p.i+digits > len(p.s) {
			return nil, p.errorf("an escape repr() does not write: \\%c", e)
		}
		n, err := strconv.ParseUint(p.s[p.i:p.i+digits], 16, 32)
		if err != nil {
			return nil, p.errorf("a bad escape \\%c%s", e, p.s[p.i:p.i+digits])
		}
		if n > unicode.MaxRune {
			return nil, p.errorf("an escape repr() does not write: \\%c%s", e, p.s[p.i:p.i+digits])
		}
		p.i += digits
		b.WriteRune(rune(n))
	}
}
