package complexityrouter

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// heuristicGolden is testdata/heuristic.json, written by testdata/gen/heuristic.py from LiteLLM's own
// ComplexityRouter (see its docstring for what each section holds).
type heuristicGolden struct {
	Prompts []string `json:"prompts"`
	Configs []string `json:"configs"`
	Score   []struct {
		Config     int      `json:"config"`
		Prompt     int      `json:"prompt"`
		Tier       string   `json:"tier"`
		Score      string   `json:"score"`
		ScoreIsInt bool     `json:"score_is_int"`
		Signals    []string `json:"signals"`
		Cause      string   `json:"cause"`
	} `json:"score"`
	Config []struct {
		Config    string `json:"config"`
		Error     string `json:"error"`
		Effective *struct {
			DimensionWeights          map[string]string `json:"dimension_weights"`
			TokenThresholds           map[string]string `json:"token_thresholds"`
			TierBoundaries            map[string]string `json:"tier_boundaries"`
			ReasoningOverrideMinScore string            `json:"reasoning_override_min_score"`
			CodeKeywords              json.RawMessage   `json:"code_keywords"`
			ReasoningKeywords         json.RawMessage   `json:"reasoning_keywords"`
			TechnicalKeywords         json.RawMessage   `json:"technical_keywords"`
			SimpleKeywords            json.RawMessage   `json:"simple_keywords"`
		} `json:"effective"`
	} `json:"config"`
	Sum []struct {
		Items []string `json:"items"`
		Sum   string   `json:"sum"`
		IsInt bool     `json:"is_int"`
	} `json:"sum"`
	Unicode struct {
		Word              string            `json:"word"`
		Space             string            `json:"space"`
		Digit             string            `json:"digit"`
		Lower             string            `json:"lower"`
		CasedNotIgnorable string            `json:"cased_not_ignorable"`
		CaseIgnorable     string            `json:"case_ignorable"`
		IgnoreCase        map[string]string `json:"ignorecase"`
	} `json:"unicode"`
}

var loadHeuristicGolden = sync.OnceValues(func() (*heuristicGolden, error) {
	data, err := os.ReadFile("testdata/heuristic.json")
	if err != nil {
		return nil, err
	}
	var g heuristicGolden
	return &g, json.Unmarshal(data, &g)
})

func heuristicGoldenData(t *testing.T) *heuristicGolden {
	t.Helper()
	g, err := loadHeuristicGolden()
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// decodeHeuristicConfig decodes a config as the proxy does, keeping ints and floats apart.
func decodeHeuristicConfig(t *testing.T, raw string) map[string]any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader([]byte(raw)))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return m
}

// pyHex reads float.hex() (Go parses the same hexadecimal form, and inf / nan).
func pyHex(t *testing.T, s string) float64 {
	t.Helper()
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		t.Fatalf("parse %q: %v", s, err)
	}
	return f
}

// sameFloat is bit equality, except that any NaN equals any NaN (float.hex drops a NaN's sign).
func sameFloat(a, b float64) bool {
	if math.IsNaN(a) || math.IsNaN(b) {
		return math.IsNaN(a) && math.IsNaN(b)
	}
	return math.Float64bits(a) == math.Float64bits(b)
}

func TestHeuristicScoreGolden(t *testing.T) {
	g := heuristicGoldenData(t)
	configs := make([]HeuristicConfig, len(g.Configs))
	for i, raw := range g.Configs {
		h, err := ParseHeuristicConfig(decodeHeuristicConfig(t, raw))
		if err != nil {
			t.Fatalf("config %s: %v", raw, err)
		}
		configs[i] = h
	}
	if len(g.Score) < 1000 {
		t.Fatalf("only %d score cases", len(g.Score))
	}
	for _, c := range g.Score {
		prompt := g.Prompts[c.Prompt]
		got := configs[c.Config].Score(prompt)
		want := pyHex(t, c.Score)
		if string(got.Tier) != c.Tier || !sameFloat(got.Score, want) || got.ScoreIsInt != c.ScoreIsInt ||
			!slices.Equal(got.Signals, c.Signals) || got.Cause != c.Cause {
			t.Errorf("config %s prompt %q:\n got  %s %v (%x, int=%v) %q %s\n want %s %v (%s, int=%v) %q %s",
				g.Configs[c.Config], prompt, got.Tier, got.Score, math.Float64bits(got.Score), got.ScoreIsInt, got.Signals, got.Cause,
				c.Tier, want, c.Score, c.ScoreIsInt, c.Signals, c.Cause)
		}
		if got.Signals == nil {
			t.Errorf("prompt %q: nil signals", prompt)
		}
	}
}

func TestHeuristicConfigGolden(t *testing.T) {
	g := heuristicGoldenData(t)
	defaults := DefaultHeuristicConfig()
	keywords := func(raw json.RawMessage, def []string) []string {
		var s string
		if json.Unmarshal(raw, &s) == nil && s == "default" {
			return def
		}
		var list []string
		if err := json.Unmarshal(raw, &list); err != nil {
			t.Fatal(err)
		}
		return list
	}
	for _, c := range g.Config {
		h, err := ParseHeuristicConfig(decodeHeuristicConfig(t, c.Config))
		if c.Effective == nil {
			if err == nil || err.Error() != c.Error {
				t.Errorf("config %s:\n got  %v\n want %s", c.Config, err, c.Error)
			}
			continue
		}
		if err != nil {
			t.Errorf("config %s: %v", c.Config, err)
			continue
		}
		e := c.Effective
		if len(h.DimensionWeights) != len(e.DimensionWeights) {
			t.Errorf("config %s: weights %v, want %v", c.Config, h.DimensionWeights, e.DimensionWeights)
		}
		for k, v := range e.DimensionWeights {
			if got, ok := h.DimensionWeights[k]; !ok || !sameFloat(got, pyHex(t, v)) {
				t.Errorf("config %s: weight %s = %v, want %s", c.Config, k, got, v)
			}
		}
		if len(h.TokenThresholds) != len(e.TokenThresholds) {
			t.Errorf("config %s: thresholds %v, want %v", c.Config, h.TokenThresholds, e.TokenThresholds)
		}
		for k, v := range e.TokenThresholds {
			if got, ok := h.TokenThresholds[k]; !ok || got != heurSaturate(v) {
				t.Errorf("config %s: threshold %s = %d, want %s (saturated to int64)", c.Config, k, got, v)
			}
		}
		b := h.Boundaries()
		if len(b) != len(e.TierBoundaries) {
			t.Errorf("config %s: boundaries %v, want %v", c.Config, b, e.TierBoundaries)
		}
		for k, v := range e.TierBoundaries {
			if !sameFloat(b[k], pyHex(t, v)) {
				t.Errorf("config %s: boundary %s = %v, want %s", c.Config, k, b[k], v)
			}
		}
		if got := h.ReasoningOverrideMinScore(); !sameFloat(got, pyHex(t, e.ReasoningOverrideMinScore)) {
			t.Errorf("config %s: override floor %v, want %s", c.Config, got, e.ReasoningOverrideMinScore)
		}
		for _, l := range []struct {
			name      string
			got, want []string
		}{
			{"code", h.CodeKeywords, keywords(e.CodeKeywords, defaults.CodeKeywords)},
			{"reasoning", h.ReasoningKeywords, keywords(e.ReasoningKeywords, defaults.ReasoningKeywords)},
			{"technical", h.TechnicalKeywords, keywords(e.TechnicalKeywords, defaults.TechnicalKeywords)},
			{"simple", h.SimpleKeywords, keywords(e.SimpleKeywords, defaults.SimpleKeywords)},
		} {
			if !slices.Equal(l.got, l.want) {
				t.Errorf("config %s: %s keywords %q, want %q", c.Config, l.name, l.got, l.want)
			}
		}
	}
}

// TestHeuristicConfigGoTypes feeds the types a YAML decoder gives rather than json.Number.
func TestHeuristicConfigGoTypes(t *testing.T) {
	h, err := ParseHeuristicConfig(map[string]any{
		"dimension_weights":            map[string]any{"codePresence": 1, "tokenCount": 0.5},
		"token_thresholds":             map[string]any{"simple": 3.0, "complex": int64(9)},
		"reasoning_override_min_score": 0,
		"simple_keywords":              []any{"Yo"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if h.DimensionWeights["codePresence"] != 1 || h.DimensionWeights["tokenCount"] != 0.5 || len(h.DimensionWeights) != 2 ||
		h.TokenThresholds["simple"] != 3 || h.TokenThresholds["complex"] != 9 ||
		h.ReasoningOverrideMinScore() != 0 || !slices.Equal(h.SimpleKeywords, []string{"Yo"}) {
		t.Errorf("parsed %+v", h)
	}
	_, err = ParseHeuristicConfig(map[string]any{"token_thresholds": map[string]any{"simple": 1.5}})
	want := "1 validation error for ComplexityRouterConfig\ntoken_thresholds.simple\n" +
		"  Input should be a valid integer, got a number with a fractional part [type=int_from_float, input_value=1.5, input_type=float]\n" +
		"    For further information visit https://errors.pydantic.dev/2.13/v/int_from_float"
	if err == nil || err.Error() != want {
		t.Errorf("got %v\nwant %s", err, want)
	}
	if h, err := ParseHeuristicConfig(nil); err != nil || h.Boundaries()["medium_complex"] != 0.35 {
		t.Errorf("nil config: %+v %v", h, err)
	}
}

func TestHeuristicPySumGolden(t *testing.T) {
	g := heuristicGoldenData(t)
	for _, c := range g.Sum {
		items := make([]heurNumber, len(c.Items))
		for i, s := range c.Items {
			if s == "int:0" {
				items[i] = heurNumber{isInt: true}
			} else {
				items[i] = heurNumber{v: pyHex(t, s)}
			}
		}
		got := heurPySum(items)
		if got.isInt != c.IsInt || !sameFloat(got.v, pyHex(t, c.Sum)) {
			t.Errorf("sum(%v) = %v (int=%v), want %s (int=%v)", c.Items, got.v, got.isInt, c.Sum, c.IsInt)
		}
	}
}

// parseRanges reads heuristic.py's "lo-hi,lo-hi" hex ranges.
func parseRanges(t *testing.T, s string) map[rune]bool {
	t.Helper()
	out := map[rune]bool{}
	if s == "" {
		return out
	}
	for part := range strings.SplitSeq(s, ",") {
		lo, hi, _ := strings.Cut(part, "-")
		a, err1 := strconv.ParseInt(lo, 16, 32)
		b, err2 := strconv.ParseInt(hi, 16, 32)
		if err1 != nil || err2 != nil {
			t.Fatalf("bad range %q", part)
		}
		for r := rune(a); r <= rune(b); r++ {
			out[r] = true
		}
	}
	return out
}

// TestHeuristicUnicodeTables checks the character semantics against Python's, for every code point:
// a Go release with a newer Unicode shows up here first.
func TestHeuristicUnicodeTables(t *testing.T) {
	u := heuristicGoldenData(t).Unicode
	word, space, digit := parseRanges(t, u.Word), parseRanges(t, u.Space), parseRanges(t, u.Digit)
	cased, ignorable := parseRanges(t, u.CasedNotIgnorable), parseRanges(t, u.CaseIgnorable)
	lower := map[rune]string{}
	for entry := range strings.SplitSeq(u.Lower, ",") {
		from, to, _ := strings.Cut(entry, ":")
		r, _ := strconv.ParseInt(from, 16, 32)
		var b strings.Builder
		for x := range strings.FieldsSeq(to) {
			c, _ := strconv.ParseInt(x, 16, 32)
			b.WriteRune(rune(c))
		}
		lower[rune(r)] = b.String()
	}
	fold := map[string]map[rune]bool{}
	for pattern, ranges := range u.IgnoreCase {
		fold[pattern] = parseRanges(t, ranges)
	}
	if len(fold) != 10 {
		t.Fatalf("ignorecase patterns: %v", u.IgnoreCase)
	}
	failures := 0
	fail := func(format string, args ...any) {
		if failures++; failures <= 20 {
			t.Errorf(format, args...)
		}
	}
	for r := range rune(0x110000) {
		if r >= 0xd800 && r < 0xe000 {
			continue
		}
		if heurIsWord(r) != word[r] {
			fail("%U: word %v, Python %v", r, heurIsWord(r), word[r])
		}
		if heurIsSpace(r) != space[r] {
			fail("%U: space %v, Python %v", r, heurIsSpace(r), space[r])
		}
		if heurIsDigit(r) != digit[r] {
			fail("%U: digit %v, Python %v", r, heurIsDigit(r), digit[r])
		}
		want, ok := lower[r]
		if !ok {
			want = string(r)
		}
		if got := heurLower(string(r)); got != want {
			fail("%U: lower %q, Python %q", r, got, want)
		}
		if heurCaseIgnorable(r) != ignorable[r] {
			fail("%U: case-ignorable %v, Python %v", r, heurCaseIgnorable(r), ignorable[r])
		}
		if got := heurCased(r) && !heurCaseIgnorable(r); got != cased[r] {
			fail("%U: cased %v, Python %v", r, got, cased[r])
		}
		for pattern, set := range fold {
			var got bool
			if pattern == "[a-z]" {
				got = heurFoldLetter(r)
			} else {
				got = heurFoldEq(r, rune(pattern[0]))
			}
			if got != set[r] {
				fail("%U: IGNORECASE %s %v, Python %v", r, pattern, got, set[r])
			}
		}
	}
}
