package localjev

import (
	"encoding/json"
	"fmt"
	"strconv"
)

// The kinds of question LocalJev answers.
const (
	KindNoul   = "noul"
	KindChoice = "choice"
	KindScore  = "score"
)

// Question is one question of a System One request, as LocalJev reads it: the client's name for it (never put in
// the prompt), its type and its instructions and criteria as the client wrote them. Any other field of the question
// is not read.
type Question struct {
	Name string
	// Type is KindNoul, KindChoice or KindScore.
	Type string
	// Instructions is any JSON value; empty or null is none.
	Instructions json.RawMessage
	// Criteria is, for a noul, {"true": …, "false": …} or null (either may be left out); for a choice, an object of
	// label to description (null is none), whose JSON order is the order of the outcomes; for a score, the array of
	// the levels, lowest first.
	Criteria json.RawMessage
}

// Prepared is a question with the internal id LocalJev asks the model about (q1, q2, … in question order) and its
// outcomes (prepareQuestions).
type Prepared struct {
	Name string
	ID   string
	Kind string

	instructions *value
	choices      []choice
	legend       []*value // a score's criteria
}

type choice struct {
	label     string
	criterion *value // nil: none (undefined)
}

// Labels are the outcomes of the question, in the order of the probabilities the model returns: yes and no for a
// noul, the labels of a choice, "0", "1", … for a score.
func (p Prepared) Labels() []string {
	out := make([]string, len(p.choices))
	for i, c := range p.choices {
		out[i] = c.label
	}
	return out
}

// Outcomes is what the question counts for in a call's outcomes: 1 for a noul (the model returns one number), else
// the number of its outcomes.
func (p Prepared) Outcomes() int {
	if p.Kind == KindNoul {
		return 1
	}
	return len(p.choices)
}

// Prepare is LocalJev's prepareQuestions: the questions, in order, with the internal ids q1, q2, … and their
// outcomes. It fails on JSON it cannot read, on an unknown type, on criteria of the wrong shape and on a choice or
// score with no outcome; the request's own validation (LiteLLM's) is the caller's. A choice or score with a single
// outcome is answered (LocalJev's validation asks for 2 or more).
func Prepare(questions []Question) ([]Prepared, error) {
	out := make([]Prepared, 0, len(questions))
	for i, q := range questions {
		p, err := prepare(q, "q"+strconv.Itoa(i+1))
		if err != nil {
			return nil, fmt.Errorf("question %q: %w", q.Name, err)
		}
		out = append(out, p)
	}
	return out, nil
}

func prepare(q Question, id string) (Prepared, error) {
	p := Prepared{Name: q.Name, ID: id, Kind: q.Type}
	var err error
	if p.instructions, err = parseOptional(q.Instructions); err != nil {
		return p, fmt.Errorf("instructions: %w", err)
	}
	criteria, err := parseOptional(q.Criteria)
	if err != nil {
		return p, fmt.Errorf("criteria: %w", err)
	}
	switch q.Type {
	case KindNoul:
		if !criteria.isNullish() && criteria.kind != kindObject {
			return p, fmt.Errorf("noul criteria must be an object or null")
		}
		yes, _ := criteria.get("true")
		no, _ := criteria.get("false")
		p.choices = []choice{{"yes", undefinedIfNull(yes)}, {"no", undefinedIfNull(no)}}
	case KindChoice:
		if criteria.isNullish() || criteria.kind != kindObject {
			return p, fmt.Errorf("choice criteria must be an object")
		}
		for i, label := range criteria.keys {
			p.choices = append(p.choices, choice{label, undefinedIfNull(criteria.vals[i])})
		}
	case KindScore:
		if criteria.isNullish() || criteria.kind != kindArray {
			return p, fmt.Errorf("score criteria must be an array")
		}
		for i, level := range criteria.items {
			p.choices = append(p.choices, choice{strconv.Itoa(i), level})
		}
		p.legend = criteria.items
	default:
		return p, fmt.Errorf("unsupported question type %q", q.Type)
	}
	if len(p.choices) == 0 {
		return p, fmt.Errorf("a %s needs at least one outcome", q.Type)
	}
	return p, nil
}

// undefinedIfNull is criterion ?? undefined.
func undefinedIfNull(v *value) *value {
	if v.isNullish() {
		return nil
	}
	return v
}

// Groups is LocalJev's Engine.groups: the questions in order, cut into the groups sent in one call each. A group is
// closed before a question when it already has questionsPerCall questions, or the question's outcomes would take
// its outcomes over outcomesPerCall; a question that alone is over the limit is a group of its own.
func Groups(questions []Prepared, questionsPerCall, outcomesPerCall int) [][]Prepared {
	var groups [][]Prepared
	var current []Prepared
	outcomes := 0
	for _, q := range questions {
		n := q.Outcomes()
		if len(current) > 0 && (len(current) >= questionsPerCall || outcomes+n > outcomesPerCall) {
			groups = append(groups, current)
			current, outcomes = nil, 0
		}
		current = append(current, q)
		outcomes += n
	}
	if len(current) > 0 {
		groups = append(groups, current)
	}
	return groups
}
