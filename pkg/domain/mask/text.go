// Package mask takes what the guardrails masked of a call out of the places where their own rewrite does not
// reach: what no guardrail reads of an answer, the logs, and the errors.
package mask

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Redacted stands for a word that is taken out.
const Redacted = "[REDACTED]"

// minAnywhere is how long a word is before it is looked for inside other words too, in characters: a shorter one
// (a first name, an age) is part of unrelated words.
const minAnywhere = 8

// Mask takes words out of texts; nil takes none. A word is found
//
//   - without regard to case;
//   - whatever parts it, where it has a space: a run of spaces, a line break, or a sign that names and
//     addresses put there ("John.Smith"). Between letters of a script written without spaces there may be a space
//     or not;
//   - escaped as in a JSON string or in a URL;
//   - as a word of its own only, when it is short.
type Mask struct {
	// words are by their first character, the longest first
	words map[rune][]word
}

type word struct {
	// runes are folded; a gap stands for what parts them
	runes []rune
	// long is whether it is found inside other words
	long bool
}

const gap = ' '

// New is the mask of words, nil without any.
func New(words []string) *Mask {
	m := &Mask{words: map[rune][]word{}}
	for _, w := range words {
		folded := foldedWord(w)
		if len(folded) == 0 {
			continue
		}
		at := m.words[folded[0]]
		if !slices.ContainsFunc(at, func(known word) bool { return slices.Equal(known.runes, folded) }) {
			m.words[folded[0]] = append(at, word{folded, len(folded) >= minAnywhere})
		}
	}
	if len(m.words) == 0 {
		return nil
	}
	for _, at := range m.words {
		slices.SortFunc(at, func(a, b word) int { return len(b.runes) - len(a.runes) })
	}
	return m
}

// foldedWord is w as it is looked for: a gap for each run of what may part words that has a space in it.
func foldedWord(w string) []rune {
	runes := []rune(strings.TrimSpace(w))
	var out []rune
	for i := 0; i < len(runes); {
		end := i
		for end < len(runes) && parts(runes[end]) {
			end++
		}
		switch {
		case end == i:
			out = append(out, fold(runes[i]))
			i++
		case i > 0 && end < len(runes) && slices.ContainsFunc(runes[i:end], unicode.IsSpace):
			out = append(out, gap)
			i = end
		default:
			for ; i < end; i++ {
				if !unicode.IsSpace(runes[i]) {
					out = append(out, fold(runes[i]))
				}
			}
		}
	}
	return out
}

// Text is s without the words.
func (m *Mask) Text(s string) string { return m.without(s, false) }

// ID is s, an id or the name of a field, without the words that none has by chance: the long ones.
func (m *Mask) ID(s string) string { return m.without(s, true) }

func (m *Mask) without(s string, longOnly bool) string {
	if m == nil || s == "" {
		return s
	}
	found := m.find(readAsIs(s), longOnly)
	if strings.ContainsAny(s, `\%`) {
		found = append(found, m.find(readEscaped(s), longOnly)...)
		slices.SortFunc(found, func(a, b span) int { return a.start - b.start })
	}
	if len(found) == 0 {
		return s
	}
	var out strings.Builder
	done := 0
	for i, f := range found {
		if i > 0 && f.start < done {
			// it runs into the one before
			done = max(done, f.end)
			continue
		}
		out.WriteString(s[done:f.start])
		out.WriteString(Redacted)
		done = f.end
	}
	out.WriteString(s[done:])
	return out.String()
}

// span is where a word is in a text.
type span struct{ start, end int }

// reading is a text as the words are looked for in it: its characters, folded, and where each starts in the
// text; one more for where it ends.
type reading struct {
	runes []rune
	at    []int
}

func readAsIs(s string) reading {
	r := reading{make([]rune, 0, len(s)), make([]int, 0, len(s)+1)}
	for i, c := range s {
		r.runes, r.at = append(r.runes, fold(c)), append(r.at, i)
	}
	r.at = append(r.at, len(s))
	return r
}

// find is where the words are in r.
func (m *Mask) find(r reading, longOnly bool) []span {
	var found []span
	for i := range r.runes {
		for _, w := range m.words[r.runes[i]] {
			if longOnly && !w.long {
				continue
			}
			end := w.endIn(r.runes, i)
			if end < 0 || !w.long && (i > 0 && joined(r.runes[i-1], r.runes[i]) || end < len(r.runes) && joined(r.runes[end-1], r.runes[end])) {
				continue
			}
			// another may start in it
			found = append(found, span{r.at[i], r.at[end]})
			break
		}
	}
	return found
}

// endIn is where w ends in text when it starts at i, -1 when it does not.
func (w word) endIn(text []rune, i int) int {
	for k, c := range w.runes {
		between := k > 0 && (c == gap && unspaced(w.runes[k-1]) && unspaced(w.runes[k+1]) || unspaced(w.runes[k-1]) && unspaced(c))
		if c == gap || between {
			start := i
			for i < len(text) && parts(text[i]) {
				i++
			}
			if c == gap {
				if i == start && !between {
					return -1
				}
				continue
			}
		}
		if i >= len(text) || text[i] != c {
			return -1
		}
		i++
	}
	return i
}

// parts is whether r may stand between the words of a name.
func parts(r rune) bool {
	return unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || strings.ContainsRune(`._-+,・·‐‑–—`, r)
}

// unspaced is whether r is of a script that is written without spaces, or where a name may be.
func unspaced(r rune) bool {
	return r == 'ー' || unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul,
		unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// joined is whether a and b, side by side, are of one word.
func joined(a, b rune) bool { return ofWord(a) && ofWord(b) }

func ofWord(r rune) bool {
	return (unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)) && !unspaced(r)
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
