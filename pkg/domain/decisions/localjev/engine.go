package localjev

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

// Usage is the tokens of the chat calls.
type Usage struct {
	InputTokens  int64
	OutputTokens int64
}

// Add adds o to u.
func (u *Usage) Add(o Usage) {
	u.InputTokens += o.InputTokens
	u.OutputTokens += o.OutputTokens
}

// Completion is what LocalJev reads of a chat completion: the first choice's message content and the usage.
type Completion struct {
	Content string
	Usage   Usage
}

// ProtocolError is LocalJev's BackendProtocolError: the upstream's answer is no OpenAI chat completion. It is not
// asked again.
type ProtocolError struct {
	Reason string
}

func (e *ProtocolError) Error() string {
	return "upstream did not return an OpenAI chat completion: TypeError: " + e.Reason
}

// MalformedOutputError is LocalJev's MalformedModelOutputError: the model's answer was still invalid after the
// last attempt.
type MalformedOutputError struct {
	Attempts int
	// Last is what was wrong with the last answer.
	Last string
}

func (e *MalformedOutputError) Error() string {
	return fmt.Sprintf("model output remained invalid after %d attempt(s): %s", e.Attempts, e.Last)
}

// ReadCompletion is how LocalJev's Engine.oneGroup reads the upstream's JSON body, decoded (map[string]any and
// []any; numbers as json.Number, float64 or Go integers): choices[0].message.content must be a string; the usage is
// prompt_tokens ?? input_tokens and completion_tokens ?? output_tokens, counted when it is a number. Other fields
// (reasoning, tool calls) are not read. A body that is no chat completion fails with a *ProtocolError, and the
// Completion still carries the usage the body reports.
func ReadCompletion(payload any) (Completion, error) {
	body, ok := payload.(map[string]any)
	if !ok {
		return Completion{}, &ProtocolError{Reason: "response is not an object"}
	}
	usage, _ := body["usage"].(map[string]any)
	completion := Completion{Usage: Usage{
		InputTokens:  tokens(nullish(usage, "prompt_tokens", "input_tokens")),
		OutputTokens: tokens(nullish(usage, "completion_tokens", "output_tokens")),
	}}
	choices, _ := body["choices"].([]any)
	if len(choices) == 0 {
		return completion, &ProtocolError{Reason: "choices are missing"}
	}
	first, ok := choices[0].(map[string]any)
	if !ok {
		return completion, &ProtocolError{Reason: "choices are missing"}
	}
	message, _ := first["message"].(map[string]any)
	content, ok := message["content"].(string)
	if !ok {
		return completion, &ProtocolError{Reason: "message content is missing"}
	}
	completion.Content = content
	return completion, nil
}

// nullish is usage[a] ?? usage[b].
func nullish(m map[string]any, a, b string) any {
	if v := m[a]; v != nil {
		return v
	}
	return m[b]
}

// tokens is a token count, 0 when v is no number (a fraction is dropped).
func tokens(v any) int64 {
	var f float64
	switch n := v.(type) {
	case json.Number:
		x, err := strconv.ParseFloat(string(n), 64)
		if err != nil {
			return 0
		}
		f = x
	case float64:
		f = n
	case float32:
		f = float64(n)
	case int:
		return int64(n)
	case int64:
		return n
	case int32:
		return int64(n)
	default:
		return 0
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return int64(f)
}

// Result is a decision: the answers of every group in question order, and the usage of every call.
type Result struct {
	Answers Answers
	Usage   Usage
}

// Merge adds a group's answers and usage, as LocalJev's Engine.decide (Object.assign, and the sums).
func (r *Result) Merge(answers Answers, usage Usage) {
	r.Answers = append(r.Answers, answers...)
	r.Usage.Add(usage)
}

// ChatFunc sends a Chat Completions body and returns the upstream's JSON answer, decoded (as ReadCompletion takes
// it). An error ends the decision as it is: LocalJev asks again only for an invalid answer.
type ChatFunc func(ctx context.Context, body []byte) (any, error)

// Decide is LocalJev's Engine.decide: it prepares the questions, cuts them into groups and asks each group's call in
// turn, asking again with CorrectionMessages while the answer is invalid, up to cfg.MalformedRetries times. seed is
// the request's (RequestSeed); each call is sent CallSeed's when cfg.Seed. It returns a *ProtocolError when an
// answer is no chat completion, a *MalformedOutputError when a group's answer stays invalid, and chat's own errors as
// they are; the usage of the calls made (a failing answer's too, when it reports one) is returned with an error too.
func Decide(ctx context.Context, questions []Question, state json.RawMessage, seed uint32, cfg Config, chat ChatFunc) (Result, error) {
	var result Result
	prepared, err := Prepare(questions)
	if err != nil {
		return result, err
	}
	for g, group := range Groups(prepared, cfg.QuestionsPerCall, cfg.OutcomesPerCall) {
		messages, err := Messages(group, state)
		if err != nil {
			return result, err
		}
		var usage Usage
		var answers Answers
		for attempt := 0; ; attempt++ {
			body, err := ChatRequest(group, messages, cfg, CallSeed(seed, g, attempt))
			if err != nil {
				return result, err
			}
			payload, err := chat(ctx, body)
			if err != nil {
				result.Usage.Add(usage)
				return result, err
			}
			completion, err := ReadCompletion(payload)
			usage.Add(completion.Usage)
			if err != nil {
				result.Usage.Add(usage)
				return result, err
			}
			answers, err = Decode(completion.Content, group)
			if err == nil {
				break
			}
			if attempt >= cfg.MalformedRetries {
				result.Usage.Add(usage)
				return result, &MalformedOutputError{Attempts: max(cfg.MalformedRetries, 0) + 1, Last: err.Error()}
			}
			messages = append(messages, CorrectionMessages(completion.Content, err)...)
		}
		result.Merge(answers, usage)
	}
	return result, nil
}
