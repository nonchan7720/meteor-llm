//go:build compat

package compat_test

import "testing"

// TestLeftOut compares the calls to deployments with a setting that YAML reads as another type than it must be:
// the ones left out of the model_list, the ones no call reaches, and the ones that are served and whose calls
// fail before they are sent.
func TestLeftOut(t *testing.T) {
	pr := mainPair(t)
	const (
		messages  = `,"max_tokens":20,"messages":[{"role":"user","content":"hi"}]}`
		chat      = `,"messages":[{"role":"user","content":"hi"}]}`
		responses = `,"input":"hi"}`
	)
	call := func(path, model, rest string) clientRequest {
		return clientRequest{Path: path, Body: `{"model":"` + model + `"` + rest}
	}
	pr.runCases(t, []compatCase{
		{name: "alone/responses", req: call("/v1/responses", "router-left-out", responses), logs: 1},
		{name: "alone/chat", req: call("/v1/chat/completions", "router-left-out", chat), logs: 1},
		{name: "alone/messages", req: call("/v1/messages", "router-left-out", messages), logs: 1},
		{name: "alone/stream", req: call("/v1/messages", "router-left-out", `,"stream":true`+messages), logs: 1},
		{name: "alone/no-messages", req: call("/v1/chat/completions", "router-left-out", `}`), logs: 1},
		{name: "alone/request-fallback", req: call("/v1/responses", "router-left-out", `,"fallbacks":["router-backup"]`+responses), replies: []reply{jsonReply(openAIText)}, logs: 2},
		{name: "next-to-one", req: call("/v1/responses", "router-left-out-one", responses), replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "fallback/configured", req: call("/v1/responses", "router-left-out-fallback", responses), replies: []reply{jsonReply(openAIText)}, logs: 2},
		{name: "known/true", req: call("/v1/responses", "true", responses), logs: 1},
		{name: "header/openai/responses", req: call("/v1/responses", "router-header-openai", `,"temperature":1,"num_retries":0`+responses), logs: 1},
		{name: "header/openai/messages", req: call("/v1/messages", "router-header-openai", `,"num_retries":0`+messages), logs: 1},
		{name: "header/azure/chat", req: call("/v1/chat/completions", "router-header-azure", `,"num_retries":0`+chat), logs: 1},
		{name: "header/azure/responses", req: call("/v1/responses", "router-header-azure", `,"temperature":1,"num_retries":0`+responses), logs: 1},
		{name: "header/anthropic/messages", req: call("/v1/messages", "router-header-claude", messages), logs: 1},
		{name: "header/anthropic/responses", req: call("/v1/responses", "router-header-claude", `,"temperature":1,"num_retries":0`+responses), logs: 1},
		{name: "header/azure/messages", req: call("/v1/messages", "router-header-azure", `,"num_retries":0`+messages), logs: 1},
		{name: "header/anthropic/date", req: call("/v1/messages", "router-header-claude-date", messages), logs: 1},
		{name: "header/converse/chat", req: call("/v1/chat/completions", "router-header-converse", `,"num_retries":0`+chat), logs: 1},
		{name: "header/converse/messages", req: call("/v1/messages", "router-header-converse", `,"num_retries":0`+messages), logs: 1},
		{name: "header/converse/responses", req: call("/v1/responses", "router-header-converse", `,"temperature":1,"num_retries":0`+responses), logs: 1},
		{name: "header-name/chat", req: call("/v1/chat/completions", "router-header-name", `,"num_retries":0`+chat), logs: 1},
		{name: "header-name/messages", req: call("/v1/messages", "router-header-name", `,"num_retries":0`+messages), logs: 1},
		{name: "header-name/responses", req: call("/v1/responses", "router-header-name", `,"temperature":1,"num_retries":0`+responses), logs: 1},
		{name: "header-name/azure/chat", req: call("/v1/chat/completions", "router-header-name-azure", `,"num_retries":0`+chat), logs: 1},
		{name: "header-name/azure/messages", req: call("/v1/messages", "router-header-name-azure", `,"num_retries":0`+messages), logs: 1},
		{name: "header-name/azure/responses", req: call("/v1/responses", "router-header-name-azure", `,"temperature":1,"num_retries":0`+responses), logs: 1},
		{name: "header-name/anthropic/messages", req: call("/v1/messages", "router-header-name-claude", `,"num_retries":0`+messages), logs: 1},
		{name: "header-name/anthropic/responses", req: call("/v1/responses", "router-header-name-claude", `,"temperature":1,"num_retries":0`+responses), logs: 1},
		{name: "headers-list/messages", req: call("/v1/messages", "router-header-list", `,"num_retries":0`+messages), logs: 1},
		{name: "headers-list/responses", req: call("/v1/responses", "router-header-list", `,"temperature":1,"num_retries":0`+responses), logs: 1},
		{name: "base-model/openai/chat", req: call("/v1/chat/completions", "router-base-model-openai", `,"num_retries":0`+chat), logs: 1},
		{name: "base-model/openai/responses", req: call("/v1/responses", "router-base-model-openai", responses), replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "base-model/anthropic/responses", req: call("/v1/responses", "router-base-model-claude", `,"temperature":1,"num_retries":0`+responses), logs: 1},
		{name: "base-model/azure/chat", req: call("/v1/chat/completions", "router-base-model-azure", `,"num_retries":0`+chat), logs: 1},
		{name: "base-model/azure/messages", req: call("/v1/messages", "router-base-model-azure", `,"num_retries":0`+messages), logs: 1},
		{name: "base-model/converse/chat", req: call("/v1/chat/completions", "router-base-model-converse", `,"num_retries":0`+chat), logs: 1},
		{name: "base-model/converse/messages", req: call("/v1/messages", "router-base-model-converse", `,"num_retries":0`+messages), logs: 1},
		{name: "base-model/converse/responses", req: call("/v1/responses", "router-base-model-converse", `,"num_retries":0`+responses), logs: 1},
		{name: "header-name/converse/chat", req: call("/v1/chat/completions", "router-header-name-converse", `,"num_retries":0`+chat), logs: 1},
		{name: "headers-list/azure/chat", req: call("/v1/chat/completions", "router-header-list-azure", `,"num_retries":0`+chat), logs: 1},
		{name: "header-name/converse/messages", req: call("/v1/messages", "router-header-name-converse", `,"num_retries":0`+messages), logs: 1},
		{name: "headers-list/anthropic/messages", req: call("/v1/messages", "router-header-list-claude", `,"num_retries":0`+messages), logs: 1},
		{name: "headers-list/azure/messages", req: call("/v1/messages", "router-header-list-azure", `,"num_retries":0`+messages), logs: 1},
		{name: "header-name/converse/responses", req: call("/v1/responses", "router-header-name-converse", `,"temperature":1,"num_retries":0`+responses), logs: 1},
		{name: "headers-list/anthropic/responses", req: call("/v1/responses", "router-header-list-claude", `,"num_retries":0`+responses), logs: 1},
		{name: "headers-list/azure/responses", req: call("/v1/responses", "router-header-list-azure", `,"num_retries":0`+responses), logs: 1},
		{name: "header/invoke/messages", req: call("/v1/messages", "router-header-invoke", `,"num_retries":0`+messages), logs: 1},
		{name: "headers-list/chat", req: call("/v1/chat/completions", "router-header-list", `,"num_retries":0`+chat), logs: 1},
		{name: "header/azure/messages-stream", req: call("/v1/messages", "router-header-azure", `,"stream":true,"num_retries":0`+messages), logs: 1},
		{name: "header/openai/messages-stream", req: call("/v1/messages", "router-header-openai", `,"stream":true,"num_retries":0`+messages), logs: 1},
		{name: "header/azure/chat-stream", req: call("/v1/chat/completions", "router-header-azure", `,"stream":true,"num_retries":0`+chat), logs: 1},
		{name: "headers-empty/openai/chat", req: call("/v1/chat/completions", "router-headers-empty-openai", `,"num_retries":0`+chat), logs: 1},
		{name: "headers-empty/openai/responses", req: call("/v1/responses", "router-headers-empty-openai", `,"num_retries":0`+responses), replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "headers-zero/openai/responses", req: call("/v1/responses", "router-headers-zero-openai", `,"num_retries":0`+responses), replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "headers-empty/azure/chat", req: call("/v1/chat/completions", "router-headers-empty-azure", `,"num_retries":0`+chat), replies: []reply{jsonReply(azureChatText)}, logs: 1},
		{name: "headers-zero/azure/chat", req: call("/v1/chat/completions", "router-headers-zero-azure", `,"num_retries":0`+chat), logs: 1},
		{name: "headers-empty/anthropic/messages", req: call("/v1/messages", "router-headers-empty-claude", `,"num_retries":0`+messages), logs: 1},
		{name: "headers-zero/converse/messages", req: call("/v1/messages", "router-headers-zero-converse", `,"num_retries":0`+messages), logs: 1},
		{name: "headers-zero/converse/chat", req: call("/v1/chat/completions", "router-headers-zero-converse", `,"num_retries":0`+chat), logs: 1},
		{name: "header/converse/chat-stream", req: call("/v1/chat/completions", "router-header-converse", `,"stream":true,"num_retries":0`+chat), logs: 1},
		{name: "header/openai/responses-stream", req: call("/v1/responses", "router-header-openai", `,"stream":true,"num_retries":0`+responses), logs: 1},
		{name: "fallback/none", req: call("/v1/responses", "router-left-out", `,"fallbacks":["router-left-out-two"]`+responses), logs: 1},
		{name: "header/openai/chat", req: call("/v1/chat/completions", "router-header-openai", `,"num_retries":0`+chat), logs: 1},
		{name: "fallback/chat", req: call("/v1/chat/completions", "router-left-out-fallback", chat), replies: []reply{jsonReply(openAIChatText)}, logs: 2},
		{name: "fallback/messages", req: call("/v1/messages", "router-left-out", `,"fallbacks":["claude-native"]`+messages), replies: []reply{jsonReply(anthropicText)}, logs: 2},
		// over two groups without deployments: the answer is compared. LiteLLM's row of the refusal names the
		// group asked for in one run and the deployment that then served the call in the next
		{name: "fallback/chain", req: call("/v1/responses", "router-left-out", `,"fallbacks":["router-left-out-two","router-backup"]`+responses), replies: []reply{jsonReply(openAIText)}, drain: map[string]int{"litellm": 2, "meteor-llm": 2}},
		{name: "fallback/configured-chain", req: call("/v1/responses", "router-left-out-three", responses), replies: []reply{jsonReply(openAIText)}, drain: map[string]int{"litellm": 2, "meteor-llm": 2}},
		{name: "environment", req: call("/v1/responses", "router-environment", responses), replies: []reply{jsonReply(openAIText)}, logs: 1},
	})
}
