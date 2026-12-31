// Package secret keeps secrets out of logs.
package secret

import (
	"html"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	mark = "REDACTED"

	// minPart is the length of the shortest start of a secret that is taken for one at the end of a text
	// that is whole: whoever wrote the text may have cut what it quotes.
	minPart = 4

	// maxEscape is the length of the longest escape looked for (a few levels of escaping within another).
	maxEscape = 16

	// escapes are the characters an escape starts with.
	escapes = `\%&+`
)

// Mask replaces the secrets in s, however they are written: as they are, or escaped for JSON, Go, a URL
// or HTML, also more than once. Secrets that overlap give one mark. cut says that s ends too early (at a
// limit, or by an error): what may be the start of a secret at its end is left out, however short.
//
// Each secret is looked for as given, an empty one is not: leave out those too short to be one, which
// any text holds.
func Mask(s string, secrets []string, cut bool) string {
	var starts [256]bool // the bytes a secret may start with
	for _, secret := range secrets {
		if secret != "" {
			starts[secret[0]] = true
		}
	}
	for _, c := range []byte(escapes) {
		starts[c] = true
	}
	var out strings.Builder
	end := 0 // of the secrets found so far
	for i := range len(s) {
		if !starts[s[i]] {
			continue
		}
		found := i
		for _, secret := range secrets {
			n, part := match(s[i:], secret)
			if part > 0 && cut && i >= end {
				return out.String() + s[end:i]
			}
			if part >= minPart || part > 0 && cut {
				n = len(s) - i
			}
			found = max(found, i+n)
		}
		if found <= end || found == i {
			continue
		}
		if i >= end {
			out.WriteString(s[end:i] + mark)
		}
		end = found
	}
	if end == 0 {
		return s
	}
	return out.String() + s[end:]
}

// match is the length of the start of s that writes secret, 0 for none. part is how much of the secret
// the whole of s writes when s ends first.
func match(s, secret string) (n, part int) {
	if secret == "" || s[0] != secret[0] && !strings.Contains(escapes, s[:1]) {
		return 0, 0
	}
	// an escape may also be the secret's own text: each reading is followed
	type reading struct{ s, secret int }
	readings := []reading{{}}
	for len(readings) > 0 {
		var next []reading
		for _, r := range readings {
			for r.s < len(s) && r.secret < len(secret) && s[r.s] == secret[r.secret] && !strings.Contains(escapes, s[r.s:r.s+1]) {
				r.s++
				r.secret++
			}
			switch rest := s[r.s:]; {
			case r.secret == len(secret):
				n = max(n, r.s)
			case rest == "":
				part = max(part, r.secret)
			default:
				if len(rest) < maxEscape && cutEscape.MatchString(rest) {
					part = max(part, r.secret, 1)
				}
				for _, w := range written(rest) {
					to := reading{r.s + w.n, r.secret + len(w.text)}
					if strings.HasPrefix(secret[r.secret:], w.text) && !slices.Contains(next, to) {
						next = append(next, to)
					}
				}
			}
		}
		readings = next
	}
	return n, part
}

// cutEscape is an escape whose end is missing.
var cutEscape = regexp.MustCompile(`^(?:%(?:25)*[0-9a-fA-F]?|\\+(?:[uUx][0-9a-fA-F]*)?|&#?\w*)$`)

type writing struct {
	text string
	n    int
}

// written is what the start of s may stand for: its first byte, or the escape there.
func written(s string) []writing {
	out := []writing{{s[:1], 1}}
	add := func(text string, n int) { out = append(out, writing{text, n}) }
	switch s = s[:min(len(s), maxEscape)]; s[0] {
	case '+':
		add(" ", 1)
	case '%':
		for i := 1; ; i += 2 { // %2F, %252F, ...
			if len(s) < i+2 {
				break
			}
			b, err := strconv.ParseUint(s[i:i+2], 16, 8)
			if err != nil {
				break
			}
			add(string([]byte{byte(b)}), i+2)
			if b == '+' {
				add(" ", i+2)
			}
			if s[i:i+2] != "25" {
				break
			}
		}
	case '\\':
		rest := strings.TrimLeft(s, `\`)
		slashes := len(s) - len(rest)
		for n := 2; n <= slashes; n *= 2 { // each escaping doubles them
			add(`\`, n)
		}
		if rest == "" {
			break
		}
		add(rest[:1], slashes+1) // \/ and \"
		if r, multibyte, tail, err := strconv.UnquoteChar(`\`+rest, 0); err == nil {
			text := string(r)
			if !multibyte {
				text = string([]byte{byte(r)})
			}
			add(text, len(s)-len(tail))
		}
	case '&':
		if ref, _, ok := strings.Cut(s, ";"); ok {
			add(html.UnescapeString(ref+";"), len(ref)+1)
		}
	}
	return out
}
