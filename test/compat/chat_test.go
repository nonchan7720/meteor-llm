//go:build compat

package compat_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// chatWeatherTool is the weather tool in the Chat Completions API's shape.
const chatWeatherTool = `{"type":"function","function":{"name":"get_weather","description":"Get the weather of a city",` +
	`"parameters":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}}`

// OpenAI's Chat Completions answers, as api.openai.com sends them.
const (
	openAIChatText = `{"id":"chatcmpl-oa-1","object":"chat.completion","created":1765000000,"model":"gpt-4o-mini-2024-07-18",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"Hello from upstream.","refusal":null,"annotations":[]},"logprobs":null,"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17,"prompt_tokens_details":{"cached_tokens":0,"audio_tokens":0},` +
		`"completion_tokens_details":{"reasoning_tokens":0,"audio_tokens":0,"accepted_prediction_tokens":0,"rejected_prediction_tokens":0}},` +
		`"service_tier":"default","system_fingerprint":"fp_oa"}`
	openAIChatToolCall = `{"id":"chatcmpl-oa-2","object":"chat.completion","created":1765000000,"model":"gpt-4o-mini-2024-07-18",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_oa_1","type":"function",` +
		`"function":{"name":"get_weather","arguments":"{\"city\":\"Tokyo\"}"}}],"refusal":null,"annotations":[]},"logprobs":null,"finish_reason":"tool_calls"}],` +
		`"usage":{"prompt_tokens":40,"completion_tokens":15,"total_tokens":55,"prompt_tokens_details":{"cached_tokens":0,"audio_tokens":0},` +
		`"completion_tokens_details":{"reasoning_tokens":0,"audio_tokens":0,"accepted_prediction_tokens":0,"rejected_prediction_tokens":0}},` +
		`"service_tier":"default","system_fingerprint":"fp_oa"}`
	openAIChatError400 = `{"error":{"message":"Unsupported value: 'temperature' does not support 0.2 with this model.","type":"invalid_request_error",` +
		`"param":"temperature","code":"unsupported_value"}}`
)

// openAIChatStream is OpenAI's stream of a call that asked for its usage: every chunk names it,
// null until the last.
var openAIChatStream = "" +
	`data: {"id":"chatcmpl-oa-3","object":"chat.completion.chunk","created":1765000000,"model":"gpt-4o-mini-2024-07-18","service_tier":"default","system_fingerprint":"fp_oa","choices":[{"index":0,"delta":{"role":"assistant","content":"","refusal":null},"logprobs":null,"finish_reason":null}],"usage":null}` + "\n\n" +
	`data: {"id":"chatcmpl-oa-3","object":"chat.completion.chunk","created":1765000000,"model":"gpt-4o-mini-2024-07-18","service_tier":"default","system_fingerprint":"fp_oa","choices":[{"index":0,"delta":{"content":"Hello"},"logprobs":null,"finish_reason":null}],"usage":null}` + "\n\n" +
	`data: {"id":"chatcmpl-oa-3","object":"chat.completion.chunk","created":1765000000,"model":"gpt-4o-mini-2024-07-18","service_tier":"default","system_fingerprint":"fp_oa","choices":[{"index":0,"delta":{"content":" from upstream."},"logprobs":null,"finish_reason":null}],"usage":null}` + "\n\n" +
	`data: {"id":"chatcmpl-oa-3","object":"chat.completion.chunk","created":1765000000,"model":"gpt-4o-mini-2024-07-18","service_tier":"default","system_fingerprint":"fp_oa","choices":[{"index":0,"delta":{},"logprobs":null,"finish_reason":"stop"}],"usage":null}` + "\n\n" +
	`data: {"id":"chatcmpl-oa-3","object":"chat.completion.chunk","created":1765000000,"model":"gpt-4o-mini-2024-07-18","service_tier":"default","system_fingerprint":"fp_oa","choices":[],"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17,"prompt_tokens_details":{"cached_tokens":0,"audio_tokens":0},"completion_tokens_details":{"reasoning_tokens":0,"audio_tokens":0,"accepted_prediction_tokens":0,"rejected_prediction_tokens":0}}}` + "\n\n" +
	"data: [DONE]\n\n"

// uncounted is the Chat Completions stream r without the usage it ends with.
func uncounted(r reply) reply {
	events := strings.SplitAfter(r.Body, "\n\n")
	return streamReply(strings.Join(slices.DeleteFunc(events, func(ev string) bool { return strings.Contains(ev, `"usage":{`) }), ""))
}

// TestChatCompletions sends the Chat Completions API (POST /v1/chat/completions) to deployments of
// each provider meteor-llm serves it on, as litellm.completion sends it: OpenAI's and Azure OpenAI's
// Chat Completions, and Bedrock's Converse. What reaches the upstream, the answer and its log are compared
// with LiteLLM's.
func TestChatCompletions(t *testing.T) {
	pr := mainPair(t)
	pr.runCases(t, []compatCase{
		{
			name: "openai/text",
			req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-mini-chat","messages":[` +
				`{"role":"system","content":"Be brief"},{"role":"user","content":"Say hello"}],"temperature":0.2,"max_tokens":256}`},
			replies: []reply{jsonReply(openAIChatText)},
			logs:    1,
		},
		{
			name:    "openai/unknown-model-config",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-native","messages":[{"role":"developer","content":"Be brief"},{"role":"user","content":"Say hello"}],"max_tokens":64}`},
			replies: []reply{jsonReply(openAIChatText)},
			logs:    1,
		},
		{
			name:    "openai/stream",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-mini-chat","messages":[{"role":"user","content":"Say hello"}],"stream":true,"stream_options":{"include_usage":true}}`},
			replies: []reply{streamReply(openAIChatStream)},
			logs:    1,
		},
		{
			name:    "openai/stream-without-usage",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-mini-chat","messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(openAIChatStream)},
			logs:    1,
		},
		{
			name:    "openai/stream-uncounted",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-mini-chat","messages":[{"role":"user","content":"Say hello"}],"stream":true,"stream_options":{"include_usage":true}}`},
			replies: []reply{uncounted(streamReply(openAIChatStream))},
			logs:    1,
		},
		{
			name: "openai/stream-uncounted-tools",
			req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-mini-chat","messages":[{"role":"system","content":"Be brief"},{"role":"user","content":"Weather?"}],` +
				`"tools":[` + chatWeatherTool + `],"stream":true,"stream_options":{"include_usage":true}}`},
			replies: []reply{uncounted(chatEvents(obj{"content": "Let me see.", "reasoning_content": "They ask for the weather.", "tool_calls": []any{
				obj{"id": "c1", "type": "function", "function": obj{"name": "get_weather", "arguments": `{"city":"東京 <&>"}`}},
				obj{"id": "c2", "type": "function", "function": obj{"name": "now", "arguments": ""}}}}))},
			logs: 1,
		},
		{
			name:    "openai/stream-uncounted-unasked",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-mini-chat","messages":[{"role":"user","content":"Weather?"}],"stream":true}`},
			replies: []reply{uncounted(chatEvents(obj{"tool_calls": []any{obj{"id": "c1", "type": "function", "function": obj{"name": "f", "arguments": "{}"}}}}))},
			logs:    1,
		},
		{
			name: "openai/tool-call",
			req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-mini-chat","messages":[{"role":"user","content":"Weather in Tokyo?"}],` +
				`"tools":[` + chatWeatherTool + `],"tool_choice":"auto","parallel_tool_calls":false}`},
			replies: []reply{jsonReply(openAIChatToolCall)},
			logs:    1,
		},
		{
			name:    "openai/upstream-400",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-mini-chat","messages":[{"role":"user","content":"hi"}],"temperature":0.2}`},
			replies: []reply{errorReply(http.StatusBadRequest, openAIChatError400, nil)},
			logs:    1,
		},
		{
			name: "openai/unsupported-param",
			req:  clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-mini-chat","messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":1024}}`},
			logs: 1,
		},
		{
			name: "azure/text",
			req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-azure","messages":[` +
				`{"role":"system","content":"Be brief"},{"role":"user","content":"Say hello"}],"temperature":0.2,"max_tokens":256}`},
			replies: []reply{jsonReply(azureChatText)},
			logs:    1,
		},
		{
			name:    "azure/no-v1-prefix",
			req:     clientRequest{Path: "/chat/completions", Body: `{"model":"gpt-azure-chat-v1","messages":[{"role":"user","content":"Say hello"}]}`},
			replies: []reply{jsonReply(azureChatText)},
			logs:    1,
		},
		{
			name:    "azure/stream",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-azure","messages":[{"role":"user","content":"Say hello"}],"stream":true,"stream_options":{"include_usage":true}}`},
			replies: []reply{streamReply(azureChatStream)},
			logs:    1,
		},
		{
			name: "azure/tool-call",
			req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-azure","messages":[{"role":"user","content":"Weather in Tokyo?"}],` +
				`"tools":[` + chatWeatherTool + `],"tool_choice":"auto"}`},
			replies: []reply{jsonReply(azureChatToolCall)},
			logs:    1,
		},
		{
			name: "azure/tool-round-trip",
			req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-azure","tools":[` + chatWeatherTool + `],"messages":[` +
				`{"role":"user","content":"Weather in Tokyo?"},` +
				`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Tokyo\"}"}}]},` +
				`{"role":"tool","tool_call_id":"call_1","content":"Sunny"}]}`},
			replies: []reply{jsonReply(azureChatText)},
			logs:    1,
		},
		{
			name:    "azure/upstream-400",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-azure","messages":[{"role":"user","content":"hi"}],"temperature":0.2}`},
			replies: []reply{errorReply(http.StatusBadRequest, azureChatError400, nil)},
			logs:    1,
		},
		{
			name:    "azure/unsupported-param",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-azure","messages":[{"role":"user","content":"hi"}],"thinking":{"type":"enabled","budget_tokens":1024}}`},
			replies: []reply{jsonReply(azureChatText)},
			logs:    1,
		},
		{
			name:    "bedrock-nova/text",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"nova-bedrock","messages":[{"role":"system","content":"Be brief"},{"role":"user","content":"Say hello"}],"top_p":0.9}`},
			replies: []reply{jsonReply(converseText)},
			logs:    1,
		},
		{
			name:    "bedrock-claude/text",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"claude-bedrock","messages":[{"role":"user","content":"Say hello"}],"max_tokens":256,"temperature":0.2}`},
			replies: []reply{jsonReply(converseText)},
			logs:    1,
		},
		{
			name:    "bedrock-nova/stream",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"nova-bedrock","messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStream}},
			logs:    1,
		},
		{
			name:    "bedrock-nova/stream-usage",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"nova-bedrock","messages":[{"role":"user","content":"Say hello"}],"stream":true,"stream_options":{"include_usage":true}}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStream}},
			logs:    1,
		},
		{
			name: "bedrock-claude/tool-call",
			req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"claude-bedrock","messages":[{"role":"user","content":"Weather in Tokyo?"}],` +
				`"tools":[` + chatWeatherTool + `],"tool_choice":"auto"}`},
			replies: []reply{jsonReply(converseToolUse)},
			logs:    1,
		},
		{
			name:    "bedrock-nova/stream-tool",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"nova-bedrock","messages":[{"role":"user","content":"Weather in Tokyo?"}],"tools":[` + chatWeatherTool + `],"stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamToolUse}},
			logs:    1,
		},
		{
			name:    "bedrock-nova/upstream-400",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"nova-bedrock","messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{errorReply(http.StatusBadRequest, converseError400, bedrockErrorType("ValidationException"))},
			logs:    1,
		},
		{
			name:    "bedrock-nova/stream-exception",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"nova-bedrock","messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamThrottled}},
			logs:    1,
		},
		{
			name:    "bedrock-nova/stream-error-frame",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"nova-bedrock","messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0}`},
			replies: []reply{{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStreamErrorFrame}},
			logs:    1,
		},
		{
			name:    "azure/stream-without-usage",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-azure","messages":[{"role":"user","content":"Say hello"}],"stream":true}`},
			replies: []reply{streamReply(azureChatStream)},
			logs:    1,
		},
		{
			name: "azure/metadata",
			req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-azure","messages":[{"role":"user","content":"Say hello"}],` +
				`"metadata":{"project":"p1"},"user":"u1"}`},
			replies: []reply{jsonReply(azureChatText)},
			logs:    1,
		},
		{
			name: "unknown-model",
			req:  clientRequest{Path: "/v1/chat/completions", Body: `{"model":"no-such-model","messages":[{"role":"user","content":"hi"}]}`},
			logs: 1,
		},
		{
			name: "no-messages",
			req:  clientRequest{Path: "/v1/chat/completions", Body: `{"model":"gpt-azure"}`},
			logs: 1,
		},
	})
}
