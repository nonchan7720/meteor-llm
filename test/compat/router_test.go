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
			// the log names no parameter of a call no deployment got
			name: "cooldown/no-deployments-stream",
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"router-cool","input":"hi","stream":true,"temperature":0.5}`},
			logs: 1,
		},
		{
			name: "cooldown/no-deployments-messages",
			req:  clientRequest{Path: "/v1/messages", Body: `{"model":"router-cool","max_tokens":50,"messages":[{"role":"user","content":"hi"}]}`},
			logs: 1,
		},
		{
			name: "cooldown/no-deployments-messages-stream",
			req:  clientRequest{Path: "/v1/messages", Body: `{"model":"router-cool","max_tokens":50,"messages":[{"role":"user","content":"hi"}],"stream":true}`},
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
			name: "cooldown/no-deployments-chat",
			req:  clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-cool","temperature":0.5,"messages":[{"role":"system","content":"Be brief"},{"role":"user","content":"hi"}]}`},
			logs: 1,
		},
		{
			name: "cooldown/no-deployments-chat-stream",
			req:  clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-cool","temperature":0.5,"messages":[{"role":"user","content":"hi"}],"stream":true}`},
			logs: 1,
		},
		{
			// the same on Anthropic's own API
			name: "cooldown/trip-claude",
			req:  clientRequest{Path: "/v1/messages", Body: `{"model":"router-cool-claude","max_tokens":50,"messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{errorReply(http.StatusTooManyRequests, anthropicError429, map[string]string{"retry-after": "30"}),
				errorReply(http.StatusTooManyRequests, anthropicError429, map[string]string{"retry-after": "30"})},
			logs: 1,
		},
		{
			// a system prompt is not among the logged messages of a call no deployment got
			name: "cooldown/no-deployments-claude/messages",
			req:  clientRequest{Path: "/v1/messages", Body: `{"model":"router-cool-claude","max_tokens":50,"system":"Be brief","messages":[{"role":"user","content":"hi"}]}`},
			logs: 1,
		},
		{
			name: "cooldown/no-deployments-claude/messages-stream",
			req:  clientRequest{Path: "/v1/messages", Body: `{"model":"router-cool-claude","max_tokens":50,"system":"Be brief","messages":[{"role":"user","content":"hi"}],"stream":true}`},
			logs: 1,
		},
		{
			name: "cooldown/no-deployments-claude/responses",
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"router-cool-claude","input":"hi","instructions":"Be brief","max_output_tokens":50}`},
			logs: 1,
		},
		{
			name: "cooldown/no-deployments-claude/responses-stream",
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"router-cool-claude","input":"hi","max_output_tokens":50,"stream":true}`},
			logs: 1,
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
		{
			// a stream a fallback served before it opened names the fallback's group on every event
			name: "fallback/responses-stream",
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"router-solo","input":"hi","stream":true,"num_retries":0}`},
			replies: []reply{errorReply(http.StatusInternalServerError, openAIError500, nil),
				streamReply(openAIStreamBackup)},
			logs: 2,
		},
		{
			// a Messages stream names the model asked for, a fallback's too
			name: "fallback/messages-stream",
			req: clientRequest{Path: "/v1/messages", Body: `{"model":"router-client-fallback","max_tokens":20,"stream":true,` +
				`"messages":[{"role":"user","content":"hi"}],"num_retries":0,"fallbacks":["router-cut-claude"]}`},
			replies: []reply{errorReply(http.StatusInternalServerError, anthropicError500, nil), streamReply(anthropicStreamBackup)},
			logs:    2,
		},
		{
			name: "fallback/chat",
			req:  clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-solo","messages":[{"role":"user","content":"hi"}],"num_retries":0}`},
			replies: []reply{errorReply(http.StatusInternalServerError, openAIError500, nil),
				jsonReply(openAIChatText)},
			logs: 2,
		},
		{
			name: "fallback/chat-stream",
			req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-solo","messages":[{"role":"user","content":"hi"}],` +
				`"stream":true,"num_retries":0}`},
			replies: []reply{errorReply(http.StatusInternalServerError, openAIError500, nil),
				streamReply(openAIChatStream)},
			logs: 2,
		},
		{
			// a request may ask for the provider's model name
			name:    "model/raw-name",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"router-order","input":"hi","litellm_metadata":{"_complexity_router_return_raw_model_name":true}}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "model/raw-name-stream",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"router-cut-claude","max_tokens":20,"stream":true,"messages":[{"role":"user","content":"hi"}],"litellm_metadata":{"_complexity_router_return_raw_model_name":true}}`},
			replies: []reply{streamReply(anthropicStreamBackup)},
			logs:    1,
		},
		{
			// the chunks Azure names a model in, and those LiteLLM's stream wrapper names it in
			name:    "model/raw-name-azure-chat-stream",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-azure","messages":[{"role":"user","content":"hi"}],"stream":true,"stream_options":{"include_usage":true},"litellm_metadata":{"_complexity_router_return_raw_model_name":true}}`},
			replies: []reply{streamReply(azureChatStream)},
			logs:    1,
		},
	})
}
