package localjev

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Answer is LocalJev's answer to one question, in the System One response's shape. MarshalJSON writes it with
// LocalJev's keys in its order: {"type","noul"}, {"type","choice","probabilities","confidence"} or
// {"type","score","legend","probabilities","confidence"}.
type Answer struct {
	// Type is KindNoul, KindChoice or KindScore.
	Type string
	// Noul is a noul's probability of yes, as the model returned it.
	Noul float64
	// Choice is a choice's most probable label (the first of equal ones).
	Choice string
	// Score is a score's expected level, Σ i·p_i.
	Score float64
	// Legend is a score's levels, keyed "0", "1", …
	Legend []Level
	// Probabilities are a choice's or score's normalized probabilities, by label in outcome order.
	Probabilities []Probability
	// Confidence is a choice's or score's confidence (Confidence).
	Confidence float64
}

// Level is a score's level: its key ("0", "1", …) and the client's criterion, as JSON.stringify writes it.
type Level struct {
	Key   string
	Value json.RawMessage
}

// Probability is the probability of an outcome.
type Probability struct {
	Label       string
	Probability float64
}

// NamedAnswer is an answer under the client's name for its question.
type NamedAnswer struct {
	Name   string
	Answer Answer
}

// Answers are the answers in question order; MarshalJSON writes them as the System One response's answers object.
type Answers []NamedAnswer

// MarshalJSON writes the answer as LocalJev's response does (Response.json, so JSON.stringify).
func (a Answer) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	a.write(&b)
	return []byte(b.String()), nil
}

func (a Answer) write(b *strings.Builder) {
	b.WriteString(`{"type":`)
	writeQuoted(b, a.Type)
	switch a.Type {
	case KindNoul:
		b.WriteString(`,"noul":`)
		b.WriteString(jsonNumber(a.Noul))
		b.WriteByte('}')
		return
	case KindChoice:
		b.WriteString(`,"choice":`)
		writeQuoted(b, a.Choice)
	default:
		b.WriteString(`,"score":`)
		b.WriteString(jsonNumber(a.Score))
		b.WriteString(`,"legend":{`)
		for i, l := range a.Legend {
			if i > 0 {
				b.WriteByte(',')
			}
			writeQuoted(b, l.Key)
			b.WriteByte(':')
			b.Write(l.Value)
		}
		b.WriteByte('}')
	}
	b.WriteString(`,"probabilities":{`)
	for i, p := range a.Probabilities {
		if i > 0 {
			b.WriteByte(',')
		}
		writeQuoted(b, p.Label)
		b.WriteByte(':')
		b.WriteString(jsonNumber(p.Probability))
	}
	b.WriteString(`},"confidence":`)
	b.WriteString(jsonNumber(a.Confidence))
	b.WriteByte('}')
}

// MarshalJSON writes the answers as an object of the questions' names, in question order.
func (as Answers) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	b.WriteByte('{')
	for i, a := range as {
		if i > 0 {
			b.WriteByte(',')
		}
		writeQuoted(&b, a.Name)
		b.WriteByte(':')
		a.Answer.write(&b)
	}
	b.WriteByte('}')
	return []byte(b.String()), nil
}

// Confidence is LocalJev's confidence: one minus the entropy of p over its largest, ln n (natural logarithms),
// clamped to [0, 1]: 1 when one outcome is certain, 0 when all are equally likely. With a single outcome it is 1
// (LocalJev, which asks for 2 or more, would divide by ln 1 = 0).
func Confidence(p []float64) float64 {
	if len(p) <= 1 {
		return 1
	}
	sum := 0.0
	for _, x := range p {
		if x > 0 {
			sum += x * math.Log(x)
		}
	}
	entropy := -sum
	return math.Max(0, math.Min(1, 1-entropy/math.Log(float64(len(p)))))
}

// ExtractJSON is LocalJev's extractJson: the first JSON object in the model's text, past a Markdown fence (```json)
// and any text before it, up to the brace that closes it (braces in strings do not count). It fails with
// LocalJev's words when there is no object or it does not close, and with "JSON Parse error: " and Go's reason when
// the object is not JSON.
func ExtractJSON(text string) (json.RawMessage, error) {
	raw, _, err := extractJSON(text)
	return raw, err
}

func extractJSON(text string) (json.RawMessage, *value, error) {
	candidate := jsTrim(text)
	if strings.HasPrefix(candidate, "```") {
		candidate = candidate[3:]
		if len(candidate) >= 4 && strings.EqualFold(candidate[:4], "json") {
			candidate = candidate[4:]
		}
		candidate = jsTrim(candidate)
		if strings.HasSuffix(candidate, "```") {
			candidate = jsTrim(candidate[:len(candidate)-3])
		}
	}
	start := strings.IndexByte(candidate, '{')
	if start < 0 {
		return nil, nil, errors.New("response contains no JSON object")
	}
	depth, quoted, escaped := 0, false, false
	for i := start; i < len(candidate); i++ {
		c := candidate[i]
		if quoted {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				quoted = false
			}
			continue
		}
		switch c {
		case '"':
			quoted = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				raw := json.RawMessage(candidate[start : i+1])
				v, err := parseJSON(raw)
				if err != nil {
					return nil, nil, fmt.Errorf("JSON Parse error: %w", err)
				}
				return raw, v, nil
			}
		}
	}
	return nil, nil, errors.New("response contains an incomplete JSON object")
}

// Decode is what LocalJev makes of a group's answer text: ExtractJSON, then DecodeAnswers. Its error is what the
// model is told in CorrectionMessages.
func Decode(text string, group []Prepared) (Answers, error) {
	_, v, err := extractJSON(text)
	if err != nil {
		return nil, err
	}
	return decodeAnswers(v, group)
}

// DecodeAnswers is LocalJev's decodeAnswers: the model's JSON object checked against the group's schema, with
// LocalJev's words for what is wrong, and made into answers. A choice's or score's probabilities are divided by
// their sum.
func DecodeAnswers(raw json.RawMessage, group []Prepared) (Answers, error) {
	v, err := parseJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("JSON Parse error: %w", err)
	}
	return decodeAnswers(v, group)
}

func decodeAnswers(raw *value, group []Prepared) (Answers, error) {
	values, ok := raw.get("answers")
	if raw.kind != kindObject || len(raw.keys) != 1 || !ok {
		return nil, errors.New("root object must contain only 'answers'")
	}
	if values.kind != kindObject || len(values.keys) != len(group) {
		return nil, errors.New("answers must contain every requested internal question id and no others")
	}
	for _, q := range group {
		if _, ok := values.get(q.ID); !ok {
			return nil, errors.New("answers must contain every requested internal question id and no others")
		}
	}
	answers := make(Answers, 0, len(group))
	for _, q := range group {
		item, _ := values.get(q.ID)
		if q.Kind == KindNoul {
			p, err := numberProbability(item, q.ID)
			if err != nil {
				return nil, err
			}
			a := Answer{Type: KindNoul, Noul: p}
			answers = append(answers, NamedAnswer{Name: q.Name, Answer: a})
			continue
		}
		p, err := normalizeDistribution(item, len(q.choices), q.ID)
		if err != nil {
			return nil, err
		}
		a := Answer{Type: q.Kind, Confidence: Confidence(p)}
		for i, c := range q.choices {
			a.Probabilities = append(a.Probabilities, Probability{Label: c.label, Probability: p[i]})
		}
		if q.Kind == KindChoice {
			best := 0
			for i := 1; i < len(p); i++ {
				if p[i] > p[best] {
					best = i
				}
			}
			a.Choice = q.choices[best].label
		} else {
			for i, x := range p {
				a.Score += float64(i) * x
			}
			for i, level := range q.legend {
				a.Legend = append(a.Legend, Level{Key: strconv.Itoa(i), Value: json.RawMessage(stringify(level, false))})
			}
		}
		answers = append(answers, NamedAnswer{Name: q.Name, Answer: a})
	}
	return answers, nil
}

func numberProbability(v *value, path string) (float64, error) {
	if v == nil || v.kind != kindNumber || math.IsInf(v.num, 0) || math.IsNaN(v.num) {
		return 0, fmt.Errorf("%s must be a number", path)
	}
	if v.num < 0 || v.num > 1 {
		return 0, fmt.Errorf("%s must be between 0 and 1", path)
	}
	return v.num, nil
}

func normalizeDistribution(v *value, size int, path string) ([]float64, error) {
	if v == nil || v.kind != kindArray || len(v.items) != size {
		return nil, fmt.Errorf("%s must be an array of exactly %d probabilities", path, size)
	}
	p := make([]float64, size)
	total := 0.0
	for i, item := range v.items {
		x, err := numberProbability(item, fmt.Sprintf("%s[%d]", path, i))
		if err != nil {
			return nil, err
		}
		p[i] = x
	}
	for _, x := range p {
		total += x
	}
	if total <= 0 {
		return nil, fmt.Errorf("%s probabilities must have a positive sum", path)
	}
	for i := range p {
		p[i] /= total
	}
	return p, nil
}
