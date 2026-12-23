package pyregex

import (
	"strings"
	"testing"
	"time"
)

// Names Python 3.13's unicodedata.lookup finds and does not (testdata/schemas.json of package
// azurechat has whole patterns).
func TestLookupName(t *testing.T) {
	for name, want := range map[string]rune{
		"SPACE":                            ' ',
		"latin small letter a":             'a',
		"TILDE":                            '~',
		"LINE FEED":                        '\n', // aliases
		"nbsp":                             0xA0,
		"VS256":                            0xE01EF,
		"BELL":                             0x1F514,
		"CJK UNIFIED IDEOGRAPH-4E00":       0x4E00,
		"cjk unified ideograph-2ebf0":      0x2EBF0,
		"CJK COMPATIBILITY IDEOGRAPH-F900": 0xF900,
		"NUSHU CHARACTER-1B2FB":            0x1B2FB,
		"TANGUT IDEOGRAPH-17000":           0x17000,
		"tangut ideograph-187f7":           0x187F7,
		"TANGUT IDEOGRAPH-18D08":           0x18D08,
		"TANGUT COMPONENT-001":             0x18800,
		"HANGUL SYLLABLE GA":               0xAC00,
		"HANGUL SYLLABLE A":                0xC544,
		"hangul syllable hih":              0xD7A3,
		"":                                 -1,
		" SPACE":                           -1,
		"SPACE;20":                         -1,
		"NO SUCH NAME":                     -1,
		"KEYCAP NUMBER SIGN":               -1, // a named sequence
		"<control>":                        -1,
		"CJK UNIFIED IDEOGRAPH-04E00":      -1,
		"CJK UNIFIED IDEOGRAPH-A000":       -1,
		"CJK UNIFIED IDEOGRAPH-FA0E":       -1,
		"TANGUT IDEOGRAPH-187F8":           -1,
		"TANGUT IDEOGRAPH-017000":          -1,
		"HANGUL SYLLABLE ":                 -1,
		"HANGUL SYLLABLE GAX":              -1,
		"GARAY DIGIT ZERO":                 -1, // Unicode 16
		"LATIN \u017fMALL LETTER A":        -1,
		"\u4e00":                           -1,
	} {
		got, ok := lookupName(name)
		if ok != (want >= 0) || ok && got != want {
			t.Errorf("lookupName(%q) = %#x, %v", name, got, ok)
		}
	}
}

// A pattern full of names costs a look-up each, not a scan of the names: the bound is hundreds of times what
// the look-ups take, and a fraction of what the scans would.
func TestManyNames(t *testing.T) {
	start := time.Now()
	if !Compiles(strings.Repeat(`\N{VS256}`, 100_000)) {
		t.Error("the pattern does not compile")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("100000 names took %v", took)
	}
}
