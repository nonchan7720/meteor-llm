//go:build compat

package compat_test

import (
	"bytes"
	"compress/gzip"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// providerHeaders are headers of every kind a provider's answer has: rate limits (OpenAI's names and
// Anthropic's), token counts (Bedrock's), request ids, a retry-after, and those no upstream may set on
// the proxy's own response (a browser's security headers, LiteLLM's own names).
var providerHeaders = map[string]string{
	"X-Ratelimit-Limit-Requests": "100", "X-Ratelimit-Remaining-Requests": "99", "X-Ratelimit-Reset-Requests": "1s",
	"X-Ratelimit-Limit-Tokens": "10000", "X-Ratelimit-Remaining-Tokens": "9900", "X-Ratelimit-Reset-Tokens": "2s",
	"X-Ratelimit-Other":                           "7",
	"Anthropic-Ratelimit-Requests-Limit":          "50",
	"Anthropic-Ratelimit-Requests-Remaining":      "49",
	"Anthropic-Ratelimit-Tokens-Limit":            "5000",
	"Anthropic-Ratelimit-Tokens-Remaining":        "4900",
	"Anthropic-Ratelimit-Tokens-Reset":            "2026-12-22T00:00:00Z",
	"X-Request-Id":                                "xreq_up_1",
	"X-Ms-Request-Id":                             "ms_up_1",
	"Retry-After":                                 "3",
	"X-Frame-Options":                             "SAMEORIGIN",
	"Content-Security-Policy":                     "default-src 'self'",
	"Access-Control-Allow-Origin":                 "*",
	"Strict-Transport-Security":                   "max-age=1",
	"X-Litellm-Model-Id":                          "spoofed",
	"X-Litellm-Attempted-Fallbacks":               "9",
	"X-Custom-Up":                                 "custom",
	"Cache-Control":                               "private",
	"Keep-Alive":                                  "timeout=5",
	"X-Amzn-Bedrock-Input-Token-Count":            "12",
	"X-Amzn-Bedrock-Output-Token-Count":           "5",
	"X-Amzn-Bedrock-Cache-Read-Input-Token-Count": "0",
	"X-Token-Usage":                               "17",
}

// credentialHeaders are the headers of a provider's answer that are about a credential.
var credentialHeaders = map[string]string{
	"Set-Cookie":           "session=up; Path=/",
	"Set-Cookie2":          "session=up",
	"Cookie":               "session=up",
	"Authorization":        "Bearer up",
	"Proxy-Authorization":  "Basic up",
	"Www-Authenticate":     "Bearer",
	"Proxy-Authenticate":   "Basic",
	"X-Auth-Token":         "up",
	"X-Api-Key":            "up",
	"X-Amz-Security-Token": "up",
}

func withHeaders(r reply, more map[string]string) reply {
	h := map[string]string{}
	for _, m := range []map[string]string{r.Header, providerHeaders, credentialHeaders, more} {
		maps.Copy(h, m)
	}
	r.Header = h
	return r
}

// TestProviderHeaders: which of the provider's headers the client gets, on every route and through
// every translation: an answer, a stream and an error.
func TestProviderHeaders(t *testing.T) {
	pr := mainPair(t)
	const input = `"input":[{"role":"user","content":"Say hello"}]`
	const messages = `"messages":[{"role":"user","content":"Say hello"}]`
	type route struct {
		name, path, model, body string
		json, stream            reply
		failure                 string
	}
	eventStream := reply{Status: http.StatusOK, ContentType: eventStreamType, Body: bedrockStreamInvocationMetrics}
	converseEvents := reply{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStream}
	routes := []route{
		{"responses/openai", "/v1/responses", "gpt-native", input, jsonReply(openAIText), streamReply(openAIStream), openAIError400},
		{"responses/azure", "/v1/responses", "gpt-azure", input, jsonReply(openAIText), streamReply(openAIStream), openAIError400},
		{"responses/anthropic", "/v1/responses", "claude-native", input, jsonReply(anthropicText), streamReply(anthropicStream), anthropicError400},
		{"responses/bedrock-nova", "/v1/responses", "nova-bedrock", input, jsonReply(converseText), converseEvents, converseError400},
		{"messages/anthropic", "/v1/messages", "claude-native", `"max_tokens":256,` + messages, jsonReply(anthropicText), streamReply(anthropicStream), anthropicError400},
		{"messages/openai", "/v1/messages", "gpt-native", `"max_tokens":256,` + messages, jsonReply(openAIText), streamReply(openAIStream), openAIError400},
		{"messages/azure", "/v1/messages", "gpt-azure", `"max_tokens":256,` + messages, jsonReply(openAIChatText), streamReply(openAIChatStream), openAIError400},
		{"messages/bedrock-claude", "/v1/messages", "claude-bedrock", `"max_tokens":256,` + messages, jsonReply(anthropicText), eventStream, bedrockError400},
		{"messages/bedrock-nova", "/v1/messages", "nova-bedrock", `"max_tokens":256,` + messages, jsonReply(converseText), converseEvents, converseError400},
		{"chat/openai", "/v1/chat/completions", "gpt-mini-chat", messages, jsonReply(openAIChatText), streamReply(openAIChatStream), openAIError400},
		{"chat/azure", "/v1/chat/completions", "gpt-azure", messages, jsonReply(openAIChatText), streamReply(openAIChatStream), openAIError400},
		{"chat/bedrock-nova", "/v1/chat/completions", "nova-bedrock", messages, jsonReply(converseText), converseEvents, converseError400},
	}
	var cases []compatCase
	for _, r := range routes {
		cases = append(cases,
			compatCase{
				name:    r.name + "/json",
				req:     clientRequest{Path: r.path, Body: `{"model":"` + r.model + `",` + r.body + `}`},
				replies: []reply{withHeaders(r.json, map[string]string{"Request-Id": "req_up_1"})},
				logs:    1,
			},
			compatCase{
				name:    r.name + "/stream",
				req:     clientRequest{Path: r.path, Body: `{"model":"` + r.model + `",` + r.body + `,"stream":true}`},
				replies: []reply{withHeaders(r.stream, nil)},
				logs:    1,
			},
			compatCase{
				name:    r.name + "/error",
				req:     clientRequest{Path: r.path, Body: `{"model":"` + r.model + `",` + r.body + `}`},
				replies: []reply{withHeaders(errorReply(http.StatusBadRequest, r.failure, nil), nil)},
				logs:    1,
			})
	}
	respond := func(model, more string) string { return `{"model":"` + model + `",` + input + more + `}` }
	chat := func(model, more string) string { return `{"model":"` + model + `",` + messages + more + `}` }
	const stream = `,"stream":true`
	cases = append(cases,
		// an answer the client library decompresses
		compatCase{name: "responses/openai/gzip", req: clientRequest{Path: "/v1/responses", Body: respond("gpt-native", "")},
			replies: []reply{gzipped(jsonReply(openAIText))}, logs: 1},
		// a failed stream, and the timeout of the deployment that failed
		compatCase{name: "responses/openai/error-stream", req: clientRequest{Path: "/v1/responses", Body: respond("gpt-native-timeout", stream)},
			replies: []reply{errorReply(http.StatusBadRequest, openAIError400, nil)}, logs: 1},
		compatCase{name: "messages/anthropic/error-timeout", req: clientRequest{Path: "/v1/messages", Body: chat("claude-native-timeout", `,"max_tokens":9`)},
			replies: []reply{errorReply(http.StatusBadRequest, anthropicError400, nil)}, logs: 1},
		compatCase{name: "chat/openai/error-stream", req: clientRequest{Path: "/v1/chat/completions", Body: chat("gpt-mini-chat", stream)},
			replies: []reply{errorReply(http.StatusBadRequest, openAIError400, nil)}, logs: 1},
		compatCase{name: "chat/bedrock-nova/error-timeout", req: clientRequest{Path: "/v1/chat/completions", Body: chat("nova-bedrock-timeout", "")},
			replies: []reply{errorReply(http.StatusBadRequest, converseError400, nil)}, logs: 1},
		compatCase{name: "chat/bedrock-nova/error-timeout-stream", req: clientRequest{Path: "/v1/chat/completions", Body: chat("nova-bedrock-timeout", stream)},
			replies: []reply{errorReply(http.StatusBadRequest, converseError400, nil)}, logs: 1},
		compatCase{name: "count-tokens/json", req: clientRequest{Path: "/v1/messages/count_tokens", Body: chat("claude-native", "")},
			replies: []reply{withHeaders(jsonReply(`{"input_tokens":12}`), nil)}},
		compatCase{name: "count-tokens/error", req: clientRequest{Path: "/v1/messages/count_tokens", Body: chat("claude-native", "")},
			replies: []reply{withHeaders(errorReply(http.StatusBadRequest, anthropicError400, nil), nil)}},
	)
	pr.compareHeaders(t, cases)
}

func gzipped(r reply) reply {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, _ = z.Write([]byte(r.Body))
	_ = z.Close()
	r.Body, r.Header = b.String(), map[string]string{"Content-Encoding": "gzip"}
	return r
}

// compareHeaders compares the headers and the status of the answers, and how many requests each proxy
// sent upstream. What those requests, the bodies and the logs hold is not compared here: the tests of
// the APIs compare it.
func (pr pair) compareHeaders(t *testing.T, cases []compatCase) {
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want, got := onBoth(pr.litellm, pr.meteor, func(p *proxy) map[string]any { return snapshot(t, p, c) })
			if want == nil || got == nil {
				return
			}
			// meteor-llm passes none of the provider's credentials on; LiteLLM all of them (known_test.go)
			header, _ := got["header"].(map[string]any)
			for k := range credentialHeaders {
				for _, name := range []string{strings.ToLower(k), "llm_provider-" + strings.ToLower(k)} {
					if v, ok := header[name]; ok {
						t.Errorf("the client got the provider's credential %s: %v", name, v)
					}
				}
			}
			for _, side := range []map[string]any{want, got} {
				calls, _ := side["upstream"].([]any)
				side["upstream calls"] = len(calls)
				delete(side, "body")
				delete(side, "upstream")
				delete(side, "log")
			}
			if diffs := allowedKnown(t.Name(), diffJSON("$", want, got)); len(diffs) > 0 {
				t.Errorf("%d differences (litellm vs meteor-llm):\n%s", len(diffs), strings.Join(diffs, "\n"))
			}
		})
	}
}

// TestStoredResponses: the calls on a stored response, which are neither billed nor logged as the
// call that made it was.
func TestStoredResponses(t *testing.T) {
	pr := mainPair(t)
	const items = `{"object":"list","data":[{"id":"msg_1","type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"first_id":"msg_1","last_id":"msg_1","has_more":false}`
	var cases []compatCase
	for _, p := range []struct{ provider, id string }{{"openai", "gpt-pair-b"}, {"openai", "gpt-native"}, {"azure", "gpt-azure"}} {
		path := "/v1/responses/" + llm.EncodeResponseID(p.provider, p.id, "resp_up_1")
		cases = append(cases,
			compatCase{name: p.id + "/get", req: clientRequest{Method: http.MethodGet, Path: path}, replies: []reply{withHeaders(jsonReply(openAIText), nil)}},
			compatCase{name: p.id + "/delete", req: clientRequest{Method: http.MethodDelete, Path: path},
				replies: []reply{withHeaders(jsonReply(`{"id":"resp_up_1","object":"response","deleted":true}`), nil)}},
			compatCase{name: p.id + "/cancel", req: clientRequest{Path: path + "/cancel"}, replies: []reply{withHeaders(jsonReply(openAIText), nil)}},
			compatCase{name: p.id + "/input-items", req: clientRequest{Method: http.MethodGet, Path: path + "/input_items"}, replies: []reply{withHeaders(jsonReply(items), nil)}},
			compatCase{name: p.id + "/get-retried", req: clientRequest{Method: http.MethodGet, Path: path},
				replies: []reply{errorReply(http.StatusInternalServerError, openAIError500, nil), withHeaders(jsonReply(openAIText), nil)}},
			compatCase{name: p.id + "/get-500", req: clientRequest{Method: http.MethodGet, Path: path},
				replies: slices.Repeat([]reply{errorReply(http.StatusInternalServerError, openAIError500, nil)}, 6)},
			compatCase{name: p.id + "/get-background", req: clientRequest{Method: http.MethodGet, Path: path},
				replies: []reply{jsonReply(strings.Replace(openAIText, `"background":false`, `"background":true`, 1))}},
			compatCase{name: p.id + "/get-404", req: clientRequest{Method: http.MethodGet, Path: path},
				replies: []reply{withHeaders(errorReply(http.StatusNotFound, `{"error":{"message":"Response not found","type":"invalid_request_error","param":"id","code":null}}`, nil), nil)}},
			// a response the provider does not know cools no deployment down
			compatCase{name: p.id + "/get-after-404", req: clientRequest{Method: http.MethodGet, Path: path}, replies: []reply{jsonReply(openAIText)}},
		)
	}
	pr.compareHeaders(t, cases)
}

// clientCallIDCases: a client's x-litellm-call-id is the call's id, in the answer and in the logs,
// however the call ends; one that is empty or too long is not taken (nor is one with a
// refused key: TestProxyEdges/auth/wrong-key).
func clientCallIDCases() []compatCase {
	id := func(v string) map[string]string { return map[string]string{"x-litellm-call-id": v} }
	const responses = `{"model":"gpt-native","input":"hi"}`
	const messages = `"messages":[{"role":"user","content":"hi"}]`
	return []compatCase{
		{
			name:    "call-id/responses",
			req:     clientRequest{Path: "/v1/responses", Header: id("compat-call-1"), Body: responses},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "call-id/longest",
			req:     clientRequest{Path: "/v1/responses", Header: id("compat-call-" + strings.Repeat("a", 244)), Body: responses},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "call-id/too-long",
			req:     clientRequest{Path: "/v1/responses", Header: id("compat-call-" + strings.Repeat("a", 245)), Body: responses},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "call-id/empty",
			req:     clientRequest{Path: "/v1/responses", Header: id(""), Body: responses},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "call-id/latin-1",
			req:     clientRequest{Path: "/v1/responses", Header: id("compat-call \"\xe9"), Body: responses},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			// answered to the client, not logged (known_test.go)
			name:    "call-id/credential",
			req:     clientRequest{Path: "/v1/responses", Header: id("sk-compat-call-0123456789"), Body: responses},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "call-id/provider-error",
			req:     clientRequest{Path: "/v1/responses", Header: id("compat-call-2"), Body: responses},
			replies: []reply{errorReply(http.StatusBadRequest, openAIError400, nil)},
			logs:    1,
		},
		{
			name:    "call-id/messages-stream",
			req:     clientRequest{Path: "/v1/messages", Header: id("compat-call-3"), Body: `{"model":"claude-native","max_tokens":9,"stream":true,` + messages + `}`},
			replies: []reply{streamReply(anthropicStream)},
			logs:    1,
		},
		{
			// the failure and the fallback's answer are one call
			name:    "call-id/fallback",
			req:     clientRequest{Path: "/v1/responses", Header: id("compat-call-4"), Body: `{"model":"router-solo","input":"hi","num_retries":0}`},
			replies: []reply{errorReply(http.StatusInternalServerError, openAIError500, nil), jsonReply(openAIText)},
			logs:    2,
		},
	}
}
