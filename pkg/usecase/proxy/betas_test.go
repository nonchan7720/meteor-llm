package proxy_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// A Responses call with a JSON schema on an Anthropic model with native structured output is sent
// with the output_format and the beta it needs, among the client's own that Anthropic is known to take (one
// LiteLLM does not know is dropped).
func TestResponsesStructuredOutputBeta(t *testing.T) {
	t.Parallel()
	gw := &gateway{reply: reply(200, "application/json", `{"id":"msg_up","type":"message","role":"assistant",
		"model":"claude-sonnet-4-5-20250929","content":[{"type":"text","text":"{\"a\":\"x\"}"}],"stop_reason":"end_turn",
		"usage":{"input_tokens":4,"output_tokens":1}}`)}
	svc := proxy.New(llm.NewDeployments([]llm.Deployment{
		{ModelName: "sonnet", ID: "sonnet-dep", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-sonnet-4-5-20250929"},
	}), gw, nil, newEnv(t).cbs)
	for _, tt := range []struct {
		name, clientBeta, want string
	}{
		{"alone", "", "structured-outputs-2025-11-13"},
		{"with the client's Anthropic takes", "b1,web-search-2025-03-05,files-api-2025-04-14", "files-api-2025-04-14,structured-outputs-2025-11-13,web-search-2025-03-05"},
		{"once", "structured-outputs-2025-11-13", "structured-outputs-2025-11-13"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			header := http.Header{}
			if tt.clientBeta != "" {
				header.Set("Anthropic-Beta", tt.clientBeta)
			}
			err := svc.Create(context.Background(), proxy.CallInput{
				CallType: hook.CallTypeResponses, Route: "/v1/responses", Header: header,
				Body: []byte(`{"model":"sonnet","input":"hi","text":{"format":{"type":"json_schema","name":"x",
					"schema":{"type":"object","properties":{"a":{"type":"string"}},"required":["a"],"additionalProperties":false}}}}`),
			}, httptest.NewRecorder())
			if err != nil {
				t.Fatal(err)
			}
			req, body := gw.last(t)
			if body["output_format"] == nil {
				t.Fatalf("no output_format: %v", body)
			}
			if got := req.Header.Values("Anthropic-Beta"); len(got) != 1 || got[0] != tt.want {
				t.Errorf("anthropic-beta %q, want %q", got, tt.want)
			}
		})
	}
}
