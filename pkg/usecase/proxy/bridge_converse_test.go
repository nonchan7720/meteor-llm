package proxy_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

const (
	novaResponses = `{"model":"bedrock-nova","input":"hi"}`
	novaMessages  = `{"model":"bedrock-nova","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`
)

// TestConverseUpstreamError: Bedrock's error on a Converse model is LiteLLM's exception mapping of it,
// for both APIs: a 500 is a 503, a timeout a 408, a 400 stays.
func TestConverseUpstreamError(t *testing.T) {
	for _, tt := range []struct {
		status, want int
		body         string
	}{
		{http.StatusInternalServerError, http.StatusServiceUnavailable, `{"message":"Internal error"}`},
		{http.StatusGatewayTimeout, http.StatusRequestTimeout, `{"message":"timed out"}`},
		{http.StatusBadRequest, http.StatusBadRequest, `{"message":"Malformed input request"}`},
	} {
		for _, c := range []struct {
			ct   hook.CallType
			body string
		}{{hook.CallTypeResponses, novaResponses}, {hook.CallTypeAnthropicMessages, novaMessages}} {
			e := newEnv(t)
			e.gw.reply = reply(tt.status, "application/json", tt.body)
			_, err := e.create(t, c.ct, c.body)
			svc, ok := errors.AsType[*hook.ServiceError](err)
			if !ok || svc.StatusCode != tt.want || !strings.HasPrefix(svc.Message, "litellm.") || !strings.Contains(svc.Message, "BedrockException") {
				t.Errorf("%s %d: %#v", c.ct, tt.status, err)
			}
			if req, _ := e.gw.last(t); req.Path != llm.BedrockConversePath {
				t.Errorf("%s: path %s", c.ct, req.Path)
			}
		}
	}
}

// TestConverseStreamFailure: an exception in ConverseStream, or an event that is not JSON, ends the
// client's stream with the API's failure (LiteLLM's status mapping), and nothing after it.
func TestConverseStreamFailure(t *testing.T) {
	start := "event: messageStart\ndata: {\"role\":\"assistant\"}\n\n" +
		"event: contentBlockDelta\ndata: {\"contentBlockIndex\":0,\"delta\":{\"text\":\"hi\"}}\n\n"
	for _, tt := range []struct {
		name, failure, after string
	}{
		{"exception", "event: exception\ndata: {\"exceptionType\":\"throttlingException\",\"message\":\"slow down\",\"body\":\"{\\\"message\\\":\\\"slow down\\\"}\"}\n\n", "RateLimitError"},
		{"not json", "event: contentBlockDelta\ndata: nope\n\n", "litellm.APIConnectionError: Expecting value: line 1 column 1 (char 0)"},
		{"not an object", "event: contentBlockDelta\ndata: [1]\n\n", "litellm.APIConnectionError: 'list' object has no attribute 'get'"},
		{"null", "event: contentBlockDelta\ndata: null\n\n", "litellm.APIConnectionError: argument of type 'NoneType' is not iterable"},
		{"broken body", "event: broken\ndata: {\"reason\":\"undecoded\",\"events\":2,\"received\":336,\"undecoded\":69,\"contentType\":\"application/vnd.amazon.eventstream\"}\n\n",
			"litellm.BadGatewayError: BedrockException - Bedrock stream ended with 69 undecoded bytes after 2 events (content-type='application/vnd.amazon.eventstream', x-amzn-requestid=None, 336 bytes received)"},
		{"stalled body", "event: broken\ndata: {\"reason\":\"timeout\",\"events\":2}\n\n",
			"litellm.Timeout: APITimeoutError - Request timed out. Error_str: Timeout on reading data from socket"},
	} {
		for _, c := range []struct {
			ct         hook.CallType
			body, fail string
		}{
			{hook.CallTypeResponses, strings.Replace(novaResponses, "}", `,"stream":true}`, 1), "event: response.failed"},
			{hook.CallTypeAnthropicMessages, strings.Replace(novaMessages, `"max_tokens"`, `"stream":true,"max_tokens"`, 1), "event: error"},
		} {
			e := newEnv(t)
			e.gw.reply = reply(http.StatusOK, "text/event-stream", start+tt.failure+
				"event: messageStop\ndata: {\"stopReason\":\"end_turn\"}\n\n")
			w, err := e.create(t, c.ct, c.body)
			if err != nil {
				t.Fatalf("%s %s: %v", tt.name, c.ct, err)
			}
			out := w.Body.String()
			i := strings.Index(out, c.fail)
			if i < 0 || !strings.Contains(out[i:], tt.after) {
				t.Errorf("%s %s: no failure in\n%s", tt.name, c.ct, out)
				continue
			}
			if rest := out[i+len(c.fail):]; strings.Contains(rest, "event: ") {
				t.Errorf("%s %s: events after the failure:\n%s", tt.name, c.ct, rest)
			}
			if !strings.Contains(out[:i], "hi") {
				t.Errorf("%s %s: the text before the failure is lost:\n%s", tt.name, c.ct, out)
			}
		}
	}
}
