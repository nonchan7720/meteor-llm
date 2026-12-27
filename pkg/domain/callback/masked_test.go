package callback_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// What a guardrail masked is in nothing that the callbacks get of a call: not in what the client says of itself
// either, nor in a tool's arguments, whatever their fields are named.
func TestMaskedCallIsLoggedWithout(t *testing.T) {
	t.Parallel()
	var body map[string]any
	dec := json.NewDecoder(strings.NewReader(`{"model":"gpt-4o","user":"JOHN SMITH","session_id":"john_smith","safety_identifier":"John Smith",
		"metadata":{"user_id":"John.Smith@example.com","John Smith":"id","tags":["John\nSmith"]},"tools":[{"type":"function","function":{"name":"f","description":"of John Smith"}}],
		"messages":[{"role":"user","content":"to {NAME}"},{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{\"action\":\"John\\u0020Smith\"}"}}]}]}`))
	dec.UseNumber()
	if err := dec.Decode(&body); err != nil {
		t.Fatal(err)
	}
	req := &hook.Request{
		CallType: hook.CallTypeCompletion, Model: "gpt-4o", CallID: "call", TraceID: "trace of John Smith", Body: body, Host: "john-smith.example.com",
		Metadata: map[string]any{"tags": []any{"John Smith"}, "guardrails": []any{"g"}}, Auth: hook.UserAPIKeyAuth{EndUserID: "John Smith"},
		Headers:           http.Header{"User-Agent": {"cli of John Smith"}, "X-John-Smith": {"1"}, "X-Name": {"John  Smith"}, "X-Litellm-Tags": {"John Smith,b"}},
		AppliedGuardrails: []string{"g"}, Masked: []string{"John Smith"}, AnswerMasked: true,
		RoutingDecision: map[string]any{"routed_model": "gpt-4o", "reason": "asks for John Smith"},
	}
	answer := map[string]any{"id": "x", "choices": []any{map[string]any{
		"finish_reason": "stop", "logprobs": map[string]any{"content": []any{map[string]any{"token": "John"}, map[string]any{"token": " Smith"}}},
		"message": map[string]any{"role": "assistant", "content": "{NAME}", "tool_calls": []any{map[string]any{"function": map[string]any{"arguments": `{"John Smith":1}`}}}},
	}}}
	ev := &callback.LogEvent{Request: req, Response: answer, Payload: callback.NewPayload(callback.PayloadInput{Request: req})}
	ev.Payload.Response = answer

	var got atomic.Pointer[callback.LogEvent]
	m := callback.NewManager(slog.New(slog.DiscardHandler))
	m.Add(eventFunc(func(e *callback.LogEvent) { got.Store(e) }), callback.EventSuccess)
	m.LogSuccess(t.Context(), ev)
	if err := m.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	logged := got.Load()
	all, err := json.Marshal([]any{logged.Payload, logged.Response, logged.Request.Body, logged.Request.Metadata, logged.Request.Headers,
		logged.Request.Host, logged.Request.TraceID, logged.Request.Auth.EndUserID, logged.Request.RoutingDecision})
	if err != nil {
		t.Fatal(err)
	}
	if lower := strings.ToLower(string(all)); strings.Contains(lower, "smith") || strings.Contains(lower, `"token"`) {
		t.Errorf("logged %s", all)
	}
	for _, kept := range []string{`"end_user":"[REDACTED]"`, `"user_agent":"cli of [REDACTED]"`, `"model":"gpt-4o"`, `"role":"assistant"`, `"finish_reason":"stop"`, `"applied_guardrails":["g"]`} {
		if !strings.Contains(string(all), kept) {
			t.Errorf("no %s in %s", kept, all)
		}
	}
	if b, _ := json.Marshal([]any{req.Body, req.Headers, answer}); !strings.Contains(string(b), "JOHN SMITH") || !strings.Contains(string(b), "X-John-Smith") || !strings.Contains(string(b), `"token"`) {
		t.Error("the call itself changed")
	}
}

type eventFunc func(*callback.LogEvent)

func (f eventFunc) LogSuccessEvent(_ context.Context, ev *callback.LogEvent) error { f(ev); return nil }
