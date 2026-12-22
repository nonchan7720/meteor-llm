package proxy_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
)

// The log of a fallback has the model parameters the hop sets over the request's, and nothing else it
// sets: a hop may carry credentials, which LiteLLM logs none of either.
func TestFallbackParamsLoggedWithoutCredentials(t *testing.T) {
	t.Parallel()
	for ct, limit := range map[hook.CallType]string{hook.CallTypeCompletion: "max_tokens", hook.CallTypeResponses: "max_output_tokens"} {
		t.Run(string(ct), func(t *testing.T) {
			t.Parallel()
			answer := chatAnswer
			input := `"messages":[{"role":"user","content":"hi"}]`
			if ct == hook.CallTypeResponses {
				input = `"input":"hi"`
				answer = `{"id":"r1","object":"response","status":"completed","model":"gpt-med","output":[]}`
			}
			up := &byModel{answers: map[string]modelAnswer{
				"gpt-big": {status: http.StatusInternalServerError, body: `{"error":{"message":"down"}}`},
				"gpt-med": {body: answer},
			}}
			srv := httptest.NewServer(up)
			t.Cleanup(srv.Close)
			settings := router.DefaultSettings()
			settings.NumRetries = 0
			fallbacks, err := router.ParseFallbacks([]any{map[string]any{"big": []any{map[string]any{
				"model": "med", "temperature": json.Number("0.7"), "api_key": "SECRET-1", "aws_secret_access_key": "SECRET-2",
				"client_secret": "SECRET-3", "extra_headers": map[string]any{"Authorization": "SECRET-4"},
				"tools":   []any{map[string]any{"type": "mcp", "headers": map[string]any{"Authorization": "SECRET-5"}}},
				"timeout": json.Number("30"), "unknown": "SECRET-6",
			}}}})
			if err != nil {
				t.Fatal(err)
			}
			settings.Fallbacks = fallbacks
			e := systemOneEnv(t, srv, settings, tierGroups()...)
			if _, err := e.create(t, ct, `{"model":"big",`+input+`,"`+limit+`":20}`); err != nil {
				t.Fatal(err)
			}
			e.flush(t)
			if len(e.rec.successes) != 1 {
				t.Fatalf("%d successes", len(e.rec.successes))
			}
			ev := e.rec.successes[0]
			if v := ev.Payload.ModelParameters["temperature"]; v != json.Number("0.7") {
				t.Errorf("logged temperature %v", v)
			}
			if _, ok := ev.Payload.ModelParameters["timeout"]; ok {
				t.Error("logged the hop's timeout")
			}
			for name, v := range map[string]any{"payload": ev.Payload, "request": ev.Request.Body} {
				if b, err := json.Marshal(v); err != nil || strings.Contains(string(b), "SECRET") {
					t.Errorf("the %s has a credential (%v): %s", name, err, b)
				}
			}
		})
	}
}
