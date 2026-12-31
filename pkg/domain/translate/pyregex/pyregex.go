// Package pyregex tells whether Python's re module compiles a regular expression: LiteLLM drops a
// JSON schema "pattern" it cannot compile before it sends a tool to OpenAI or Azure
// (drop_non_python_regex_patterns), as OpenAI's validator refuses one.
//
// It is a port of the checks of CPython's re._parser (sre_parse) and of the fixed width
// re._compiler requires of a lookbehind, for str patterns. A \N{...} escape is taken to name a
// character whenever its name is spelled as Unicode names are: Go has no table of the names.
package pyregex

import (
	"strconv"
	"strings"
	"unicode"
)

// maxRepeat is MAXREPEAT, the bound of an unbounded repeat.
const maxRepeat = 1<<32 - 1

// maxGroups is MAXGROUPS.
const maxGroups = 1<<31 - 1

// maxCalls is how deep the calls of _parse_sub and _parse get below LiteLLM's handling of a Chat
// Completions call before Python raises RecursionError, which it treats like re.error: 486 nested
// groups compile and 487 do not, as do 973 and 974 nested conditional references. It also keeps a
// pattern of brackets from overflowing the stack, which ends the whole process.
const maxCalls = 975

// Compiles reports whether re.compile(pattern) succeeds.
func Compiles(pattern string) bool {
	p := &parser{src: []rune(pattern), state: &state{groups: 1, groupWidths: []*width{nil}, groupDict: map[string]int{}, lookbehind: -1}}
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(reError); !ok {
				panic(r)
			}
		}
	}()
	return p.parse()
}

// reError is re.error, raised as a panic inside the parser.
type reError struct{}

func fail() { panic(reError{}) }

// width is a pattern's minimum and maximum length (SubPattern.getwidth).
type width struct{ lo, hi int64 }

func (w width) add(o width) width { return width{capped(w.lo + o.lo), capped(w.hi + o.hi)} }

func capped(n int64) int64 { return min(n, maxRepeat) }

type state struct {
	groups      int // the number of the next group, as State.groups
	groupWidths []*width
	groupDict   map[string]int
	groupRefs   []int // the groups conditional references name by number, checked at the end
	lookbehind  int   // State.lookbehindgroups, -1 for None
	verboseFlag bool  // state.flags & SRE_FLAG_VERBOSE
	typeFlag    rune  // the a or u flag turned on, 0 for none
}

func (s *state) checkGroup(gid int) bool { return gid < s.groups && s.groupWidths[gid] != nil }

func (s *state) checkLookbehindGroup(gid int) {
	if s.lookbehind >= 0 {
		if !s.checkGroup(gid) || gid >= s.lookbehind {
			fail()
		}
	}
}

type parser struct {
	src   []rune
	pos   int
	calls int // the calls of parseSub and parseSeq under way
	state *state
}

// enter counts a call of parseSub or parseSeq until the function it returns is called.
func (p *parser) enter() func() {
	if p.calls++; p.calls > maxCalls {
		fail() // RecursionError
	}
	return func() { p.calls-- }
}

func (p *parser) next() (rune, bool) {
	if p.pos < len(p.src) {
		return p.src[p.pos], true
	}
	return 0, false
}

func (p *parser) nextIs(r rune) bool {
	c, ok := p.next()
	return ok && c == r
}

// token is Tokenizer.get: one character, or a backslash and the character it escapes.
func (p *parser) token() (string, bool) {
	if p.pos >= len(p.src) {
		return "", false
	}
	c := p.src[p.pos]
	p.pos++
	if c != '\\' {
		return string(c), true
	}
	if p.pos >= len(p.src) {
		fail() // bad escape (end of pattern)
	}
	e := p.src[p.pos]
	p.pos++
	return "\\" + string(e), true
}

func (p *parser) match(r rune) bool {
	if p.nextIs(r) {
		p.pos++
		return true
	}
	return false
}

// getWhile reads up to n characters of set.
func (p *parser) getWhile(n int, set string) string {
	var b strings.Builder
	for range n {
		c, ok := p.next()
		if !ok || !strings.ContainsRune(set, c) {
			break
		}
		b.WriteRune(c)
		p.pos++
	}
	return b.String()
}

// getUntil reads a name up to terminator (Tokenizer.getuntil).
func (p *parser) getUntil(terminator rune) string {
	start := p.pos
	for {
		c, ok := p.next()
		if !ok {
			fail()
		}
		p.pos++
		if c == terminator {
			break
		}
	}
	name := string(p.src[start : p.pos-1])
	if name == "" {
		fail()
	}
	return name
}

func (p *parser) parse() bool {
	w := p.parseSub(p.state.verboseFlag, 0)
	if p.pos < len(p.src) {
		fail() // unbalanced parenthesis
	}
	for _, g := range p.state.groupRefs {
		if g >= p.state.groups {
			fail()
		}
	}
	_ = w
	return true
}

// item is one element of a subpattern, as far as the checks need it.
type item struct {
	kind  itemKind
	width width
}

type itemKind int

const (
	kindOther itemKind = iota
	kindAt
	kindRepeat
	kindLiteral
	kindIn
)

// parseSub is _parse_sub: alternatives separated by "|".
func (p *parser) parseSub(verbose bool, nested int) width {
	defer p.enter()()
	w := p.parseSeq(verbose, nested, nested == 0)
	for p.match('|') {
		b := p.parseSeq(verbose, nested, false)
		w = width{min(w.lo, b.lo), max(w.hi, b.hi)}
	}
	return w
}

const (
	specialChars = ".\\[{()*+?^$|"
	repeatChars  = "*+?{"
	digits       = "0123456789"
	octDigits    = "01234567"
	hexDigits    = "0123456789abcdefABCDEF"
	whitespace   = " \t\n\r\v\f"
	asciiLetters = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	flagChars    = "imsxauL"
)

// parseSeq is _parse: the items of one alternative.
func (p *parser) parseSeq(verbose bool, nested int, first bool) width {
	defer p.enter()()
	var items []item
	for {
		c, ok := p.next()
		if !ok || c == '|' || c == ')' {
			break
		}
		this, _ := p.token()
		if verbose {
			if strings.Contains(whitespace, this) && len(this) == 1 {
				continue
			}
			if this == "#" {
				for {
					t, ok := p.token()
					if !ok || t == "\n" {
						break
					}
				}
				continue
			}
		}
		switch {
		case this[0] == '\\':
			items = append(items, p.escape(this))
		case !strings.Contains(specialChars, this):
			items = append(items, item{kind: kindLiteral, width: width{1, 1}})
		case this == "[":
			p.charClass()
			items = append(items, item{kind: kindIn, width: width{1, 1}})
		case strings.Contains(repeatChars, this):
			lo, hi, literal := p.repeatBounds(this)
			if literal {
				items = append(items, item{kind: kindLiteral, width: width{1, 1}})
				continue
			}
			if len(items) == 0 || items[len(items)-1].kind == kindAt {
				fail() // nothing to repeat
			}
			last := items[len(items)-1]
			if last.kind == kindRepeat {
				fail() // multiple repeat
			}
			if !p.match('?') {
				p.match('+')
			}
			items[len(items)-1] = item{kind: kindRepeat, width: width{capped(last.width.lo * lo), capped(last.width.hi * hi)}}
		case this == ".":
			items = append(items, item{width: width{1, 1}})
		case this == "(":
			it, global := p.group(verbose, nested, first && len(items) == 0)
			if global {
				verbose = p.state.verboseFlag
				continue
			}
			if it != nil {
				items = append(items, *it)
			}
		case this == "^" || this == "$":
			items = append(items, item{kind: kindAt})
		}
	}
	var w width
	for _, it := range items {
		w = w.add(it.width)
	}
	return w
}

// repeatBounds reads a repeat's bounds; literal is true for a "{" that opens none.
func (p *parser) repeatBounds(this string) (lo, hi int64, literal bool) {
	switch this {
	case "?":
		return 0, 1, false
	case "*":
		return 0, maxRepeat, false
	case "+":
		return 1, maxRepeat, false
	}
	if p.nextIs('}') {
		return 0, 0, true
	}
	here := p.pos
	loText := p.getWhile(len(p.src), digits)
	hiText := loText
	if p.match(',') {
		hiText = p.getWhile(len(p.src), digits)
	}
	if !p.match('}') {
		p.pos = here
		return 0, 0, true
	}
	lo, hi = 0, maxRepeat
	if loText != "" {
		lo = bound(loText)
	}
	if hiText != "" {
		hi = bound(hiText)
		if hi < lo {
			fail()
		}
	}
	return lo, hi, false
}

func bound(text string) int64 {
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil || n >= maxRepeat {
		fail() // the repetition number is too large
	}
	return n
}

// group parses what follows "(": the item it makes (nil for a comment or a flag group of its own)
// and whether it set global flags.
func (p *parser) group(verbose bool, nested int, first bool) (*item, bool) {
	capture := true
	name := ""
	named := false
	subVerbose := verbose
	if p.match('?') {
		c, ok := p.next()
		if !ok {
			fail()
		}
		p.pos++
		switch {
		case c == 'P':
			switch {
			case p.match('<'):
				name = p.getUntil('>')
				checkGroupName(name)
				named = true
			case p.match('='):
				name = p.getUntil(')')
				checkGroupName(name)
				gid, ok := p.state.groupDict[name]
				if !ok || !p.state.checkGroup(gid) {
					fail()
				}
				p.state.checkLookbehindGroup(gid)
				return &item{width: *p.state.groupWidths[gid]}, false
			default:
				fail()
			}
		case c == ':':
			capture = false
		case c == '#':
			for {
				t, ok := p.next()
				if !ok {
					fail()
				}
				p.pos++
				if t == ')' {
					break
				}
			}
			return nil, false
		case c == '=' || c == '!' || c == '<':
			lookbehind := false
			if c == '<' {
				d, ok := p.next()
				if !ok || (d != '=' && d != '!') {
					fail()
				}
				p.pos++
				lookbehind = true
			}
			saved := p.state.lookbehind
			if lookbehind && saved < 0 {
				p.state.lookbehind = p.state.groups
			}
			w := p.parseSub(verbose, nested+1)
			if lookbehind && saved < 0 {
				p.state.lookbehind = -1
			}
			if !p.match(')') {
				fail()
			}
			if lookbehind && w.lo != w.hi {
				fail() // look-behind requires fixed-width pattern
			}
			return &item{}, false
		case c == '(':
			return p.conditional(verbose, nested), false
		case c == '>':
			capture = false
		case strings.ContainsRune(flagChars, c) || c == '-':
			add, del, global := p.flags(c)
			if global {
				if !first {
					fail() // global flags not at the start of the expression
				}
				return nil, true
			}
			capture = false
			subVerbose = (verbose || strings.ContainsRune(add, 'x')) && !strings.ContainsRune(del, 'x')
		default:
			fail()
		}
	}
	gid := -1
	if capture {
		gid = p.state.groups
		p.state.groups++
		p.state.groupWidths = append(p.state.groupWidths, nil)
		if p.state.groups > maxGroups {
			fail()
		}
		if named {
			if _, dup := p.state.groupDict[name]; dup {
				fail() // redefinition of group name
			}
			p.state.groupDict[name] = gid
		}
	}
	w := p.parseSub(subVerbose, nested+1)
	if !p.match(')') {
		fail()
	}
	if gid >= 0 {
		p.state.groupWidths[gid] = &w
	}
	return &item{width: w}, false
}

// conditional parses "(?(id/name)yes|no)" after "(?(".
func (p *parser) conditional(verbose bool, nested int) *item {
	cond := p.getUntil(')')
	if isIdentifier(cond) {
		gid, ok := p.state.groupDict[cond]
		if !ok {
			fail()
		}
		p.state.checkLookbehindGroup(gid)
	} else {
		n, err := strconv.Atoi(cond)
		if err != nil || n < 0 || !isDecimal(cond) {
			fail() // bad character in group name
		}
		if n == 0 || n >= maxGroups {
			fail()
		}
		p.state.groupRefs = append(p.state.groupRefs, n)
		p.state.checkLookbehindGroup(n)
	}
	yes := p.parseSeq(verbose, nested+1, false)
	w := width{0, yes.hi}
	if p.match('|') {
		no := p.parseSeq(verbose, nested+1, false)
		if p.nextIs('|') {
			fail() // conditional backref with more than two branches
		}
		w = width{min(yes.lo, no.lo), max(yes.hi, no.hi)}
	}
	if !p.match(')') {
		fail()
	}
	return &item{width: w}
}

// flags is _parse_flags after "(?" and its first character c: the flags turned on and off, or
// global for "(?flags)".
func (p *parser) flags(c rune) (add, del string, global bool) {
	if c != '-' {
		for {
			if c == 'L' {
				fail() // cannot use 'L' flag with a str pattern
			}
			if c == 'a' || c == 'u' {
				for _, t := range add {
					if (t == 'a' || t == 'u') && t != c {
						fail()
					}
				}
			}
			add += string(c)
			n, ok := p.next()
			if !ok {
				fail()
			}
			p.pos++
			c = n
			if c == ')' || c == '-' || c == ':' {
				break
			}
			if !strings.ContainsRune(flagChars, c) {
				fail()
			}
		}
	}
	if c == ')' {
		for _, t := range add {
			if (t == 'a' || t == 'u') && p.state.typeFlag != 0 && p.state.typeFlag != t {
				fail()
			}
			if t == 'a' || t == 'u' {
				p.state.typeFlag = t
			}
			if t == 'x' {
				p.state.verboseFlag = true
			}
		}
		return add, "", true
	}
	if c == '-' {
		n, ok := p.next()
		if !ok || !strings.ContainsRune(flagChars, n) {
			fail()
		}
		p.pos++
		c = n
		for {
			if c == 'a' || c == 'u' || c == 'L' {
				fail() // cannot turn off flags 'a', 'u' and 'L'
			}
			del += string(c)
			n, ok := p.next()
			if !ok {
				fail()
			}
			p.pos++
			c = n
			if c == ':' {
				break
			}
			if !strings.ContainsRune(flagChars, c) {
				fail()
			}
		}
	}
	for _, t := range add {
		if strings.ContainsRune(del, t) {
			fail() // flag turned on and off
		}
	}
	return add, del, false
}

// charClass parses a character set after "[".
func (p *parser) charClass() {
	p.match('^')
	empty := true
	for {
		this, ok := p.token()
		if !ok {
			fail() // unterminated character set
		}
		if this == "]" && !empty {
			return
		}
		var lo rune
		literal := true
		if this[0] == '\\' {
			lo, literal = p.classEscape(this)
		} else {
			lo = []rune(this)[0]
		}
		if p.match('-') {
			that, ok := p.token()
			if !ok {
				fail()
			}
			if that == "]" {
				return
			}
			var hi rune
			hiLiteral := true
			if that[0] == '\\' {
				hi, hiLiteral = p.classEscape(that)
			} else {
				hi = []rune(that)[0]
			}
			if !literal || !hiLiteral || hi < lo {
				fail() // bad character range
			}
		}
		empty = false
	}
}

// classEscape is _class_escape: the character an escape in a set stands for, literal false for a
// category (\d, \w, ...).
func (p *parser) classEscape(esc string) (rune, bool) {
	c := []rune(esc)[1]
	switch c {
	case 'a', 'b', 'f', 'n', 'r', 't', 'v', '\\':
		return c, true
	case 'd', 'D', 's', 'S', 'w', 'W':
		return 0, false
	}
	if r, ok := p.codeEscape(c); ok {
		return r, true
	}
	if strings.ContainsRune(octDigits, c) {
		text := string(c) + p.getWhile(2, octDigits)
		n, _ := strconv.ParseInt(text, 8, 32)
		if n > 0o377 {
			fail()
		}
		return rune(n), true
	}
	if strings.ContainsRune(digits, c) || strings.ContainsRune(asciiLetters, c) {
		fail() // bad escape
	}
	return c, true
}

// escape is _escape: an escape outside a set.
func (p *parser) escape(esc string) item {
	c := []rune(esc)[1]
	switch c {
	case 'A', 'b', 'B', 'Z':
		return item{kind: kindAt}
	case 'd', 'D', 's', 'S', 'w', 'W':
		return item{kind: kindIn, width: width{1, 1}}
	case 'a', 'f', 'n', 'r', 't', 'v', '\\':
		return item{kind: kindLiteral, width: width{1, 1}}
	}
	if _, ok := p.codeEscape(c); ok {
		return item{kind: kindLiteral, width: width{1, 1}}
	}
	if c == '0' {
		p.getWhile(2, octDigits)
		return item{kind: kindLiteral, width: width{1, 1}}
	}
	if strings.ContainsRune(digits, c) {
		text := string(c)
		if n, ok := p.next(); ok && strings.ContainsRune(digits, n) {
			p.pos++
			text += string(n)
			if o, ok := p.next(); ok && strings.ContainsRune(octDigits, rune(text[0])) &&
				strings.ContainsRune(octDigits, rune(text[1])) && strings.ContainsRune(octDigits, o) {
				p.pos++
				v, _ := strconv.ParseInt(text+string(o), 8, 32)
				if v > 0o377 {
					fail()
				}
				return item{kind: kindLiteral, width: width{1, 1}}
			}
		}
		gid, _ := strconv.Atoi(text)
		if gid >= p.state.groups || !p.state.checkGroup(gid) {
			fail() // invalid group reference, or one to an open group
		}
		p.state.checkLookbehindGroup(gid)
		return item{width: *p.state.groupWidths[gid]}
	}
	if strings.ContainsRune(asciiLetters, c) {
		fail() // bad escape
	}
	return item{kind: kindLiteral, width: width{1, 1}}
}

// codeEscape reads the \x, \u, \U and \N escapes, whose character follows the letter c; ok is
// false for any other letter.
func (p *parser) codeEscape(c rune) (rune, bool) {
	n := map[rune]int{'x': 2, 'u': 4, 'U': 8}[c]
	switch {
	case n > 0:
		text := p.getWhile(n, hexDigits)
		if len(text) != n {
			fail() // incomplete escape
		}
		v, err := strconv.ParseInt(text, 16, 32)
		if err != nil || v < 0 || v > unicode.MaxRune {
			fail() // beyond U+10FFFF: Python's "bad escape"
		}
		return rune(v), true
	case c == 'N':
		if !p.match('{') {
			fail()
		}
		name := p.getUntil('}')
		if !unicodeName(name) {
			fail() // undefined character name
		}
		return 'a', true
	}
	return 0, false
}

// unicodeName reports whether name is spelled as a Unicode character name or alias.
func unicodeName(name string) bool {
	for _, r := range name {
		if (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != ' ' && r != '-' {
			return false
		}
	}
	return true
}

func checkGroupName(name string) {
	if !isIdentifier(name) {
		fail() // bad character in group name
	}
}

// isIdentifier is str.isidentifier, as far as letters, digits and underscores go.
func isIdentifier(s string) bool {
	for i, r := range []rune(s) {
		if r == '_' || unicode.IsLetter(r) || i > 0 && (unicode.IsDigit(r) || unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r)) {
			continue
		}
		return false
	}
	return s != ""
}

func isDecimal(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
