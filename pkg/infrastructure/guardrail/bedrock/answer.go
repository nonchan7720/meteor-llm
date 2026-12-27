package bedrock

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

type rawAnswerKey struct{}

// rawAnswer is an HTTP answer of Bedrock as it came: the logs and the errors show it, with what the
// SDK's types leave out.
type rawAnswer struct {
	status int
	body   []byte
}

// keepAnswer stores the answer to a call in the *rawAnswer of its context.
var keepAnswer = middleware.DeserializeMiddlewareFunc("KeepGuardrailAnswer",
	func(ctx context.Context, in middleware.DeserializeInput, next middleware.DeserializeHandler) (middleware.DeserializeOutput, middleware.Metadata, error) {
		out, md, err := next.HandleDeserialize(ctx, in)
		resp, ok := out.RawResponse.(*smithyhttp.Response)
		raw, _ := ctx.Value(rawAnswerKey{}).(*rawAnswer)
		if !ok || raw == nil || resp.Body == nil {
			return out, md, err
		}
		body, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if readErr != nil {
			return out, md, readErr
		}
		raw.status, raw.body = resp.StatusCode, body
		resp.Body = io.NopCloser(bytes.NewReader(body))
		return out, md, err
	})

// message is the message of an error answer: its message, its error or that error's message, or its
// text (BedrockGuardrail._parse_bedrock_guardrail_error_response).
func (r rawAnswer) message() string {
	const unknown = "Bedrock guardrail request failed"
	var body any
	if json.Unmarshal(r.body, &body) != nil {
		if text := strings.TrimSpace(string(r.body)); text != "" {
			return text
		}
		return unknown
	}
	fields, _ := body.(map[string]any)
	if s, ok := fields["message"].(string); ok {
		return s
	}
	switch e := fields["error"].(type) {
	case string:
		return e
	case map[string]any:
		if s, ok := e["message"].(string); ok {
			return s
		}
	}
	return unknown
}

// tooLargeMessages are what an AWS error says of an input over the size one call takes.
var tooLargeMessages = []string{"text unit", "maximum input size", "content size", "too long", "too large", "exceeds the maximum"}

// tooLarge reports whether message is AWS's for an input over the size one call takes, which it
// answers as throttling though no retry can succeed.
func tooLarge(message string) bool {
	message = strings.ToLower(message)
	return slices.ContainsFunc(tooLargeMessages, func(s string) bool { return strings.Contains(message, s) })
}

// answer is an ApplyGuardrail response, in Bedrock's JSON shape.
type answer map[string]any

func (a answer) intervened() bool { return a["action"] == "GUARDRAIL_INTERVENED" }

// blocks reports whether Bedrock intervened with a BLOCKED action; ANONYMIZED alone masks
// (BedrockGuardrail._should_raise_guardrail_blocked_exception).
func (a answer) blocks() bool { return a.intervened() && len(a.blockedAssessments()) > 0 }

// failure is why a 200 answer is no verdict: the AWS exception it carries, or that it names no action; "" when
// it is one.
func (a answer) failure() string {
	output, _ := a["Output"].(map[string]any)
	for _, m := range []map[string]any{output, a} {
		if kind, _ := m["__type"].(string); strings.Contains(kind, "Exception") {
			return kind
		}
	}
	if action, _ := a["action"].(string); action == "" {
		return "the answer has no verdict"
	}
	return ""
}

// outputs are the outputs under either of their names.
func (a answer) outputs() []any {
	if out, _ := a["outputs"].([]any); len(out) > 0 {
		return out
	}
	out, _ := a["output"].([]any)
	return out
}

// texts are the non-empty texts of the outputs (BedrockGuardrail._extract_masked_texts_from_response).
func (a answer) texts() []string {
	var texts []string
	for o := range objects(a.outputs()) {
		if s, _ := o["text"].(string); s != "" {
			texts = append(texts, s)
		}
	}
	return texts
}

// allTexts are the texts of the outputs, with the empty ones.
func (a answer) allTexts() []string {
	var texts []string
	for o := range objects(a.outputs()) {
		s, _ := o["text"].(string)
		texts = append(texts, s)
	}
	return texts
}

// keeps is whether what Bedrock made of the texts of calls can be written back to them.
func (a answer) keeps(calls []callText) bool {
	if !a.intervened() {
		return true
	}
	made := a.allTexts()
	if len(made) != len(calls) {
		return false
	}
	for i, t := range calls {
		if !t.keeps(made[i]) {
			return false
		}
	}
	return true
}

// withoutTexts is the answer as the logs get it when it refuses a call: its outputs are the call but for what was
// masked, so each is replaced.
func (a answer) withoutTexts() map[string]any {
	out := maps.Clone(a)
	var hidden []any
	for o := range objects(a.outputs()) {
		if text, _ := o["text"].(string); text != "" {
			o = maps.Clone(o)
			o["text"] = refusedCall
		}
		hidden = append(hidden, o)
	}
	out["output"], out["outputs"] = hidden, hidden
	return out
}

// guardedImages is how many images Bedrock says it checked.
func (a answer) guardedImages() int {
	coverage, _ := a["guardrailCoverage"].(map[string]any)
	images, _ := coverage["images"].(map[string]any)
	n, _ := images["guarded"].(float64)
	return int(n)
}

// policies are the policies of an assessment, with their lists of findings and the fields of a
// finding an error names.
var policies = []struct {
	name  string
	lists []findingList
}{
	{"topicPolicy", []findingList{{"topics", []string{"name", "type", "action"}}}},
	{"contentPolicy", []findingList{{"filters", []string{"type", "confidence", "filterStrength", "action"}}}},
	{"wordPolicy", []findingList{
		{"customWords", []string{"match", "action"}},
		{"managedWordLists", []string{"type", "match", "action"}},
	}},
	{"sensitiveInformationPolicy", []findingList{
		{"piiEntities", []string{"type", "match", "action"}},
		{"regexes", []string{"name", "regex", "match", "action"}},
	}},
	{"contextualGroundingPolicy", []findingList{{"filters", []string{"type", "threshold", "score", "action"}}}},
}

type findingList struct {
	name   string
	fields []string
}

// blockedAssessments lists the policies that BLOCKED, with what fired
// (BedrockGuardrail._extract_blocked_assessments).
func (a answer) blockedAssessments() []any {
	var out []any
	for assessment := range objects(a["assessments"]) {
		for _, p := range policies {
			policy, _ := assessment[p.name].(map[string]any)
			var matches []any
			for _, list := range p.lists {
				for finding := range objects(policy[list.name]) {
					if finding["action"] != "BLOCKED" {
						continue
					}
					match := map[string]any{"category": list.name}
					for _, f := range list.fields {
						match[f] = finding[f]
					}
					matches = append(matches, match)
				}
			}
			if len(matches) > 0 {
				out = append(out, map[string]any{"policy": p.name, "matches": matches})
			}
		}
	}
	return out
}

// detail is what the logs say of the answer beside it. The categories are the labels of what
// blocked, never what the user wrote.
func (a answer) detail() hook.GuardrailDetail {
	var d hook.GuardrailDetail
	for block := range objects(a.blockedAssessments()) {
		for match := range objects(block["matches"]) {
			label, _ := match["name"].(string)
			if label == "" {
				label, _ = match["type"].(string)
			}
			if label != "" {
				d.ViolationCategories = append(d.ViolationCategories, label)
			}
		}
	}
	d.GuardrailAction, _ = a["action"].(string)
	usage, _ := a["usage"].(map[string]any)
	for _, unit := range slices.Sorted(maps.Keys(usage)) {
		if n, ok := usage[unit].(float64); ok && n == float64(int64(n)) {
			if d.GuardrailUsage == nil {
				d.GuardrailUsage = map[string]int64{}
			}
			d.GuardrailUsage[unit] = int64(n)
		}
	}
	return d
}

// objects are the objects of the list v.
func objects(v any) func(func(map[string]any) bool) {
	return func(yield func(map[string]any) bool) {
		list, _ := v.([]any)
		for _, e := range list {
			if m, ok := e.(map[string]any); ok && !yield(m) {
				return
			}
		}
	}
}
