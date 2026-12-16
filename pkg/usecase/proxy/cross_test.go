package proxy_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// The Anthropic Messages API on an OpenAI deployment goes to the Responses API and back.
func TestMessagesOnOpenAIDeployment(t *testing.T) {
	e := newEnv(t)
	e.gw.reply = reply(200, "application/json", `{"id":"resp_up","object":"response","status":"completed","model":"gpt-4o",
		"output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hello","annotations":[]}]}],
		"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`)
	w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"gpt","max_tokens":10,"messages":[{"role":"user","content":"hi"}],"guardrails":["x"]}`)
	if err != nil {
		t.Fatal(err)
	}
	req, body := e.gw.last(t)
	if req.Path != "/responses" || req.Deployment.ID != "gpt-dep" || body["model"] != "gpt-4o" || body["input"] == nil || body["messages"] != nil || body["guardrails"] != nil {
		t.Errorf("upstream %s %v", req.Path, body)
	}
	if req.Header.Get("Anthropic-Beta") != "" {
		t.Errorf("anthropic headers sent to openai: %v", req.Header)
	}
	resp := decode(t, w.Body.Bytes())
	content, _ := resp["content"].([]any)
	if resp["type"] != "message" || len(content) != 1 || content[0].(map[string]any)["text"] != "hello" {
		t.Errorf("response %v", resp)
	}
	e.flush(t)
	if len(e.rec.successes) != 1 || e.rec.successes[0].Payload.PromptTokens != 3 || e.rec.successes[0].Payload.CustomLLMProvider != "openai" {
		t.Errorf("logged %+v", e.rec.successes)
	}
}

// The Responses API on an Anthropic deployment goes to the Messages API and back.
func TestResponsesOnAnthropicDeployment(t *testing.T) {
	e := newEnv(t)
	e.gw.reply = reply(200, "application/json", `{"id":"msg_up","type":"message","role":"assistant","model":"claude-x",
		"content":[{"type":"text","text":"hello"}],"stop_reason":"end_turn","usage":{"input_tokens":4,"output_tokens":1}}`)
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"claude","input":"hi"}`)
	if err != nil {
		t.Fatal(err)
	}
	req, body := e.gw.last(t)
	if req.Path != "/v1/messages" || req.Deployment.ID != "claude-dep" || body["model"] != "claude-x" || body["messages"] == nil || body["input"] != nil {
		t.Errorf("upstream %s %v", req.Path, body)
	}
	resp := decode(t, w.Body.Bytes())
	id, _ := resp["id"].(string)
	d, ok := llm.DecodeResponseID(id)
	if resp["object"] != "response" || !ok || d.ModelID != "claude-dep" {
		t.Errorf("response %v", resp)
	}
	if out, _ := resp["output"].([]any); len(out) == 0 {
		t.Errorf("no output: %v", resp)
	}
}

// A provider's error is reported in the client's format, not passed through.
func TestCrossFormatUpstreamError(t *testing.T) {
	e := newEnv(t)
	e.gw.reply = reply(429, "application/json", `{"error":{"message":"slow down","type":"rate_limit"}}`)
	_, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"gpt","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`)
	svc, ok := errors.AsType[*hook.ServiceError](err)
	if !ok || svc.StatusCode != 429 || svc.Message != "slow down" || svc.Body != nil {
		t.Fatalf("err = %#v", err)
	}
}

func TestCrossFormatRejects(t *testing.T) {
	e := newEnv(t)
	for _, tt := range []struct {
		ct   hook.CallType
		body string
	}{
		// TODO(cross-format-stream): streaming across the APIs
		{hook.CallTypeAnthropicMessages, `{"model":"gpt","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}]}`},
		{hook.CallTypeResponses, `{"model":"claude","stream":true,"input":"hi"}`},
		// the conversation state of a Responses call to Anthropic is not stored
		{hook.CallTypeResponses, `{"model":"claude","input":"hi","previous_response_id":"resp_x"}`},
	} {
		_, err := e.create(t, tt.ct, tt.body)
		if httpErr, ok := errors.AsType[*hook.HTTPError](err); !ok || httpErr.StatusCode != 400 {
			t.Errorf("%s: %v", tt.body, err)
		}
	}
}

// A response made through the bridge is stored nowhere, so calls on it answer 404.
func TestOpsOnTranslatedResponse(t *testing.T) {
	e := newEnv(t)
	id := llm.EncodeResponseID("anthropic", "claude-dep", "msg_up")
	w := httptest.NewRecorder()
	err := e.svc.ResponsesOp(t.Context(), proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: http.MethodGet, ResponseID: id}, w)
	if httpErr, ok := errors.AsType[*hook.HTTPError](err); !ok || httpErr.StatusCode != http.StatusNotFound {
		t.Fatalf("err = %v", err)
	}
}

func TestCountTokensOnOpenAIDeployment(t *testing.T) {
	e := newEnv(t)
	w := httptest.NewRecorder()
	err := e.svc.CountTokens(t.Context(), proxy.CallInput{CallType: hook.CallTypeAnthropicCountTokens, Body: []byte(`{"model":"gpt","messages":[]}`)}, w)
	if httpErr, ok := errors.AsType[*hook.HTTPError](err); !ok || httpErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("err = %v", err)
	}
}
