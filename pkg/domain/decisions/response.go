package decisions

import (
	"encoding/json"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Response is a provider's System One response as LiteLLM returns it to the client.
type Response struct {
	// Body is the client's response, as LiteLLM's proxy writes it (ORJSONResponse): model, answers
	// and usage, then the provider's other members.
	Body []byte
	// Model is the model the provider says it used, nil when it says none.
	Model *string
	// Usage is the provider's usage, nil when it reports none.
	Usage *Usage
}

// Usage is a System One response's usage.
type Usage struct {
	InputTokens, OutputTokens int64
	// CachedTokens and CacheWriteTokens are the prompt's tokens read from and written to the cache:
	// the call is priced by them, and the client's body has none of them.
	CachedTokens, CacheWriteTokens int64
	// Unpriced is set when the call bills more tokens of a kind than a uint64 has: LiteLLM's cost
	// calculator fails on them, so the call has no cost but one the provider states.
	Unpriced bool
	// Cost is the cost the provider reports in usage.cost, when it is a number (a boolean too, which
	// Python takes for an int): LiteLLM charges it instead of the model's price.
	Cost *float64
}

// Tokens are the prompt, completion and total tokens LiteLLM logs of a Decisions call
// (_decisions_usage): the input and output tokens and their sum; none without usage.
func (u *Usage) Tokens() (prompt, completion, total int64) {
	if u == nil {
		return 0, 0, 0
	}
	return u.InputTokens, u.OutputTokens, u.InputTokens + u.OutputTokens
}

// answer is a validated answer (NoulAnswer, ChoiceAnswer, ScoreAnswer or BoxAnswer).
type answer struct {
	typ string
	// value is the noul or the score
	value      float64
	choice     string
	confidence *float64
	// probabilities and legend keep the provider's order; probabilities' values are pyNumber
	probabilities object
	legend        object
	// box is the box, its values pyNumber
	box    object
	extras object
}

var answerFields = map[string][]string{
	"noul":   {"type", "noul"},
	"choice": {"type", "choice", "confidence", "probabilities"},
	"score":  {"type", "score", "confidence", "legend", "probabilities"},
	"box":    {"type", "box", "confidence"},
}

var boxFields = []string{"top", "bottom", "left", "right"}

// ParseResponse reads the provider's response to the call (parse_systemone_response and
// ir_to_systemone_response): a score's legend given as an array becomes an object keyed by
// level; the response must be a DecisionsResponse (every answer, of a question asked or not,
// valid); each question's answer is the one under its name when its type is the question's
// (others are left out), a score keeps the probabilities and legend of its levels only, and a
// choice or score answer must have a confidence. A response that is not so fails with an
// InternalServerError (500).
func (c *Call) ParseResponse(data []byte) (*Response, error) {
	fail := func(detail string) error { return unexpectedResponse(c.provider, detail) }
	payload, err := decodeLax(data)
	if err != nil {
		return nil, fail("the body is not JSON")
	}
	payload, err = normalizeLegends(payload)
	if err != nil {
		return nil, fail(err.Error())
	}
	top, ok := payload.(object)
	if !ok {
		return nil, fail("expected a JSON object, got " + kind(payload))
	}

	var is issues
	var model *string
	switch m := top.value("model").(type) {
	case nil:
	case string:
		model = &m
	default:
		is.add("model", "expected a string, got "+kind(m))
	}
	answers := map[string]answer{}
	switch a, present := top.get("answers"); x := a.(type) {
	case object:
		for _, m := range x {
			if ans, ok := checkAnswer(&is, joinLoc("answers", m.key), m.val); ok {
				answers[m.key] = ans
			}
		}
	default:
		if present {
			is.add("answers", "expected an object of answers, got "+kind(a))
		} else {
			is.missing("answers")
		}
	}
	var usage *Usage
	var usageOut any
	if u := top.value("usage"); u != nil {
		usage, usageOut = checkUsage(&is, u)
	}
	if len(is) > 0 {
		return nil, fail(is.text())
	}

	out := object{{"model", nil}}
	if model != nil {
		out[0].val = *model
	}
	written := object{}
	for _, q := range c.sent {
		a, ok := answers[q.name]
		if !ok || a.typ != q.typ {
			continue
		}
		if (a.typ == "choice" || a.typ == "score") && a.confidence == nil {
			return nil, fail("a choice or score answer has no confidence")
		}
		written = append(written, member{q.name, a.output(q)})
	}
	out = append(out, member{"answers", written}, member{"usage", usageOut})
	for _, m := range top {
		switch m.key {
		case "model", "answers", "usage":
		default:
			out = append(out, m)
		}
	}
	return &Response{Body: orjsonStyle.encode(out), Model: model, Usage: usage}, nil
}

// normalizeLegends is _normalize_systemone_response: a score answer's legend given as an array of
// labels becomes {"0": label, "1": ...}. A label that is not a string fails the response.
func normalizeLegends(payload any) (any, error) {
	top, ok := payload.(object)
	if !ok {
		return payload, nil
	}
	answers, ok := top.value("answers").(object)
	if !ok {
		return payload, nil
	}
	normalized := make(object, len(answers))
	for i, m := range answers {
		normalized[i] = m
		a, ok := m.val.(object)
		if !ok || a.value("type") != "score" {
			continue
		}
		labels, ok := a.value("legend").([]any)
		if !ok {
			continue
		}
		legend := make(object, len(labels))
		for j, l := range labels {
			if _, ok := l.(string); !ok {
				return nil, issueError("answers." + m.key + ".legend[" + strconv.Itoa(j) + "]: expected a string, got " + kind(l))
			}
			legend[j] = member{strconv.Itoa(j), l}
		}
		normalized[i].val = a.with("legend", legend)
	}
	return top.with("answers", normalized), nil
}

type issueError string

func (e issueError) Error() string { return string(e) }

func checkAnswer(is *issues, loc string, v any) (answer, bool) {
	o, ok := v.(object)
	if !ok {
		is.add(loc, "expected an answer object, got "+kind(v))
		return answer{}, false
	}
	t, hasType := o.get("type")
	if !hasType {
		is.add(loc, "an answer needs a type: noul, choice, score or box")
		return answer{}, false
	}
	typ, _ := t.(string)
	fields, known := answerFields[typ]
	if !known {
		is.add(loc, "unknown answer type "+describe(t)+": expected noul, choice, score or box")
		return answer{}, false
	}
	before := len(*is)
	a := answer{typ: typ}
	for _, m := range o {
		if !slices.Contains(fields, m.key) {
			a.extras = append(a.extras, m)
		}
	}
	switch typ {
	case "noul":
		a.value = requiredFloat(is, loc, o, "noul")
	case "choice":
		switch c, present := o.get("choice"); s := c.(type) {
		case string:
			a.choice = s
		default:
			if present {
				is.add(joinLoc(loc, "choice"), "expected a string, got "+kind(c))
			} else {
				is.missing(joinLoc(loc, "choice"))
			}
		}
		a.confidence = optionalFloat(is, loc, o, "confidence", false)
		a.probabilities = floatMap(is, joinLoc(loc, "probabilities"), o)
	case "score":
		a.value = requiredFloat(is, loc, o, "score")
		a.confidence = optionalFloat(is, loc, o, "confidence", false)
		a.legend = legendMap(is, joinLoc(loc, "legend"), o)
		a.probabilities = floatMap(is, joinLoc(loc, "probabilities"), o)
	case "box":
		a.box = checkBox(is, joinLoc(loc, "box"), o)
		a.confidence = optionalFloat(is, loc, o, "confidence", true)
	}
	return a, len(*is) == before
}

func requiredFloat(is *issues, loc string, o object, key string) float64 {
	v, present := o.get(key)
	if !present {
		is.missing(joinLoc(loc, key))
		return 0
	}
	f, problem := laxFloat(v)
	if problem != "" {
		is.add(joinLoc(loc, key), problem)
	}
	return f
}

// optionalFloat is a float | None field: nil for null (or absent, unless required).
func optionalFloat(is *issues, loc string, o object, key string, required bool) *float64 {
	v, present := o.get(key)
	if !present {
		if required {
			is.missing(joinLoc(loc, key))
		}
		return nil
	}
	if v == nil {
		return nil
	}
	f, problem := laxFloat(v)
	if problem != "" {
		is.add(joinLoc(loc, key), problem)
		return nil
	}
	return &f
}

// floatMap is a required Mapping[str, float] field.
func floatMap(is *issues, loc string, o object) object {
	key := loc[strings.LastIndexByte(loc, '.')+1:]
	v, present := o.get(key)
	m, ok := v.(object)
	if !ok {
		if present {
			is.add(loc, "expected an object of numbers, got "+kind(v))
		} else {
			is.missing(loc)
		}
		return nil
	}
	out := make(object, len(m))
	for i, e := range m {
		f, problem := laxFloat(e.val)
		if problem != "" {
			is.add(joinLoc(loc, e.key), problem)
		}
		out[i] = member{e.key, pyNumber(f)}
	}
	return out
}

// legendMap is ScoreAnswer's legend: a required Mapping[str, DecisionsJSON].
func legendMap(is *issues, loc string, o object) object {
	v, present := o.get("legend")
	m, ok := v.(object)
	if !ok {
		if present {
			is.add(loc, "expected an object of labels, got "+kind(v))
		} else {
			is.missing(loc)
		}
		return nil
	}
	for _, e := range m {
		checkJSON(is, joinLoc(loc, e.key), e.val, false)
	}
	return m
}

// checkBox is a box answer's DecisionsBox: top, bottom, left and right, then its other members.
func checkBox(is *issues, loc string, o object) object {
	v, present := o.get("box")
	b, ok := v.(object)
	if !ok {
		if present {
			is.add(loc, "expected an object, got "+kind(v))
		} else {
			is.missing(loc)
		}
		return nil
	}
	out := make(object, 0, len(b))
	for _, k := range boxFields {
		out = append(out, member{k, pyNumber(requiredFloat(is, loc, b, k))})
	}
	for _, m := range b {
		if !slices.Contains(boxFields, m.key) {
			out = append(out, m)
		}
	}
	return out
}

var usageFields = []string{"input_tokens", "output_tokens", "cached_tokens", "cache_write_tokens"}

// capped is n as an int64, the nearest one when it is beyond.
func capped(n *big.Int) int64 {
	switch {
	case n.IsInt64():
		return n.Int64()
	case n.Sign() < 0:
		return math.MinInt64
	}
	return math.MaxInt64
}

// unpriced reports whether LiteLLM's cost calculator fails on the prompt's tokens (_billed_prompt_tokens):
// one of the counts it bills is above uint64. The text it bills is what the cache leaves of the input, which a
// negative count adds to, but the cached tokens on their own when they are negative and the input covers the
// tokens written.
func unpriced(input, cached, written *big.Int) bool {
	counts := []*big.Int{cached, written}
	text := new(big.Int).Sub(input, written)
	if cached.Sign() < 0 && written.Cmp(input) <= 0 {
		counts = append(counts, new(big.Int).Neg(cached), text)
	} else {
		counts = append(counts, text.Sub(text, cached))
	}
	return slices.ContainsFunc(counts, func(n *big.Int) bool { return n.Sign() > 0 && !n.IsUint64() })
}

// checkUsage is DecisionsUsage: four token counts (0 when absent), of which cached_tokens and
// cache_write_tokens are not written back, then the provider's other members.
func checkUsage(is *issues, v any) (*Usage, any) {
	o, ok := v.(object)
	if !ok {
		is.add("usage", "expected an object, got "+kind(v))
		return nil, nil
	}
	counts := [4]*big.Int{{}, {}, {}, {}}
	for i, k := range usageFields {
		if x, present := o.get(k); present {
			n, problem := laxInt(x)
			if problem != "" {
				is.add(joinLoc("usage", k), problem)
				continue
			}
			counts[i] = n
		}
	}
	// the tokens the call is logged with, and their total, must be int64s (LiteLLM's have no limit)
	total := new(big.Int).Add(counts[0], counts[1])
	if !counts[0].IsInt64() || !counts[1].IsInt64() || !total.IsInt64() {
		is.add("usage", "input_tokens and output_tokens are of more than 64 bits")
		return nil, nil
	}
	u := &Usage{InputTokens: counts[0].Int64(), OutputTokens: counts[1].Int64(),
		CachedTokens: capped(counts[2]), CacheWriteTokens: capped(counts[3]), Unpriced: unpriced(counts[0], counts[2], counts[3])}
	out := object{{"input_tokens", u.InputTokens}, {"output_tokens", u.OutputTokens}}
	for _, m := range o {
		if slices.Contains(usageFields, m.key) {
			continue
		}
		out = append(out, m)
		if m.key == "cost" {
			u.Cost = pythonNumber(m.val)
		}
	}
	return u, out
}

// pythonNumber is v as a float when Python takes it for an int or a float (a bool too).
func pythonNumber(v any) *float64 {
	var f float64
	switch x := v.(type) {
	case json.Number:
		f = pyFloat(x)
	case pyNumber: // Infinity, -Infinity or NaN, which Python reads as floats
		f = float64(x)
	case bool:
		if x {
			f = 1
		}
	default:
		return nil
	}
	return &f
}

// output is the answer as LiteLLM writes it back for question q (_systemone_answer): its fields
// in the model's order, then its other members.
func (a answer) output(q question) object {
	var conf any
	if a.confidence != nil {
		conf = pyNumber(*a.confidence)
	}
	var o object
	switch a.typ {
	case "noul":
		o = object{{"type", "noul"}, {"noul", pyNumber(a.value)}}
	case "choice":
		o = object{{"type", "choice"}, {"choice", a.choice}, {"confidence", conf}, {"probabilities", a.probabilities}}
	case "score":
		levels, _ := q.criteria.([]any)
		legend, probabilities := object{}, object{}
		for i, level := range levels {
			key := strconv.Itoa(i)
			p, ok := a.probabilities.get(key)
			if !ok {
				continue
			}
			label := level
			if l, ok := a.legend.get(key); ok {
				label = l
			}
			legend = append(legend, member{key, label})
			probabilities = append(probabilities, member{key, p})
		}
		o = object{{"type", "score"}, {"score", pyNumber(a.value)}, {"confidence", conf},
			{"legend", legend}, {"probabilities", probabilities}}
	case "box":
		o = object{{"type", "box"}, {"box", a.box}, {"confidence", conf}}
	}
	return append(o, a.extras...)
}

// floatText is a number as Python's float() reads text, as pydantic's lax mode does: spaces
// around it, an optional sign, underscores between digits, inf, infinity and nan.
var floatText = regexp.MustCompile(`(?i)^[+-]?(?:(?:\d(?:_?\d)*(?:\.(?:\d(?:_?\d)*)?)?|\.\d(?:_?\d)*)(?:e[+-]?\d(?:_?\d)*)?|inf|infinity|nan)$`)

// intText is an int as pydantic's lax mode reads text: an optional sign, digits (underscores
// between them) and a fraction of one zero or more ("3.0"; "3." is no int).
var intTextPattern = regexp.MustCompile(`^[+-]?\d(?:_?\d)*(?:\.0+)?$`)

// laxFloat is pydantic's float in lax mode: a number, a bool, or text that reads as a number.
func laxFloat(v any) (float64, string) {
	switch x := v.(type) {
	case json.Number:
		if f := pyFloat(x); f != 0 || !isInt(x) {
			return f, ""
		}
		return 0, "" // the int -0 is 0
	case pyNumber:
		return float64(x), ""
	case bool:
		if x {
			return 1, ""
		}
		return 0, ""
	case string:
		s := strings.TrimSpace(x)
		if !floatText.MatchString(s) {
			return 0, "expected a number, got a string that is not one"
		}
		if strings.EqualFold(strings.TrimLeft(s, "+-"), "nan") {
			return math.NaN(), ""
		}
		f, err := strconv.ParseFloat(strings.ReplaceAll(s, "_", ""), 64)
		if err != nil && !isRangeError(err) {
			return 0, "expected a number, got a string that is not one"
		}
		return f, ""
	}
	return 0, "expected a number, got " + kind(v)
}

// laxInt is pydantic's int in lax mode: an int, a bool, a float without a fraction (within an int64),
// or text that reads as an int. Python's int has no limit.
func laxInt(v any) (*big.Int, string) {
	const (
		tooLong = "expected an integer of at most 64 bits"
		digits  = 4300 // sys.get_int_max_str_digits()
	)
	switch x := v.(type) {
	case json.Number:
		if isInt(x) {
			n, _ := new(big.Int).SetString(intText(x), 10)
			return n, ""
		}
		f := pyFloat(x)
		if f != math.Trunc(f) || math.IsInf(f, 0) {
			return nil, "expected an integer, got a number with a fractional part"
		}
		if math.Abs(f) >= math.MaxInt64 {
			return nil, tooLong
		}
		return big.NewInt(int64(f)), ""
	case pyNumber:
		return nil, "expected a finite integer"
	case bool:
		if x {
			return big.NewInt(1), ""
		}
		return new(big.Int), ""
	case string:
		s := strings.TrimSpace(x)
		if !intTextPattern.MatchString(s) {
			return nil, "expected an integer, got a string that is not one"
		}
		s, _, _ = strings.Cut(strings.ReplaceAll(s, "_", ""), ".")
		if len(s) > digits {
			return nil, tooLong
		}
		n, _ := new(big.Int).SetString(s, 10)
		return n, ""
	}
	return nil, "expected an integer, got " + kind(v)
}

func isRangeError(err error) bool {
	ne, ok := err.(*strconv.NumError)
	return ok && ne.Err == strconv.ErrRange
}
