// Package pyyaml reads a YAML document as PyYAML's safe_load does, which reads the configs of LiteLLM:
// YAML 1.1's scalars (yes and off are booleans, 010 and 1:30 integers, 1e3 a string), merges, repeated
// keys (the last one counts) and the documents it refuses. go.yaml.in/yaml reads YAML 1.2's scalars with
// some of 1.1's.
package pyyaml

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// The short tags of the values a document may hold.
const (
	tagNull      = "!!null"
	tagBool      = "!!bool"
	tagInt       = "!!int"
	tagFloat     = "!!float"
	tagStr       = "!!str"
	tagBinary    = "!!binary"
	tagTimestamp = "!!timestamp"
	tagSeq       = "!!seq"
	tagMap       = "!!map"
	tagSet       = "!!set"
	tagOmap      = "!!omap"
	tagPairs     = "!!pairs"
	// tagTuple is a pair of an ordered map: Python makes a tuple of it
	tagTuple = "!!python/tuple"
	tagMerge = "!!merge"
	tagValue = "!!value"
)

// maxNodes bounds the tree of a document, whose aliases are written out.
const maxNodes = 1_000_000

// Load reads the one document of b, which must be UTF-8: a tree of scalars, sequences and mappings, with
// no aliases or merge keys left, no key twice in a mapping, and each scalar tagged with its type and
// written as Python prints it (str), but null, true and false, and a float's .inf and .nan. nil is an
// empty stream.
func Load(b []byte) (*yaml.Node, error) {
	if err := checkText(b); err != nil {
		return nil, err
	}
	s, err := scan(string(b))
	if err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(strings.NewReader(knownDirectives(s.edited())))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, err
	}
	var next yaml.Node
	switch err := dec.Decode(&next); {
	case err == nil:
		return nil, at(&next, "expected a single document in the stream, but found another document")
	case !errors.Is(err, io.EOF):
		return nil, err
	}
	l := &loader{nonSpecific: s.nonSpecific, open: map[*yaml.Node]bool{}}
	return l.value(doc.Content[0])
}

var (
	// startLine is the start of a document; text glued to it makes it a plain scalar, which no directive may
	// come before
	startLine   = regexp.MustCompile("^---(?:[ \t\r\n\u0085\u2028\u2029]|$)")
	versionLine = regexp.MustCompile(`^%YAML +1\.[0-9]+`)
	unknownLine = regexp.MustCompile(`^%[0-9A-Za-z_-]+(?: .*)?\s*$`)
)

// knownDirectives is the document with the directives ahead of it that go.yaml.in/yaml takes: PyYAML reads
// every version 1.x as 1.1, and skips a directive it does not know.
func knownDirectives(doc string) string {
	var out strings.Builder
	rest := strings.TrimPrefix(doc, "\ufeff")
	out.WriteString(doc[:len(doc)-len(rest)])
	for line := range strings.Lines(rest) {
		switch text := strings.TrimSpace(line); {
		case startLine.MatchString(line):
			return out.String() + rest
		case strings.HasPrefix(line, "%YAML"):
			out.WriteString(versionLine.ReplaceAllString(line, "%YAML 1.1"))
		case text == "", text[0] == '#', strings.HasPrefix(line, "%TAG"):
			out.WriteString(line)
		case unknownLine.MatchString(line):
			out.WriteString("#" + line)
		default:
			// not a document with directives
			return doc
		}
		rest = rest[len(line):]
	}
	return doc
}

// checkText refuses what PyYAML's reader does: text that is not UTF-8 (the encoding LiteLLM opens a file
// in), and characters it does not take as printable.
func checkText(b []byte) error {
	line := 1
	for i := 0; i < len(b); {
		r, size := utf8.DecodeRune(b[i:])
		switch {
		case r == utf8.RuneError && size == 1:
			return fmt.Errorf("line %d: not UTF-8", line)
		case r == '\n':
			line++
		case r == '\t', r == '\r', r == 0x85, r >= 0x20 && r <= 0x7e, r >= 0xa0 && r <= 0xfffd, r >= 0x10000:
		default:
			return fmt.Errorf("line %d: the character U+%04X is not allowed", line, r)
		}
		i += size
	}
	return nil
}

func at(n *yaml.Node, what string) error {
	return fmt.Errorf("line %d, column %d: %s", n.Line, n.Column, what)
}

type loader struct {
	// nonSpecific are the places of the nodes with the tag "!", which PyYAML then reads as plain ones and
	// which yaml.Node does not tell
	nonSpecific map[position]bool
	// open are the collections being read: an alias in one to itself has no value here
	open  map[*yaml.Node]bool
	nodes int
}

// tag is the short tag of n, resolved as YAML 1.1's when it is written without one.
func (l *loader) tag(n *yaml.Node) string {
	if n.Style&yaml.TaggedStyle != 0 {
		return n.ShortTag()
	}
	switch n.Kind {
	case yaml.SequenceNode:
		return tagSeq
	case yaml.MappingNode:
		return tagMap
	}
	if n.Style != 0 && !l.nonSpecific[position{n.Line, n.Column}] {
		return tagStr
	}
	return resolve(n.Value)
}

// value is the canonical node of n.
func (l *loader) value(n *yaml.Node) (*yaml.Node, error) {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if l.nodes++; l.nodes > maxNodes {
		return nil, at(n, "the document is too large")
	}
	if n.Kind != yaml.ScalarNode {
		if l.open[n] {
			return nil, at(n, "an anchor that refers to itself is not supported")
		}
		l.open[n] = true
		defer delete(l.open, n)
	}
	tag := l.tag(n)
	switch tag {
	case tagSeq:
		return l.sequence(n)
	case tagMap, tagSet:
		return l.mapping(n, tag)
	case tagOmap, tagPairs:
		return l.pairs(n)
	}
	text, err := l.scalar(n)
	if err != nil {
		return nil, err
	}
	value, err := construct(tag, text)
	if err != nil {
		return nil, at(n, err.Error())
	}
	out := &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value, Line: n.Line, Column: n.Column}
	if tag == tagStr {
		out.Style = yaml.DoubleQuotedStyle
	}
	return out, nil
}

// scalar is the text of a scalar, or of a mapping's "=" (SafeConstructor.construct_scalar).
func (l *loader) scalar(n *yaml.Node) (string, error) {
	switch n.Kind {
	case yaml.ScalarNode:
		return n.Value, nil
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if l.tag(alias(n.Content[i])) == tagValue {
				v := alias(n.Content[i+1])
				if v == n {
					break
				}
				return l.scalar(v)
			}
		}
	}
	return "", at(n, "expected a scalar")
}

func alias(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.AliasNode {
		return n.Alias
	}
	return n
}

func (l *loader) sequence(n *yaml.Node) (*yaml.Node, error) {
	if n.Kind != yaml.SequenceNode {
		return nil, at(n, "expected a sequence")
	}
	out := &yaml.Node{Kind: yaml.SequenceNode, Tag: tagSeq, Line: n.Line, Column: n.Column}
	for _, c := range n.Content {
		v, err := l.value(c)
		if err != nil {
			return nil, err
		}
		out.Content = append(out.Content, v)
	}
	return out, nil
}

func (l *loader) mapping(n *yaml.Node, tag string) (*yaml.Node, error) {
	content, err := l.flatten(n)
	if err != nil {
		return nil, err
	}
	out := &yaml.Node{Kind: yaml.MappingNode, Tag: tag, Line: n.Line, Column: n.Column}
	index := map[string]int{}
	for i := 0; i < len(content); i += 2 {
		k := alias(content[i])
		var key *yaml.Node
		if l.tag(k) == tagValue && k.Kind == yaml.ScalarNode {
			key = &yaml.Node{Kind: yaml.ScalarNode, Tag: tagStr, Style: yaml.DoubleQuotedStyle, Value: k.Value, Line: k.Line, Column: k.Column}
		} else if key, err = l.value(k); err != nil {
			return nil, err
		}
		if key.Kind != yaml.ScalarNode {
			return nil, at(k, "found unhashable key")
		}
		v, err := l.value(content[i+1])
		if err != nil {
			return nil, err
		}
		// the first of the keys that are equal stays, with the value of the last
		id := identity(key)
		if at, repeated := index[id]; repeated {
			out.Content[at] = v
			continue
		}
		index[id] = len(out.Content) + 1
		out.Content = append(out.Content, key, v)
	}
	return out, nil
}

// flatten is the content of a mapping after that of the mappings it merges, which its own keys follow
// and so replace (flatten_mapping).
func (l *loader) flatten(n *yaml.Node) ([]*yaml.Node, error) {
	if n.Kind != yaml.MappingNode {
		return nil, at(n, "expected a mapping")
	}
	if l.nodes += len(n.Content); l.nodes > maxNodes {
		return nil, at(n, "the document is too large")
	}
	var merged, own []*yaml.Node
	merge := func(from *yaml.Node) ([]*yaml.Node, error) {
		if from.Kind != yaml.MappingNode {
			return nil, at(from, "expected a mapping for merging")
		}
		if from == n || l.open[from] && !slices.Contains(n.Content, from) {
			return nil, at(from, "an anchor that refers to itself is not supported")
		}
		l.open[from] = true
		defer delete(l.open, from)
		return l.flatten(from)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := alias(n.Content[i]), alias(n.Content[i+1])
		if l.tag(k) != tagMerge {
			own = append(own, n.Content[i], n.Content[i+1])
			continue
		}
		from := []*yaml.Node{v}
		if v.Kind == yaml.SequenceNode {
			// the first of a list replaces the others
			from = slices.Clone(v.Content)
			slices.Reverse(from)
		}
		for _, f := range from {
			content, err := merge(alias(f))
			if err != nil {
				return nil, err
			}
			merged = append(merged, content...)
		}
	}
	return append(merged, own...), nil
}

// pairs are the pairs of an ordered map.
func (l *loader) pairs(n *yaml.Node) (*yaml.Node, error) {
	if n.Kind != yaml.SequenceNode {
		return nil, at(n, "expected a sequence")
	}
	out := &yaml.Node{Kind: yaml.SequenceNode, Tag: tagSeq, Line: n.Line, Column: n.Column}
	for _, c := range n.Content {
		c = alias(c)
		if c.Kind != yaml.MappingNode || len(c.Content) != 2 {
			return nil, at(c, "expected a mapping of length 1")
		}
		pair := &yaml.Node{Kind: yaml.SequenceNode, Tag: tagTuple, Line: c.Line, Column: c.Column}
		for _, item := range c.Content {
			v, err := l.value(item)
			if err != nil {
				return nil, err
			}
			pair.Content = append(pair.Content, v)
		}
		out.Content = append(out.Content, pair)
	}
	return out, nil
}

// binary is base64 text as Python's base64.decodebytes reads it, encoded again: only the padding at the end
// counts, and what is no base64 is skipped.
func binary(text string) (string, error) {
	var digits []byte
	pads := 0
	for _, r := range text {
		switch {
		case r > 0x7f:
			return "", errors.New("failed to convert base64 data into ascii")
		case r == '=':
			pads++
		case r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '+' || r == '/':
			digits, pads = append(digits, byte(r)), 0
		}
	}
	if rest := len(digits) % 4; rest == 1 || rest > 1 && rest+pads < 4 {
		return "", errors.New("failed to decode base64 data")
	}
	raw, err := base64.RawStdEncoding.DecodeString(string(digits))
	return base64.StdEncoding.EncodeToString(raw), err
}

// The forms of a plain scalar (yaml/resolver.py), in the order they are tried. A line
// break may follow, as Python's $ matches before one: a block scalar with the tag "!" may end with it.
var forms = []struct {
	tag  string
	form *regexp.Regexp
}{
	{tagBool, regexp.MustCompile(`^(?:yes|Yes|YES|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF)\n?$`)},
	{tagFloat, regexp.MustCompile(`^(?:[-+]?(?:[0-9][0-9_]*)\.[0-9_]*(?:[eE][-+][0-9]+)?` +
		`|\.[0-9][0-9_]*(?:[eE][-+][0-9]+)?` +
		`|[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*` +
		`|[-+]?\.(?:inf|Inf|INF)` +
		`|\.(?:nan|NaN|NAN))\n?$`)},
	{tagInt, regexp.MustCompile(`^(?:[-+]?0b[0-1_]+` +
		`|[-+]?0[0-7_]+` +
		`|[-+]?(?:0|[1-9][0-9_]*)` +
		`|[-+]?0x[0-9a-fA-F_]+` +
		`|[-+]?[1-9][0-9_]*(?::[0-5]?[0-9])+)\n?$`)},
	{tagMerge, regexp.MustCompile(`^<<\n?$`)},
	{tagNull, regexp.MustCompile(`^(?:~|null|Null|NULL|)\n?$`)},
	{tagTimestamp, regexp.MustCompile(`^(?:[0-9]{4}-[0-9]{2}-[0-9]{2}` +
		`|[0-9]{4}-[0-9]{1,2}-[0-9]{1,2}(?:[Tt]|[ \t]+)[0-9]{1,2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]*)?(?:[ \t]*(?:Z|[-+][0-9]{1,2}(?::[0-9]{2})?))?)\n?$`)},
	{tagValue, regexp.MustCompile(`^=\n?$`)},
}

// resolve is the tag of a plain scalar.
func resolve(value string) string {
	for _, f := range forms {
		if f.form.MatchString(value) {
			return f.tag
		}
	}
	return tagStr
}

// construct is the canonical text of the value of a scalar with the tag (see Load). Its errors do not quote the
// value or the tag, which may be a secret written without its quotes.
func construct(tag, text string) (string, error) {
	switch tag {
	case tagStr:
		return text, nil
	case tagNull:
		return "null", nil
	case tagBool:
		switch strings.ToLower(text) {
		case "yes", "true", "on":
			return "true", nil
		case "no", "false", "off":
			return "false", nil
		}
		return "", errors.New("not a boolean")
	case tagInt:
		if v, ok := integer(text); ok {
			return v.String(), nil
		}
		return "", errors.New("not an integer")
	case tagFloat:
		v, ok := float(text)
		switch {
		case !ok:
			return "", errors.New("not a number")
		case math.IsNaN(v):
			return ".nan", nil
		case math.IsInf(v, 1):
			return ".inf", nil
		case math.IsInf(v, -1):
			return "-.inf", nil
		}
		return pytext.FloatRepr(v), nil
	case tagBinary:
		return binary(text)
	case tagTimestamp:
		return timestamp(text)
	}
	return "", errors.New("could not determine a constructor for the tag")
}

// signed splits the sign off a number written without its underscores.
func signed(text string) (negative bool, digits string) {
	if text != "" && (text[0] == '-' || text[0] == '+') {
		return text[0] == '-', text[1:]
	}
	return false, text
}

// integer is construct_yaml_int.
func integer(text string) (*big.Int, bool) {
	negative, digits := signed(strings.ReplaceAll(text, "_", ""))
	v := new(big.Int)
	ok := false
	switch {
	case digits == "":
		return nil, false
	case digits == "0":
		ok = true
	case strings.HasPrefix(digits, "0b"):
		v, ok = pyInt(digits[2:], 2)
	case strings.HasPrefix(digits, "0x"):
		v, ok = pyInt(digits[2:], 16)
	case digits[0] == '0':
		v, ok = pyInt(digits, 8)
	case strings.Contains(digits, ":"):
		for part := range strings.SplitSeq(digits, ":") {
			var d *big.Int
			if d, ok = pyInt(part, 10); !ok {
				return nil, false
			}
			v.Add(v.Mul(v, big.NewInt(60)), d)
		}
	default:
		v, ok = pyInt(digits, 10)
	}
	if !ok {
		return nil, false
	}
	if negative {
		v.Neg(v)
	}
	return v, true
}

// decimal is text with the decimal digits of every script as ASCII's, as Python reads a number.
func decimal(text string) string {
	return strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf || !unicode.Is(unicode.Nd, r) {
			return r
		}
		// the digits of a script follow each other from its zero, and no two scripts share a block of ten
		value := rune(0)
		for d := r - 1; unicode.Is(unicode.Nd, d); d-- {
			value++
		}
		return '0' + value%10
	}, text)
}

// maxDigits is the longest decimal number Python reads (sys.int_info.default_max_str_digits).
const maxDigits = 4300

// pyInt is Python's int(text, base) of text without underscores.
func pyInt(text string, base int) (*big.Int, bool) {
	negative, digits := signed(pytext.Strip(decimal(text)))
	if prefix := map[int]string{2: "0b", 8: "0o", 16: "0x"}[base]; prefix != "" && len(digits) > 2 && strings.EqualFold(digits[:2], prefix) {
		digits = digits[2:]
	}
	if digits == "" || digits[0] == '-' || digits[0] == '+' || base == 10 && len(digits) > maxDigits {
		return nil, false
	}
	v, ok := new(big.Int).SetString(digits, base)
	if ok && negative {
		v.Neg(v)
	}
	return v, ok
}

// float is construct_yaml_float.
func float(text string) (float64, bool) {
	negative, digits := signed(strings.ToLower(strings.ReplaceAll(text, "_", "")))
	var v float64
	switch {
	case digits == "":
		return 0, false
	case digits == ".inf":
		v = math.Inf(1)
	case digits == ".nan":
		return math.NaN(), true
	case strings.Contains(digits, ":"):
		// from the last part on, as Python adds them
		parts := strings.Split(digits, ":")
		base := 1.0
		for _, part := range slices.Backward(parts) {
			d, ok := pyFloat(part)
			if !ok {
				return 0, false
			}
			v += d * base
			base *= 60
		}
	default:
		var ok bool
		if v, ok = pyFloat(digits); !ok {
			return 0, false
		}
	}
	if negative {
		v = -v
	}
	return v, true
}

// pyFloat is Python's float(text) of text without underscores.
func pyFloat(text string) (float64, bool) {
	text = pytext.Strip(decimal(text))
	if _, digits := signed(text); strings.HasPrefix(digits, "0x") {
		return 0, false
	}
	v, err := strconv.ParseFloat(text, 64)
	// too large is infinite
	return v, err == nil || errors.Is(err, strconv.ErrRange)
}

var timestampForm = regexp.MustCompile(`^([0-9]{4})-([0-9][0-9]?)-([0-9][0-9]?)` +
	`(?:(?:[Tt]|[ \t]+)([0-9][0-9]?):([0-9][0-9]):([0-9][0-9])(?:\.([0-9]*))?` +
	`(?:[ \t]*(Z|([-+])([0-9][0-9]?)(?::([0-9][0-9]))?))?)?\n?$`)

// timestamp is str() of the date, or date and time, that construct_yaml_timestamp makes.
func timestamp(text string) (string, error) {
	m := timestampForm.FindStringSubmatch(text)
	if m == nil {
		return "", errors.New("not a date")
	}
	n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	year, month, day := n(1), n(2), n(3)
	d := time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
	if year < 1 || d.Year() != year || int(d.Month()) != month || d.Day() != day {
		return "", errors.New("not a date that exists")
	}
	out := d.Format("2006-01-02")
	if m[4] == "" {
		return out, nil
	}
	if n(4) > 23 || n(5) > 59 || n(6) > 59 {
		return "", errors.New("not a time that exists")
	}
	out += fmt.Sprintf(" %02d:%02d:%02d", n(4), n(5), n(6))
	if fraction := (m[7] + "000000")[:6]; fraction != "000000" {
		out += "." + fraction
	}
	switch {
	case m[9] != "":
		minutes := n(10)*60 + n(11)
		if minutes >= 24*60 {
			return "", errors.New("not a time zone that exists")
		}
		sign := m[9]
		if minutes == 0 {
			sign = "+"
		}
		out += fmt.Sprintf("%s%02d:%02d", sign, minutes/60, minutes%60)
	case m[8] != "":
		out += "+00:00"
	}
	return out, nil
}

// identity tells the keys apart that a Python dict does: numbers and booleans are equal by value.
func identity(key *yaml.Node) string {
	switch key.Tag {
	case tagBool:
		if key.Value == "true" {
			return "number 1"
		}
		return "number 0"
	case tagInt:
		return "number " + key.Value
	case tagFloat:
		if f, ok := new(big.Float).SetString(key.Value); ok && f.IsInt() {
			// as large as a float is, exactly
			v, _ := strconv.ParseFloat(key.Value, 64)
			i, _ := new(big.Float).SetFloat64(v).Int(nil)
			return "number " + i.String()
		}
		return "float " + key.Value
	case tagTimestamp:
		// times with a zone are equal when they are the same instant
		if t, err := time.Parse("2006-01-02 15:04:05.999999-07:00", key.Value); err == nil {
			return "instant " + t.UTC().Format(time.RFC3339Nano)
		}
	}
	return key.Tag + " " + key.Value
}
