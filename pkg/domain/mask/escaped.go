package mask

import (
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// readEscaped is the reading of s, of which a part may be a JSON string, in however many others, or a URL: an
// escape is the character it stands for.
func readEscaped(s string) reading {
	r := reading{make([]rune, 0, len(s)), make([]int, 0, len(s)+1)}
	for i := 0; i < len(s); {
		c, size := jsonEscape(s[i:])
		if size == 0 {
			c, size = urlEscape(s[i:])
		}
		if size == 0 {
			c, size = utf8.DecodeRuneInString(s[i:])
		}
		r.runes, r.at = append(r.runes, fold(c)), append(r.at, i)
		i += size
	}
	r.at = append(r.at, len(s))
	return r
}

// jsonEscapes are the characters of the short escapes.
var jsonEscapes = map[byte]rune{'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t', '"': '"', '/': '/'}

// jsonEscape is the character of the escape that s starts with, and its length: 0 when it starts with none. The
// backslash of a string in a string is escaped itself.
func jsonEscape(s string) (rune, int) {
	rest := strings.TrimLeft(s, `\`)
	slashes := len(s) - len(rest)
	if slashes == 0 || rest == "" {
		return 0, 0
	}
	if c, ok := jsonEscapes[rest[0]]; ok {
		return c, slashes + 1
	}
	c, ok := codeUnit(rest)
	if !ok {
		return 0, 0
	}
	if !utf16.IsSurrogate(c) {
		return c, slashes + 5
	}
	second := strings.TrimLeft(rest[5:], `\`)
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
