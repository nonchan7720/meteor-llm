package pyregex

import "testing"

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
