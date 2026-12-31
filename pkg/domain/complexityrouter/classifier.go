package complexityrouter

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// Question is the System One call that asks Jev for a request's tier.
type Question struct {
	State        string
	Model        string
	Instructions string
	// CriteriaKeys are the tiers offered, in severity order; Criteria describe them.
	CriteriaKeys []string
	Criteria     map[string]string
}

// Questions are the call's questions: the one choice question, tier.
func (q Question) Questions() map[string]any {
	criteria := make(map[string]any, len(q.Criteria))
	for k, v := range q.Criteria {
		criteria[k] = v
	}
	return map[string]any{"tier": map[string]any{"type": "choice", "instructions": q.Instructions, "criteria": criteria}}
}

// Body is the body of the direct call to TypeSafe: state, model and questions, in that order.
func (q Question) Body() []byte {
	return []byte(q.json(true))
}

// Request is the body of the System One call to model, a model group (a typesafe or localjev
// deployment's), that asks the question: the router's call is the deployment's, with its model.
func (q Question) Request(model string) []byte {
	var b strings.Builder
	b.WriteString(`{"model":`)
	pytext.EncodeJSON(&b, model, ",", ":", false)
	b.WriteByte(',')
	b.WriteString(strings.TrimPrefix(q.json(false), "{"))
	return []byte(b.String())
}

// json is the call's compact JSON as pydantic writes it, with or without the model.
func (q Question) json(withModel bool) string {
	var b strings.Builder
	b.WriteString(`{"state":`)
	pytext.EncodeJSON(&b, q.State, ",", ":", false)
	if withModel {
		b.WriteString(`,"model":`)
		pytext.EncodeJSON(&b, q.Model, ",", ":", false)
	}
	b.WriteString(`,"questions":`)
	q.writeQuestions(&b, ",", ":", false)
	b.WriteByte('}')
	return b.String()
}

// LogContent is the message LiteLLM logs for the call through a deployment (adecisions): json.dumps
// of its questions and state.
func (q Question) LogContent() string {
	var b strings.Builder
	b.WriteString(`{"questions": `)
	q.writeQuestions(&b, ", ", ": ", true)
	b.WriteString(`, "state": `)
	pytext.EncodeJSON(&b, q.State, ", ", ": ", true)
	b.WriteByte('}')
	return b.String()
}

// writeQuestions writes the call's questions as json.dumps does with the separators given; ascii
// escapes every character outside ASCII.
func (q Question) writeQuestions(b *strings.Builder, itemSep, keySep string, ascii bool) {
	b.WriteString(`{"tier"` + keySep + `{"type"` + keySep + `"choice"` + itemSep + `"instructions"` + keySep)
	pytext.EncodeJSON(b, q.Instructions, itemSep, keySep, ascii)
	b.WriteString(itemSep + `"criteria"` + keySep + `{`)
	for i, k := range q.CriteriaKeys {
		if i > 0 {
			b.WriteString(itemSep)
		}
		pytext.EncodeJSON(b, k, itemSep, keySep, ascii)
		b.WriteString(keySep)
		pytext.EncodeJSON(b, q.Criteria[k], itemSep, keySep, ascii)
	}
	b.WriteString(`}}}`)
}

// Answer is what the classifier call answered: the System One response body, and on a call through
// a deployment its cost and provider.
type Answer struct {
	Body []byte
	// Cost is the call's cost, nil when it is unknown: a direct call to TypeSafe is then priced
	// from its usage (Env.Price).
	Cost *float64
	// Provider is the deployment's provider ("typesafe", "localjev"); empty for a direct call.
	Provider string
}

// ClassifierError is a classifier call that failed, named as LiteLLM's exception class.
type ClassifierError struct {
	// Class is the exception class (the routing decision's classifier_error_type).
	Class string
	// Timeout marks a call that timed out.
	Timeout bool
	Err     error
}

func (e *ClassifierError) Error() string {
	if e.Err != nil {
		return e.Class + ": " + e.Err.Error()
	}
	return e.Class
}

func (e *ClassifierError) Unwrap() error { return e.Err }

// errValue is a verdict the router cannot route (Python's ValueError).
type errValue string

func (e errValue) Error() string { return string(e) }

// errValidation is an answer of the wrong shape (pydantic's ValidationError).
type errValidation string

func (e errValidation) Error() string { return string(e) }

// verdict is Jev's answer to the tier question.
type verdict struct {
	label         string
	probabilities []probability
	confidence    *float64
	model         string
	cost          *float64
	provider      string
}

type probability struct {
	label string
	p     float64
}

// parseAnswer validates a System One response as LiteLLM's JevSystemOneResponse: every answer a
// choice with probabilities and an optional confidence in [0, 1], an optional usage of
// non-negative integers. The tier answer's probabilities keep their order.
func parseAnswer(body []byte) (answers map[string]*verdict, model string, usage *[2]int64, err error) {
	v, err := decodeOrdered(body)
	if err != nil {
		return nil, "", nil, errValidation("the classifier answer is no JSON: " + err.Error())
	}
	top, ok := v.(ordered)
	if !ok {
		return nil, "", nil, errValidation("the classifier answer is no JSON object")
	}
	if m, ok := top.get("model"); ok && m != nil {
		s, isStr := m.(string)
		if !isStr {
			return nil, "", nil, errValidation("model must be a string")
		}
		model = s
	}
	raw, ok := top.get("answers")
	if !ok {
		return nil, "", nil, errValidation("answers is required")
	}
	all, ok := raw.(ordered)
	if !ok {
		return nil, "", nil, errValidation("answers must be an object")
	}
	answers = map[string]*verdict{}
	for _, m := range all {
		a, err := parseChoice(m.key, m.val)
		if err != nil {
			return nil, "", nil, err
		}
		answers[m.key] = a
	}
	if u, ok := top.get("usage"); ok && u != nil {
		uo, ok := u.(ordered)
		if !ok {
			return nil, "", nil, errValidation("usage must be an object")
		}
		var counts [2]int64
		for i, key := range []string{"input_tokens", "output_tokens"} {
			n, present := uo.get(key)
			if !present {
				continue
			}
			c, ok := usageCount(n, i == 0)
			if !ok {
				return nil, "", nil, errValidation("usage." + key + " must be a non-negative integer")
			}
			counts[i] = c
		}
		usage = &counts
	}
	return answers, model, usage, nil
}

func parseChoice(name string, v any) (*verdict, error) {
	o, ok := v.(ordered)
	if !ok {
		return nil, errValidation("answers." + name + " must be an object")
	}
	if t, _ := o.get("type"); t != "choice" {
		return nil, errValidation("answers." + name + ".type must be 'choice'")
	}
	choice, ok := o.value("choice").(string)
	if !ok {
		return nil, errValidation("answers." + name + ".choice must be a string")
	}
	a := &verdict{label: choice}
	probs, ok := o.value("probabilities").(ordered)
	if !ok {
		return nil, errValidation("answers." + name + ".probabilities must be an object")
	}
	for _, m := range probs {
		p, ok := unitFloat(m.val)
		if !ok {
			return nil, errValidation("answers." + name + ".probabilities." + m.key + " must be a number in [0, 1]")
		}
		a.probabilities = append(a.probabilities, probability{m.key, p})
	}
	if c, present := o.get("confidence"); present && c != nil {
		f, ok := unitFloat(c)
		if !ok {
			return nil, errValidation("answers." + name + ".confidence must be a number in [0, 1]")
		}
		a.confidence = &f
	}
	return a, nil
}

// unitFloat is v as pydantic's lax float in [0, 1] reads it, without NaN or infinities.
func unitFloat(v any) (float64, bool) {
	var f float64
	switch v := v.(type) {
	case json.Number:
		var err error
		if f, err = v.Float64(); err != nil {
			return 0, false
		}
	case string:
		var ok bool
		if f, ok = laxFloat(v); !ok {
			return 0, false
		}
	default:
		return 0, false
	}
	return f, !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 && f <= 1
}

// usageCount is a token count of usage: input_tokens a strict integer, output_tokens a lax one.
func usageCount(v any, strict bool) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		if s, isStr := v.(string); isStr && !strict {
			if i, ok := laxInt(s); ok && i >= 0 {
				return int64(i), true
			}
		}
		return 0, false
	}
	if i, err := n.Int64(); err == nil {
		return i, i >= 0
	}
	if strict {
		return 0, false
	}
	f, err := n.Float64()
	// pydantic's lax int refuses a float past the 64-bit range (int_parsing_size)
	if err != nil || f != math.Trunc(f) || f < 0 || f >= math.MaxInt64 {
		return 0, false
	}
	return int64(f), true
}

// Target is a System One model the question may go to, with the longest input it takes (nil for
// unknown), which bounds the question (jev_input_targets).
type Target struct {
	Model     string
	MaxTokens *int
}

// budgeted is the question fitted to the targets' input limits, nil when it cannot fit, and what
// the routing decision records of the fit.
type budgeted struct {
	question  *Question
	telemetry map[string]any
}

// fit fits the question to the targets' input limits (fit_jev_request): 75% of the smallest known
// limit, counted in UTF-8 bytes of the question's JSON (without the model), or in tokens when the
// bytes exceed it. Over the budget the system prompt, then the ask, is halved until it fits.
func fit(build func(prompt string, system *string) Question, prompt string, system *string, targets []Target, count func(string) int) budgeted {
	var known []Target
	for _, t := range targets {
		if t.MaxTokens != nil {
			known = append(known, t)
		}
	}
	if len(known) == 0 {
		q := build(prompt, system)
		return budgeted{&q, map[string]any{"classifier_input_budget_status": "unknown_limits", "classifier_input_truncated": false}}
	}
	least := *known[0].MaxTokens
	for _, t := range known[1:] {
		least = min(least, *t.MaxTokens)
	}
	budget := max(1, int(float64(least)*0.75))
	initialCap := max(120, budget*8)
	boundedPrompt := truncate(prompt, initialCap)
	truncated := boundedPrompt != prompt
	var boundedSystem *string
	if system != nil {
		s := truncate(*system, initialCap)
		truncated = truncated || s != *system
		boundedSystem = &s
	}
	unknownLimits := len(known) != len(targets)
	prompt, system = boundedPrompt, boundedSystem
	attempts := bitLen(runeLen(prompt)) + bitLen(runeLen(deref(system))) + 1
	for {
		q := build(prompt, system)
		n, method := requestCount(q, budget, count)
		status := "within_budget"
		if unknownLimits {
			status = "unknown_limits"
		} else if truncated {
			status = "truncated"
		}
		telemetry := map[string]any{
			"classifier_input_budget_tokens": budget, "classifier_input_tokens": n, "classifier_input_count_method": method,
			"classifier_input_truncated": truncated, "classifier_input_budget_status": status,
		}
		if n <= budget {
			return budgeted{&q, telemetry}
		}
		if attempts == 0 || (runeLen(deref(system)) <= 123 && runeLen(prompt) <= 123) {
			telemetry["classifier_input_budget_status"] = "untrimmable_input"
			return budgeted{nil, telemetry}
		}
		if system != nil && runeLen(*system) > 123 {
			s := truncate(*system, max(120, runeLen(*system)/2))
			system = &s
		} else {
			prompt = truncate(prompt, max(120, runeLen(prompt)/2))
		}
		truncated = true
		attempts--
	}
}

// requestCount is the question's size: its UTF-8 bytes, or its cl100k tokens when the bytes exceed
// the budget (_jev_request_count).
func requestCount(q Question, budget int, count func(string) int) (int, string) {
	payload := q.json(false)
	if len(payload) <= budget || count == nil {
		return len(payload), "utf8_bytes"
	}
	if n := count(payload); n > 0 {
		return n, "estimated_tokens"
	}
	return len(payload), "utf8_bytes"
}

func bitLen(n int) int {
	l := 0
	for ; n > 0; n >>= 1 {
		l++
	}
	return l
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// breaker skips the classifier for a cooldown after it timed out (_ClassifierCircuitBreaker): one
// timeout opens it; after the cooldown one probe is let through, whose failure of any kind reopens
// it. Outcomes of calls let through before it last opened are ignored.
type breaker struct {
	mu         sync.Mutex
	cooldown   time.Duration
	now        func() time.Time
	state      int // closed, open, half-open
	openedAt   time.Time
	generation int
}

const (
	breakerClosed = iota
	breakerOpen
	breakerHalfOpen
)

func newBreaker(cooldown time.Duration) *breaker {
	return &breaker{cooldown: cooldown, now: time.Now}
}

// acquire lets a call through, returning its permit, or reports that the circuit is open.
func (b *breaker) acquire() (int, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch b.state {
	case breakerClosed:
		return b.generation, true
	case breakerOpen:
		if b.now().Sub(b.openedAt) >= b.cooldown {
			b.state = breakerHalfOpen
			return b.generation, true
		}
	}
	return 0, false
}

func (b *breaker) success(permit int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == breakerHalfOpen && permit == b.generation {
		b.state = breakerClosed
	}
}

func (b *breaker) failure(permit int, timeout bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if permit != b.generation || b.state == breakerOpen || (b.state == breakerClosed && !timeout) {
		return
	}
	b.generation++
	b.state = breakerOpen
	b.openedAt = b.now()
}

// ordered is a JSON object in the order of its members.
type ordered []struct {
	key string
	val any
}

func (o ordered) get(key string) (any, bool) {
	for _, m := range o {
		if m.key == key {
			return m.val, true
		}
	}
	return nil, false
}

func (o ordered) value(key string) any {
	v, _ := o.get(key)
	return v
}

// decodeOrdered decodes JSON keeping the order of objects' members (the last of a repeated key
// wins in place, as a Python dict keeps it).
func decodeOrdered(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := decodeValue(dec, 0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		// Python's json.loads refuses anything after the value, malformed or not
		return nil, errors.New("extra data after the value")
	}
	return v, nil
}

// maxDepth is how deep a value may nest, as in encoding/json: Decoder.Token itself has no limit, and
// a stack that overflows ends the whole process.
const maxDepth = 10000

func decodeValue(dec *json.Decoder, depth int) (any, error) {
	if depth > maxDepth {
		return nil, errors.New("the JSON value nests too deeply")
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			var o ordered
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, _ := kt.(string)
				val, err := decodeValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				replaced := false
				for i := range o {
					if o[i].key == key {
						o[i].val, replaced = val, true
					}
				}
				if !replaced {
					o = append(o, struct {
						key string
						val any
					}{key, val})
				}
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			if o == nil {
				o = ordered{}
			}
			return o, nil
		case '[':
			list := []any{}
			for dec.More() {
				val, err := decodeValue(dec, depth+1)
				if err != nil {
					return nil, err
				}
				list = append(list, val)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return list, nil
		}
		return nil, fmt.Errorf("unexpected %v", t)
	}
	return tok, nil
}
