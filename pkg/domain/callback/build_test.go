package callback_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

func TestNewPayloadSuccess(t *testing.T) {
	start := time.Unix(100, 0)
	req := &hook.Request{
		CallType: hook.CallTypeAnthropicMessages, Route: "/v1/messages", CallID: "call-1", Model: "claude", Stream: true,
		Body:                 map[string]any{"model": "claude", "messages": []any{"hi"}, "max_tokens": json.Number("10"), "stream": true},
		Metadata:             map[string]any{"tags": []any{"a", "b"}},
		Headers:              http.Header{"User-Agent": {"ua"}},
		Auth:                 hook.UserAPIKeyAuth{APIKeyHash: "h"},
		GuardrailInformation: []hook.GuardrailInformation{{GuardrailName: "g", GuardrailStatus: hook.GuardrailSuccess}},
		AppliedGuardrails:    []string{"g"},
	}
	resp := map[string]any{"id": "msg_1", "usage": map[string]any{"input_tokens": json.Number("3"), "output_tokens": float64(4)}}
	p := callback.NewPayload(callback.PayloadInput{
		Request: req, Response: resp, StartTime: start, EndTime: start.Add(2 * time.Second),
		CompletionStartTime: start.Add(time.Second), Provider: "anthropic", APIBase: "https://api.anthropic.com", UpstreamModel: "claude-x",
		RequesterIP: "10.0.0.1",
	})
	if p.ID != "call-1" || p.LiteLLMCallID != "call-1" || p.CallType != "anthropic_messages" || !p.Stream || p.Status != callback.StatusSuccess {
		t.Errorf("ids: %+v", p)
	}
	if p.PromptTokens != 3 || p.CompletionTokens != 4 || p.TotalTokens != 7 {
		t.Errorf("tokens: %d %d %d", p.PromptTokens, p.CompletionTokens, p.TotalTokens)
	}
	if p.StartTime != 100 || p.EndTime != 102 || p.CompletionStartTime != 101 || p.ResponseTime != 2 {
		t.Errorf("times: %v %v %v %v", p.StartTime, p.EndTime, p.CompletionStartTime, p.ResponseTime)
	}
	if p.Model != "claude-x" || p.ModelGroup != "claude" || p.CustomLLMProvider != "anthropic" || p.APIBase != "https://api.anthropic.com" {
		t.Errorf("model: %+v", p)
	}
	if p.Metadata.UserAPIKeyHash != "h" || p.Metadata.UserAgent != "ua" || p.RequesterIPAddress != "10.0.0.1" || p.Metadata.UserAPIKeyRequestRoute != "/v1/messages" {
		t.Errorf("metadata: %+v", p.Metadata)
	}
	if len(p.RequestTags) != 2 || p.StatusFields.GuardrailStatus != hook.GuardrailSuccess || p.HiddenParams.ProviderResponseID != "msg_1" {
		t.Errorf("tags/status: %+v", p)
	}
	if _, ok := p.ModelParameters["max_tokens"]; !ok {
		t.Errorf("model parameters: %v", p.ModelParameters)
	}
	if _, ok := p.ModelParameters["messages"]; ok {
		t.Errorf("messages in model parameters")
	}
	if p.Messages == nil || p.ErrorStr != nil {
		t.Errorf("messages %v error %v", p.Messages, p.ErrorStr)
	}
}

func TestNewPayloadFailure(t *testing.T) {
	req := &hook.Request{CallType: hook.CallTypeResponses, CallID: "c", Body: map[string]any{"input": "x"}}
	p := callback.NewPayload(callback.PayloadInput{
		Request: req, Err: &hook.ServiceError{Service: "openai", StatusCode: 502, Message: "bad gateway"}, Provider: "openai",
	})
	if p.Status != callback.StatusFailure || p.ErrorStr == nil || p.ErrorInformation == nil {
		t.Fatalf("payload: %+v", p)
	}
	if ei := p.ErrorInformation; ei.ErrorCode != "502" || ei.ErrorClass != "ServiceError" || ei.LLMProvider != "openai" || ei.ErrorMessage != "bad gateway" {
		t.Errorf("error information: %+v", ei)
	}
	p = callback.NewPayload(callback.PayloadInput{Request: req, Err: errors.New("x")})
	if p.ErrorInformation.ErrorCode != "500" {
		t.Errorf("error code %q", p.ErrorInformation.ErrorCode)
	}
}
