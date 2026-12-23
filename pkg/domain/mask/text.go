// Package mask takes what the guardrails masked of a call out of the places where their own rewrite does not
// reach: what no guardrail reads of an answer, the logs, and the errors.
package mask

import (
	"slices"
	"strings"
	"unicode"
)

// Redacted stands for a word that is taken out.
const Redacted = "[REDACTED]"

const (
	// minAnywhere is how long a word is before it is looked for inside other words too, in characters: a shorter
	// one (a first name, an age) is part of unrelated words.
	minAnywhere = 8
	// minNumber is how many digits a number has before it is looked for however its digits are grouped.
	minNumber = 7
)

// Mask takes words out of texts; nil takes none. A word is found
//
//   - in any of the forms Unicode has for its characters (full-width letters, half-width kana, accents of their
//     own), and without regard to case;
//   - whatever parts it, or nothing, where a space or a sign parts it: "John Smith" is "John.Smith" and
//     "JohnSmith". Between letters of a script written without spaces there may be a space or not, and a number is
//     found by its digits. Only the signs of an e-mail address are part of it;
//   - escaped as in a JSON string, a URL or HTML;
//   - as a word of its own only, when it is short.
type Mask struct {
	// words are by their first character, the longest first
	words map[rune][]word
	// client is whether the masked text is a client's: see Client
	client bool
}

type word struct {
	// runes are what the word is looked for by; a gap stands for what parts them
	runes []char
	// long is whether it is found inside other words
	long bool
	// common is whether it may be a common word too: it is short and has one part
	common bool
	// single is whether it is one character of a script written without spaces
	single bool
	// number is whether anything may part its digits
	number bool
	// address is whether its signs are part of it
	address bool
}

const gap = ' '

// New is the mask of words for a log, nil without any. No log may hold what was masked, so it takes out what
// may be one of the words.
func New(words []string) *Mask {
	m := &Mask{words: map[rune][]word{}}
	for _, text := range words {
		w, ok := newWord(text)
		if !ok {
			continue
		}
		first := w.runes[0].folded
		if !slices.ContainsFunc(m.words[first], w.same) {
			m.words[first] = append(m.words[first], w)
		}
	}
	if len(m.words) == 0 {
		return nil
	}
	for _, at := range m.words {
		slices.SortStableFunc(at, func(a, b word) int { return len(b.runes) - len(a.runes) })
	}
	return m
}

// Client is the mask of words for what a client gets, nil without any: a short word, which may be a common one
// too, is taken out only in its own case, and nothing of the fields that name things or that only the API can read,
// which the client sends back.
func Client(words []string) *Mask {
	m := New(words)
	if m != nil {
		m.client = true
	}
	return m
}

// newWord is text as it is looked for, false when there is nothing in it.
func newWord(text string) (word, bool) {
	chars := readAsIs(strings.TrimSpace(text)).chars
	first := slices.IndexFunc(chars, inWord)
	if first < 0 {
		// signs alone
		return word{runes: chars, address: true}, len(chars) > 0
	}
	last := len(chars) - 1
	for !inWord(chars[last]) {
		last--
	}
	digits, spaces, at := true, false, false
	for _, c := range chars[first : last+1] {
		if inWord(c) {
			digits = digits && unicode.IsDigit(c.folded)
		} else {
			spaces, at = spaces || unicode.IsSpace(c.folded), at || c.folded == '@'
		}
	}
	size := length(chars[first : last+1])
	w := word{address: at && !spaces, number: digits && size >= minNumber}
	from, to := first, last+1
	if !w.number && size < minAnywhere {
		// the signs around a short word may tell it from another
		for from > 0 && !encloses(chars[from-1].folded) {
			from--
		}
		for to < len(chars) && !encloses(chars[to].folded) {
			to++
		}
	}
	for i, c := range chars[from:to] {
		inside := from+i > first && from+i < last
		switch {
		case inWord(c) || w.address || !inside:
			w.runes = append(w.runes, c)
		case !w.number && w.runes[len(w.runes)-1].folded != gap:
			w.runes = append(w.runes, char{folded: gap, start: c.start, end: c.end})
		}
	}
	w.long = length(w.runes) >= minAnywhere
	w.common = !w.long && !w.address && !slices.ContainsFunc(w.runes, func(c char) bool { return !inWord(c) })
	w.single = length(w.runes) == 1 && unspaced(w.runes[0].folded)
	return w, true
}

// length is how many characters chars are, as they were written: neither an accent nor what one is made of counts.
func length(chars []char) int {
	n := 0
	for i, c := range chars {
		if !partOfLetter(c.folded) && (i == 0 || c.start != chars[i-1].start) {
			n++
		}
	}
	return n
}

// same is whether w and other are looked for in the same way.
func (w word) same(other word) bool {
	return w.number == other.number && w.address == other.address &&
		slices.EqualFunc(w.runes, other.runes, func(a, b char) bool { return a.folded == b.folded && (w.long || a.cased == b.cased) })
}

// encloses is whether r is a sign that is around a word, not of it.
func encloses(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune(`.,;:!?()[]{}<>"'、。「」『』`, r)
}

// Text is s without the words.
func (m *Mask) Text(s string) string { return m.without(s, false) }

// ID is s, an id or the name of a field, without the words that none has by chance: the long ones.
func (m *Mask) ID(s string) string { return m.without(s, true) }

func (m *Mask) without(s string, longOnly bool) string { return without(s, m.spans(s, longOnly)) }

// spans is where the words are in s, in order; words that run into each other are one.
func (m *Mask) spans(s string, longOnly bool) []span {
	if m == nil || s == "" {
		return nil
	}
	found := m.find(readAsIs(s), longOnly)
	if strings.ContainsAny(s, `\%&`) {
		found = append(found, m.find(readEscaped(s), longOnly)...)
	}
	slices.SortFunc(found, func(a, b span) int { return int(a.start - b.start) })
	merged := found[:0]
	for _, f := range found {
		if last := len(merged) - 1; last >= 0 && f.start < merged[last].end {
			merged[last].end = max(merged[last].end, f.end)
			continue
		}
		merged = append(merged, f)
	}
	return merged
}

// without is s without what is in found.
func without(s string, found []span) string {
	if len(found) == 0 {
		return s
	}
	var out strings.Builder
	done := int32(0)
	for _, f := range found {
		out.WriteString(s[done:f.start])
		out.WriteString(Redacted)
		done = f.end
	}
	out.WriteString(s[done:])
	return out.String()
}

// span is where a word is in a text.
type span struct{ start, end int32 }

// find is where the words are in r.
func (m *Mask) find(r reading, longOnly bool) []span {
	var found []span
	for i, c := range r.chars {
		for _, w := range m.words[c.folded] {
			if longOnly && !w.long {
				continue
			}
			end := w.endIn(r.chars, i, m.client && w.common)
			if end < 0 {
				continue
			}
			var before, after rune
			if i > 0 {
				before = r.chars[i-1].folded
			}
			if end < len(r.chars) {
				after = r.chars[end].folded
			}
			first, last := r.chars[i].folded, r.chars[end-1].folded
			switch {
			case !w.long && (joined(before, first) || joined(last, after)),
				m.client && w.single && (unspaced(before) || unspaced(after)),
				partOfLetter(after) && (m.client || !w.long):
				// it is another word, or its last letter another
				continue
			}
			for end < len(r.chars) && partOfLetter(r.chars[end].folded) {
				// the accent of its last letter
				end++
			}
			// another may start in it
			found = append(found, span{c.start, r.chars[end-1].end})
			break
		}
	}
	return found
}

// endIn is where w ends in text when it starts at i, -1 when it does not. exact finds it only in its own case.
func (w word) endIn(text []char, i int, exact bool) int {
	for k, c := range w.runes {
		if c.folded == gap && !w.address {
			for i < len(text) && !inWord(text[i]) {
				i++
			}
			continue
		}
		if k > 0 && (w.number || !w.address && unspaced(w.runes[k-1].folded) && unspaced(c.folded)) {
			for i < len(text) && (unicode.IsSpace(text[i].folded) || (w.number || !exact) && !inWord(text[i])) {
				i++
			}
		}
		if w.address && c.folded == '\\' {
			// a JSON string has several for one
			for i+1 < len(text) && text[i].folded == '\\' && text[i+1].folded == '\\' {
				i++
			}
		}
		if i >= len(text) || text[i].folded != c.folded || exact && text[i].cased != c.cased {
			return -1
		}
		i++
	}
	return i
}

// inWord is whether c is of a word, not what parts two.
func inWord(c char) bool {
	return unicode.IsLetter(c.folded) || unicode.IsNumber(c.folded) || unicode.IsMark(c.folded)
}

// partOfLetter is whether r is an accent, or what follows the first of a syllable of Hangul.
func partOfLetter(r rune) bool { return unicode.IsMark(r) || vowelFirst <= r && r < 0x1200 }

// unspaced is whether r is of a script that is written without spaces, or where a name may be.
func unspaced(r rune) bool {
	return r == 'ー' || r == '\u3099' || r == '\u309a' || unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul,
		unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// joined is whether a and b, side by side, are of one word.
func joined(a, b rune) bool { return ofWord(a) && ofWord(b) }

func ofWord(r rune) bool { return inWord(char{folded: r}) && !unspaced(r) }
