//go:build compat

package compat_test

import (
	"fmt"
	"net/http"
	"testing"
)

// chatChunk is a chunk of an OpenAI Chat Completions stream with choices and, after them, more.
func chatChunk(choices, more string) string {
	return `data: {"id":"chatcmpl-oa-4","object":"chat.completion.chunk","created":1765000000,"model":"gpt-4o-mini-2024-07-18","choices":[` +
		choices + `]` + more + "}\n\n"
}

// choiceOf is the choice index of a chunk, with its delta and finish_reason (JSON).
func choiceOf(index int, delta, finish string) string {
	return fmt.Sprintf(`{"index":%d,"delta":%s,"finish_reason":%s}`, index, delta, finish)
}

// chatDelta is a chunk of the first choice.
func chatDelta(delta, finish string) string { return chatChunk(choiceOf(0, delta, finish), "") }

// The events of converseStream around its text.
var (
	converseStart    = sse(`messageStart`, `{"role":"assistant","p":"abc"}`)
	converseStop     = sse(`messageStop`, `{"stopReason":"end_turn","p":"a"}`)
	converseMetadata = sse(`metadata`, `{"usage":{"inputTokens":12,"outputTokens":5,"totalTokens":17},"metrics":{"latencyMs":321},"p":"ab"}`)
)

func converseReply(events string) reply {
	return reply{Status: http.StatusOK, ContentType: converseStreamType, Body: events}
}

// TestChatStreamShape compares what the client gets of a Chat Completions stream whose chunks are not
// OpenAI's usual ones, and the usage LiteLLM counts where the provider does not report it.
func TestChatStreamShape(t *testing.T) {
	const done = "data: [DONE]\n\n"
	role, text := chatDelta(`{"role":"assistant","content":""}`, "null"), chatDelta(`{"content":"Hello"}`, "null")
	stop := chatDelta(`{}`, `"stop"`)
	usage := chatChunk("", `,"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17}`)
	call := chatDelta(`{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"f","arguments":""}}]}`, "null") +
		chatDelta(`{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}`, "null")
	reasoning := chatDelta(`{"reasoning_content":"let me think"}`, "null")
	two := chatChunk(choiceOf(0, `{"role":"assistant","content":"a"}`, "null")+","+choiceOf(1, `{"role":"assistant","content":"b"}`, "null"), "")

	pr := mainPair(t)
	var cases []compatCase
	add := func(name, model string, r reply, logs int) {
		for suffix, opts := range map[string]string{"": "", "/usage": `,"stream_options":{"include_usage":true}`} {
			cases = append(cases, compatCase{
				name:    name + suffix,
				req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"` + model + `","messages":[{"role":"user","content":"Say hello"}],"stream":true` + opts + `}`},
				replies: []reply{r}, logs: logs,
			})
		}
	}
	for name, stream := range map[string]string{
		"finish/with-text":     role + chatDelta(`{"content":"Hello"}`, `"stop"`) + usage,
		"finish/with-role":     chatDelta(`{"role":"assistant","content":""}`, `"stop"`) + usage,
		"finish/with-usage":    role + text + chatChunk(choiceOf(0, "{}", `"stop"`), `,"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17}`),
		"finish/twice":         role + text + stop + stop + usage,
		"finish/then-text":     role + text + stop + text + usage,
		"finish/unknown":       role + text + chatDelta(`{}`, `"eos"`) + usage,
		"finish/tool-stop":     role + call + stop + usage,
		"empty-chunks":         role + text + chatDelta(`{}`, "null") + chatDelta(`{"content":""}`, "null") + stop + usage,
		"refusal":              role + chatDelta(`{"refusal":"no"}`, "null") + stop + usage,
		"tool-call":            role + call + chatDelta(`{}`, `"tool_calls"`) + usage,
		"two-choices":          two + chatChunk(choiceOf(0, "{}", `"stop"`), "") + chatChunk(choiceOf(1, "{}", `"length"`), "") + usage,
		"two-choices/one":      two + chatChunk(choiceOf(0, "{}", `"stop"`)+","+choiceOf(1, "{}", `"length"`), "") + usage,
		"no-usage/text":        role + text + stop,
		"no-usage/reasoning":   role + reasoning + text + stop,
		"no-usage/no-text":     role + stop,
		"usage/no-prompt":      role + text + stop + chatChunk("", `,"usage":{"completion_tokens":5}`),
		"usage/with-reasoning": role + reasoning + text + stop + usage,
	} {
		add("openai/"+name, "gpt-mini-chat", streamReply(stream+done), 1)
	}
	for name, stream := range map[string]string{
		"no-usage":        cutStream(converseStream, 5, ""),
		"finish/no-text":  converseStart + converseStop + converseMetadata,
		"finish/only":     converseStop,
		"no-finish/usage": cutStream(converseStream, 4, ""),
	} {
		add("bedrock-nova/"+name, "nova-bedrock", converseReply(stream), 1)
	}
	pr.runCases(t, cases)
}

// TestChatStreamEnd compares a Chat Completions stream that ends early or fails: before its first chunk,
// when it is an attempt that failed; before it generated anything, when a fallback takes over; and later.
func TestChatStreamEnd(t *testing.T) {
	const (
		done     = "data: [DONE]\n\n"
		drop     = streamDrop + "\n\n"
		boom     = `data: {"error":{"message":"boom","type":"server_error"}}` + "\n\n"
		slow     = `data: {"error":{"message":"slow down","type":"requests","code":"rate_limit_exceeded"}}` + "\n\n"
		coded    = `data: {"error":{"message":"slow down","type":"requests","code":429}}` + "\n\n"
		filtered = `data: {"id":"","object":"","created":0,"model":"","choices":[],"prompt_filter_results":[{"prompt_index":0,"content_filter_results":{}}]}` + "\n\n"
		usage    = `"stream_options":{"include_usage":true}`
		throttle = "event: exception:throttlingException\ndata: {\"message\":\"slow down\"}\n\n"
		invalid  = "event: exception:validationException\ndata: {\"message\":\"bad\"}\n\n"
	)
	role, text := chatDelta(`{"role":"assistant","content":""}`, "null"), chatDelta(`{"content":"Hello"}`, "null")
	stop, reasoning := chatDelta(`{}`, `"stop"`), chatDelta(`{"reasoning_content":"let me think"}`, "null")
	ok, converseOK := streamReply(openAIChatStream), converseReply(converseStream)
	began, first := streamReply(role+drop), streamReply(boom)
	refused, converseRefused := serverError, reply{Status: http.StatusInternalServerError, Body: `{"message":"boom"}`}
	const toNova, toAzure = `"num_retries":0,"fallbacks":["nova-bedrock"]`, `"num_retries":0,"fallbacks":["gpt-azure"]`
	const toBoth, retried = `"num_retries":0,"fallbacks":["gpt-azure","nova-bedrock"]`, `"num_retries":2`

	pr := mainPair(t)
	var cases []compatCase
	add := func(name, model, params string, logs int, replies ...reply) {
		if params != "" {
			params = "," + params
		}
		cases = append(cases, compatCase{
			name:    name,
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"` + model + `","messages":[{"role":"user","content":"Say hello"}],"stream":true` + params + `}`},
			replies: replies, logs: logs,
		})
	}
	const mini, azure, nova = "gpt-mini-chat", "gpt-azure", "nova-bedrock"

	add("empty", mini, usage, 0, streamReply(done))
	add("early/role", mini, "", 1, streamReply(role))
	add("early/text", mini, "", 1, streamReply(role+text+done))
	add("dropped/text", mini, "", 1, streamReply(role+text+drop))
	add("dropped/reasoning", mini, toNova, 1, streamReply(role+reasoning+drop))
	add("dropped/finished", mini, "", 1, streamReply(role+text+stop+drop))
	add("error/role", mini, "", 1, streamReply(role+slow))
	add("unreadable", mini, "", 1, streamReply(role+text+"data: {bad\n\n"))
	add("bedrock-nova/early/start", nova, "", 0, converseReply(converseStart))
	add("bedrock-nova/dropped/text", nova, "", 1, converseReply(cutStream(converseStream, 2, streamDrop)))
	add("bedrock-nova/dropped/finished", nova, "", 1, converseReply(cutStream(converseStream, 5, streamDrop)))
	add("bedrock-nova/exception/text", nova, `"num_retries":0,"fallbacks":["gpt-mini-chat"]`, 1, converseReply(cutStream(converseStream, 2, invalid)))

	// before the first chunk: retried and sent to a fallback as a refusal, each logged
	add("first/error/retried", mini, retried, 2, first, ok)
	add("first/error/spent", mini, retried, 3, first, first, first)
	add("first/error/code", mini, `"num_retries":0`, 1, streamReply(coded))
	add("first/error/fallback", mini, toNova, 2, first, converseOK)
	add("first/dropped/retried", mini, retried, 2, streamReply(drop), ok)
	add("first/usage-alone", mini, `"num_retries":0`, 1, streamReply(chatChunk("", `,"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17}`)+done))
	add("first/after-refusal", mini, retried, 2, refused, first, ok)
	add("bedrock-nova/first/empty", nova, `"num_retries":1`, 2, converseReply(""), converseReply(""))
	add("bedrock-nova/first/throttled", nova, retried, 2, converseReply(throttle), converseOK)
	add("bedrock-nova/first/invalid", nova, retried, 1, converseReply(invalid))
	add("bedrock-nova/first/dropped", nova, `"num_retries":0,"fallbacks":["gpt-mini-chat"]`, 2, converseReply(converseStart+drop), ok)

	// after it, a fallback takes over what the client already got
	add("fallback/dropped", mini, toNova, 2, began, converseOK)
	add("fallback/dropped/usage", mini, toAzure+","+usage, 2, began, streamReply(azureChatStream))
	add("fallback/not-retried", mini, `"num_retries":2,"fallbacks":["nova-bedrock"]`, 2, began, converseOK)
	add("fallback/error", mini, toNova, 2, streamReply(role+slow), converseOK)
	add("fallback/early", mini, toNova, 2, streamReply(role), converseOK)
	add("fallback/refused", mini, toNova, 2, began, converseRefused)
	add("fallback/fails-too", mini, toAzure, 2, began, began)
	add("fallback/fails-first", mini, toAzure, 2, began, first)
	add("fallback/second", mini, toBoth, 3, began, began, converseOK)
	add("fallback/second-after-refusal", mini, toBoth, 3, began, refused, converseOK)
	add("fallback/of-a-fallback", mini, toBoth, 2, refused, began, converseOK)

	// a chunk the client does not get (Azure's prompt filter results) is the first too
	add("azure/filtered/dropped", azure, retried, 1, streamReply(filtered+drop))
	add("azure/filtered/dropped/usage", azure, retried+","+usage, 1, streamReply(filtered+drop))
	add("azure/filtered/early", azure, "", 1, streamReply(filtered+done))
	add("azure/filtered/fallback", azure, toNova, 2, streamReply(filtered+drop), converseOK)
	add("azure/filtered/fallback-refused", azure, toNova, 2, streamReply(filtered+drop), converseRefused)
	pr.runCases(t, cases)
}
