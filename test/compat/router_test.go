//go:build compat

package compat_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// openAIError500 is a provider failing on its side.
const openAIError500 = `{"error":{"message":"The server had an error while processing your request.","type":"server_error","param":null,"code":null}}`

// anthropicError500 is the Messages API failing on the provider's side.
const anthropicError500 = `{"type":"error","error":{"type":"api_error","message":"Internal server error"}}`

// openAIError429 is a provider's rate limit.
const openAIError429 = `{"error":{"message":"Rate limit reached for requests","type":"requests","param":null,"code":"rate_limit_exceeded"}}`

// openAIContextWindow is a request longer than the model's context window.
const openAIContextWindow = `{"error":{"message":"This model's maximum context length is 8192 tokens. However, your messages resulted in 9000 tokens.","type":"invalid_request_error","param":"input","code":"context_length_exceeded"}}`

// TestRouter compares how a call is routed: the deployment picked in a group, the retries on a
// failure, the fallbacks to another group and the cooldown of a failing deployment. Each case has
// its own group (see the config), as a cooldown outlives the case that caused it.
func TestRouter(t *testing.T) {
	pr := mainPair(t)
	pr.runCases(t, []compatCase{
		{
			// a deployment that fails is retried at once on the other deployment of the group
			name:    "retry/other-deployment",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"router-retry","input":"hi"}`},
			replies: []reply{errorReply(http.StatusInternalServerError, openAIError500, nil), jsonReply(openAIText)},
			logs:    2,
		},
		{
			name:    "retry/stream-before-output",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"router-retry","max_tokens":20,"messages":[{"role":"user","content":"hi"}],"stream":true}`},
			replies: []reply{errorReply(http.StatusInternalServerError, openAIError500, nil), streamReply(openAIStream)},
			logs:    2,
		},
		{
			// a request that may not be retried is answered with the provider's error
			name:    "retry/not-retried",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"router-retry","input":"hi"}`},
			replies: []reply{errorReply(http.StatusBadRequest, openAIError400, nil), jsonReply(openAIText)},
			logs:    1,
		},
		{
			// the group's retries run out, then the group it falls back to serves the call
			name: "fallback/after-retries",
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"router-solo","input":"hi"}`},
			replies: append(slices.Repeat([]reply{errorReply(http.StatusInternalServerError, openAIError500, nil)}, 3),
				jsonReply(openAIText)),
			logs: 2,
		},
		{
			name: "fallback/no-retries",
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"router-solo","input":"hi","num_retries":0}`},
			replies: []reply{errorReply(http.StatusInternalServerError, openAIError500, nil),
				jsonReply(openAIText)},
			logs: 2,
		},
		{
			// the client gets the error typed as LiteLLM's InternalServerError, not as the provider's
			name: "fallback/all-fail/chat",
			req:  clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-solo","messages":[{"role":"user","content":"hi"}],"num_retries":0}`},
			replies: []reply{errorReply(http.StatusInternalServerError, openAIError500, nil),
				errorReply(http.StatusInternalServerError, openAIError500, nil)},
			logs: 1,
		},
		{
			name: "fallback/all-fail",
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"router-solo","input":"hi","num_retries":0}`},
			replies: []reply{errorReply(http.StatusInternalServerError, openAIError500, nil),
				errorReply(http.StatusInternalServerError, openAIError500, nil)},
			logs: 1,
		},
		{
			// a request longer than the context window goes to the context-window fallback at once
			name:    "fallback/context-window",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"router-ctx","input":"hi"}`},
			replies: []reply{errorReply(http.StatusBadRequest, openAIContextWindow, nil), jsonReply(openAIText)},
			logs:    2,
		},
		{
			// the fallbacks a request names
			name: "fallback/from-request",
			req: clientRequest{Path: "/v1/messages", Body: `{"model":"router-client-fallback","max_tokens":20,` +
				`"messages":[{"role":"user","content":"hi"}],"num_retries":0,"fallbacks":["router-backup"]}`},
			replies: []reply{errorReply(http.StatusInternalServerError, anthropicError500, nil), jsonReply(openAIText)},
			logs:    2,
		},
		{
			// a rate limit cools the deployment down; with both down, the call fails
			name: "cooldown/trip",
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"router-cool","input":"hi"}`},
			replies: []reply{errorReply(http.StatusTooManyRequests, openAIError429, map[string]string{"retry-after": "30"}),
				errorReply(http.StatusTooManyRequests, openAIError429, map[string]string{"retry-after": "30"})},
			logs: 1,
		},
		{
			// no deployment of the group is left to call
			name: "cooldown/no-deployments",
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"router-cool","input":"hi"}`},
			logs: 1,
		},
		{
			name: "cooldown/no-deployments-responses-params",
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"router-cool","input":"hi","instructions":"Be brief","temperature":0.2,"stream":true}`},
			logs: 1,
		},
		{
			name: "cooldown/no-deployments-chat",
			req:  clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-cool","messages":[{"role":"user","content":"hi"}],"temperature":0.2}`},
			logs: 1,
		},
		{
			name: "cooldown/no-deployments-chat-stream",
			req:  clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-cool","messages":[{"role":"user","content":"hi"}],"stream":true}`},
			logs: 1,
		},
		{
			name: "cooldown/no-deployments-messages",
			req:  clientRequest{Path: "/v1/messages", Body: `{"model":"router-cool","max_tokens":20,"temperature":0.2,"messages":[{"role":"user","content":"hi"}]}`},
			logs: 1,
		},
		{
			// a deployment of weight 0 is never picked while another has weight
			name:    "pick/weight",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"router-weight","input":"hi"}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			// least-busy, named by the request, picks the first deployment while none is busy
			name:    "pick/least-busy",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"router-busy","input":"hi","routing_strategy":"least-busy"}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			// the deployments of the lowest order are picked first; the next order is a fallback
			name:    "pick/order",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"router-order","input":"hi"}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			// a fallback group walks its own fallbacks
			name: "fallback/nested",
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"router-nest-a","input":"hi","num_retries":0}`},
			replies: []reply{errorReply(http.StatusInternalServerError, openAIError500, nil),
				errorReply(http.StatusInternalServerError, openAIError500, nil), jsonReply(openAIText)},
			logs: 2,
		},
		{
			// max_fallbacks bounds how deep the fallbacks go, not how many targets of a level are tried
			name: "fallback/max-depth",
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-nest-a","input":"hi","num_retries":0,` +
				`"max_fallbacks":1,"fallbacks":["router-nest-b","router-backup"]}`},
			replies: slices.Repeat([]reply{errorReply(http.StatusInternalServerError, openAIError500, nil)}, 3),
			logs:    1,
		},
		{
			// a request's list keyed by group
			name: "fallback/request-keyed",
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-nest-a","input":"hi","num_retries":0,` +
				`"fallbacks":[{"router-other":["router-nest-c"]},{"router-nest-a":["router-backup"]}]}`},
			replies: []reply{errorReply(http.StatusInternalServerError, openAIError500, nil), jsonReply(openAIText)},
			logs:    2,
		},
		{
			name: "fallback/next-order",
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"router-order","input":"hi","num_retries":0}`},
			replies: []reply{errorReply(http.StatusInternalServerError, openAIError500, nil),
				jsonReply(openAIText)},
			logs: 2,
		},
	})
}

// providerErrors are a provider's errors, for errorCases.
func providerErrors() []providerError {
	failure := func(typ, param, code, extra string) string {
		return `{"error":{"message":"It failed","type":` + typ + `,"param":` + param + `,"code":` + code + extra + `}}`
	}
	return []providerError{
		{"429", http.StatusTooManyRequests, failure(`"requests"`, `null`, `"rate_limit_exceeded"`, ``)},
		{"400", http.StatusBadRequest, failure(`"image_error"`, `"input"`, `"invalid_value"`, ``)},
		{"400-extras", http.StatusBadRequest, failure(`"BadRequestError"`, `"None"`, `400`, `,"object":"error","inner":{"a":[1,2.5]}`)},
		{"400-declared", http.StatusBadRequest, failure(`null`, `null`, `"x"`, `,"inner":1,"provider_specific_fields":{"z":1}`)},
		{"400-flat", http.StatusBadRequest, `{"object":"error","message":"It failed","type":"BadRequestError","param":null,"code":1234}`},
		{"400-no-message", http.StatusBadRequest, `{"error":{"code":"x","inner":1}}`},
		{"400-text", http.StatusBadRequest, `{"error":"It failed"}`},
		{"422", http.StatusUnprocessableEntity, failure(`"some_error"`, `null`, `"c"`, ``)},
		{"500", http.StatusInternalServerError, failure(`"server_error"`, `null`, `"503"`, ``)},
		// what the text says comes before the status
		{"401-invalid-request", http.StatusUnauthorized, failure(`"invalid_request_error"`, `null`, `"invalid_api_key"`, ``)},
		{"403-invalid-request", http.StatusForbidden, failure(`"invalid_request_error"`, `null`, `null`, ``)},
		{"404-invalid-request", http.StatusNotFound, failure(`"invalid_request_error"`, `null`, `"not_found"`, ``)},
		{"429-invalid-request", http.StatusTooManyRequests, failure(`"invalid_request_error"`, `null`, `"c"`, ``)},
		{"500-invalid-request", http.StatusInternalServerError, failure(`"invalid_request_error"`, `"input"`, `"c"`, ``)},
		{"400-encrypted-content", http.StatusBadRequest, failure(`"some_error"`, `null`, `"invalid_encrypted_content"`, ``)},
		{"400-rate-limit", http.StatusBadRequest, `{"error":{"message":"The rate limit is reached","type":"some_error","param":null,"code":"c"}}`},
		{"400-too-large", http.StatusBadRequest, `{"error":{"message":"Request too large","type":"some_error","param":null,"code":"c"}}`},
		{"400-timeout", http.StatusBadRequest, `{"error":{"message":"A timeout occurred","type":"some_error","param":null,"code":"c"}}`},
		{"429-server-error", http.StatusTooManyRequests, `{"error":{"message":"The server had an error processing your request.","type":"some_error","param":null,"code":"c"}}`},
		{"503", http.StatusServiceUnavailable, failure(`"server_error"`, `null`, `"overloaded"`, ``)},
		{"529", 529, failure(`"server_error"`, `"input"`, `"busy"`, ``)},
	}
}

type providerError struct {
	name   string
	status int
	body   string
}

// errorCases are calls of req to a deployment that answers with each of providerErrors.
func errorCases(name string, req clientRequest) []compatCase {
	var cases []compatCase
	for _, e := range providerErrors() {
		cases = append(cases, compatCase{name: name + "/" + e.name, logs: 1, replies: []reply{errorReply(e.status, e.body, nil)}, req: req})
	}
	return cases
}

// TestProviderErrors: a provider's error reaches the client of an OpenAI API in the proxy's envelope:
// the status as its code, the provider's own fields in provider_specific_fields. (TestCrossFormat and
// TestAzure have those of the Messages API.)
func TestProviderErrors(t *testing.T) {
	pr := mainPair(t)
	responses := func(model, params string) clientRequest {
		return clientRequest{Path: "/v1/responses", Body: `{"model":"` + model + `","num_retries":0,"input":"hi"` + params + `}`}
	}
	messages := func(model, params string) clientRequest {
		return clientRequest{Path: "/v1/messages", Body: `{"model":"` + model + `","num_retries":0,"max_tokens":20,"messages":[{"role":"user","content":"hi"}]` + params + `}`}
	}
	chat := func(model string) clientRequest {
		return clientRequest{Path: "/v1/chat/completions", Body: `{"model":"` + model + `","num_retries":0,"messages":[{"role":"user","content":"hi"}]}`}
	}
	overloaded := []reply{errorReply(529, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`, nil)}
	cases := slices.Concat(
		errorCases("responses/openai", responses("router-errors-openai", "")),
		errorCases("responses/azure", responses("router-errors-azure", "")),
		errorCases("chat/openai", chat("router-errors-openai")),
		errorCases("chat/azure", chat("router-errors-azure")),
		// a stream refused before it starts is answered as any other call
		errorCases("responses/openai/stream", responses("router-errors-openai", `,"stream":true`))[:1],
		[]compatCase{
			{name: "responses/anthropic/529", logs: 1, replies: overloaded, req: responses("claude-native", "")},
			{name: "responses/anthropic/413", logs: 1, req: responses("claude-native", ""), replies: []reply{
				errorReply(http.StatusRequestEntityTooLarge, `{"type":"error","error":{"type":"request_too_large","message":"Request exceeds the maximum size"}}`, nil)}},
			{name: "messages/anthropic/413", logs: 1, req: messages("claude-native", ""), replies: []reply{
				errorReply(http.StatusRequestEntityTooLarge, `{"type":"error","error":{"type":"request_too_large","message":"Request exceeds the maximum size"}}`, nil)}},
			{name: "messages/anthropic/details", logs: 1, req: messages("claude-native", `,"stream":true`), replies: []reply{
				errorReply(http.StatusBadRequest, `{"type":"error","error":{"type":"some_error","message":"It failed","code":"c","details":{"a":1}},"request_id":"r"}`, nil)}},
			{name: "messages/anthropic/402", logs: 1, req: messages("claude-native", ""), replies: []reply{
				errorReply(http.StatusPaymentRequired, `{"type":"error","error":{"type":"billing_error","message":"It failed"}}`, nil)}},
			{name: "messages/anthropic/529", logs: 1, replies: overloaded,
				req: messages("claude-native", "")},
		},
	)
	// so are the calls on a stored response
	stored := "/v1/responses/" + llm.EncodeResponseID("openai", "router-errors-openai-1", "resp_up_1")
	for _, c := range errorCases("stored", clientRequest{Method: http.MethodGet, Path: stored}) {
		c.logs = 0
		cases = append(cases, c)
	}
	// an id that names a deployment and a group is routed to the group, which retries
	failed := errorReply(http.StatusTooManyRequests, openAIError429, nil)
	cases = append(cases, compatCase{name: "stored/of-a-group", replies: []reply{failed, failed, failed},
		req: clientRequest{Method: http.MethodGet, Path: "/v1/responses/" + llm.EncodeResponseID("azure", "router-errors-azure", "resp_up_1")}})
	for name, req := range map[string]clientRequest{"stored/delete": {Method: http.MethodDelete, Path: stored}, "stored/cancel": {Path: stored + "/cancel"}} {
		c := errorCases(name, req)[0]
		c.logs = 0
		cases = append(cases, c)
	}
	pr.runCases(t, cases)
}
