package localjev

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// LocalJev reads JSON with JSON.parse and writes it with JSON.stringify. This file is those two, as far as LocalJev
// uses them: value is a parsed JSON value that keeps the order of an object's keys, and stringify writes it as
// JSON.stringify does (no spaces, numbers as JavaScript prints them, only the escapes JSON needs).

type kind uint8

const (
	kindNull kind = iota
	kindBool
	kindNumber
	kindString
	kindArray
	kindObject
)

type value struct {
	kind  kind
	bool  bool
	num   float64
	str   string
	items []*value // an array's
	keys  []string // an object's, in JSON order; a repeated key keeps its first place and its last value, as JSON.parse
	vals  []*value
	index map[string]int // an object's key → its place in keys
}

func nullValue() *value            { return &value{kind: kindNull} }
func numberValue(f float64) *value { return &value{kind: kindNumber, num: f} }
func stringValue(s string) *value  { return &value{kind: kindString, str: s} }
func boolValue(b bool) *value      { return &value{kind: kindBool, bool: b} }
func arrayValue(items ...*value) *value {
	return &value{kind: kindArray, items: items}
}

// object builds an object from key, value pairs.
func object(pairs ...any) *value {
	o := &value{kind: kindObject}
	for i := 0; i+1 < len(pairs); i += 2 {
		o.set(pairs[i].(string), pairs[i+1].(*value))
	}
	return o
}

// set is JavaScript's o[key] = v: a key already there keeps its place.
func (v *value) set(key string, item *value) {
	if i, ok := v.index[key]; ok {
		v.vals[i] = item
		return
	}
	if v.index == nil {
		v.index = map[string]int{}
	}
	v.index[key] = len(v.keys)
	v.keys = append(v.keys, key)
	v.vals = append(v.vals, item)
}

// get is o[key], and whether the object has it.
func (v *value) get(key string) (*value, bool) {
	if v == nil || v.kind != kindObject {
		return nil, false
	}
	if i, ok := v.index[key]; ok {
		return v.vals[i], true
	}
	return nil, false
}

// isNullish is JavaScript's v === null || v === undefined (a nil value is undefined).
func (v *value) isNullish() bool { return v == nil || v.kind == kindNull }

// parseJSON is JSON.parse. Numbers are float64 as in JavaScript: one too large is ±Infinity, which stringify writes
// as null. Strings are Go's: an unpaired surrogate escape (\ud800) becomes U+FFFD.
func parseJSON(data []byte) (*value, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := parseValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return nil, errors.New("unexpected data after the JSON value")
		}
		return nil, err
	}
	return v, nil
}

// maxDepth is how deep a value may nest, as in encoding/json: Decoder.Token itself has no limit, and
// a stack that overflows ends the whole process.
const maxDepth = 10000

func parseValue(dec *json.Decoder, depth int) (*value, error) {
	if depth > maxDepth {
		return nil, errors.New("the JSON value nests too deeply")
	}
	tok, err := dec.Token()
	if err == io.EOF {
		return nil, io.ErrUnexpectedEOF
	}
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case nil:
		return nullValue(), nil
	case bool:
		return boolValue(t), nil
	case string:
		return stringValue(t), nil
	case json.Number:
		f, err := strconv.ParseFloat(string(t), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			return nil, err
		}
		return numberValue(f), nil
	case json.Delim:
		switch t {
		case '[':
			a := &value{kind: kindArray}
			for dec.More() {
				item, err := parseValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				a.items = append(a.items, item)
			}
			_, err := dec.Token()
			return a, err
		case '{':
			o := &value{kind: kindObject}
			for dec.More() {
				tok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := tok.(string)
				if !ok {
					return nil, fmt.Errorf("object key %v is not a string", tok)
				}
				item, err := parseValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				o.set(key, item)
			}
			_, err := dec.Token()
			return o, err
		}
	}
	return nil, fmt.Errorf("unexpected JSON token %v", tok)
}

// parseOptional parses raw, which may be empty (absent: nil).
func parseOptional(raw json.RawMessage) (*value, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	return parseJSON(raw)
}

// stringify is JSON.stringify(v); sorted writes the keys of every object in LocalJev's stableStringify order.
func stringify(v *value, sorted bool) string {
	var b strings.Builder
	writeJSON(&b, v, sorted)
	return b.String()
}

func writeJSON(b *strings.Builder, v *value, sorted bool) {
	if v == nil {
		b.WriteString("null")
		return
	}
	switch v.kind {
	case kindNull:
		b.WriteString("null")
	case kindBool:
		b.WriteString(strconv.FormatBool(v.bool))
	case kindNumber:
		b.WriteString(jsonNumber(v.num))
	case kindString:
		writeQuoted(b, v.str)
	case kindArray:
		b.WriteByte('[')
		for i, item := range v.items {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSON(b, item, sorted)
		}
		b.WriteByte(']')
	case kindObject:
		order := make([]int, len(v.keys))
		for i := range order {
			order[i] = i
		}
		if sorted {
			slices.SortStableFunc(order, keyOrder(v.keys))
		}
		b.WriteByte('{')
		for n, i := range order {
			if n > 0 {
				b.WriteByte(',')
			}
			writeQuoted(b, v.keys[i])
			b.WriteByte(':')
			writeJSON(b, v.vals[i], sorted)
		}
		b.WriteByte('}')
	}
}

// jsonNumber is JSON.stringify of a number: null when it is not finite.
func jsonNumber(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "null"
	}
	return jsNumber(f)
}

// jsNumber is JavaScript's Number::toString(f) (ECMA-262 6.1.6.1.20) for a finite f: the shortest digits that
// read back as f, in plain notation from 1e-7 up to 1e21 and in exponent notation (1e+21, 1.5e-7) outside.
func jsNumber(f float64) string {
	if f == 0 {
		return "0" // and -0
	}
	sign := ""
	if f < 0 {
		sign, f = "-", -f
	}
	e := strconv.FormatFloat(f, 'e', -1, 64) // d.ddde±XX
	mantissa, exponent, _ := strings.Cut(e, "e")
	digits := strings.Replace(mantissa, ".", "", 1)
	exp, _ := strconv.Atoi(exponent)
	k, n := len(digits), exp+1
	switch {
	case k <= n && n <= 21:
		return sign + digits + strings.Repeat("0", n-k)
	case 0 < n && n <= 21:
		return sign + digits[:n] + "." + digits[n:]
	case -6 < n && n <= 0:
		return sign + "0." + strings.Repeat("0", -n) + digits
	}
	out := digits[:1]
	if k > 1 {
		out += "." + digits[1:]
	}
	if n-1 >= 0 {
		return sign + out + "e+" + strconv.Itoa(n-1)
	}
	return sign + out + "e-" + strconv.Itoa(1-n)
}

// writeQuoted is JSON.stringify of a string: only ", \ and the control characters are escaped (not <, >, &, U+2028
// or U+2029, which Go's encoding/json escapes).
func writeQuoted(b *strings.Builder, s string) {
	b.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20:
			fmt.Fprintf(b, `\u%04x`, r)
		case r == utf8.RuneError && size == 1:
			b.WriteRune(utf8.RuneError)
		default:
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	b.WriteByte('"')
}

// jsTrim is JavaScript's String.prototype.trim: it strips ECMAScript's WhiteSpace and LineTerminator, which differ
// from Go's unicode.IsSpace (U+FEFF is one, U+0085 is not).
func jsTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		switch r {
		case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
			return true
		}
		return r >= 0x2000 && r <= 0x200a
	})
}

// keyOrder is the order LocalJev's stableStringify sorts an object's keys in: a.localeCompare(b), ICU's collation
// for the locale. When every key is ASCII, asciiCollate is that collation (checked against Bun's in
// testdata/collate.json); with any other key, the keys are sorted by UTF-16 code units, as meteor-llm has no ICU.
func keyOrder(keys []string) func(a, b int) int {
	ascii := true
	for _, k := range keys {
		for i := range len(k) {
			if k[i] >= utf8.RuneSelf {
				ascii = false
			}
		}
	}
	if ascii {
		return func(a, b int) int { return asciiCollate(keys[a], keys[b]) }
	}
	return func(a, b int) int {
		return slices.Compare(utf16.Encode([]rune(keys[a])), utf16.Encode([]rune(keys[b])))
	}
}

// asciiPrimary is the primary weight of each ASCII character in ICU's root collation, which Bun's localeCompare uses
// for en-US (0: ignorable). A letter and its capital share one; the order is whitespace, punctuation, symbols,
// digits, letters.
var asciiPrimary = func() [128]uint8 {
	var w [128]uint8
	order := "\t\n\v\f\r _-,;:!?.'\"()[]{}@*/\\&#%`^+<=>|~$0123456789"
	for i := range len(order) {
		w[order[i]] = uint8(i + 1)
	}
	for c := byte('a'); c <= 'z'; c++ {
		w[c] = uint8(len(order)) + 1 + c - 'a'
		w[c-'a'+'A'] = w[c]
	}
	return w
}()

// asciiCollate compares two ASCII strings as ICU's root collation at its default (tertiary) strength: the primary
// weights first, then case (small before capital). Characters of no weight (the C0 controls but tab to carriage
// return, and DEL) are ignored, so strings that differ only in them are equal.
func asciiCollate(a, b string) int {
	pa, ca := collationKey(a)
	pb, cb := collationKey(b)
	if c := slices.Compare(pa, pb); c != 0 {
		return c
	}
	return slices.Compare(ca, cb)
}

func collationKey(s string) (primary, tertiary []uint8) {
	for i := range len(s) {
		w := asciiPrimary[s[i]&0x7f]
		if w == 0 {
			continue
		}
		primary = append(primary, w)
		if s[i] >= 'A' && s[i] <= 'Z' {
			tertiary = append(tertiary, 1)
		} else {
			tertiary = append(tertiary, 0)
		}
	}
	return primary, tertiary
}
