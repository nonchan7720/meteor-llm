//go:build compat

package compat_test

import (
	"fmt"
	"testing"
)

// TestAnthropicBetas: the anthropic-beta header each provider is sent, made of the client's, of the
// deployment's extra_headers and of what the request uses.
func TestAnthropicBetas(t *testing.T) {
	pr := mainPair(t)
	const client = "zeta-client, effort-2025-11-24,context-1m-2025-08-07"
	of := func(name, path, body string, header map[string]string, r reply) compatCase {
		return compatCase{name: name, req: clientRequest{Path: path, Body: body, Header: header}, replies: []reply{r}, logs: 1}
	}
	native := func(name, fields string) compatCase {
		return of("messages/"+name, "/v1/messages", threadMessage("claude-native", fields), betas(client), jsonReply(anthropicText))
	}
	pr.runCases(t, []compatCase{
		native("compaction", `"compaction":{"type":"auto"}`),
		native("edits", `"context_management":{"edits":[{"type":"compact_20260112"},{"type":"clear_tool_uses_20250919"}]}`),
		native("output-format", `"output_config":{"format":{"type":"json_schema","schema":{"type":"object","properties":{},"additionalProperties":false}}}`),
		native("fast", `"speed":"fast"`),
		of("messages/fast-model", "/v1/messages", threadMessage("claude-opus", `"speed":"fast","temperature":1`), betas(client), jsonReply(anthropicText)),
		native("safeguards", `"safeguards":{"type":"x"}`),
		native("thread", createThread),
		native("advisor-and-search", `"tools":[{"type":"advisor_20260301","name":"advisor","model":"claude-opus-4-6"},{"type":"tool_search_tool_regex_20251119","name":"tool_search_tool_regex"}]`),
		native("nothing", `"top_k":5`),
		of("messages/deployment", "/v1/messages", threadMessage("claude-headers", `"top_k":5`), nil, jsonReply(anthropicText)),
		of("messages/deployment-and-client", "/v1/messages", threadMessage("claude-headers", `"top_k":5`), betas(client), jsonReply(anthropicText)),
		of("responses/deployment", "/v1/responses", threadResponse("claude-headers", `"temperature":0.5`), nil, jsonReply(anthropicText)),
		of("responses/deployment-and-client", "/v1/responses", threadResponse("claude-headers", `"temperature":0.5`), betas(client), jsonReply(anthropicText)),
		of("responses/client", "/v1/responses", threadResponse("claude-native", `"temperature":0.5`), betas(client), jsonReply(anthropicText)),
		of("responses/converse-claude", "/v1/responses", threadResponse("claude-bedrock", `"temperature":0.5`), betas(client), jsonReply(converseText)),
		of("chat/converse-claude", "/v1/chat/completions", threadChat("claude-bedrock", `"temperature":0.5`), betas(client), jsonReply(converseText)),
		of("chat/converse-nova", "/v1/chat/completions", threadChat("nova-bedrock", `"temperature":0.5`), betas(client), jsonReply(converseText)),
		of("chat/converse-unknown", "/v1/chat/completions", threadChat("claude-bedrock", `"temperature":0.5`), betas("zeta-client"), jsonReply(converseText)),
		of("messages/converse-nova", "/v1/messages", threadMessage("nova-bedrock", `"temperature":0.5`), betas(client), jsonReply(converseText)),
		of("messages/invoke", "/v1/messages", threadMessage("claude-bedrock-invoke", `"temperature":0.5`), betas(client), jsonReply(anthropicText)),
		of("messages/openai", "/v1/messages", threadMessage("gpt-native", `"temperature":0.5`), betas(client), jsonReply(openAIText)),
		of("chat/azure", "/v1/chat/completions", threadChat("gpt-azure", `"temperature":0.5`), betas(client), jsonReply(azureChatText)),
	})
}

func betas(b string) map[string]string { return map[string]string{"anthropic-beta": b} }

// threadMessage is a Messages request to model with the fields besides.
func threadMessage(model, fields string) string {
	return fmt.Sprintf(`{"model":%q,"max_tokens":64,"messages":[{"role":"user","content":"Say hello"}],%s}`, model, fields)
}

// threadChat and threadResponse are the Chat Completions and Responses requests like it.
func threadChat(model, fields string) string {
	return fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"Say hello"}],%s}`, model, fields)
}

func threadResponse(model, fields string) string {
	return fmt.Sprintf(`{"model":%q,"input":"Say hello",%s}`, model, fields)
}

const createThread = `"thread":{"type":"create"}`
