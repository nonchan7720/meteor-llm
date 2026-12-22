package upstream

import (
	"encoding/base64"
	"errors"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// This file ports what httpx's encode_host does with a host that is not ASCII:
// idna.encode(host.lower()), of the idna package (3.19) and the str.lower of the Python (3.13) in
// LiteLLM's image. What they read of each code point is in idnadata.go, written by them
// (testdata/gen/idna.py).

var errIDNA = errors.New("invalid IDNA")

// idnaAttr is what check_label reads of a code point of an IDNA 2008 class.
type idnaAttr struct {
	// class is 1 for PVALID, 2 for CONTEXTJ, 3 for CONTEXTO, 0 for none (DISALLOWED, UNASSIGNED)
	class uint8
	// bidi is unicodedata.bidirectional ("" for a code point unicodedata does not know)
	bidi string
	// mark is whether unicodedata.category starts with M
	mark bool
	// virama is whether unicodedata.combining is 9
	virama bool
	// joining is the joining type (1 C, 2 D, 3 L, 4 R, 5 T, 0 none)
	joining uint8
	// script is 1 Greek, 2 Hebrew, 3 Hiragana, 4 Katakana, 5 Han, 0 other
	script uint8
}

const (
	classPVALID = 1 + iota
	classCONTEXTJ
	classCONTEXTO
)

const (
	joiningC = 1 + iota
	joiningD
	joiningL
	joiningR
	joiningT
)

const (
	scriptGreek = 1 + iota
	scriptHebrew
	scriptHiragana
	scriptKatakana
	scriptHan
)

// runTable maps a code point to the value of the run it is in.
type runTable struct {
	starts []rune
	values []uint8
}

func (t runTable) at(r rune) uint8 {
	i := sort.Search(len(t.starts), func(i int) bool { return t.starts[i] > r }) - 1
	if i < 0 {
		return 0
	}
	return t.values[i]
}

func decodeRuns(data string) runTable {
	b := mustBase64(data)
	var t runTable
	for i := 0; i+4 <= len(b); i += 4 {
		t.starts = append(t.starts, rune(b[i])<<16|rune(b[i+1])<<8|rune(b[i+2]))
		t.values = append(t.values, b[i+3])
	}
	return t
}

func mustBase64(data string) []byte {
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(data, "\n", ""))
	if err != nil {
		panic(err)
	}
	return b
}

// lowerRun is a run of lowerRunsData: count code points from start, stride apart, whose
// lowercase is the code point delta on.
type lowerRun struct {
	start, stride, delta rune
	count                int
}

type unicodeTables struct {
	idna, cases runTable
	lower       []lowerRun
}

var tables = sync.OnceValue(func() unicodeTables {
	t := unicodeTables{idna: decodeRuns(idnaRunsData), cases: decodeRuns(caseRunsData)}
	b := mustBase64(lowerRunsData)
	for i := 0; i+9 <= len(b); i += 9 {
		delta := rune(b[i+6])<<16 | rune(b[i+7])<<8 | rune(b[i+8])
		if delta&0x800000 != 0 {
			delta -= 1 << 24
		}
		t.lower = append(t.lower, lowerRun{
			start:  rune(b[i])<<16 | rune(b[i+1])<<8 | rune(b[i+2]),
			count:  int(b[i+3])<<8 | int(b[i+4]),
			stride: rune(b[i+5]),
			delta:  delta,
		})
	}
	return t
})

func attrOf(r rune) idnaAttr { return idnaAttrs[tables().idna.at(r)] }

// lowerRune is chr(r).lower() for every code point but U+0130 and U+03A3, which pyLower writes.
func lowerRune(r rune) rune {
	runs := tables().lower
	i := sort.Search(len(runs), func(i int) bool { return runs[i].start > r }) - 1
	if i < 0 {
		return r
	}
	run := runs[i]
	if off := r - run.start; off%run.stride == 0 && int(off/run.stride) < run.count {
		return r + run.delta
	}
	return r
}

// pyLower is Python's str.lower: each code point's full lowercase (U+0130 to "i\u0307"), and a
// capital sigma to a final one in its Final_Sigma context (a cased code point before it and none
// after it, case-ignorable ones skipped), as handle_capital_sigma writes it.
func pyLower(s []rune) []rune {
	cases := tables().cases
	const ignorable, cased = 1, 2
	out := make([]rune, 0, len(s))
	for i, r := range s {
		switch r {
		case 0x130:
			out = append(out, 'i', 0x307)
			continue
		case 0x3A3:
			j := i - 1
			for j >= 0 && cases.at(s[j]) == ignorable {
				j--
			}
			final := j >= 0 && cases.at(s[j]) == cased
			if final && i+1 < len(s) {
				j = i + 1
				for j < len(s) && cases.at(s[j]) == ignorable {
					j++
				}
				final = j == len(s) || cases.at(s[j]) != cased
			}
			if final {
				out = append(out, 0x3C2)
			} else {
				out = append(out, 0x3C3)
			}
			continue
		}
		out = append(out, lowerRune(r))
	}
	return out
}

// isIDNADot is a separator idna.encode splits a name at (_unicode_dots_re).
func isIDNADot(r rune) bool { return r == '.' || r == 0x3002 || r == 0xFF0E || r == 0xFF61 }

const idnaMaxInput = 1024

// idnaEncode is idna.encode(host.lower()) of a host that is not ASCII. A host that is not UTF-8 is
// refused: os.environ gives Python its bytes as lone surrogates, of no IDNA 2008 class.
func idnaEncode(host string) (string, error) {
	if !utf8.ValidString(host) {
		return "", errIDNA
	}
	s := pyLower([]rune(host))
	if len(s) > idnaMaxInput || len(s) > 254 {
		return "", errIDNA
	}
	var labels [][]rune
	start := 0
	for i, r := range s {
		if isIDNADot(r) {
			labels = append(labels, s[start:i])
			start = i + 1
		}
	}
	labels = append(labels, s[start:])
	if len(labels) == 1 && len(labels[0]) == 0 {
		return "", errIDNA
	}
	trailing := false
	if len(labels[len(labels)-1]) == 0 {
		labels, trailing = labels[:len(labels)-1], true
	}
	out := make([]string, 0, len(labels)+1)
	for _, label := range labels {
		a, err := alabel(label)
		if err != nil {
			return "", err
		}
		if a == "" {
			return "", errIDNA
		}
		out = append(out, a)
	}
	if trailing {
		out = append(out, "")
	}
	encoded := strings.Join(out, ".")
	maxLen := 253
	if trailing {
		maxLen = 254
	}
	if len(encoded) > maxLen {
		return "", errIDNA
	}
	return encoded, nil
}

func isASCIIRunes(label []rune) bool {
	for _, r := range label {
		if r >= 0x80 {
			return false
		}
	}
	return true
}

// alabel is idna.alabel.
func alabel(label []rune) (string, error) {
	if len(label) > idnaMaxInput {
		return "", errIDNA
	}
	if isASCIIRunes(label) {
		if err := ulabelASCII(string(label)); err != nil {
			return "", err
		}
		if len(label) > 63 {
			return "", errIDNA
		}
		return string(label), nil
	}
	if err := checkLabel(label); err != nil {
		return "", err
	}
	a := "xn--" + punycodeEncode(label)
	if len(a) > 63 {
		return "", errIDNA
	}
	return a, nil
}

// ulabelASCII is idna.ulabel of an ASCII label: an A-label is decoded, and must be the canonical
// encoding of a valid U-label.
func ulabelASCII(label string) error {
	if len(label) > idnaMaxInput {
		return errIDNA
	}
	b := strings.ToLower(label)
	rest, ok := strings.CutPrefix(b, "xn--")
	if !ok {
		return checkLabel([]rune(b))
	}
	if rest == "" || strings.HasSuffix(rest, "-") {
		return errIDNA
	}
	u, err := punycodeDecode(rest)
	if err != nil {
		return err
	}
	if punycodeEncode(u) != rest {
		return errIDNA
	}
	return checkLabel(u)
}

// checkLabel is idna.check_label.
func checkLabel(label []rune) error {
	if len(label) > idnaMaxInput || len(label) == 0 || len(label) > 254 {
		return errIDNA
	}
	// check_nfc: the NFC of a string of code points unicodedata (15.1) knows is the same in later
	// versions (Unicode's normalization stability), and a label with one it does not know is
	// refused by check_bidi whatever its NFC
	if s := string(label); norm.NFC.String(s) != s {
		return errIDNA
	}
	// check_hyphen_ok
	if len(label) >= 4 && label[2] == '-' && label[3] == '-' || label[0] == '-' || label[len(label)-1] == '-' {
		return errIDNA
	}
	// check_initial_combiner: a mark of no IDNA 2008 class is refused below all the same
	if attrOf(label[0]).mark {
		return errIDNA
	}
	for pos, r := range label {
		switch attrOf(r).class {
		case classPVALID:
		case classCONTEXTJ:
			if !validContextJ(label, pos) {
				return errIDNA
			}
		case classCONTEXTO:
			if !validContextO(label, pos) {
				return errIDNA
			}
		default:
			return errIDNA
		}
	}
	return checkBidi(label)
}

// validContextJ is idna.valid_contextj. The code points before pos have passed check_label's
// class check; one after it of no class is refused there, whatever this answers.
func validContextJ(label []rune, pos int) bool {
	switch label[pos] {
	case 0x200C:
		if pos > 0 && attrOf(label[pos-1]).virama {
			return true
		}
		ok := false
		for i := pos - 1; i >= 0; i-- {
			j := attrOf(label[i]).joining
			if j == joiningT {
				continue
			}
			ok = j == joiningL || j == joiningD
			break
		}
		if !ok {
			return false
		}
		for i := pos + 1; i < len(label); i++ {
			j := attrOf(label[i]).joining
			if j == joiningT {
				continue
			}
			return j == joiningR || j == joiningD
		}
		return false
	case 0x200D:
		return pos > 0 && attrOf(label[pos-1]).virama
	}
	return false
}

// validContextO is idna.valid_contexto. A code point of a script it looks for that has no IDNA
// 2008 class is refused by check_label all the same.
func validContextO(label []rune, pos int) bool {
	r := label[pos]
	switch {
	case r == 0xB7:
		return 0 < pos && pos < len(label)-1 && label[pos-1] == 'l' && label[pos+1] == 'l'
	case r == 0x375:
		return pos < len(label)-1 && len(label) > 1 && attrOf(label[pos+1]).script == scriptGreek
	case r == 0x5F3 || r == 0x5F4:
		return pos > 0 && attrOf(label[pos-1]).script == scriptHebrew
	case r == 0x30FB:
		for _, c := range label {
			if c == 0x30FB {
				continue
			}
			switch attrOf(c).script {
			case scriptHiragana, scriptKatakana, scriptHan:
				return true
			}
		}
		return false
	case 0x660 <= r && r <= 0x669:
		return !slices.ContainsFunc(label, func(c rune) bool { return 0x6F0 <= c && c <= 0x6F9 })
	case 0x6F0 <= r && r <= 0x6F9:
		return !slices.ContainsFunc(label, func(c rune) bool { return 0x660 <= c && c <= 0x669 })
	}
	return false
}

func bidiIn(d string, set ...string) bool { return slices.Contains(set, d) }

// checkBidi is idna.check_bidi, of a label whose code points all have an IDNA 2008 class.
func checkBidi(label []rune) error {
	rtlLabel := false
	for _, r := range label {
		d := attrOf(r).bidi
		if d == "" {
			return errIDNA
		}
		if bidiIn(d, "R", "AL", "AN") {
			rtlLabel = true
		}
	}
	if !rtlLabel {
		return nil
	}
	var rtl bool
	switch d := attrOf(label[0]).bidi; {
	case bidiIn(d, "R", "AL"):
		rtl = true
	case d == "L":
	default:
		return errIDNA
	}
	validEnding := false
	numberType := ""
	for _, r := range label {
		d := attrOf(r).bidi
		if rtl {
			if !bidiIn(d, "R", "AL", "AN", "EN", "ES", "CS", "ET", "ON", "BN", "NSM") {
				return errIDNA
			}
			if bidiIn(d, "R", "AL", "EN", "AN") {
				validEnding = true
			} else if d != "NSM" {
				validEnding = false
			}
			if bidiIn(d, "AN", "EN") {
				if numberType == "" {
					numberType = d
				} else if numberType != d {
					return errIDNA
				}
			}
			continue
		}
		if !bidiIn(d, "L", "EN", "ES", "CS", "ET", "ON", "BN", "NSM") {
			return errIDNA
		}
		if bidiIn(d, "L", "EN") {
			validEnding = true
		} else if d != "NSM" {
			validEnding = false
		}
	}
	if !validEnding {
		return errIDNA
	}
	return nil
}

// The punycode codec of Python's encodings.punycode.

const punycodeDigits = "abcdefghijklmnopqrstuvwxyz0123456789"

func punycodeT(j, bias int) int { return min(max(36*(j+1)-bias, 1), 26) }

func punycodeAdapt(delta int, first bool, numchars int) int {
	if first {
		delta /= 700
	} else {
		delta /= 2
	}
	delta += delta / numchars
	divisions := 0
	for delta > 455 {
		delta /= 35
		divisions += 36
	}
	return divisions + 36*delta/(delta+38)
}

// punycodeEncode is str.encode("punycode").
func punycodeEncode(s []rune) string {
	var base []byte
	var extended []rune
	for _, r := range s {
		if r < 128 {
			base = append(base, byte(r))
		} else if !slices.Contains(extended, r) {
			extended = append(extended, r)
		}
	}
	slices.Sort(extended)
	// insertion_unsort
	var deltas []int
	oldchar, oldindex := rune(0x80), -1
	for _, c := range extended {
		curlen := 0
		for _, r := range s {
			if r < c {
				curlen++
			}
		}
		delta := (curlen + 1) * int(c-oldchar)
		index := -1
		for _, r := range s {
			if r < c {
				index++
				continue
			}
			if r != c {
				continue
			}
			index++
			delta += index - oldindex
			deltas = append(deltas, delta-1)
			oldindex = index
			delta = 0
		}
		oldchar = c
	}
	// generate_integers
	var out []byte
	bias := 72
	for points, delta := range deltas {
		n := delta
		for j := 0; ; j++ {
			t := punycodeT(j, bias)
			if n < t {
				out = append(out, punycodeDigits[n])
				break
			}
			out = append(out, punycodeDigits[t+(n-t)%(36-t)])
			n = (n - t) / (36 - t)
		}
		bias = punycodeAdapt(delta, points == 0, len(base)+points+1)
	}
	if len(base) > 0 {
		return string(base) + "-" + string(out)
	}
	return string(out)
}

// punycodeLimit bounds a decoded delta: one past it puts the code point past U+10FFFF in a label
// idna lets through (at most 1024 code points), which the codec refuses.
const punycodeLimit = 0x110000 * (idnaMaxInput + 2)

// punycodeDecode is bytes.decode("punycode") (errors "strict") of an ASCII label.
func punycodeDecode(text string) ([]rune, error) {
	var base []rune
	extended := text
	if before, after, ok := strings.CutLast(text, "-"); ok {
		base, extended = []rune(before), after
	}
	extended = strings.ToUpper(extended)
	char, pos, bias, extpos := 0x80, -1, 72, 0
	for extpos < len(extended) {
		// decode_generalized_number
		result, w := 0, 1
		start := extpos
		for j := 0; ; j++ {
			if extpos >= len(extended) {
				return nil, errIDNA
			}
			c := extended[extpos]
			extpos++
			var digit int
			switch {
			case 'A' <= c && c <= 'Z':
				digit = int(c - 'A')
			case '0' <= c && c <= '9':
				digit = int(c) - 22
			default:
				return nil, errIDNA
			}
			t := punycodeT(j, bias)
			result += digit * w
			if result > punycodeLimit {
				return nil, errIDNA
			}
			if digit < t {
				break
			}
			w *= 36 - t
		}
		delta := result
		pos += delta + 1
		char += pos / (len(base) + 1)
		if char > 0x10FFFF {
			return nil, errIDNA
		}
		// a lone surrogate has no IDNA 2008 class: check_label refuses it after the codec
		if 0xD800 <= char && char < 0xE000 {
			return nil, errIDNA
		}
		pos %= len(base) + 1
		base = slices.Insert(base, pos, rune(char))
		bias = punycodeAdapt(delta, start == 0, len(base))
	}
	return base, nil
}
