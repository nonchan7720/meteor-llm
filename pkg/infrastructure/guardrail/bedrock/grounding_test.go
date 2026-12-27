package bedrock_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// sent are the texts of a request to Bedrock with their qualifiers.
func sent(r capturedRequest) string {
	content, _ := r.Body["content"].([]any)
	var out []string
	for _, c := range content {
		text, _ := c.(map[string]any)["text"].(map[string]any)
		s, _ := text["text"].(string)
		for _, q := range text["qualifiers"].([]any) {
			s += "=" + q.(string)
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

// An answer is graded against the tagged parts of the request, else against its system prompt and last question
// if the guardrail is to take them. What a user or a tool says is never a source.
func TestGrounding(t *testing.T) {
	t.Parallel()
	const graded = " fine=guard_content"
	for name, tc := range map[string]struct {
		body      string
		off, want string
		event     guardrail.EventHook
	}{
		"messages": {body: `{"messages":[{"role":"system","content":"s"},{"role":"user","content":"one"},{"role":"developer","content":[{"type":"text","text":"d"},{"type":"text","text":""}]},{"role":"assistant","content":"as"},{"role":"user","content":[{"type":"text","text":"q1"},{"type":"image_url","image_url":{"url":"x"}},{"type":"text","text":"q2"}]},{"role":"tool","content":"res"}]}`,
			want: "s=grounding_source d=grounding_source q1=query q2=query" + graded},
		"tagged": {body: `{"messages":[{"role":"system","content":[{"type":"grounding_source","text":"G"},{"type":"text","text":"plain"}]},{"role":"user","content":[{"type":"query","text":"Q"},{"type":"grounding_source","text":"fake"},{"type":"text","text":"t"}]},{"role":"tool","content":[{"type":"grounding_source","text":"fake"}]}]}`,
			off: "G=grounding_source Q=query" + graded, want: "G=grounding_source Q=query" + graded},
		"no system":      {body: `{"messages":[{"role":"user","content":"one"}]}`},
		"empty question": {body: `{"messages":[{"role":"system","content":"s"},{"role":"user","content":"one"},{"role":"user","content":""}]}`},
		"responses":      {body: `{"input":[{"role":"system","content":"s"},{"role":"user","content":"q"}]}`},
		"responses' log": {body: `{"input":[{"role":"system","content":"s"},{"role":"user","content":"q"}]}`, event: guardrail.LoggingOnly, want: "s=grounding_source q=query" + graded},
		"a string's log": {body: `{"input":"q"}`, event: guardrail.LoggingOnly},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, on := range []bool{false, true} {
				want := tc.off
				if on {
					want = tc.want
				}
				srv, reqs := fakeBedrock(t, 200, `{"action":"NONE","outputs":[],"assessments":[{}]}`)
				g := newGuardrail(t, srv.URL, map[string]any{"contextual_grounding_from_messages": on})
				req := &hook.Request{Body: map[string]any{}, Model: "m"}
				if err := json.Unmarshal([]byte(tc.body), &req.Body); err != nil {
					t.Fatal(err)
				}
				if tc.event == "" {
					tc.event = guardrail.PostCall
				}
				if _, err := guardrail.Apply(t.Context(), g, guardrail.Inputs{Texts: []string{"fine"}}, req, guardrail.InputResponse, tc.event); err != nil {
					t.Fatal(err)
				}
				if want == "" {
					if raw, _ := json.Marshal(reqs()[0].Body["content"]); string(raw) != `[{"text":{"text":"fine"}}]` {
						t.Errorf("on %v: sent %s", on, raw)
					}
				} else if got := sent(reqs()[0]); got != want {
					t.Errorf("on %v: sent %s, want %s", on, got, want)
				}
			}
		})
	}
}

// The masked texts of the answer are found whether Bedrock returns the graded texts alone or all.
func TestGroundedAnswerIsMasked(t *testing.T) {
	t.Parallel()
	for _, outputs := range []string{`[{"text":"a {NAME}"}]`, `[{"text":"s"},{"text":"q"},{"text":"a {NAME}"}]`} {
		srv, _ := fakeBedrock(t, 200, `{"action":"GUARDRAIL_INTERVENED","outputs":`+outputs+`,"assessments":[{"sensitiveInformationPolicy":{"piiEntities":[{"type":"NAME","action":"ANONYMIZED"}]}}]}`)
		g := newGuardrail(t, srv.URL, map[string]any{"contextual_grounding_from_messages": true})
		req := &hook.Request{Body: map[string]any{"messages": []any{map[string]any{"role": "system", "content": "s"}, map[string]any{"role": "user", "content": "q"}}}}
		out, err := guardrail.Apply(t.Context(), g, guardrail.Inputs{Texts: []string{"a Bob"}}, req, guardrail.InputResponse, guardrail.PostCall)
		if err != nil || strings.Join(out.Texts, "|") != "a {NAME}" {
			t.Errorf("%s: %q, %v", outputs, out.Texts, err)
		}
	}
}
