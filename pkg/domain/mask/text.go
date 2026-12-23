// Package mask takes what the guardrails masked of a call out of the places where their own rewrite does not
// reach: what no guardrail reads of an answer, the logs, and the errors.
package mask

import (
	"math/bits"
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
//
// A log may not hold a word without its accents either.
type Mask struct {
	*finder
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
	// letters are how many of the runes are no signs, and before how many signs are ahead of them
	letters, before int
}

const gap = ' '

// New is the mask of words for a log, nil without any. No log may hold what was masked, so it takes out what
// may be one of the words.
func New(words []string) *Mask { return newMask(words, false) }

// Client is the mask of words for what a client gets, nil without any: a short word, which may be a common one
// too, is taken out only in its own case, and nothing of the fields that name things or that only the API can read,
// which the client sends back.
func Client(words []string) *Mask { return newMask(words, true) }

func newMask(words []string, client bool) *Mask {
	f := newFinder()
	seen := map[string]bool{}
	for _, text := range words {
		w, ok := newWord(text, client)
		if !ok {
			continue
		}
		if key := w.key(); !seen[key] {
			seen[key] = true
			f.add(w, client && w.common)
		}
	}
	if len(f.words) == 0 {
		return nil
	}
	return &Mask{f, client}
}

// newWord is text as it is looked for, false when there is nothing in it.
func newWord(text string, client bool) (word, bool) {
	chars := readAsIs(strings.TrimSpace(text), client).chars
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
	w := word{address: at && !spaces, number: digits && !at && size >= minNumber}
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
	w.before = first - from
	for _, c := range w.runes {
		if inWord(c) {
			w.letters++
		}
	}
	w.long = length(w.runes) >= minAnywhere
	w.common = !w.long && !w.address && !slices.ContainsFunc(w.runes, func(c char) bool { return !inWord(c) })
	w.single = length(w.runes) == 1 && unspaced(w.runes[0].folded)
	return w, true
}

// start is where w starts in a text that it ends in at end. letters are where those of the text are up to there
// that are not signs: what parts the word is not of it.
func (w word) start(end int, letters []int32) int {
	if w.address {
		return end - len(w.runes) + 1
	}
	return int(letters[len(letters)-w.letters]) - w.before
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

// key is one for the words that are looked for in the same way.
func (w word) key() string {
	key := []rune{0, 0}
	if w.number {
		key[0] = 1
	}
	if w.address {
		key[1] = 1
	}
	for _, c := range w.runes {
		if key = append(key, c.folded); !w.long {
			key = append(key, c.cased)
		}
	}
	return string(key)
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
	found := m.find(readAsIs(s, m.client), longOnly)
	if strings.ContainsAny(s, `\%&`) {
		found = append(found, m.find(readEscaped(s, m.client), longOnly)...)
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
	m.finder.scan(r.chars, func(w word, start, end int) {
		if longOnly && !w.long {
			return
		}
		var before, after rune
		if start > 0 {
			before = r.chars[start-1].folded
		}
		if end < len(r.chars) {
			after = r.chars[end].folded
		}
		first, last := r.chars[start].folded, r.chars[end-1].folded
		switch {
		case !w.long && (joined(before, first) || joined(last, after)),
			m.client && w.single && (unspaced(before) || unspaced(after)),
			partOfLetter(after) && (m.client || !w.long):
			// it is another word, or its last letter another
			return
		}
		for end < len(r.chars) && partOfLetter(r.chars[end].folded) {
			// the accent of its last letter
			end++
		}
		found = append(found, span{r.chars[start].start, r.chars[end-1].end})
	})
	return found
}

// finder finds words in a text, all in one pass, however many of them start alike and wherever they repeat. It
// knows how much of each it has read, one bit a character: the bits of all the words follow each other in blocks.
type finder struct {
	words  []word
	blocks []block
	// size is how many bits are in use
	size int
	// starts are the first bits of the words, by the character there
	starts map[rune][]places
	// exact is whether a word is found in its own case only
	exact bool
}

// places are some bits of a block.
type places struct {
	block int
	set   uint64
}

// block is 64 characters of the words.
type block struct {
	// is are the bits by character
	is map[rune]uint64
	// first and last are the bits of the first and the last characters of words
	first, last uint64
	// overSpace and overSign are the bits of the characters that a space, and that a sign, may follow before the
	// next one of the word
	overSpace, overSign uint64
	// words is how many words end before the block
	words int
}

func newFinder() *finder { return &finder{starts: map[rune][]places{}} }

// add adds w, exact to find it in its own case only.
func (f *finder) add(w word, exact bool) {
	f.words, f.exact = append(f.words, w), f.exact || exact
	var bit uint64
	for i, c := range w.runes {
		if c.folded == gap && !w.address {
			at := &f.blocks[(f.size-1)/64]
			at.overSpace, at.overSign = at.overSpace|bit, at.overSign|bit
			continue
		}
		if i > 0 && (w.number || !w.address && unspaced(w.runes[i-1].folded) && unspaced(c.folded)) {
			at := &f.blocks[(f.size-1)/64]
			at.overSpace |= bit
			if w.number || !exact {
				at.overSign |= bit
			}
		}
		if f.size%64 == 0 {
			f.blocks = append(f.blocks, block{is: map[rune]uint64{}, words: len(f.words) - 1})
		}
		n := f.size / 64
		at := &f.blocks[n]
		key := c.folded
		if exact {
			key = cased(c)
		}
		bit = 1 << (f.size % 64)
		at.is[key] |= bit
		if i == 0 {
			at.first |= bit
			if s := f.starts[key]; len(s) > 0 && s[len(s)-1].block == n {
				s[len(s)-1].set |= bit
			} else {
				f.starts[key] = append(s, places{n, bit})
			}
		}
		f.size++
	}
	f.blocks[(f.size-1)/64].last |= bit
}

// cased is what stands for c where its case matters.
func cased(c char) rune { return ^c.cased }

// scan calls found with every place of a word in text. It returns how many blocks it went through.
func (f *finder) scan(text []char, found func(w word, start, end int)) (steps int) {
	// now is how far words are, after the last character, next after this one, and reached where those before it lead
	now, next, reached := make([]uint64, len(f.blocks)), make([]uint64, len(f.blocks)), make([]uint64, len(f.blocks))
	var active, activeNext, touched []int
	reach := func(n int, set uint64) {
		if set == 0 {
			return
		}
		if reached[n] == 0 {
			touched = append(touched, n)
		}
		reached[n] |= set
	}
	// letters are where those of the text are so far that are not signs
	letters := make([]int32, 0, len(text))
	for i, c := range text {
		letter := inWord(c)
		if letter {
			letters = append(letters, int32(i)) //nolint:gosec // no body is that long
		}
		space := !letter && unicode.IsSpace(c.folded)
		for _, n := range active {
			steps++
			set := now[n]
			now[n] = 0
			reach(n, set<<1&^f.blocks[n].first)
			if set>>63 != 0 && n+1 < len(f.blocks) {
				reach(n+1, 1&^f.blocks[n+1].first)
			}
			switch {
			case letter:
				continue
			case space:
				set &= f.blocks[n].overSpace
			default:
				set &= f.blocks[n].overSign
			}
			if set != 0 {
				next[n], activeNext = set, append(activeNext, n)
			}
		}
		for _, s := range f.starts[c.folded] {
			reach(s.block, s.set)
		}
		if f.exact {
			for _, s := range f.starts[cased(c)] {
				reach(s.block, s.set)
			}
		}
		for _, n := range touched {
			steps++
			at := &f.blocks[n]
			is := at.is[c.folded]
			if f.exact {
				is |= at.is[cased(c)]
			}
			set := reached[n] & is
			if reached[n] = 0; set == 0 {
				continue
			}
			for ends := set & at.last; ends != 0; ends &= ends - 1 {
				w := f.words[at.words+bits.OnesCount64(at.last&(ends&-ends-1))]
				found(w, w.start(i, letters), i+1)
			}
			if next[n] == 0 {
				activeNext = append(activeNext, n)
			}
			next[n] |= set
		}
		touched = touched[:0]
		now, next = next, now
		active, activeNext = activeNext, active[:0]
	}
	return steps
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
