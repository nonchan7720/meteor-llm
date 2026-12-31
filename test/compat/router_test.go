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

// openAINoPrevious is the Responses API refusing a previous_response_id it does not have.
const openAINoPrevious = `{"error":{"message":"Previous response with id 'resp_elsewhere' not found.","type":"invalid_request_error","param":"previous_response_id","code":"previous_response_not_found"}}`

// anthropicError500 is the Messages API failing on the provider's side.
const anthropicError500 = `{"type":"error","error":{"type":"api_error","message":"Internal server error"}}`

// openAIError429 is a provider's rate limit.
const openAIError429 = `{"error":{"message":"Rate limit reached for requests","type":"requests","param":null,"code":"rate_limit_exceeded"}}`

// openAIError404 is a response the provider does not have.
const openAIError404 = `{"error":{"message":"Response with id 'resp_up_1' not found.","type":"invalid_request_error","param":"id","code":null}}`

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
			// a rate limit cools down the deployment a previous response is on
			name: "pin/cool",
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-pin","input":"hi","num_retries":0,"previous_response_id":"` +
				llm.EncodeResponseID("openai", "router-pin-a", "resp_prev") + `"}`},
			replies: []reply{errorReply(http.StatusTooManyRequests, openAIError429, map[string]string{"retry-after": "30"})},
			logs:    1,
		},
		{
			// the call is kept on the previous response's deployment only while it is healthy: cooling
			// down, the call goes to another deployment of the group
			name: "pin/cooling",
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-pin","input":"hi","num_retries":0,"previous_response_id":"` +
				llm.EncodeResponseID("openai", "router-pin-a", "resp_prev") + `"}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			// the previous response is not on the deployment: that is no failure of the deployment's
			name:    "previous/not-found",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"router-previous","input":"hi","num_retries":0,"previous_response_id":"resp_elsewhere"}`},
			replies: []reply{errorReply(http.StatusNotFound, openAINoPrevious, nil)},
			logs:    1,
		},
		{
			// so it does not cool down, as it would by any other 404
			name:    "previous/still-healthy",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"router-previous","input":"hi","num_retries":0}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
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
	pr.runCases(t, storedCases())
}

// storedCases are calls on stored responses, which count as their deployment's calls do. They run in order: the
// deployment the group's calls go to is out from the rate limit on.
func storedCases() []compatCase {
	const a, b, c = "router-stored-a", "router-stored-b", "router-stored-c"
	get := func(id, query string) clientRequest {
		return clientRequest{Method: http.MethodGet, Path: "/v1/responses/" + routedOn(id) + query}
	}
	remove := func(id string) clientRequest {
		return clientRequest{Method: http.MethodDelete, Path: "/v1/responses/" + routedOn(id)}
	}
	cancel := func(id, body string) clientRequest {
		return clientRequest{Path: "/v1/responses/" + routedOn(id) + "/cancel", Body: body}
	}
	items := func(id, query string) clientRequest {
		return clientRequest{Method: http.MethodGet, Path: "/v1/responses/" + routedOn(id) + "/input_items" + query}
	}
	notFound := errorReply(http.StatusNotFound, openAIError404, nil)
	broken := errorReply(http.StatusInternalServerError, openAIError500, nil)
	limited := errorReply(http.StatusTooManyRequests, openAIError429, nil)
	group := func(name string) compatCase {
		return compatCase{name: name, logs: 1, replies: []reply{jsonReply(openAIText)},
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-stored","input":"hi"}`}}
	}
	cases := []compatCase{
		{name: "stored/not-found/get", req: get(b, ""), replies: []reply{notFound}, logs: 1},
		{name: "stored/not-found/delete", req: remove(b), replies: []reply{notFound}, logs: 1},
		{name: "stored/not-found/cancel", req: cancel(b, ""), replies: []reply{notFound}, logs: 1},
		{name: "stored/not-found/input-items", req: items(b, ""), replies: []reply{notFound}, logs: 1},
		{name: "stored/not-found/again", req: get(b, ""), replies: []reply{notFound}, logs: 1},
		group("stored/after-not-found"),
		{name: "stored/server-error/get", req: get(a, ""), replies: []reply{broken}, logs: 1},
		{name: "stored/server-error/delete", req: remove(a), replies: []reply{broken}, logs: 1},
		{name: "stored/server-error/cancel", req: cancel(a, `{"num_retries":2}`), replies: []reply{broken}, logs: 1},
		{name: "stored/server-error/input-items", req: items(a, ""), replies: []reply{broken}, logs: 1},
		{name: "stored/rate-limit", req: cancel(b, ""), replies: []reply{limited}, logs: 1},
		group("stored/after-rate-limit"),
		{name: "stored/cooling-down/get", req: get(b, ""), replies: []reply{jsonReply(openAIText)}, logs: 1, allow: storedCallGaps},
		{name: "stored/query/get", req: get(a, "?include=a&include%5B%5D=b&foo=1&starting_after=2"), replies: []reply{jsonReply(openAIText)}, logs: 1, allow: storedCallGaps},
		{name: "stored/query/input-items", req: items(a, "?limit=3&order=asc&after=x&include=a,b&foo=1"), replies: []reply{inputItemsReply}, logs: 1,
			// LiteLLM logs a usage of zeros
			allow: slices.Concat(storedCallGaps, []string{"$.log[0].metadata.usage_object"})},
		{name: "stored/query/invalid-stream", req: get(a, "?stream=1"), logs: 1},
		{name: "stored/query/invalid-limit", req: items(a, "?limit=x"), logs: 1},
		{name: "stored/server-error/stream", req: get(a, "?stream=true"), replies: []reply{broken}, logs: 1},
	}
	// a fallback of the deployment's id takes over whatever the status
	served := slices.Concat(storedCallGaps, []string{"$.log[1].hidden_params.litellm_overhead_time_ms"})
	return append(cases,
		compatCase{name: "stored/fallback/get", req: get(c, ""), replies: []reply{notFound, jsonReply(openAIText)}, logs: 2, allow: served},
		compatCase{name: "stored/fallback/cancel", req: cancel(c, ""), replies: []reply{broken, jsonReply(openAIText)}, logs: 2, allow: served},
		compatCase{name: "stored/fallback/from-request", req: cancel(a, `{"fallbacks":["router-backup"]}`), replies: []reply{broken, jsonReply(openAIText)}, logs: 2, allow: served},
		// LiteLLM logs the deletion's failure twice, and not that a fallback served it
		compatCase{name: "stored/fallback/delete", req: remove(c), replies: []reply{broken, deletedReply}, allow: storedCallGaps},
		compatCase{name: "stored/fallback/all-fail", req: get(c, ""), replies: []reply{notFound, broken}, logs: 1},
		compatCase{name: "stored/fallback/disabled", req: cancel(c, `{"disable_fallbacks":true}`), replies: []reply{broken}, logs: 1},
	)
}
