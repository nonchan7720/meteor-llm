package pyregex

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// namesGz is the names of Unicode 15.1's characters, Python 3.13's, in the format
// testdata/gen/names.py writes and describes.
//
//go:embed names.txt.gz
var namesGz []byte

type nameRange struct {
	prefix      string
	first, last rune
}

// nameTable reads namesGz, once a pattern has a \N{...}: the ranges, and the lines of the other
// names, after a line break.
var nameTable = sync.OnceValues(func() ([]nameRange, string) {
	r, err := gzip.NewReader(bytes.NewReader(namesGz))
	if err != nil {
		panic(fmt.Sprintf("pyregex: names.txt.gz: %v", err))
	}
	data, err := io.ReadAll(r)
	if err != nil {
		panic(fmt.Sprintf("pyregex: names.txt.gz: %v", err))
	}
	text := string(data)
	var ranges []nameRange
	for strings.HasPrefix(text, "*") {
		var line string
		line, text, _ = strings.Cut(text, "\n")
		fields := strings.Split(line[1:], ";")
		ranges = append(ranges, nameRange{fields[0], hexRune(fields[1]), hexRune(fields[2])})
	}
	return ranges, "\n" + text
})

func hexRune(s string) rune {
	n, err := strconv.ParseInt(s, 16, 32)
	if err != nil {
		panic(fmt.Sprintf("pyregex: names.txt.gz: %v", err))
	}
	return rune(n)
}

// lookupName is unicodedata.lookup: the character with the name or alias, whatever its case. A named
// sequence, which is no single character, is not found: re refuses it as an unknown name.
func lookupName(name string) (rune, bool) {
	for i := range len(name) {
		if c := name[i]; c != ' ' && c != '-' && (c < '0' || c > '9') && (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') {
			return 0, false
		}
	}
	name = strings.ToUpper(name)
	if name == "" {
		return 0, false
	}
	if syllable, ok := strings.CutPrefix(name, "HANGUL SYLLABLE "); ok {
		return hangulSyllable(syllable)
	}
	ranges, lines := nameTable()
	for _, r := range ranges {
		digits, ok := strings.CutPrefix(name, r.prefix)
		if !ok {
			continue
		}
		if n, err := strconv.ParseInt(digits, 16, 32); err == nil && rune(n) >= r.first && rune(n) <= r.last && fmt.Sprintf("%04X", n) == digits {
			return rune(n), true
		}
	}
	at := strings.Index(lines, "\n"+name+"\n")
	if at < 0 {
		if at = strings.Index(lines, "\n"+name+";"); at < 0 {
			return 0, false
		}
	}
	// the code point is that of the last line with one, plus the lines since
	for since := rune(0); ; since++ {
		line, _, _ := strings.Cut(lines[at+1:], "\n")
		if _, code, ok := strings.Cut(line, ";"); ok {
			return hexRune(code) + since, true
		}
		at = strings.LastIndexByte(lines[:at], '\n')
	}
}

// The Hangul jamo in the order the syllables combine them.
var (
	hangulLeads  = []string{"G", "GG", "N", "D", "DD", "R", "M", "B", "BB", "S", "SS", "", "J", "JJ", "C", "K", "T", "P", "H"}
	hangulVowels = []string{"A", "AE", "YA", "YAE", "EO", "E", "YEO", "YE", "O", "WA", "WAE", "OE", "YO", "U", "WEO", "WE", "WI", "YU", "EU", "YI", "I"}
	hangulTails  = []string{"", "G", "GG", "GS", "N", "NJ", "NH", "D", "L", "LG", "LM", "LB", "LS", "LT", "LP", "LH", "M", "B", "BS", "S", "SS", "NG", "J", "C", "K", "T", "P", "H"}
)

// hangulSyllable is the syllable spelled by its jamo.
func hangulSyllable(name string) (rune, bool) {
	vowelAt := strings.IndexAny(name, "AEIOUWY")
	if vowelAt < 0 {
		return 0, false
	}
	tailAt := vowelAt + strings.IndexFunc(name[vowelAt:]+"-", func(r rune) bool { return !strings.ContainsRune("AEIOUWY", r) })
	lead := slices.Index(hangulLeads, name[:vowelAt])
	vowel := slices.Index(hangulVowels, name[vowelAt:tailAt])
	tail := slices.Index(hangulTails, name[tailAt:])
	if lead < 0 || vowel < 0 || tail < 0 {
		return 0, false
	}
	return rune(0xAC00 + (lead*len(hangulVowels)+vowel)*len(hangulTails) + tail), true
}
