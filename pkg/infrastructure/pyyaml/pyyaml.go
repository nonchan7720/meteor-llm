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
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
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
	tagMerge     = "!!merge"
	tagValue     = "!!value"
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
		return nil, unquoted(err)
	}
	var next yaml.Node
	switch err := dec.Decode(&next); {
	case err == nil:
		return nil, at(&next, "expected a single document in the stream, but found another document")
	case !errors.Is(err, io.EOF):
		return nil, unquoted(err)
	}
	l := &loader{nonSpecific: s.nonSpecific, anchors: map[string]bool{}, open: map[*yaml.Node]bool{}}
	root := doc.Content[0]
	if err := l.checkAnchors(root); err != nil {
		return nil, err
	}
	return l.value(root)
}

var (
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
		case strings.HasPrefix(line, "---"):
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

// unquoted is an error of go.yaml.in/yaml without the text of the document some quote.
func unquoted(err error) error {
	if strings.Contains(err.Error(), "'") && strings.Contains(err.Error(), "anchor") {
		return errors.New("found undefined alias")
	}
	return err
}

func at(n *yaml.Node, what string) error {
	return fmt.Errorf("line %d, column %d: %s", n.Line, n.Column, what)
}

type loader struct {
	// nonSpecific are the places of the nodes with the tag "!", which PyYAML then reads as plain ones and
	// which yaml.Node does not tell
	nonSpecific map[position]bool
	anchors     map[string]bool
	// open are the collections being read: an alias in one to itself has no value here
	open  map[*yaml.Node]bool
	nodes int
}

// checkAnchors refuses an anchor that is defined twice.
func (l *loader) checkAnchors(n *yaml.Node) error {
	if n.Kind != yaml.AliasNode && n.Anchor != "" {
		if l.anchors[n.Anchor] {
			return at(n, "found duplicate anchor")
		}
		l.anchors[n.Anchor] = true
	}
	for _, c := range n.Content {
		if err := l.checkAnchors(c); err != nil {
			return err
		}
	}
	return nil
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
// and so replace (flatten_mapping). Of the pairs that are merged, one whose key is the same object as that of a
// pair before it is left out, so that the first of them counts; of keys that are only equal, the last does.
func (l *loader) flatten(n *yaml.Node) ([]*yaml.Node, error) {
	if n.Kind != yaml.MappingNode {
		return nil, at(n, "expected a mapping")
	}
	if l.nodes += len(n.Content); l.nodes > maxNodes {
		return nil, at(n, "the document is too large")
	}
	var merged, own []*yaml.Node
	seen := map[any]bool{}
	merge := func(from *yaml.Node) error {
		if from.Kind != yaml.MappingNode {
			return at(from, "expected a mapping for merging")
		}
		if from == n || l.open[from] && !slices.Contains(n.Content, from) {
			return at(from, "an anchor that refers to itself is not supported")
		}
		l.open[from] = true
		defer delete(l.open, from)
		content, err := l.flatten(from)
		for i := 0; i+1 < len(content); i += 2 {
			if id := object(alias(content[i])); !seen[id] {
				seen[id] = true
				merged = append(merged, content[i], content[i+1])
			}
		}
		return err
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := alias(n.Content[i]), alias(n.Content[i+1])
		if l.tag(k) != tagMerge {
			own = append(own, n.Content[i], n.Content[i+1])
			continue
		}
		from := []*yaml.Node{v}
		if v.Kind == yaml.SequenceNode {
			from = v.Content
		}
		for _, f := range from {
			if err := merge(alias(f)); err != nil {
				return nil, err
			}
		}
	}
	return append(merged, own...), nil
}

// object tells the values of two keys apart as Python's id() does: a node has its own, but for a text of at
// most one character up to U+00FF, which Python has only one object of.
func object(key *yaml.Node) any {
	if r := []rune(key.Value); key.Kind == yaml.ScalarNode && (len(r) == 0 || len(r) == 1 && r[0] <= 0xff) {
		return key.Value
	}
	return key
}

// pairs are the pairs of an ordered map, as lists of two.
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
		pair := &yaml.Node{Kind: yaml.SequenceNode, Tag: tagSeq, Line: c.Line, Column: c.Column}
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

// binary is base64 text as Python's base64.decodebytes reads it, encoded again.
func binary(text string) (string, error) {
	for _, r := range text {
		if r > 0x7f {
			return "", errors.New("failed to convert base64 data into ascii")
		}
	}
	raw, err := base64.StdEncoding.DecodeString(strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '+' || r == '/' || r == '=' {
			return r
		}
		return -1
	}, text))
	if err != nil {
		return "", errors.New("failed to decode base64 data")
	}
	return base64.StdEncoding.EncodeToString(raw), nil
}
