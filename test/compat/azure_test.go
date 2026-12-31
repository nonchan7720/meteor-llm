//go:build compat

package compat_test

import (
	"net/http"
	"regexp"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// Azure OpenAI's error responses, as its Responses API sends them.
const (
	azureError400 = `{"error":{"message":"Invalid value for 'temperature': must be at most 2.","type":"invalid_request_error","param":"temperature","code":"invalid_value"}}`
	azureError429 = `{"error":{"code":"429","message":"Requests to the Responses API have exceeded token rate limit of your current pricing tier. Please retry after 2 seconds."}}`
	azureContent  = `{"error":{"message":"The response was filtered due to the prompt triggering Azure OpenAI's content management policy.","type":null,"param":"prompt","code":"content_filter",` +
		`"status":400,"innererror":{"code":"ResponsibleAIPolicyViolation","content_filter_result":{"hate":{"filtered":true,"severity":"high"}}}}}`
)

// Azure OpenAI's Chat Completions answers, which the Messages API reaches it through.
const (
	azureChatText = `{"id":"chatcmpl-up-1","object":"chat.completion","created":1765000000,"model":"gpt-4.1-2025-04-14","system_fingerprint":"fp_1",` +
		`"prompt_filter_results":[{"prompt_index":0,"content_filter_results":{"hate":{"filtered":false,"severity":"safe"}}}],` +
		`"choices":[{"index":0,"finish_reason":"stop","logprobs":null,"content_filter_results":{"hate":{"filtered":false,"severity":"safe"}},` +
		`"message":{"role":"assistant","content":"Hello from upstream.","refusal":null,"annotations":[]}}],` +
		`"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}}`
	azureChatToolCall = `{"id":"chatcmpl-up-2","object":"chat.completion","created":1765000000,"model":"gpt-4.1-2025-04-14",` +
		`"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":null,` +
		`"tool_calls":[{"id":"call_up_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Tokyo\"}"}}]}}],` +
		`"usage":{"prompt_tokens":40,"completion_tokens":15,"total_tokens":55}}`
	azureChatError400 = `{"error":{"message":"Unsupported value: 'temperature' does not support 0.2 with this model.","type":"invalid_request_error","param":"temperature","code":"unsupported_value"}}`
)

// Azure's usage with details, some of them unknown, and with empty ones.
const (
	azureUsageDetails = `"usage":{"prompt_tokens":120,"completion_tokens":50,"total_tokens":180,"prompt_tokens_details":{"cached_tokens":40,"cache_write_tokens":30,"other_tokens":1},` +
		`"completion_tokens_details":{"reasoning_tokens":20,"accepted_prediction_tokens":0,"other_tokens":2}}`
	azureUsageEmpty = `"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17,"prompt_tokens_details":{},"completion_tokens_details":{}}`
)

// azureChatUsageOf is Azure's answer (whose usage comes last) with another usage.
func azureChatUsageOf(answer, usage string) string {
	return regexp.MustCompile(`"usage":[^\n]*`).ReplaceAllLiteralString(answer, usage+"}")
}

// azureChatStream is a streamed Chat Completions answer, its usage last (include_usage).
var azureChatStream = "" +
	`data: {"id":"","object":"","created":0,"model":"","choices":[],"prompt_filter_results":[{"prompt_index":0,"content_filter_results":{}}]}` + "\n\n" +
	`data: {"id":"chatcmpl-up-3","object":"chat.completion.chunk","created":1765000000,"model":"gpt-4.1-2025-04-14","choices":[{"index":0,"delta":{"role":"assistant","content":"","refusal":null},"finish_reason":null,"logprobs":null,"content_filter_results":{}}]}` + "\n\n" +
	`data: {"id":"chatcmpl-up-3","object":"chat.completion.chunk","created":1765000000,"model":"gpt-4.1-2025-04-14","choices":[{"index":0,"delta":{"content":"Hello"},"finish_reason":null,"logprobs":null,"content_filter_results":{}}]}` + "\n\n" +
	`data: {"id":"chatcmpl-up-3","object":"chat.completion.chunk","created":1765000000,"model":"gpt-4.1-2025-04-14","choices":[{"index":0,"delta":{"content":" from upstream."},"finish_reason":null,"logprobs":null,"content_filter_results":{}}]}` + "\n\n" +
	`data: {"id":"chatcmpl-up-3","object":"chat.completion.chunk","created":1765000000,"model":"gpt-4.1-2025-04-14","choices":[{"index":0,"delta":{},"finish_reason":"stop","logprobs":null,"content_filter_results":{}}]}` + "\n\n" +
	`data: {"id":"chatcmpl-up-3","object":"chat.completion.chunk","created":1765000000,"model":"gpt-4.1-2025-04-14","choices":[],"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17}}` + "\n\n" +
	"data: [DONE]\n\n"

// TestAzure sends both APIs to Azure OpenAI deployments: one with a key and a dated api-version
// (/openai/responses?api-version=...), one with an Entra ID token on the v1 API
// (/openai/v1/responses?api-version=preview). What reaches the upstream (its path, query, api-key or
// Authorization, and body) is compared with LiteLLM's, as is the answer and its log.
func TestAzure(t *testing.T) {
	pr := mainPair(t)
	pr.runCases(t, []compatCase{
		{
			name:    "responses/text",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-azure","input":"Say hello","instructions":"Be brief","temperature":0.2}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "responses/v1-entra-token",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-azure-v1","input":"Say hello"}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "responses/stream",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-azure","input":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(openAIStream)},
			logs:    1,
		},
		{
			name: "responses/function-call",
			logs: 1,
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-azure","input":"Weather in Tokyo?","tools":[` + weatherToolOpenAI + `],` +
				`"tool_choice":"auto"}`},
			replies: []reply{jsonReply(openAIFunctionCall)},
		},
		{
			// Azure refuses the status of an input message and of a reasoning item
			name: "responses/input-statuses",
			logs: 1,
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-azure","input":[` +
				`{"type":"message","role":"user","status":"completed","content":[{"type":"input_text","text":"Weather in Tokyo?"}]},` +
				`{"type":"reasoning","id":"rs_1","status":"completed","summary":[]},` +
				`{"type":"function_call","id":"fc_1","status":"completed","call_id":"call_1","name":"get_weather","arguments":"{\"city\":\"Tokyo\"}"},` +
				`{"type":"function_call_output","call_id":"call_1","output":"Sunny"}],"tools":[` + weatherToolOpenAI + `]}`},
			replies: []reply{jsonReply(openAIText)},
		},
		{
			name:    "responses/upstream-400",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-azure","input":"hi","temperature":5}`},
			replies: []reply{errorReply(http.StatusBadRequest, azureError400, nil)},
			logs:    1,
		},
		{
			name:    "responses/upstream-content-filter",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-azure","input":"hi"}`},
			replies: []reply{errorReply(http.StatusBadRequest, azureContent, nil)},
			logs:    1,
		},
		{
			name: "responses/upstream-429",
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-azure-v1","input":"hi"}`},
			// the router retries once
			replies: []reply{errorReply(http.StatusTooManyRequests, azureError429, map[string]string{"retry-after": "0"}),
				errorReply(http.StatusTooManyRequests, azureError429, map[string]string{"retry-after": "0"})},
			logs: 1,
		},
		{
			name: "responses/context-management",
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-azure","input":"hi",` +
				`"context_management":[{"type":"compaction","compact_threshold":1000}]}`},
			logs: 1,
		},
		{
			name: "responses/context-management-dropped",
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-azure","input":"hi","drop_params":true,` +
				`"context_management":[{"type":"compaction","compact_threshold":1000}]}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "responses/get",
			req:     clientRequest{Method: http.MethodGet, Path: "/v1/responses/" + llm.EncodeResponseID("azure", "gpt-azure", "resp_up_1")},
			replies: []reply{jsonReply(openAIText)},
			// LiteLLM answers a read of a stored response with the cost and retry headers of a call;
			// meteor-llm does not, for OpenAI's either (not Azure's own)
			allow: []string{"$.header.x-litellm-*"},
		},
		{
			// the Messages API reaches Azure through its Chat Completions, as LiteLLM sends it
			name:    "messages/text",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-azure","max_tokens":256,"system":"Be brief","messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(azureChatText)},
			logs:    1,
		},
		{
			name: "messages/chat-stream",
			req: clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-azure","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],` +
				`"stream":true}`},
			replies: []reply{streamReply(azureChatStream)},
			logs:    1,
		},
		{
			// the logged usage has the details Azure gave, as it gave them
			name:    "messages/chat-usage-details",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-azure","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(azureChatUsageOf(azureChatText, azureUsageDetails))},
			logs:    1,
		},
		{
			name:    "messages/chat-usage-empty-details",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-azure","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(azureChatUsageOf(azureChatText, azureUsageEmpty))},
			logs:    1,
		},
		{
			name:    "messages/chat-stream-usage-details",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-azure","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(azureChatUsageOf(azureChatStream, azureUsageDetails))},
			logs:    1,
		},
		{
			name:    "messages/chat-stream-usage-empty-details",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-azure","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(azureChatUsageOf(azureChatStream, azureUsageEmpty))},
			logs:    1,
		},
		{
			name: "messages/chat-v1-entra-token",
			req: clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-azure-chat-v1","max_tokens":256,"temperature":0.2,` +
				`"messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(azureChatText)},
			logs:    1,
		},
		{
			name:    "messages/chat-upstream-400",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-azure","max_tokens":256,"temperature":0.2,"messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{errorReply(http.StatusBadRequest, azureChatError400, nil)},
			logs:    1,
		},
		{
			// a model routed to the Responses API (responses/) reaches it, as LiteLLM's completion
			// bridges it
			name: "messages/stream",
			req: clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-azure-v1","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],` +
				`"stream":true}`},
			replies: []reply{streamReply(openAIStream)},
			logs:    1,
		},
		{
			name: "messages/tool-use",
			logs: 1,
			req: clientRequest{Path: "/v1/messages", Body: `{"model":"gpt-azure","max_tokens":256,"tools":[` + weatherToolAnthropic + `],` +
				`"messages":[{"role":"user","content":"Weather in Tokyo?"}]}`},
			replies: []reply{jsonReply(azureChatToolCall)},
		},
		// a model of Mistral or Cohere goes to api_base as OpenAI's own do, by the name azure/<model>
		{
			name:    "responses/azure-mistral",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"azure-mistral","input":"Say hello","instructions":"Be brief","temperature":0.2}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "chat/azure-mistral",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"azure-mistral","temperature":0.2,"top_k":3,"messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(openAIChatText)},
			logs:    1,
		},
		{
			name:    "messages/azure-mistral",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"azure-mistral","max_tokens":256,"system":"Be brief","messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "responses/azure-cohere",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"azure-cohere","input":"Say hello","instructions":"Be brief","temperature":0.2}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "chat/azure-cohere",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"azure-cohere","temperature":0.2,"top_k":3,"messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(openAIChatText)},
			logs:    1,
		},
		{
			name:    "messages/azure-cohere",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"azure-cohere","max_tokens":256,"system":"Be brief","messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name:    "chat/azure-mistral-stream",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"azure-mistral","stream":true,"messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{streamReply(openAIChatStream)},
			logs:    1,
		},
		{
			// sent: OpenAI's provider knows nothing of the model
			name:    "responses/azure-mistral-reasoning",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"azure-mistral","input":"hi","reasoning":{"effort":"low"},"max_output_tokens":5}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			name: "messages/azure-mistral-effort",
			req: clientRequest{Path: "/v1/messages", Body: `{"model":"azure-mistral","max_tokens":2048,"output_config":{"effort":"low"},` +
				`"thinking":{"type":"enabled","budget_tokens":1024},"messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{jsonReply(openAIText)},
			logs:    1,
		},
		{
			// a refusal of the Responses API is Azure's, by the model's name; the others are OpenAI's
			name:    "responses/azure-mistral-upstream-400",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"azure-mistral","input":"hi"}`},
			replies: []reply{errorReply(http.StatusBadRequest, azureError400, nil)},
			logs:    1,
		},
		{
			name:    "chat/azure-mistral-upstream-400",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"azure-mistral","messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{errorReply(http.StatusBadRequest, azureChatError400, nil)},
			logs:    1,
		},
		{
			name:    "messages/azure-mistral-upstream-400",
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"azure-mistral","max_tokens":256,"messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{errorReply(http.StatusBadRequest, openAIError400, nil)},
			logs:    1,
		},
	})
}
