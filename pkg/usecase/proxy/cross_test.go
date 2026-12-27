package proxy_test

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/guardrail"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/usecase/proxy"
)

// The Anthropic Messages API on an OpenAI deployment goes to the Responses API and back.
func TestMessagesOnOpenAIDeployment(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = reply(429, "application/json", `{"error":{"message":"slow down","type":"rate_limit"}}`)
	_, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"gpt","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`)
	svc, ok := errors.AsType[*hook.ServiceError](err)
	if !ok || svc.StatusCode != 429 || svc.Message != "slow down" || svc.Body != nil {
		t.Fatalf("err = %#v", err)
	}
}

// A provider's error code reaches the log through the bridge, as LiteLLM logs the code of the
// provider's exception, though the client's error does not carry it.
func TestCrossFormatUpstreamErrorCodeLogged(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = reply(400, "application/json", `{"error":{"message":"bad value","type":"invalid_request_error","code":"invalid_value","param":"input"}}`)
	if _, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"gpt","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`); err == nil {
		t.Fatal("no error")
	}
	e.flush(t)
	if len(e.rec.failures) != 1 {
		t.Fatalf("%d failures logged", len(e.rec.failures))
	}
	if code := e.rec.failures[0].Payload.ErrorInformation.ErrorCode; code != "invalid_value" {
		t.Errorf("logged code %q", code)
	}
}

// The logged code of a provider's error is the provider's own only when LiteLLM's exception is given
// the error's body, else the status; an overloaded Anthropic is logged as the 500 it is raised as.
func TestLoggedErrorCode(t *testing.T) {
	t.Parallel()
	const (
		responses = `{"model":"%s","input":"hi"}`
		chat      = `{"model":"%s","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`
	)
	deps := llm.NewDeployments([]llm.Deployment{
		{ModelName: "gpt", ID: "gpt", Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"},
		{ModelName: "azure", ID: "azure", Provider: llm.ProviderAzure, UpstreamModel: "gpt-dep"},
		{ModelName: "claude", ID: "claude", Provider: llm.ProviderAnthropic, UpstreamModel: "claude-x"},
	})
	coded := `{"error":{"message":"m","type":"invalid_request_error","code":"c"}}`
	flat := `{"message":"m","code":1234}`
	for _, tt := range []struct {
		ct          hook.CallType
		model       string
		status      int
		body        string
		class, code string
	}{
		{hook.CallTypeResponses, "gpt", 400, coded, "BadRequestError", "c"},
		{hook.CallTypeResponses, "gpt", 400, flat, "BadRequestError", "400"},
		{hook.CallTypeResponses, "gpt", 401, coded, "AuthenticationError", "c"},
		{hook.CallTypeResponses, "gpt", 422, coded, "BadRequestError", "c"},
		{hook.CallTypeResponses, "gpt", 429, coded, "BadRequestError", "c"},
		{hook.CallTypeResponses, "gpt", 500, coded, "BadRequestError", "c"},
		{hook.CallTypeResponses, "gpt", 503, `{"error":{"message":"m","code":"c"}}`, "ServiceUnavailableError", "503"},
		{hook.CallTypeResponses, "gpt", 529, `{"error":{"message":"m","code":"c"}}`, "APIError", "529"},
		{hook.CallTypeCompletion, "gpt", 400, flat, "BadRequestError", "1234"},
		{hook.CallTypeCompletion, "gpt", 401, coded, "AuthenticationError", "c"},
		{hook.CallTypeCompletion, "gpt", 401, `{"error":{"message":"m","code":"c"}}`, "AuthenticationError", "401"},
		{hook.CallTypeCompletion, "gpt", 429, coded, "RateLimitError", "429"},
		{hook.CallTypeAnthropicMessages, "gpt", 503, coded, "BadRequestError", "c"},
		{hook.CallTypeResponses, "azure", 400, coded, "BadRequestError", "400"},
		{hook.CallTypeCompletion, "azure", 400, coded, "BadRequestError", "c"},
		{hook.CallTypeCompletion, "azure", 422, coded, "BadRequestError", "422"},
		{hook.CallTypeCompletion, "azure", 500, coded, "APIError", "500"},
		{hook.CallTypeAnthropicMessages, "azure", 400, coded, "BadRequestError", "c"},
		{hook.CallTypeResponses, "claude", 529, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, "InternalServerError", "500"},
		{hook.CallTypeAnthropicMessages, "claude", 529, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, "InternalServerError", "500"},
	} {
		e := newEnvOf(t, deps)
		e.gw.reply = reply(tt.status, "application/json", tt.body)
		body := chat
		if tt.ct == hook.CallTypeResponses {
			body = responses
		}
		if _, err := e.create(t, tt.ct, fmt.Sprintf(body, tt.model)); err == nil {
			t.Fatal("no error")
		}
		e.flush(t)
		if len(e.rec.failures) == 0 {
			t.Fatalf("%s %s %d: nothing logged", tt.ct, tt.model, tt.status)
		}
		if got := e.rec.failures[0].Payload.ErrorInformation; got.ErrorClass != tt.class || got.ErrorCode != tt.code {
			t.Errorf("%s %s %d %s: logged %s %s, want %s %s", tt.ct, tt.model, tt.status, tt.body, got.ErrorClass, got.ErrorCode, tt.class, tt.code)
		}
	}
}

func TestCrossFormatRejects(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, tt := range []struct {
		ct   hook.CallType
		body string
	}{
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
	t.Parallel()
	e := newEnv(t)
	id := llm.EncodeResponseID("anthropic", "claude-dep", "msg_up")
	w := httptest.NewRecorder()
	err := e.svc.ResponsesOp(t.Context(), proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: http.MethodGet, ResponseID: id}, w)
	if httpErr, ok := errors.AsType[*hook.HTTPError](err); !ok || httpErr.StatusCode != http.StatusNotFound {
		t.Fatalf("err = %v", err)
	}
}

func TestCountTokensOnOpenAIDeployment(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	w := httptest.NewRecorder()
	err := e.svc.CountTokens(t.Context(), proxy.CallInput{CallType: hook.CallTypeAnthropicCountTokens, Body: []byte(`{"model":"gpt","messages":[]}`)}, w)
	if httpErr, ok := errors.AsType[*hook.HTTPError](err); !ok || httpErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("err = %v", err)
	}
}

// A Messages stream on an OpenAI deployment is the Responses API's stream, translated event by event.
func TestMessagesStreamOnOpenAIDeployment(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = reply(200, "text/event-stream", sseBody(
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_up","object":"response","status":"in_progress","model":"gpt-4o","output":[]}}`,
		`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","status":"in_progress","content":[]}}`,
		`{"type":"response.content_part.added","sequence_number":2,"output_index":0,"content_index":0,"item_id":"msg_1","part":{"type":"output_text","text":"","annotations":[]}}`,
		`{"type":"response.output_text.delta","sequence_number":3,"output_index":0,"content_index":0,"item_id":"msg_1","delta":"hello"}`,
		`{"type":"response.output_text.done","sequence_number":4,"output_index":0,"content_index":0,"item_id":"msg_1","text":"hello"}`,
		`{"type":"response.content_part.done","sequence_number":5,"output_index":0,"content_index":0,"item_id":"msg_1","part":{"type":"output_text","text":"hello","annotations":[]}}`,
		`{"type":"response.output_item.done","sequence_number":6,"output_index":0,"item":{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hello","annotations":[]}]}}`,
		`{"type":"response.completed","sequence_number":7,"response":{"id":"resp_up","object":"response","status":"completed","model":"gpt-4o",`+
			`"output":[{"type":"message","id":"msg_1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"hello","annotations":[]}]}],`+
			`"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`,
	))
	w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"gpt","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	req, body := e.gw.last(t)
	if req.Path != "/responses" || body["stream"] != true || body["input"] == nil {
		t.Errorf("upstream %s %v", req.Path, body)
	}
	out := w.Body.String()
	for _, want := range []string{"event: message_start\n", "event: content_block_delta\n", `"text":"hello"`, "event: message_stop\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("stream lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "response.") || w.Header().Get("Content-Type") != "text/event-stream" {
		t.Errorf("stream %v\n%s", w.Header(), out)
	}
	e.flush(t)
	if p := e.rec.successes[0].Payload; !p.Stream || p.PromptTokens != 3 || p.CompletionTokens != 2 {
		t.Errorf("payload %+v", p)
	}
}

// A Responses stream on an Anthropic deployment is the Messages API's stream, translated event by event.
func TestResponsesStreamOnAnthropicDeployment(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = reply(200, "text/event-stream", anthropicStream)
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"claude","stream":true,"input":"hi"}`)
	if err != nil {
		t.Fatal(err)
	}
	req, body := e.gw.last(t)
	if req.Path != "/v1/messages" || body["stream"] != true || body["messages"] == nil {
		t.Errorf("upstream %s %v", req.Path, body)
	}
	out := w.Body.String()
	for _, want := range []string{"event: response.created\n", "event: response.output_text.delta\n", `"delta":"secret"`, "event: response.completed\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("stream lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "message_start") {
		t.Errorf("untranslated stream:\n%s", out)
	}
	e.flush(t)
	p := e.rec.successes[0].Payload
	logged, _ := p.Response.(map[string]any)["id"].(string)
	d, ok := llm.DecodeResponseID(logged)
	if !bool(p.Stream) || p.PromptTokens != 4 || p.CompletionTokens != 6 || !ok || d.ModelID != "claude-dep" {
		t.Errorf("payload %+v", p)
	}
	if !strings.Contains(out, logged) {
		t.Errorf("the stream does not carry the encoded id %s", logged)
	}
}

// Guardrails check a translated stream in the client's format.
func TestCrossFormatStreamPostCallBlock(t *testing.T) {
	t.Parallel()
	var seen []string
	g := &guard{base: guardrail.Base{Name: "b", DefaultOn: true, Mode: guardrail.Mode{guardrail.PostCall}}, apply: func(in guardrail.Inputs, it guardrail.InputType) (guardrail.Inputs, error) {
		seen = append(seen, in.Texts...)
		return guardrail.Inputs{}, &hook.HTTPError{StatusCode: 400, Detail: "blocked"}
	}}
	e := newEnv(t, g)
	e.gw.reply = reply(200, "text/event-stream", anthropicStream)
	w, err := e.create(t, hook.CallTypeResponses, `{"model":"claude","stream":true,"input":"hi"}`)
	if _, ok := errors.AsType[*hook.HTTPError](err); !ok {
		t.Fatalf("err = %v", err)
	}
	if w.Body.Len() != 0 || len(seen) != 1 || seen[0] != "secret" {
		t.Errorf("body %q seen %v", w.Body.String(), seen)
	}
}

// A provider's stream that cannot be translated fails the call while nothing was sent.
func TestCrossFormatStreamUntranslatable(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.gw.reply = reply(200, "text/event-stream", "event: response.created\ndata: {not json\n\n")
	w, err := e.create(t, hook.CallTypeAnthropicMessages, `{"model":"gpt","max_tokens":5,"stream":true,"messages":[{"role":"user","content":"hi"}]}`)
	svc, ok := errors.AsType[*hook.ServiceError](err)
	if !ok || svc.StatusCode != http.StatusInternalServerError || w.Body.Len() != 0 {
		t.Fatalf("err = %#v body %q", err, w.Body.String())
	}
	// each attempt of a Messages call logs its failure
	e.flush(t)
	if len(e.rec.failures) != 3 || len(e.gw.reqs) != 3 {
		t.Errorf("logged %d failures of %d attempts", len(e.rec.failures), len(e.gw.reqs))
	}
}

// The id of a response whose deployment is named as a model group is routed to the group, which retries;
// any other goes once to its deployment.
func TestStoredResponseOfAGroup(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		id    string
		calls int
	}{{"gpt", 3}, {"gpt-1", 1}} {
		e := newEnvOf(t, llm.NewDeployments([]llm.Deployment{{ModelName: "gpt", ID: tt.id, Provider: llm.ProviderOpenAI, UpstreamModel: "gpt-4o"}}))
		e.gw.reply = reply(500, "application/json", `{"error":{"message":"m"}}`)
		err := e.svc.ResponsesOp(t.Context(), proxy.OpInput{CallType: hook.CallTypeGetResponses, Method: http.MethodGet, ResponseID: llm.EncodeResponseID("openai", tt.id, "r")}, httptest.NewRecorder())
		if err == nil || len(e.gw.reqs) != tt.calls {
			t.Errorf("%s: %d calls (%v), want %d", tt.id, len(e.gw.reqs), err, tt.calls)
		}
	}
}
