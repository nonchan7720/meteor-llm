package mask

import (
	_ "embed"
	"html"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

//go:generate go run ./testdata/gen
//go:embed nfkd.txt
var nfkd string

// decompositions are what a character is made of (NFKD), of those that are made of others.
var decompositions = sync.OnceValue(func() map[rune]string {
	out := make(map[rune]string, 6000)
	for line := range strings.Lines(nfkd) {
		r, size := utf8.DecodeRuneInString(line)
		out[r] = strings.TrimSuffix(line[size:], "\n")
	}
	return out
})

// char is a character of a text as words are looked for in it: folded, so that it is the same in either case, and
// cased, as it is. Of one that is made of several there are several, all of them from start to end in the text.
type char struct {
	folded, cased, start, end int32
}

// reading is a text as the words are looked for in it. Several backslashes are one, which a JSON string has two for,
// and a string in it four.
type reading struct {
	chars []char
	// accents is whether a Latin letter with an accent is another than the letter without
	accents bool
}

func readAsIs(s string, accents bool) reading {
	r := reading{make([]char, 0, len(s)), accents}
	for i := 0; i < len(s); {
		c, size := utf8.DecodeRuneInString(s[i:])
		if c == '\\' {
			size = backslashes(s[i:])
		}
		r.add(c, int32(i), int32(i+size)) //nolint:gosec // no body is that long
		i += size
	}
	return r.ordered()
}

// readEscaped is the reading of s, of which a part may be a JSON string, in however many others, a URL or HTML: an
// escape is the character it stands for.
func readEscaped(s string, accents bool) reading {
	r := reading{make([]char, 0, len(s)), accents}
	for i := 0; i < len(s); {
		c, size := jsonEscape(s[i:])
		if size == 0 {
			c, size = urlEscape(s[i:])
		}
		if size == 0 {
			c, size = htmlEscape(s[i:])
		}
		if size == 0 {
			c, size = utf8.DecodeRuneInString(s[i:])
		}
		r.add(c, int32(i), int32(i+size)) //nolint:gosec // no body is that long
		i += size
	}
	return r.ordered()
}

// The syllables of Hangul, which are made of a leading consonant, a vowel and maybe a trailing consonant.
const (
	hangulFirst, hangulLast            = 0xAC00, 0xD7A3
	leadFirst, vowelFirst, trailBefore = 0x1100, 0x1161, 0x11A7
	vowels, trails                     = 21, 28
)

// add adds the character c, from start to end in the text.
func (r *reading) add(c rune, start, end int32) {
	if c < utf8.RuneSelf {
		r.chars = append(r.chars, char{unicode.ToLower(c), c, start, end})
		return
	}
	switch {
	case unicode.In(c, unicode.Cf, unicode.Variation_Selector):
		// it is not seen
		if n := len(r.chars); n > 0 {
			r.chars[n-1].end = end
		}
		return
	case c == 'ß' || c == 'ẞ':
		r.chars = append(r.chars, char{'s', c, start, end}, char{'s', c, start, end})
		return
	case c == 'İ' || c == 'ı':
		r.chars = append(r.chars, char{'i', c, start, end})
		return
	case hangulFirst <= c && c <= hangulLast:
		i := c - hangulFirst
		for _, part := range []rune{leadFirst + i/(vowels*trails), vowelFirst + i%(vowels*trails)/trails, trailBefore + i%trails} {
			if part != trailBefore {
				r.chars = append(r.chars, char{part, part, start, end})
			}
		}
		return
	}
	parts, ok := decompositions()[c]
	if !ok {
		r.append(c, start, end)
		return
	}
	for _, part := range parts {
		r.append(part, start, end)
	}
}

// append adds a character that is not made of others.
func (r *reading) append(c rune, start, end int32) {
	if n := len(r.chars); n > 0 {
		letter := r.chars[n-1].folded
		if c == '\u0307' && letter == 'i' || !r.accents && unicode.Is(unicode.Mn, c) && unicode.Is(unicode.Latin, letter) {
			// the dot of an i, which a capital one has of its own in Turkish, or an accent
			r.chars[n-1].end = end
			return
		}
	}
	r.chars = append(r.chars, char{fold(c), c, start, end})
}

// ordered is r with the accents of each letter in one order: they may be written in any.
func (r reading) ordered() reading {
	for i := 0; i < len(r.chars); i++ {
		end := i
		for end < len(r.chars) && unicode.Is(unicode.Mn, r.chars[end].folded) {
			end++
		}
		if end-i > 1 {
			marks := r.chars[i:end]
			first, last := marks[0].start, marks[len(marks)-1].end
			slices.SortStableFunc(marks, func(a, b char) int { return int(a.folded - b.folded) })
			for j := range marks {
				marks[j].start, marks[j].end = first, last
			}
		}
		i = max(i, end-1)
	}
	return r
}

// fold is one of the characters that are r but for their case.
func fold(r rune) rune {
	if r < utf8.RuneSelf {
		return unicode.ToLower(r)
	}
	least := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		least = min(least, f)
	}
	return unicode.ToLower(least)
}

// jsonEscapes are the characters of the short escapes.
var jsonEscapes = map[byte]rune{'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t', '"': '"', '/': '/'}

// backslashes is how many s starts with.
func backslashes(s string) int { return len(s) - len(strings.TrimLeft(s, `\`)) }

// jsonEscape is the character of the escape that s starts with, and its length: 0 when it starts with no backslash.
// The backslash of a string in a string is escaped itself. Those that escape nothing are one.
func jsonEscape(s string) (rune, int) {
	slashes := backslashes(s)
	if slashes == 0 {
		return 0, 0
	}
	rest := s[slashes:]
	if rest == "" {
		return '\\', slashes
	}
	if c, ok := jsonEscapes[rest[0]]; ok {
		return c, slashes + 1
	}
	c, ok := codeUnit(rest)
	if !ok {
		return '\\', slashes
	}
	if !utf16.IsSurrogate(c) {
		return c, slashes + 5
	}
	second := rest[5+backslashes(rest[5:]):]
	if low, ok := codeUnit(second); ok {
		if whole := utf16.DecodeRune(c, low); whole != utf8.RuneError {
			return whole, len(s) - len(second) + 5
		}
	}
	return utf8.RuneError, slashes + 5
}

// codeUnit is the number of the "uXXXX" that s starts with.
func codeUnit(s string) (rune, bool) {
	if len(s) < 5 || s[0] != 'u' {
		return 0, false
	}
	n, err := strconv.ParseUint(s[1:5], 16, 16)
	return rune(n), err == nil
}

// urlEscape is the character of the percent-encoded bytes that s starts with, and their length: 0 when it starts
// with none.
func urlEscape(s string) (rune, int) {
	var b []byte
	for len(b) < utf8.UTFMax && len(s) >= 3*len(b)+3 && s[3*len(b)] == '%' {
		n, err := strconv.ParseUint(s[3*len(b)+1:3*len(b)+3], 16, 8)
		if err != nil {
			break
		}
		if b = append(b, byte(n)); utf8.FullRune(b) {
			break
		}
	}
	if len(b) == 0 {
		return 0, 0
	}
	c, size := utf8.DecodeRune(b)
	return c, 3 * size
}

// maxEntity is how long the name of an HTML entity is that is looked for.
const maxEntity = 34

// htmlEscape is the character of the entity that s starts with, and its length: 0 when it starts with none.
func htmlEscape(s string) (rune, int) {
	if s[0] != '&' {
		return 0, 0
	}
	end := strings.IndexByte(s[:min(len(s), maxEntity)], ';')
	if end < 0 {
		return 0, 0
	}
	text := html.UnescapeString(s[:end+1])
	c, size := utf8.DecodeRuneInString(text)
	if size != len(text) {
		return 0, 0
	}
	return c, end + 1
}
