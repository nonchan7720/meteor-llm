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
		{"messages-openai", "/v1/messages", "gpt-native", messages, openAIText},
		{"messages-azure", "/v1/messages", "gpt-azure", messages, azureChatText},
		{"messages-bedrock", "/v1/messages", "claude-bedrock", messages, anthropicText},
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
	pr.runCases(t, cases)
}
