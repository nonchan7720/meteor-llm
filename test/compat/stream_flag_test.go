//go:build compat

package compat_test

import "testing"

// TestStreamFlag compares the stream flag the provider gets for a call that does not stream, of a client
// that says so, that sends null and that says nothing: LiteLLM sends false, or no flag, as the provider's
// transformation has it.
func TestStreamFlag(t *testing.T) {
	pr := mainPair(t)
	const input, messages = `"input":"hi"`, `"max_tokens":64,"messages":[{"role":"user","content":"hi"}]`
	var cases []compatCase
	for _, d := range []struct{ name, path, model, body, reply string }{
		{"messages-anthropic", "/v1/messages", "claude-native", messages, anthropicText},
		{"responses-openai", "/v1/responses", "gpt-native", input, openAIText},
		{"responses-azure", "/v1/responses", "gpt-azure-v1", input, openAIText},
		{"responses-anthropic", "/v1/responses", "claude-native", input, anthropicText},
		{"chat-openai", "/v1/chat/completions", "gpt-mini-chat", messages, openAIChatText},
		{"chat-azure", "/v1/chat/completions", "gpt-azure", messages, azureChatText},
	} {
		for _, flag := range []struct{ name, field string }{{"none", ""}, {"false", `,"stream":false`}, {"null", `,"stream":null`}} {
			cases = append(cases, compatCase{
				name:    d.name + "/" + flag.name,
				req:     clientRequest{Path: d.path, Body: `{"model":"` + d.model + `",` + d.body + flag.field + `}`},
				replies: []reply{jsonReply(d.reply)},
				logs:    1,
			})
		}
	}
	// every other parameter that is null is left out too
	const nulls = `,"temperature":null,"top_p":null,"metadata":null,"tools":null,"tool_choice":null,"service_tier":null,"unknown":null`
	for _, d := range []struct{ name, path, model, body, reply string }{
		{"messages", "/v1/messages", "claude-native", messages + `,"system":null,"stop_sequences":null,"thinking":null,"top_k":null`, anthropicText},
		{"responses", "/v1/responses", "gpt-native", input + `,"instructions":null,"max_output_tokens":null,"reasoning":null,"store":null,"text":null,"user":null`, openAIText},
		{"chat", "/v1/chat/completions", "gpt-mini-chat", messages + `,"seed":null,"stop":null,"response_format":null`, openAIChatText},
	} {
		cases = append(cases, compatCase{
			name:    d.name + "/null-parameters",
			req:     clientRequest{Path: d.path, Body: `{"model":"` + d.model + `",` + d.body + nulls + `}`},
			replies: []reply{jsonReply(d.reply)},
			logs:    1,
		})
	}
	pr.runCases(t, cases)
}
