package otel_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/callback/otel"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/logseal"
)

var start = time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)

func payload() *callback.StandardLoggingPayload {
	return &callback.StandardLoggingPayload{
		ID:                "call-1",
		LiteLLMCallID:     "call-1",
		CallType:          "responses",
		Stream:            true,
		CustomLLMProvider: "openai",
		Model:             "gpt-4o-2024",
		ModelGroup:        "gpt-4o",
		APIBase:           "https://api.openai.com:8443/v1",
		StartTime:         float64(start.Unix()),
		EndTime:           float64(start.Add(2 * time.Second).Unix()),
		PromptTokens:      10,
		CompletionTokens:  5,
		TotalTokens:       15,
		Metadata:          callback.Metadata{KeyHash: "h", AppliedGuardrails: []string{"g"}},
		ModelParameters:   map[string]any{"max_tokens": json.Number("100"), "temperature": 0.5, "user": "u1", "instructions": "be brief"},
		Messages:          []any{map[string]any{"role": "user", "content": "hi"}},
		Response: map[string]any{"id": "resp_1", "model": "gpt-4o-2024-08-06", "output": []any{
			map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "hello"}}},
		}},
	}
}

func attrs(kv []attribute.KeyValue) map[string]attribute.Value {
	m := map[string]attribute.Value{}
	for _, a := range kv {
		m[string(a.Key)] = a.Value
	}
	return m
}

func TestSuccessSpan(t *testing.T) {
	t.Parallel()
	exp := tracetest.NewInMemoryExporter()
	l, err := otel.NewWithExporter(nil, exp, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: payload()}); err != nil {
		t.Fatal(err)
	}
	spans := exp.GetSpans() // the in-memory exporter forgets its spans on Close
	if err := l.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(spans) != 1 {
		t.Fatalf("spans: %d", len(spans))
	}
	s := spans[0]
	if s.Name != "litellm_request" || !s.StartTime.Equal(start) || !s.EndTime.Equal(start.Add(2*time.Second)) || s.Status.Code != codes.Ok {
		t.Errorf("span: %s %s %s %v", s.Name, s.StartTime, s.EndTime, s.Status)
	}
	a := attrs(s.Attributes)
	for k, want := range map[string]string{
		"gen_ai.system":               "openai",
		"gen_ai.request.model":        "gpt-4o-2024",
		"gen_ai.response.model":       "gpt-4o-2024-08-06",
		"gen_ai.response.id":          "resp_1",
		"gen_ai.operation.name":       "responses",
		"llm.request.type":            "responses",
		"llm.is_streaming":            "True",
		"llm.user":                    "u1",
		"litellm.call_id":             "call-1",
		"server.address":              "api.openai.com",
		"metadata.user_api_key_hash":  "h",
		"metadata.applied_guardrails": `["g"]`,
		"gen_ai.system_instructions":  "be brief",
		"gen_ai.input.messages":       `[{"parts":[{"content":"hi","type":"text"}],"role":"user"}]`,
		"gen_ai.output.messages":      `[{"parts":[{"content":"hello","type":"text"}],"role":"assistant"}]`,
	} {
		if got := a[k].AsString(); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	for k, want := range map[string]int64{
		"server.port": 8443, "gen_ai.usage.input_tokens": 10, "gen_ai.usage.output_tokens": 5,
		"gen_ai.usage.total_tokens": 15, "gen_ai.request.max_tokens": 100,
	} {
		if got := a[k].AsInt64(); got != want {
			t.Errorf("%s = %d, want %d", k, got, want)
		}
	}
	if a["gen_ai.request.temperature"].AsFloat64() != 0.5 {
		t.Errorf("temperature: %v", a["gen_ai.request.temperature"])
	}
	if _, ok := a["hidden_params"]; !ok {
		t.Error("hidden_params missing")
	}
}

func TestMessageLoggingOff(t *testing.T) {
	t.Parallel()
	exp := tracetest.NewInMemoryExporter()
	l, err := otel.NewWithExporter(callback.Settings{"message_logging": false}, exp, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	_ = l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: payload()})
	a := attrs(exp.GetSpans()[0].Attributes)
	_ = l.Close(t.Context())
	for _, k := range []string{"gen_ai.input.messages", "gen_ai.output.messages", "gen_ai.system_instructions"} {
		if _, ok := a[k]; ok {
			t.Errorf("%s logged with message_logging off", k)
		}
	}
	if _, ok := a["gen_ai.usage.total_tokens"]; !ok {
		t.Error("metadata attributes dropped too")
	}
}

func TestFailureSpan(t *testing.T) {
	t.Parallel()
	exp := tracetest.NewInMemoryExporter()
	l, err := otel.NewWithExporter(nil, exp, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	p := payload()
	p.Status = callback.StatusFailure
	p.Response = nil
	p.ErrorInformation = &callback.ErrorInformation{ErrorCode: "429", ErrorClass: "RateLimitError", ErrorMessage: "slow down", LLMProvider: new("openai")}
	_ = l.LogFailureEvent(t.Context(), &callback.LogEvent{Payload: p})
	s := exp.GetSpans()[0]
	_ = l.Close(t.Context())
	if s.Status.Code != codes.Error || s.Status.Description != "slow down" {
		t.Errorf("status: %v", s.Status)
	}
	a := attrs(s.Attributes)
	if a["error.code"].AsString() != "429" || a["http.response.status_code"].AsInt64() != 429 ||
		a["error.type"].AsString() != "RateLimitError" || a["error.llm_provider"].AsString() != "openai" {
		t.Errorf("error attributes: %v", a)
	}
}

func TestEndpoint(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"http://collector:4318":           "http://collector:4318/v1/traces",
		"http://collector:4318/":          "http://collector:4318/v1/traces",
		"http://collector:4318/v1":        "http://collector:4318/v1/traces",
		"http://collector:4318/v1/logs":   "http://collector:4318/v1/traces",
		"http://collector:4318/v1/traces": "http://collector:4318/v1/traces",
		"https://x/v2/trace/otlp":         "https://x/v2/trace/otlp",
	} {
		if got := otel.TracesEndpoint(in); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	if got := otel.Headers("a=1,b=x=y"); got["a"] != "1" || got["b"] != "x=y" {
		t.Errorf("headers: %v", got)
	}
}

func TestNewFromEnv(t *testing.T) {
	for _, e := range []string{"console", "otlp_http", "otlp_grpc", "unknown"} {
		t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "")
		t.Setenv("OTEL_EXPORTER", e)
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
		t.Setenv("OTEL_ENDPOINT", "http://localhost:4318")
		l, err := otel.New(otel.Console{Seal: logseal.New("k").Seal})(nil, slog.Default())
		if err != nil {
			t.Fatalf("%s: %v", e, err)
		}
		_ = l.Close(t.Context())
	}
}

// The Messages API's system prompt is the span's system instructions, as LiteLLM reads it from the
// request's `system`.
func TestAnthropicSystemInstructions(t *testing.T) {
	t.Parallel()
	exp := tracetest.NewInMemoryExporter()
	l, err := otel.NewWithExporter(nil, exp, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	p := payload()
	p.CallType = "anthropic_messages"
	p.ModelParameters = map[string]any{"max_tokens": json.Number("100")}
	blocks := []any{map[string]any{"type": "text", "text": "be brief"}}
	req := &hook.Request{Body: map[string]any{"system": blocks}}
	if err := l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: p, Request: req}); err != nil {
		t.Fatal(err)
	}
	a := attrs(exp.GetSpans()[0].Attributes)
	_ = l.Close(t.Context())
	if got := a["gen_ai.system_instructions"].AsString(); got != `[{"parts":[{"content":"be brief","type":"text"}],"role":"system"}]` {
		t.Errorf("gen_ai.system_instructions = %q", got)
	}
}

// A traceparent header makes the span a child of the caller's trace.
func TestTraceparentParentsTheSpan(t *testing.T) {
	t.Parallel()
	exp := tracetest.NewInMemoryExporter()
	l, err := otel.NewWithExporter(nil, exp, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	h.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	if err := l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: payload(), Request: &hook.Request{Headers: h}}); err != nil {
		t.Fatal(err)
	}
	s := exp.GetSpans()[0]
	if got := s.SpanContext.TraceID().String(); got != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("trace id %s", got)
	}
	if got := s.Parent.SpanID().String(); got != "00f067aa0ba902b7" {
		t.Errorf("parent span id %s", got)
	}
}

// Each guardrail run is a `guardrail` span under the call's span.
func TestGuardrailSpan(t *testing.T) {
	t.Parallel()
	exp := tracetest.NewInMemoryExporter()
	l, err := otel.NewWithExporter(nil, exp, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	p := payload()
	gStart := float64(start.Unix())
	p.GuardrailInfo = []hook.GuardrailInformation{{
		GuardrailName: "pii", GuardrailMode: "pre_call", GuardrailStatus: hook.GuardrailIntervened,
		GuardrailResponse: map[string]any{"action": "GUARDRAIL_INTERVENED"},
		StartTime:         gStart, EndTime: gStart + 1, MaskedEntityCount: map[string]int{"EMAIL": 2},
	}}
	if err := l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: p}); err != nil {
		t.Fatal(err)
	}
	spans := exp.GetSpans()
	if len(spans) != 2 {
		t.Fatalf("%d spans, want 2", len(spans))
	}
	var call, g tracetest.SpanStub
	for _, s := range spans {
		switch s.Name {
		case otel.SpanName:
			call = s
		case "guardrail":
			g = s
		}
	}
	if g.Parent.SpanID() != call.SpanContext.SpanID() {
		t.Error("the guardrail span is not under the call's span")
	}
	if !g.StartTime.Equal(start) || !g.EndTime.Equal(start.Add(time.Second)) {
		t.Errorf("guardrail span %v-%v", g.StartTime, g.EndTime)
	}
	a := attrs(g.Attributes)
	for k, want := range map[string]string{
		"openinference.span.kind": "GUARDRAIL",
		"guardrail_name":          "pii",
		"guardrail_mode":          "pre_call",
		"guardrail_status":        "guardrail_intervened",
		"guardrail_response":      `{"action":"GUARDRAIL_INTERVENED"}`,
		"masked_entity_count":     `{"EMAIL":2}`,
	} {
		if got := a[k].AsString(); got != want {
			t.Errorf("%s: %q, want %q", k, got, want)
		}
	}
}

// The finish reason, the requested tools and the tool calls of the response are on the span.
func TestFinishReasonsAndTools(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		callType string
		tools    []any
		response map[string]any
		finish   string
		args     string
	}{
		"responses": {
			callType: "responses",
			tools:    []any{map[string]any{"type": "function", "name": "get_weather", "description": "weather", "parameters": map[string]any{"type": "object"}}},
			response: map[string]any{"id": "resp_1", "status": "completed", "output": []any{
				map[string]any{"type": "function_call", "name": "get_weather", "arguments": `{"city":"Tokyo"}`},
			}},
			finish: `["completed"]`,
			args:   `{"city":"Tokyo"}`,
		},
		"messages": {
			callType: "anthropic_messages",
			tools:    []any{map[string]any{"name": "get_weather", "description": "weather", "input_schema": map[string]any{"type": "object"}}},
			response: map[string]any{"id": "msg_1", "role": "assistant", "stop_reason": "tool_use", "content": []any{
				map[string]any{"type": "tool_use", "id": "tu_1", "name": "get_weather", "input": map[string]any{"city": "Tokyo"}},
			}},
			finish: `["tool_use"]`,
			args:   `{"city":"Tokyo"}`,
		},
		"chat tools": {
			callType: "responses",
			tools:    []any{map[string]any{"type": "function", "function": map[string]any{"name": "get_weather", "description": "weather", "parameters": map[string]any{"type": "object"}}}},
			response: map[string]any{"id": "resp_1", "status": "completed", "output": []any{
				map[string]any{"type": "function_call", "name": "get_weather", "arguments": `{"city":"Tokyo"}`},
			}},
			finish: `["completed"]`,
			args:   `{"city":"Tokyo"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			exp := tracetest.NewInMemoryExporter()
			l, err := otel.NewWithExporter(nil, exp, slog.Default())
			if err != nil {
				t.Fatal(err)
			}
			p := payload()
			p.CallType = c.callType
			p.ModelParameters = map[string]any{"tools": c.tools}
			p.Response = c.response
			if err := l.LogSuccessEvent(t.Context(), &callback.LogEvent{Payload: p}); err != nil {
				t.Fatal(err)
			}
			a := attrs(exp.GetSpans()[0].Attributes)
			for k, want := range map[string]string{
				"gen_ai.response.finish_reasons":              c.finish,
				"gen_ai.completion.0.function_call.name":      "get_weather",
				"gen_ai.completion.0.function_call.arguments": c.args,
				"llm.request.functions.0.name":                "get_weather",
				"llm.request.functions.0.description":         "weather",
				"llm.request.functions.0.parameters":          `{"type":"object"}`,
			} {
				if got := a[k].AsString(); got != want {
					t.Errorf("%s: %q, want %q", k, got, want)
				}
			}
		})
	}
}
