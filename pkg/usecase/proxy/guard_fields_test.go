package proxy_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// What a guardrail masks in a prediction and in an answer's schema is what the provider is sent and what is logged,
// also where allowed_openai_params lets the field through to an API or a provider that has none.
func TestMaskedFieldsAreSentMasked(t *testing.T) {
	t.Parallel()
	const fields = `,"allowed_openai_params":["prediction","response_format"],"prediction":{"type":"content","content":"secret code"},` +
		`"response_format":{"type":"json_schema","json_schema":{"name":"n","schema":{"type":"object","description":"secret code","properties":{}}}}`
	for ct, ask := range asks {
		for _, model := range []string{"gpt", "claude", "bedrock-nova"} {
			if ct == hook.CallTypeCompletion && model == "claude" {
				continue // not served yet
			}
			t.Run(string(ct)+"/"+model, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t, &guard{base: guardrail.Base{Name: "g", DefaultOn: true, Mode: guardrail.Mode{guardrail.PreCall}}, apply: upper})
				e.gw.reply = translatedReply
				if _, err := e.create(t, ct, `{"model":"`+model+`",`+ask+fields+`}`); err != nil {
					t.Fatal(err)
				}
				e.flush(t)
				_, body := e.gw.last(t)
				sent, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				logged, err := json.Marshal(e.rec.successes[0].Payload)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(sent), "secret code") || strings.Contains(string(logged), "secret code") {
					t.Errorf("sent %s\nlogged %s", sent, logged)
				}
				// a request to the Responses or the Messages API takes neither field
				if takes := model == "bedrock-nova" || ct == hook.CallTypeCompletion || ct == hook.CallTypeResponses && model == "claude"; strings.Contains(string(sent), "SECRET CODE") != takes {
					t.Errorf("sent %s", sent)
				}
			})
		}
	}
}
