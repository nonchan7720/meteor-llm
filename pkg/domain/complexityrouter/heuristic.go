package complexityrouter

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// This file ports LiteLLM's v1 weighted heuristic scorer: ComplexityRouter._classify_locally, which
// runs _score_and_classify when no heuristic_v2 predictor is configured. It is the scorer of
// classifier_type heuristic and the default fallback (classifier_fallback heuristic) of jev.

// The scorer's dimensions, in the order _score_and_classify lists them: signals and the weighted
// sum follow this order.
const (
	heurTokenCount         = "tokenCount"
	heurCodePresence       = "codePresence"
	heurReasoningMarkers   = "reasoningMarkers"
	heurTechnicalTerms     = "technicalTerms"
	heurSimpleIndicators   = "simpleIndicators"
	heurMultiStepPatterns  = "multiStepPatterns"
	heurQuestionComplexity = "questionComplexity"
)

// DEFAULT_CODE_KEYWORDS.
var defaultCodeKeywords = []string{
	"function", "class", "def", "const", "let", "var", "import", "export", "return", "async", "await",
	"try", "catch", "exception", "error", "debug", "api", "endpoint", "request", "response", "database",
	"sql", "query", "schema", "algorithm", "implement", "refactor", "optimize", "python", "javascript",
	"typescript", "java", "rust", "golang", "react", "vue", "angular", "node", "docker", "kubernetes",
	"git", "commit", "merge", "branch", "pull request",
}

// DEFAULT_REASONING_KEYWORDS.
var defaultReasoningKeywords = []string{
	"step by step", "think through", "let's think", "reason through", "analyze this", "break down",
	"explain your reasoning", "show your work", "chain of thought", "think carefully", "consider all",
	"evaluate", "pros and cons", "compare and contrast", "weigh the options", "logical", "deduce",
	"infer", "conclude",
}

// DEFAULT_TECHNICAL_KEYWORDS.
var defaultTechnicalKeywords = []string{
	"architecture", "distributed", "scalable", "microservice", "machine learning", "neural network",
	"deep learning", "encryption", "authentication", "authorization", "performance", "latency",
	"throughput", "benchmark", "concurrency", "parallel", "threading", "memory", "cpu", "gpu",
	"optimization", "protocol", "tcp", "http", "grpc", "websocket", "container", "orchestration",
}

// DEFAULT_SIMPLE_KEYWORDS.
var defaultSimpleKeywords = []string{
	"what is", "what's", "define", "definition of", "who is", "who was", "when did", "when was",
	"where is", "where was", "how many", "how much", "yes or no", "true or false", "simple", "brief",
	"short", "quick", "hello", "hi", "hey", "thanks", "thank you", "goodbye", "bye", "okay",
}

// DEFAULT_DIMENSION_WEIGHTS.
var defaultDimensionWeights = map[string]float64{
	heurTokenCount:         0.10,
	heurCodePresence:       0.30,
	heurReasoningMarkers:   0.25,
	heurTechnicalTerms:     0.25,
	heurSimpleIndicators:   0.05,
	heurMultiStepPatterns:  0.03,
	heurQuestionComplexity: 0.02,
}

// DEFAULT_TIER_BOUNDARIES, also the fallbacks of _effective_tier_boundaries for a missing key.
var defaultTierBoundaries = map[string]float64{
	"simple_medium":     0.15,
	"medium_complex":    0.35,
	"complex_reasoning": 0.60,
}

// DEFAULT_TOKEN_THRESHOLDS, also the fallbacks of _score_token_count for a missing key.
var defaultTokenThresholds = map[string]int64{"simple": 15, "complex": 400}

// HeuristicConfig is what the v1 heuristic scorer reads from complexity_router_config.
type HeuristicConfig struct {
	// DimensionWeights is dimension_weights as configured. A dimension it does not list weighs 0:
	// LiteLLM replaces the default map rather than merging into it.
	DimensionWeights map[string]float64
	// TokenThresholds is token_thresholds; "simple" and "complex" fall back to 15 and 400 when
	// missing. Integers beyond int64 (Python's are unbounded) are saturated, which keeps every
	// comparison with a token count as it is in Python.
	TokenThresholds map[string]int64
	// TierBoundaries is tier_boundaries; simple_medium, medium_complex and complex_reasoning fall
	// back to 0.15, 0.35 and 0.60 when missing. Other keys are kept but never read.
	TierBoundaries map[string]float64
	// ReasoningOverrideMin is reasoning_override_min_score; nil tracks the simple_medium boundary.
	ReasoningOverrideMin *float64
	// The effective keyword lists: the configured list, else the default (an empty list counts as
	// unset, as LiteLLM's `or` does), with custom_technical_keywords appended to TechnicalKeywords.
	CodeKeywords      []string
	ReasoningKeywords []string
	TechnicalKeywords []string
	SimpleKeywords    []string
}

// DefaultHeuristicConfig is the scorer of a complexity_router_config that sets none of its fields.
func DefaultHeuristicConfig() HeuristicConfig {
	return HeuristicConfig{
		DimensionWeights:  cloneMap(defaultDimensionWeights),
		TokenThresholds:   cloneMap(defaultTokenThresholds),
		TierBoundaries:    cloneMap(defaultTierBoundaries),
		CodeKeywords:      append([]string(nil), defaultCodeKeywords...),
		ReasoningKeywords: append([]string(nil), defaultReasoningKeywords...),
		TechnicalKeywords: append([]string(nil), defaultTechnicalKeywords...),
		SimpleKeywords:    append([]string(nil), defaultSimpleKeywords...),
	}
}

func cloneMap[V any](m map[string]V) map[string]V {
	out := make(map[string]V, len(m))
	maps.Copy(out, m)
	return out
}

// Scored is the outcome of the heuristic scorer.
type Scored struct {
	Tier Tier
	// Score is the weighted score.
	Score float64
	// ScoreIsInt reports that LiteLLM's score is the Python int 0 rather than a float, as it is
	// when every weighted product is int*int (no dimension fired and none of them has a weight),
	// so that a serializer can write 0 where Python writes 0, not 0.0.
	ScoreIsInt bool
	// Signals are the signals of the dimensions that fired, in dimension order; never nil.
	Signals []string
	// Cause is "heuristic_scorer", or "reasoning_override" when two or more reasoning markers
	// promoted the request to REASONING.
	Cause string
}

// Boundaries returns tier_boundaries as the routing_decision logs them
// (_effective_tier_boundaries): the three boundaries with their defaults filled in.
func (h HeuristicConfig) Boundaries() map[string]float64 {
	out := make(map[string]float64, len(defaultTierBoundaries))
	for k, def := range defaultTierBoundaries {
		if v, ok := h.TierBoundaries[k]; ok {
			out[k] = v
		} else {
			out[k] = def
		}
	}
	return out
}

// ReasoningOverrideMinScore is the score two or more reasoning markers need to promote a request to
// REASONING (_effective_reasoning_override_min_score): unset tracks the simple_medium boundary.
func (h HeuristicConfig) ReasoningOverrideMinScore() float64 {
	if h.ReasoningOverrideMin != nil {
		return *h.ReasoningOverrideMin
	}
	return h.Boundaries()["simple_medium"]
}

func (h HeuristicConfig) tokenThreshold(key string) int64 {
	if v, ok := h.TokenThresholds[key]; ok {
		return v
	}
	return defaultTokenThresholds[key]
}

// heurDimension is a DimensionScore. isInt marks the Python int 0 every dimension scores when it
// does not fire, which keeps the arithmetic of the weighted sum Python's.
type heurDimension struct {
	name   string
	score  float64
	isInt  bool
	signal string
}

var heurIntZero = heurDimension{isInt: true}

// Score classifies ask, the caller's own message (never the system prompt), as
// _score_and_classify does.
func (h HeuristicConfig) Score(ask string) Scored {
	text := heurLower(ask)
	runes := []rune(text)
	tokens := int64(utf8.RuneCountInString(ask) / 4)

	code, _ := heurKeywordScore(text, keywordsOr(h.CodeKeywords, defaultCodeKeywords), heurCodePresence, "code", 1, 2, 0.5, 1.0)
	reasoning, reasoningHits := heurKeywordScore(text, keywordsOr(h.ReasoningKeywords, defaultReasoningKeywords), heurReasoningMarkers, "reasoning", 1, 2, 0.7, 1.0)
	technical, _ := heurKeywordScore(text, keywordsOr(h.TechnicalKeywords, defaultTechnicalKeywords), heurTechnicalTerms, "technical", 2, 4, 0.5, 1.0)
	simple, _ := heurKeywordScore(text, keywordsOr(h.SimpleKeywords, defaultSimpleKeywords), heurSimpleIndicators, "simple", 1, 2, -1.0, -1.0)
	dims := [...]heurDimension{
		h.scoreTokenCount(tokens),
		code,
		reasoning,
		technical,
		simple,
		heurScoreMultiStep(runes),
		heurScoreQuestions(ask),
	}

	signals := []string{}
	products := make([]heurNumber, len(dims))
	for i, d := range dims {
		if d.signal != "" {
			signals = append(signals, d.signal)
		}
		products[i] = h.weighted(d)
	}
	// sum(...) of the built-in products, plus sum(()) == 0 for the (unported) custom dimensions.
	total := heurPySum(products)
	if !total.isInt {
		total.v += 0
	}

	out := Scored{Score: total.v, ScoreIsInt: total.isInt, Signals: signals, Cause: "heuristic_scorer"}
	if reasoningHits >= 2 && total.v >= h.ReasoningOverrideMinScore() {
		out.Tier, out.Cause = TierReasoning, "reasoning_override"
		return out
	}
	b := h.Boundaries()
	switch {
	case total.v < b["simple_medium"]:
		out.Tier = TierSimple
	case total.v < b["medium_complex"]:
		out.Tier = TierMedium
	case total.v < b["complex_reasoning"]:
		out.Tier = TierComplex
	default:
		out.Tier = TierReasoning
	}
	return out
}

func keywordsOr(list, def []string) []string {
	if len(list) == 0 {
		return def
	}
	return list
}

// weighted is d.score * weights.get(d.name, 0) with Python's types: an int 0 times a missing
// weight (the int 0) stays the int 0; anything else is a float product. The explicit conversion
// keeps the compiler from fusing the product into the sum.
func (h HeuristicConfig) weighted(d heurDimension) heurNumber {
	w, ok := h.DimensionWeights[d.name]
	if !ok {
		if d.isInt {
			return heurNumber{isInt: true}
		}
		w = 0
	}
	return heurNumber{v: float64(d.score * w)}
}

// scoreTokenCount is _score_token_count.
func (h HeuristicConfig) scoreTokenCount(tokens int64) heurDimension {
	switch {
	case tokens < h.tokenThreshold("simple"):
		return heurDimension{name: heurTokenCount, score: -1.0, signal: fmt.Sprintf("short (%d tokens)", tokens)}
	case tokens > h.tokenThreshold("complex"):
		return heurDimension{name: heurTokenCount, score: 1.0, signal: fmt.Sprintf("long (%d tokens)", tokens)}
	}
	d := heurIntZero
	d.name = heurTokenCount
	return d
}

// heurKeywordScore is _score_keyword_match: no score below low matches, scoreLow from low,
// scoreHigh from high; the signal names the first three matched keywords as configured.
func heurKeywordScore(text string, keywords []string, name, label string, low, high int, scoreLow, scoreHigh float64) (heurDimension, int) {
	var matches []string
	for _, kw := range keywords {
		if heurKeywordMatches(text, kw) {
			matches = append(matches, kw)
		}
	}
	if len(matches) < low {
		d := heurIntZero
		d.name = name
		return d, len(matches)
	}
	score := scoreLow
	if len(matches) >= high {
		score = scoreHigh
	}
	detail := strings.Join(matches[:min(3, len(matches))], ", ")
	return heurDimension{name: name, score: score, signal: fmt.Sprintf("%s (%s)", label, detail)}, len(matches)
}

// heurKeywordMatches is _keyword_matches on the lowered text: a keyword holding a space or a CJK
// character is a plain substring; any other is re.search(r"\b" + re.escape(kw) + r"\b"), whose
// \b uses Python's Unicode word characters (Go's regexp \b is ASCII-only, so it is done by hand).
func heurKeywordMatches(text, keyword string) bool {
	kw := heurLower(keyword)
	if strings.Contains(kw, " ") || strings.ContainsFunc(kw, heurIsCJK) {
		return strings.Contains(text, kw)
	}
	for start := 0; start <= len(text); {
		i := strings.Index(text[start:], kw)
		if i < 0 {
			return false
		}
		i += start
		if heurWordBoundary(text, i) && heurWordBoundary(text, i+len(kw)) {
			return true
		}
		if i == len(text) {
			return false
		}
		_, size := utf8.DecodeRuneInString(text[i:])
		start = i + size
	}
	return false
}

// heurWordBoundary is \b at byte offset i of s: exactly one side is a word character.
func heurWordBoundary(s string, i int) bool {
	before, after := false, false
	if i > 0 {
		r, _ := utf8.DecodeLastRuneInString(s[:i])
		before = heurIsWord(r)
	}
	if i < len(s) {
		r, _ := utf8.DecodeRuneInString(s[i:])
		after = heurIsWord(r)
	}
	return before != after
}

// heurIsCJK is _CJK_CHARACTER.
func heurIsCJK(r rune) bool {
	return (r >= 0x3040 && r <= 0x30ff) || (r >= 0x31f0 && r <= 0x31ff) || (r >= 0x3400 && r <= 0x4dbf) ||
		(r >= 0x4e00 && r <= 0x9fff) || (r >= 0xf900 && r <= 0xfaff) || (r >= 0xff66 && r <= 0xff9d) ||
		(r >= 0x20000 && r <= 0x3ffff)
}

// heurScoreMultiStep is _score_multi_step: any of the patterns
// first.*?then (IGNORECASE), step\s*\d (IGNORECASE), \d+\.\s, [a-z]\)\s (IGNORECASE)
// found in the lowered text. Matched by hand for Python re's Unicode \s and \d and its IGNORECASE
// equivalences (ı and İ match i, ſ matches s, K matches k).
func heurScoreMultiStep(text []rune) heurDimension {
	if heurFirstThen(text) || heurStepDigit(text) || heurNumberedItem(text) || heurLetteredItem(text) {
		return heurDimension{name: heurMultiStepPatterns, score: 0.5, signal: "multi-step"}
	}
	d := heurIntZero
	d.name = heurMultiStepPatterns
	return d
}

// heurFirstThen is first.*?then: "." stops at "\n", so a "then" counts only after a "first" on the
// same line; the earliest "first" of a line leaves the most room.
func heurFirstThen(t []rune) bool {
	firstEnd := -1
	for i, r := range t {
		if r == '\n' {
			firstEnd = -1
			continue
		}
		if firstEnd >= 0 && i >= firstEnd && heurFoldAt(t, i, "then") {
			return true
		}
		if firstEnd < 0 && heurFoldAt(t, i, "first") {
			firstEnd = i + len("first")
		}
	}
	return false
}

// heurStepDigit is step\s*\d.
func heurStepDigit(t []rune) bool {
	for i := range t {
		if !heurFoldAt(t, i, "step") {
			continue
		}
		j := i + len("step")
		for j < len(t) && heurIsSpace(t[j]) {
			j++
		}
		if j < len(t) && heurIsDigit(t[j]) {
			return true
		}
	}
	return false
}

// heurNumberedItem is \d+\.\s: some digit directly before ". ".
func heurNumberedItem(t []rune) bool {
	for i := 0; i+2 < len(t); i++ {
		if heurIsDigit(t[i]) && t[i+1] == '.' && heurIsSpace(t[i+2]) {
			return true
		}
	}
	return false
}

// heurLetteredItem is [a-z]\)\s with IGNORECASE.
func heurLetteredItem(t []rune) bool {
	for i := 0; i+2 < len(t); i++ {
		if heurFoldLetter(t[i]) && t[i+1] == ')' && heurIsSpace(t[i+2]) {
			return true
		}
	}
	return false
}

// heurFoldAt reports whether the ASCII word lit matches t at i under Python's IGNORECASE.
func heurFoldAt(t []rune, i int, lit string) bool {
	if i+len(lit) > len(t) {
		return false
	}
	for k := 0; k < len(lit); k++ {
		if !heurFoldEq(t[i+k], rune(lit[k])) {
			return false
		}
	}
	return true
}

// heurFoldEq is whether the pattern letter c (ASCII lowercase) matches r with re.IGNORECASE.
// Besides the ASCII case pair, sre matches the letters whose case maps meet c's
// (re._casefix): İ and ı for i, ſ for s, the Kelvin sign for k.
func heurFoldEq(r, c rune) bool {
	if r == c || r == c-'a'+'A' {
		return true
	}
	switch c {
	case 'i':
		return r == 0x130 || r == 0x131
	case 's':
		return r == 0x17f
	case 'k':
		return r == 0x212a
	}
	return false
}

// heurFoldLetter is [a-z] with re.IGNORECASE.
func heurFoldLetter(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == 0x130 || r == 0x131 || r == 0x17f || r == 0x212a
}

// heurScoreQuestions is _score_question_complexity, on the ask as written.
func heurScoreQuestions(ask string) heurDimension {
	if n := strings.Count(ask, "?"); n > 3 {
		return heurDimension{name: heurQuestionComplexity, score: 0.5, signal: fmt.Sprintf("%d questions", n)}
	}
	d := heurIntZero
	d.name = heurQuestionComplexity
	return d
}

// heurNumber is a Python number of the weighted sum: a float, or (isInt) the int 0.
type heurNumber struct {
	v     float64
	isInt bool
}

// heurPySum is CPython 3.13's builtin sum() from the int 0: ints accumulate exactly until the first
// float, which is added to them; from there floats go through Neumaier's compensated summation
// (ints are added plainly) and the compensation is added once at the end when it is finite and
// non-zero. Every int here is 0, so int accumulation needs no width.
func heurPySum(items []heurNumber) heurNumber {
	i := 0
	for i < len(items) && items[i].isInt {
		i++
	}
	if i == len(items) {
		return heurNumber{isInt: true}
	}
	f := 0.0 + items[i].v
	c := 0.0
	for _, it := range items[i+1:] {
		if it.isInt {
			f += it.v
			continue
		}
		x := it.v
		t := f + x
		if math.Abs(f) >= math.Abs(x) {
			c += (f - t) + x
		} else {
			c += (x - t) + f
		}
		f = t
	}
	if c != 0 && !math.IsInf(c, 0) && !math.IsNaN(c) {
		f += c
	}
	return heurNumber{v: f}
}

// ─── Python's character semantics ───
//
// Python 3.13 follows Unicode 15.1; Go's unicode package a later version. Code points assigned
// since are unassigned to Python: not word characters, digits, cased or case-ignorable, and
// str.lower() leaves them alone. heurNewSinceUnicode151 lists those Go assigns; the two remaining
// differences are properties Unicode changed for an existing character. heuristic_test.go checks
// every code point against Python's own tables.

// heurLower is Python's str.lower(): the full lowercase mapping (İ becomes "i̇"), with Σ lowered to
// ς at the end of a word (the Final_Sigma context).
func heurLower(s string) string {
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			ascii = false
			break
		}
	}
	if ascii {
		return strings.ToLower(s)
	}
	runes := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	for i, r := range runes {
		switch {
		case r == 0x130:
			b.WriteString("i\u0307")
		case r == 0x3a3:
			if heurFinalSigma(runes, i) {
				b.WriteRune(0x3c2)
			} else {
				b.WriteRune(0x3c3)
			}
		case unicode.Is(heurNewSinceUnicode151, r):
			b.WriteRune(r)
		default:
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// heurFinalSigma is CPython's handle_capital_sigma: a cased letter precedes runes[i] (past any
// case-ignorable ones) and none follows it.
func heurFinalSigma(runes []rune, i int) bool {
	j := i - 1
	for j >= 0 && heurCaseIgnorable(runes[j]) {
		j--
	}
	if j < 0 || !heurCased(runes[j]) {
		return false
	}
	j = i + 1
	for j < len(runes) && heurCaseIgnorable(runes[j]) {
		j++
	}
	return j == len(runes) || !heurCased(runes[j])
}

// heurIsWord is a word character of Python's re for str patterns: str.isalnum() or "_".
func heurIsWord(r rune) bool {
	if r == '_' {
		return true
	}
	return (unicode.IsLetter(r) || unicode.IsNumber(r)) && !unicode.Is(heurNewSinceUnicode151, r)
}

// heurIsSpace is \s of Python's re for str patterns: str.isspace(), which counts the information
// separators U+001C..U+001F that Unicode's White_Space does not.
func heurIsSpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}

// heurIsDigit is \d of Python's re for str patterns: a decimal digit (Nd).
func heurIsDigit(r rune) bool {
	return unicode.Is(unicode.Nd, r) && !unicode.Is(heurNewSinceUnicode151, r)
}

// heurMidLetter are the Word_Break MidLetter, MidNumLet and Single_Quote characters, which Unicode
// counts as case-ignorable.
var heurMidLetter = map[rune]bool{
	0x27: true, 0x2e: true, 0x3a: true, 0xb7: true, 0x387: true, 0x55f: true, 0x5f4: true, 0x2018: true,
	0x2019: true, 0x2024: true, 0x2027: true, 0xfe13: true, 0xfe52: true, 0xfe55: true, 0xff07: true,
	0xff0e: true, 0xff1a: true,
}

// heurCaseIgnorable is Unicode 15.1's Case_Ignorable (_PyUnicode_IsCaseIgnorable).
func heurCaseIgnorable(r rune) bool {
	if r == 0x1171e { // Mn in Unicode 15.1, Mc in Go's tables
		return true
	}
	if unicode.Is(heurNewSinceUnicode151, r) {
		return false
	}
	return heurMidLetter[r] || unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf, unicode.Lm, unicode.Sk)
}

// heurCased is Unicode 15.1's Cased (_PyUnicode_IsCased), exact for the characters
// heurFinalSigma asks about: those that are not case-ignorable.
func heurCased(r rune) bool {
	if r == 0x295 { // Ll in Unicode 15.1, Lo in Go's tables
		return true
	}
	if unicode.Is(heurNewSinceUnicode151, r) {
		return false
	}
	return unicode.In(r, unicode.Lu, unicode.Ll, unicode.Lt, unicode.Other_Lowercase, unicode.Other_Uppercase)
}

// heurNewSinceUnicode151 are the code points Go's unicode tables assign that Unicode 15.1 (Python
// 3.13) leaves unassigned (heuristic_test.go derives the same set from Python's tables).
var heurNewSinceUnicode151 = &unicode.RangeTable{
	R16: []unicode.Range16{
		{0x088f, 0x088f, 1}, {0x0897, 0x0897, 1}, {0x0c5c, 0x0c5c, 1}, {0x0cdc, 0x0cdc, 1},
		{0x1acf, 0x1add, 1}, {0x1ae0, 0x1aeb, 1}, {0x1b4e, 0x1b4f, 1}, {0x1b7f, 0x1b7f, 1},
		{0x1c89, 0x1c8a, 1}, {0x20c1, 0x20c1, 1}, {0x2427, 0x2429, 1}, {0x2b96, 0x2b96, 1},
		{0x31e4, 0x31e5, 1}, {0xa7cb, 0xa7cf, 1}, {0xa7d2, 0xa7d2, 1}, {0xa7d4, 0xa7d4, 1},
		{0xa7da, 0xa7dc, 1}, {0xa7f1, 0xa7f1, 1}, {0xfbc3, 0xfbd2, 1}, {0xfd90, 0xfd91, 1},
		{0xfdc8, 0xfdce, 1},
	},
	R32: []unicode.Range32{
		{0x105c0, 0x105f3, 1}, {0x10940, 0x10959, 1}, {0x10d40, 0x10d65, 1}, {0x10d69, 0x10d85, 1},
		{0x10d8e, 0x10d8f, 1}, {0x10ec2, 0x10ec7, 1}, {0x10ed0, 0x10ed8, 1}, {0x10efa, 0x10efc, 1},
		{0x11380, 0x11389, 1}, {0x1138b, 0x1138b, 1}, {0x1138e, 0x1138e, 1}, {0x11390, 0x113b5, 1},
		{0x113b7, 0x113c0, 1}, {0x113c2, 0x113c2, 1}, {0x113c5, 0x113c5, 1}, {0x113c7, 0x113ca, 1},
		{0x113cc, 0x113d5, 1}, {0x113d7, 0x113d8, 1}, {0x113e1, 0x113e2, 1}, {0x116d0, 0x116e3, 1},
		{0x11b60, 0x11b67, 1}, {0x11bc0, 0x11be1, 1}, {0x11bf0, 0x11bf9, 1}, {0x11db0, 0x11ddb, 1},
		{0x11de0, 0x11de9, 1}, {0x11f5a, 0x11f5a, 1}, {0x13460, 0x143fa, 1}, {0x16100, 0x16139, 1},
		{0x16d40, 0x16d79, 1}, {0x16ea0, 0x16eb8, 1}, {0x16ebb, 0x16ed3, 1}, {0x16ff2, 0x16ff6, 1},
		{0x187f8, 0x187ff, 1}, {0x18cff, 0x18cff, 1}, {0x18d09, 0x18d1e, 1}, {0x18d80, 0x18df2, 1},
		{0x1cc00, 0x1ccfc, 1}, {0x1cd00, 0x1ceb3, 1}, {0x1ceba, 0x1ced0, 1}, {0x1cee0, 0x1cef0, 1},
		{0x1e5d0, 0x1e5fa, 1}, {0x1e5ff, 0x1e5ff, 1}, {0x1e6c0, 0x1e6de, 1}, {0x1e6e0, 0x1e6f5, 1},
		{0x1e6fe, 0x1e6ff, 1}, {0x1f6d8, 0x1f6d8, 1}, {0x1f777, 0x1f77a, 1}, {0x1f8b2, 0x1f8bb, 1},
		{0x1f8c0, 0x1f8c1, 1}, {0x1f8d0, 0x1f8d8, 1}, {0x1fa54, 0x1fa57, 1}, {0x1fa89, 0x1fa8a, 1},
		{0x1fa8e, 0x1fa8f, 1}, {0x1fabe, 0x1fabe, 1}, {0x1fac6, 0x1fac6, 1}, {0x1fac8, 0x1fac8, 1},
		{0x1facd, 0x1facd, 1}, {0x1fadc, 0x1fadc, 1}, {0x1fadf, 0x1fadf, 1}, {0x1fae9, 0x1faea, 1},
		{0x1faef, 0x1faef, 1}, {0x1fbcb, 0x1fbef, 1}, {0x1fbfa, 0x1fbfa, 1}, {0x2b73a, 0x2b73f, 1},
		{0x2cea2, 0x2cead, 1}, {0x323b0, 0x33479, 1},
	},
}

// ─── complexity_router_config ───

// HeuristicConfigError is the pydantic ValidationError ComplexityRouterConfig.model_validate raises
// for the scorer's fields; Error() is its str(). Lines are in field order, and within one dict in
// key order (sorted: a decoded map no longer has the YAML/JSON order Python reports in).
type HeuristicConfigError struct {
	Lines []HeuristicConfigErrorLine
}

// HeuristicConfigErrorLine is one error of a ValidationError.
type HeuristicConfigErrorLine struct {
	// Loc is the error's location, e.g. ["token_thresholds", "simple"].
	Loc []string
	// Type is pydantic's error type, e.g. "int_parsing".
	Type string
	// Msg is pydantic's message.
	Msg string
	// Input is the offending value.
	Input any
}

// heurPydanticDocs is the documentation link pydantic 2.13 appends to every error.
const heurPydanticDocs = "https://errors.pydantic.dev/2.13/v/"

func (e *HeuristicConfigError) Error() string {
	var b strings.Builder
	plural := "s"
	if len(e.Lines) == 1 {
		plural = ""
	}
	fmt.Fprintf(&b, "%d validation error%s for ComplexityRouterConfig", len(e.Lines), plural)
	for _, l := range e.Lines {
		b.WriteString("\n")
		b.WriteString(l.String())
	}
	return b.String()
}

// String is the line as str(ValidationError) prints it.
func (l HeuristicConfigErrorLine) String() string {
	return fmt.Sprintf("%s\n  %s [type=%s, input_value=%s, input_type=%s]\n    For further information visit %s%s",
		strings.Join(l.Loc, "."), l.Msg, l.Type, heurInputRepr(l.Input), heurPyTypeName(l.Input), heurPydanticDocs, l.Type)
}

// heurInputRepr is pydantic's input_value: repr() of the input, cut to its first 25 and last 24
// bytes (at character boundaries, inward) when longer than 50.
func heurInputRepr(v any) string {
	r := heurRepr(v)
	if len(r) <= 50 {
		return r
	}
	head := 25
	for head > 0 && !utf8.RuneStart(r[head]) {
		head--
	}
	tail := len(r) - 24
	for tail < len(r) && !utf8.RuneStart(r[tail]) {
		tail++
	}
	return r[:head] + "..." + r[tail:]
}

func heurRepr(v any) string {
	if s := pytext.Repr(v); s != "" || v == nil {
		return s
	}
	return fmt.Sprint(v)
}

// heurPyTypeName is the Python type of a decoded value, as input_type names it.
func heurPyTypeName(v any) string {
	switch v.(type) {
	case nil:
		return "NoneType"
	case bool:
		return "bool"
	case string:
		return "str"
	case []any:
		return "list"
	case map[string]any:
		return "dict"
	}
	if jsonvalue.IsInt(v) {
		return "int"
	}
	if jsonvalue.IsNumber(v) {
		return "float"
	}
	return fmt.Sprintf("%T", v)
}

type heurErrors struct{ lines []HeuristicConfigErrorLine }

func (e *heurErrors) add(typ, msg string, input any, loc ...string) {
	e.lines = append(e.lines, HeuristicConfigErrorLine{Loc: loc, Type: typ, Msg: msg, Input: input})
}

// ParseHeuristicConfig reads the scorer's fields from a decoded complexity_router_config (as YAML or
// JSON decoding gives it; numbers may be int, float64 or json.Number) over the defaults. Invalid
// values are reported as a *HeuristicConfigError carrying pydantic's messages, after pydantic's lax
// coercions: dict[str, float], dict[str, int], float | None and list[str] | None.
func ParseHeuristicConfig(cfg map[string]any) (HeuristicConfig, error) {
	h := DefaultHeuristicConfig()
	var errs heurErrors
	if v, ok := cfg["tier_boundaries"]; ok {
		if m, ok := errs.floatDict(v, "tier_boundaries"); ok {
			h.TierBoundaries = m
		}
	}
	if v, ok := cfg["reasoning_override_min_score"]; ok && v != nil {
		if f, ok := errs.float(v, "reasoning_override_min_score"); ok {
			h.ReasoningOverrideMin = &f
		}
	}
	if v, ok := cfg["token_thresholds"]; ok {
		if m, ok := errs.intDict(v, "token_thresholds"); ok {
			h.TokenThresholds = m
		}
	}
	if v, ok := cfg["dimension_weights"]; ok {
		if m, ok := errs.floatDict(v, "dimension_weights"); ok {
			h.DimensionWeights = m
		}
	}
	code := errs.strList(cfg, "code_keywords")
	reasoning := errs.strList(cfg, "reasoning_keywords")
	technical := errs.strList(cfg, "technical_keywords")
	custom := errs.strList(cfg, "custom_technical_keywords")
	simple := errs.strList(cfg, "simple_keywords")
	if len(errs.lines) > 0 {
		return HeuristicConfig{}, &HeuristicConfigError{Lines: errs.lines}
	}
	// ComplexityRouter.__init__: config list `or` the default; custom technical keywords appended.
	h.CodeKeywords = keywordsOr(code, h.CodeKeywords)
	h.ReasoningKeywords = keywordsOr(reasoning, h.ReasoningKeywords)
	h.TechnicalKeywords = heurAppendCustom(keywordsOr(technical, h.TechnicalKeywords), custom)
	h.SimpleKeywords = keywordsOr(simple, h.SimpleKeywords)
	return h, nil
}

// heurAppendCustom is _append_custom_keywords: custom keywords not already in base (ignoring case)
// are appended once each, at the position of their first occurrence with the spelling of their last.
func heurAppendCustom(base, custom []string) []string {
	if len(custom) == 0 {
		return base
	}
	inBase := make(map[string]bool, len(base))
	for _, k := range base {
		inBase[heurLower(k)] = true
	}
	var order []string
	spelling := map[string]string{}
	for _, k := range custom {
		l := heurLower(k)
		if inBase[l] {
			continue
		}
		if _, seen := spelling[l]; !seen {
			order = append(order, l)
		}
		spelling[l] = k
	}
	out := append([]string(nil), base...)
	for _, l := range order {
		out = append(out, spelling[l])
	}
	return out
}

// strList validates list[str] | None; nil (absent or None) is unset.
func (e *heurErrors) strList(cfg map[string]any, field string) []string {
	v, ok := cfg[field]
	if !ok || v == nil {
		return nil
	}
	list, ok := v.([]any)
	if !ok {
		if ss, ok := v.([]string); ok {
			return ss
		}
		e.add("list_type", "Input should be a valid list", v, field)
		return nil
	}
	out := make([]string, 0, len(list))
	for i, item := range list {
		s, ok := item.(string)
		if !ok {
			e.add("string_type", "Input should be a valid string", item, field, strconv.Itoa(i))
			continue
		}
		out = append(out, s)
	}
	return out
}

func (e *heurErrors) floatDict(v any, field string) (map[string]float64, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		e.add("dict_type", "Input should be a valid dictionary", v, field)
		return nil, false
	}
	out := make(map[string]float64, len(m))
	valid := true
	for _, k := range jsonvalue.SortedKeys(m) {
		f, ok := e.float(m[k], field, k)
		valid = valid && ok
		out[k] = f
	}
	return out, valid
}

func (e *heurErrors) intDict(v any, field string) (map[string]int64, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		e.add("dict_type", "Input should be a valid dictionary", v, field)
		return nil, false
	}
	out := make(map[string]int64, len(m))
	valid := true
	for _, k := range jsonvalue.SortedKeys(m) {
		n, ok := e.int(m[k], field, k)
		valid = valid && ok
		out[k] = n
	}
	return out, valid
}

// float is pydantic's lax float: a bool or number, or a string that parses as one.
func (e *heurErrors) float(v any, loc ...string) (float64, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		if f, ok := heurParseFloatString(x); ok {
			return f, true
		}
		e.add("float_parsing", "Input should be a valid number, unable to parse string as a number", v, loc...)
		return 0, false
	case json.Number:
		if jsonvalue.IsInt(x) {
			// float(int): correctly rounded; an int beyond float range is not a number to pydantic.
			f, err := strconv.ParseFloat(string(x), 64)
			if err != nil {
				e.add("float_type", "Input should be a valid number", v, loc...)
				return 0, false
			}
			return f, true
		}
	}
	if f, ok := jsonvalue.Float(v); ok {
		return f, true
	}
	e.add("float_type", "Input should be a valid number", v, loc...)
	return 0, false
}

// int is pydantic's lax int: a bool, an int, an integral finite float within int64, or a string of
// an integer (optionally with a zero fraction).
func (e *heurErrors) int(v any, loc ...string) (int64, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		if n, ok := heurParseIntString(x); ok {
			return n, true
		}
		e.add("int_parsing", "Input should be a valid integer, unable to parse string as an integer", v, loc...)
		return 0, false
	case json.Number:
		if jsonvalue.IsInt(x) {
			return heurSaturate(string(x)), true
		}
	case int:
		return int64(x), true
	case int64:
		return x, true
	case int32:
		return int64(x), true
	case uint64:
		if x > math.MaxInt64 {
			return math.MaxInt64, true
		}
		return int64(x), true
	}
	f, ok := jsonvalue.Float(v)
	if !ok {
		e.add("int_type", "Input should be a valid integer", v, loc...)
		return 0, false
	}
	switch {
	case math.IsInf(f, 0) || math.IsNaN(f):
		e.add("finite_number", "Input should be a finite number", v, loc...)
	case f != math.Trunc(f):
		e.add("int_from_float", "Input should be a valid integer, got a number with a fractional part", v, loc...)
	case f >= 0x1p63 || f <= -0x1p63:
		e.add("int_parsing_size", "Unable to parse input string as an integer, exceeded maximum size", v, loc...)
	default:
		return int64(f), true
	}
	return 0, false
}

// heurParseFloatString is pydantic-core's float from str: surrounding White_Space trimmed;
// underscores allowed anywhere but first, last or doubled, and dropped; then Rust's f64 syntax
// (decimal with optional exponent, or inf / infinity / nan in any case, all optionally signed).
func heurParseFloatString(s string) (float64, bool) {
	s = strings.TrimFunc(s, unicode.IsSpace)
	if strings.HasPrefix(s, "_") || strings.HasSuffix(s, "_") || strings.Contains(s, "__") {
		return 0, false
	}
	s = strings.ReplaceAll(s, "_", "")
	body := strings.TrimLeft(s, "+-")
	if len(s)-len(body) > 1 {
		return 0, false
	}
	switch strings.ToLower(body) {
	case "inf", "infinity":
		if strings.HasPrefix(s, "-") {
			return math.Inf(-1), true
		}
		return math.Inf(1), true
	case "nan":
		return math.NaN(), true
	}
	if !heurDecimalSyntax(body) {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); !ok || ne.Err != strconv.ErrRange {
			return 0, false
		}
	}
	return f, true
}

// heurDecimalSyntax is digits[.digits][e[sign]digits] with at least one mantissa digit (ASCII only,
// no hex, which strconv would otherwise accept).
func heurDecimalSyntax(s string) bool {
	i, digits := 0, 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i, digits = i+1, digits+1
	}
	if i < len(s) && s[i] == '.' {
		i++
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i, digits = i+1, digits+1
		}
	}
	if digits == 0 {
		return false
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		exp := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i, exp = i+1, exp+1
		}
		if exp == 0 {
			return false
		}
	}
	return i == len(s)
}

// heurParseIntString is pydantic-core's int from str: surrounding White_Space trimmed, an optional
// fraction of zeros ("15.0") dropped, then an optionally signed run of ASCII digits with single
// underscores between them.
func heurParseIntString(s string) (int64, bool) {
	s = strings.TrimFunc(s, unicode.IsSpace)
	if whole, frac, ok := strings.Cut(s, "."); ok {
		if frac == "" || strings.Trim(frac, "0") != "" {
			return 0, false
		}
		s = whole
	}
	digits := s
	if strings.HasPrefix(digits, "+") || strings.HasPrefix(digits, "-") {
		digits = digits[1:]
	}
	if digits == "" || digits[0] == '_' || digits[len(digits)-1] == '_' || strings.Contains(digits, "__") {
		return 0, false
	}
	for i := 0; i < len(digits); i++ {
		if (digits[i] < '0' || digits[i] > '9') && digits[i] != '_' {
			return 0, false
		}
	}
	return heurSaturate(strings.ReplaceAll(s, "_", "")), true
}

// heurSaturate is the integer literal s (optionally signed decimal digits) clamped to int64.
func heurSaturate(s string) int64 {
	n, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return 0
	}
	switch {
	case n.IsInt64():
		return n.Int64()
	case n.Sign() > 0:
		return math.MaxInt64
	default:
		return math.MinInt64
	}
}
