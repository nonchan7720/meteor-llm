package pyyaml

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
)

// scanner reads the tokens of a document as PyYAML's does (yaml/scanner.py), to refuse what it refuses and
// go.yaml.in/yaml takes, tabs between tokens above all. It makes no tokens: it keeps what the nodes of
// go.yaml.in/yaml do not tell.
type scanner struct {
	text      []rune
	pos       int
	line, col int
	// flow is how many flow collections are open, indent the column of the innermost block collection
	flow    int
	indent  int
	indents []int
	// simpleKey is whether a key without "?" may start here, keys the last place one did, by flow level
	simpleKey bool
	keys      map[int]simpleKey

	// nonSpecific are the places of the nodes with the tag "!"
	nonSpecific map[position]bool
	// anchorAt is where the anchor is that the last token was, if it was one
	anchorAt *position
	// anchors are the anchors so far
	anchors map[string]bool
	// loneKey is the place after a "?" in a flow collection that was the last token, loneLine its line; 0 for none
	loneKey, loneLine int
	// edits are what go.yaml.in/yaml does not take, in what it does
	edits []edit
	// moved is the line of the last edit that moves what follows it, and by how many columns
	moved position
}

type simpleKey struct {
	required       bool
	pos, line, col int
}

// position is a line and column, both from 1.
type position struct{ line, column int }

// edit puts text in the place of the length characters at pos.
type edit struct {
	pos, length int
	text        string
	// end is where spaces make up for a shorter text, so that what follows keeps its column; 0 for nowhere
	end int
}

const (
	breaks = "\r\n\u0085\u2028\u2029"
	// end is what a token ends at, blank what follows an indicator; 0 is the end of the document
	end   = "\x00 " + breaks
	blank = "\x00 \t" + breaks
)

func in(set string, r rune) bool { return strings.ContainsRune(set, r) }

// scan reads the whole of text.
func scan(text string) (*scanner, error) {
	s := &scanner{text: []rune(text), indent: -1, simpleKey: true, keys: map[int]simpleKey{}, nonSpecific: map[position]bool{}, anchors: map[string]bool{}}
	for {
		more, err := s.token()
		if err != nil {
			return nil, err
		}
		if !more {
			return s, nil
		}
	}
}

func (s *scanner) peek(i int) rune {
	if s.pos+i < len(s.text) {
		return s.text[s.pos+i]
	}
	return 0
}

func (s *scanner) forward(n int) {
	for range n {
		if s.pos >= len(s.text) {
			return
		}
		r := s.text[s.pos]
		s.pos++
		if in("\n\u0085\u2028\u2029", r) || r == '\r' && s.peek(0) != '\n' {
			s.line++
			s.col = 0
		} else if r != '\ufeff' {
			s.col++
		}
	}
}

func (s *scanner) fail(format string, args ...any) error {
	return fmt.Errorf("line %d, column %d: "+format, append([]any{s.line + 1, s.col + 1}, args...)...)
}

// at is where go.yaml.in/yaml sees the current place.
func (s *scanner) at() position {
	p := position{s.line + 1, s.col + 1}
	if s.moved.line == p.line {
		p.column += s.moved.column
	}
	return p
}

// token reads the next token (fetch_more_tokens); more is false at the end of the document.
func (s *scanner) token() (more bool, err error) {
	s.skipToToken()
	if err := s.staleKeys(); err != nil {
		return false, err
	}
	s.unwind(s.col)
	anchor := s.anchorAt
	s.anchorAt = nil
	r := s.peek(0)
	indicator := in(blank, s.peek(1))
	if s.loneKey > 0 && in(",:]", r) {
		// go.yaml.in/yaml takes no "?" without a key, nor then a ":" without a space after it
		shift := len(" ~")
		s.edits = append(s.edits, edit{pos: s.loneKey, text: " ~"})
		if s.loneLine != s.line {
			shift = 0
		}
		if r == ':' && !indicator {
			s.edits = append(s.edits, edit{pos: s.pos + 1, text: " "})
			shift++
		}
		if shift > 0 {
			s.moved = position{s.line + 1, s.at().column - s.col - 1 + shift}
		}
	}
	s.loneKey = 0
	switch {
	case r == 0:
		s.unwind(-1)
		return false, s.dropKey()
	case r == '%' && s.col == 0:
		return true, s.document(s.directive)
	case (r == '-' || r == '.') && s.documentMark():
		return true, s.document(func() error { s.forward(3); return nil })
	case r == '[' || r == '{':
		if err := s.saveKey(); err != nil {
			return false, err
		}
		s.flow++
		s.simpleKey = true
		s.forward(1)
	case r == ']' || r == '}':
		if err := s.dropKey(); err != nil {
			return false, err
		}
		s.flow--
		s.simpleKey = false
		s.forward(1)
	case r == ',':
		s.simpleKey = true
		if err := s.dropKey(); err != nil {
			return false, err
		}
		s.forward(1)
	case r == '-' && indicator:
		return true, s.blockIndicator("sequence entries", true)
	case r == '?' && (s.flow > 0 || indicator):
		return true, s.blockIndicator("mapping keys", s.flow == 0)
	case r == ':' && (s.flow > 0 || indicator):
		return true, s.valueIndicator()
	case r == '*' || r == '&':
		return true, s.keyToken(s.anchor)
	case r == '!':
		return true, s.keyToken(func() error { return s.tag(anchor) })
	case (r == '|' || r == '>') && s.flow == 0:
		s.simpleKey = true
		if err := s.dropKey(); err != nil {
			return false, err
		}
		return true, s.blockScalar()
	case r == '\'' || r == '"':
		return true, s.keyToken(s.quoted)
	case s.startsPlain():
		return true, s.keyToken(s.plain)
	default:
		return false, s.fail("found a character that cannot start any token")
	}
	return true, nil
}

func (s *scanner) skipToToken() {
	if s.pos == 0 && s.peek(0) == '\ufeff' {
		s.forward(1)
	}
	for {
		for s.peek(0) == ' ' {
			s.forward(1)
		}
		if s.peek(0) == '#' {
			s.skipLine()
		}
		if !s.lineBreak() {
			return
		}
		if s.flow == 0 {
			s.simpleKey = true
		}
	}
}

// skipLine goes to the end of the line.
func (s *scanner) skipLine() {
	for !in("\x00"+breaks, s.peek(0)) {
		s.forward(1)
	}
}

func (s *scanner) lineBreak() bool {
	if !in(breaks, s.peek(0)) {
		return false
	}
	if s.peek(0) == '\r' && s.peek(1) == '\n' {
		s.forward(1)
	}
	s.forward(1)
	return true
}

// ignoredLine is what may follow a directive or the head of a block scalar on its line.
func (s *scanner) ignoredLine() error {
	for s.peek(0) == ' ' {
		s.forward(1)
	}
	if s.peek(0) == '#' {
		s.skipLine()
	}
	if !in("\x00"+breaks, s.peek(0)) {
		return s.fail("expected a comment or a line break")
	}
	s.lineBreak()
	return nil
}

// staleKeys forgets the places that can start no key any more: a key is on one line, of 1024 characters at most.
func (s *scanner) staleKeys() error {
	for level, k := range s.keys {
		if k.line != s.line || s.pos-k.pos > 1024 {
			if k.required {
				return s.fail("could not find expected ':'")
			}
			delete(s.keys, level)
		}
	}
	return nil
}

func (s *scanner) saveKey() error {
	if !s.simpleKey {
		return nil
	}
	if err := s.dropKey(); err != nil {
		return err
	}
	s.keys[s.flow] = simpleKey{required: s.flow == 0 && s.indent == s.col, pos: s.pos, line: s.line, col: s.col}
	return nil
}

func (s *scanner) dropKey() error {
	if s.keys[s.flow].required {
		return s.fail("could not find expected ':'")
	}
	delete(s.keys, s.flow)
	return nil
}

func (s *scanner) unwind(col int) {
	for s.flow == 0 && s.indent > col {
		s.indent = s.indents[len(s.indents)-1]
		s.indents = s.indents[:len(s.indents)-1]
	}
}

func (s *scanner) addIndent(col int) {
	if s.indent < col {
		s.indents = append(s.indents, s.indent)
		s.indent = col
	}
}

// document reads a directive or a document mark, which ends the collections before it.
func (s *scanner) document(read func() error) error {
	s.unwind(-1)
	if err := s.dropKey(); err != nil {
		return err
	}
	s.simpleKey = false
	return read()
}

func (s *scanner) documentMark() bool {
	r := s.peek(0)
	return s.col == 0 && (r == '-' || r == '.') && s.peek(1) == r && s.peek(2) == r && in(blank, s.peek(3))
}

// blockIndicator reads a "-" or "?".
func (s *scanner) blockIndicator(what string, simpleKey bool) error {
	if s.flow == 0 {
		if !s.simpleKey {
			return s.fail("%s are not allowed here", what)
		}
		s.addIndent(s.col)
	}
	s.simpleKey = simpleKey
	if err := s.dropKey(); err != nil {
		return err
	}
	s.forward(1)
	if s.flow > 0 {
		s.loneKey, s.loneLine = s.pos, s.line
	}
	return nil
}

// valueIndicator reads a ":".
func (s *scanner) valueIndicator() error {
	if k, ok := s.keys[s.flow]; ok {
		delete(s.keys, s.flow)
		if s.flow == 0 {
			s.addIndent(k.col)
		}
		s.simpleKey = false
	} else {
		if s.flow == 0 {
			if !s.simpleKey {
				return s.fail("mapping values are not allowed here")
			}
			s.addIndent(s.col)
		}
		s.simpleKey = s.flow == 0
	}
	s.forward(1)
	return nil
}

// keyToken reads a token that may start a key.
func (s *scanner) keyToken(read func() error) error {
	if err := s.saveKey(); err != nil {
		return err
	}
	s.simpleKey = false
	return read()
}

// word reads letters, digits, "-" and "_".
func (s *scanner) word() (string, error) {
	start := s.pos
	for r := s.peek(0); isWord(r); r = s.peek(0) {
		s.forward(1)
	}
	if s.pos == start {
		return "", s.fail("expected an alphabetic or numeric character")
	}
	return string(s.text[start:s.pos]), nil
}

func isWord(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r == '-' || r == '_'
}

func isHex(r rune) bool {
	return r >= '0' && r <= '9' || r >= 'A' && r <= 'F' || r >= 'a' && r <= 'f'
}

func (s *scanner) directive() error {
	s.forward(1)
	name, err := s.word()
	if err != nil {
		return err
	}
	if !in(end, s.peek(0)) {
		return s.fail("expected an alphabetic or numeric character")
	}
	switch name {
	case "YAML", "TAG":
		// go.yaml.in/yaml reads their values, and ends them at a tab too
		for r := s.peek(0); !in("\x00\t#"+breaks, r); r = s.peek(0) {
			s.forward(1)
		}
	default:
		s.skipLine()
	}
	return s.ignoredLine()
}

func (s *scanner) anchor() error {
	defined := s.peek(0) == '&'
	if defined {
		at := s.at()
		s.anchorAt = &at
	}
	start := *s
	s.forward(1)
	name, err := s.word()
	switch {
	case err != nil:
		return err
	case !in(blank+"?:,]}%@`", s.peek(0)):
		return s.fail("expected an alphabetic or numeric character")
	case defined && s.anchors[name]:
		return start.fail("found duplicate anchor")
	case !defined && !s.anchors[name]:
		return start.fail("found undefined alias")
	}
	s.anchors[name] = true
	return nil
}

// tag reads a tag, after the anchor of the same node if there is one.
func (s *scanner) tag(anchor *position) error {
	at := s.at()
	if anchor != nil {
		at = *anchor
	}
	s.forward(1)
	verbatim := s.peek(0) == '<'
	if in(blank, s.peek(0)) {
		s.nonSpecific[at] = true
	}
	for r := s.peek(0); isWord(r) || r != 0 && in(`;/?:@&=+$,.!~*'()[]%`, r) || verbatim && (r == '<' || r == '>'); r = s.peek(0) {
		s.forward(1)
	}
	if !in(end, s.peek(0)) {
		return s.fail("expected a space after a tag")
	}
	return nil
}

func (s *scanner) blockScalar() error {
	s.forward(1)
	head, increment := s.pos, 0
	for i, seen := 0, ""; i < 2; i++ {
		r := s.peek(0)
		switch {
		case in("+-", r) && seen != "chomping":
			seen = "chomping"
		case r >= '0' && r <= '9' && seen != "indentation":
			if r == '0' {
				return s.fail("expected an indentation indicator in the range 1-9")
			}
			increment, seen = int(r-'0'), "indentation"
		default:
			continue
		}
		s.forward(1)
	}
	if !in(end, s.peek(0)) {
		return s.fail("expected chomping or indentation indicators")
	}
	if err := s.ignoredLine(); err != nil {
		return err
	}
	indent := max(s.indent+1, 1)
	if increment > 0 {
		indent += increment - 1
		s.scalarBreaks(indent)
	} else {
		deepest := 0
		for in(" "+breaks, s.peek(0)) {
			if !s.lineBreak() {
				s.forward(1)
				deepest = max(deepest, s.col)
			}
		}
		if first := max(indent, deepest); s.col == first && s.peek(0) == '\t' && first-indent < 9 {
			// go.yaml.in/yaml finds no indentation before a tab: it is told
			s.edits = append(s.edits, edit{pos: head, text: strconv.Itoa(first - indent + 1)})
		}
		indent = max(indent, deepest)
	}
	for s.col == indent && s.peek(0) != 0 {
		s.skipLine()
		s.lineBreak()
		s.scalarBreaks(indent)
	}
	return nil
}

// scalarBreaks goes over the empty lines of a block scalar and the indentation of the next one.
func (s *scanner) scalarBreaks(indent int) {
	for {
		for s.col < indent && s.peek(0) == ' ' {
			s.forward(1)
		}
		if !s.lineBreak() {
			return
		}
	}
}

func (s *scanner) quoted() error {
	quote := s.peek(0)
	first := len(s.edits)
	s.forward(1)
	for s.peek(0) != quote || quote == '\'' && s.peek(1) == '\'' {
		r := s.peek(0)
		switch {
		case r == 0:
			return s.fail("found unexpected end of stream")
		case r == '\'' && quote == '\'':
			s.forward(2)
		case r == '\\' && quote == '"':
			if err := s.escape(); err != nil {
				return err
			}
		case in(breaks, r):
			s.lineBreak()
			// what is on a line above moves nothing after the scalar
			first = len(s.edits)
			if s.documentMark() {
				return s.fail("found unexpected document separator")
			}
		default:
			s.forward(1)
		}
	}
	s.forward(1)
	for i := range s.edits[first:] {
		s.edits[first+i].end = s.pos
	}
	return nil
}

// escape reads an escape in double quotes.
func (s *scanner) escape() error {
	digits := map[rune]int{'x': 2, 'u': 4, 'U': 8}[s.peek(1)]
	switch {
	case digits > 0:
		if r, ok := s.surrogatePair(); ok {
			s.edits = append(s.edits, edit{pos: s.pos, length: len(`\ud83d\ude00`), text: fmt.Sprintf(`\U%08X`, r)})
			s.forward(len(`\ud83d\ude00`))
			return nil
		}
		s.forward(2)
		for range digits {
			if !isHex(s.peek(0)) {
				return s.fail("expected an escape sequence of %d hexadecimal numbers", digits)
			}
			s.forward(1)
		}
	case s.peek(1) == '\r' && s.peek(2) == '\n':
		s.forward(1)
	case s.peek(1) == '/':
		s.edits = append(s.edits, edit{pos: s.pos, length: 2, text: "/"})
		s.forward(2)
	case s.peek(1) != 0 && in("0abt\tnvfre \"\\N_LP", s.peek(1)):
		s.forward(2)
	case in(breaks, s.peek(1)):
		s.forward(1)
	default:
		return s.fail("found an unknown escape character")
	}
	return nil
}

// surrogatePair is the character of the escaped surrogate pair that starts here. PyYAML keeps the two halves,
// which are the character once the text is encoded as JSON.
func (s *scanner) surrogatePair() (rune, bool) {
	half := func(at int) rune {
		if s.peek(at) != '\\' || s.peek(at+1) != 'u' || s.pos+at+6 > len(s.text) {
			return 0
		}
		v, err := strconv.ParseUint(string(s.text[s.pos+at+2:s.pos+at+6]), 16, 16)
		if err != nil {
			return 0
		}
		return rune(v)
	}
	r := utf16.DecodeRune(half(0), half(6))
	return r, r != unicode.ReplacementChar
}

func (s *scanner) startsPlain() bool {
	r := s.peek(0)
	return !in(blank+"-?:,[]{}#&*!|>'\"%@`", r) ||
		!in(blank, s.peek(1)) && (r == '-' || s.flow == 0 && (r == '?' || r == ':'))
}

func (s *scanner) plain() error {
	indent := s.indent + 1
	flowEnd := ""
	if s.flow > 0 {
		flowEnd = ",[]{}"
	}
	for s.peek(0) != '#' {
		start := s.pos
		for {
			r := s.peek(0)
			if in(blank, r) || r == ':' && in(blank+flowEnd, s.peek(1)) || s.flow > 0 && in(",?[]{}", r) {
				break
			}
			s.forward(1)
		}
		if s.flow > 0 && s.peek(0) == ':' && in(flowEnd, s.peek(1)) {
			// go.yaml.in/yaml takes a ":" before a "," or a bracket as part of the scalar
			s.edits = append(s.edits, edit{pos: s.pos + 1, text: " "})
			s.moved = position{s.line + 1, s.at().column - s.col - 1 + len(" ")}
		}
		if s.pos == start {
			break
		}
		s.simpleKey = false
		if !s.plainSpaces() || s.flow == 0 && s.col < indent {
			break
		}
	}
	return nil
}

// plainSpaces goes over the spaces and line breaks in a plain scalar; it is false where the scalar ends.
func (s *scanner) plainSpaces() bool {
	start := s.pos
	for s.peek(0) == ' ' {
		s.forward(1)
	}
	if !s.lineBreak() {
		return s.pos > start
	}
	s.simpleKey = true
	for !s.documentMark() {
		if s.peek(0) == ' ' {
			s.forward(1)
		} else if !s.lineBreak() {
			return true
		}
	}
	return false
}

// edited is the text for go.yaml.in/yaml.
func (s *scanner) edited() string {
	var out strings.Builder
	if len(s.text) > 1 && s.text[0] == '\ufeff' && s.text[1] == '\ufeff' {
		// PyYAML takes the first off, go.yaml.in/yaml two
		out.WriteRune('\ufeff')
	}
	pos, spaces := 0, 0
	for i, e := range s.edits {
		out.WriteString(string(s.text[pos:e.pos]) + e.text)
		pos = e.pos + e.length
		if e.end == 0 {
			continue
		}
		spaces += e.length - len(e.text)
		if i+1 == len(s.edits) || s.edits[i+1].end != e.end {
			out.WriteString(string(s.text[pos:e.end]) + strings.Repeat(" ", spaces))
			pos, spaces = e.end, 0
		}
	}
	out.WriteString(string(s.text[pos:]))
	return out.String()
}
