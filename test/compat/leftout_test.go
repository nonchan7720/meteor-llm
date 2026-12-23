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
		{name: "fallback", req: call("/v1/responses", "router-left-out-fallback", responses), replies: []reply{jsonReply(openAIText)}, logs: 2},
		{name: "listed/true", req: call("/v1/responses", "True", responses), logs: 1},
		{name: "known/true", req: call("/v1/responses", "true", responses), logs: 1},
		{name: "header/openai/responses", req: call("/v1/responses", "router-header-openai", `,"num_retries":0`+responses), logs: 1},
		{name: "header/openai/messages", req: call("/v1/messages", "router-header-openai", `,"num_retries":0`+messages), logs: 1},
		{name: "header/azure/chat", req: call("/v1/chat/completions", "router-header-azure", `,"num_retries":0`+chat), logs: 1},
		{name: "header/azure/responses", req: call("/v1/responses", "router-header-azure", `,"num_retries":0`+responses), logs: 1},
		{name: "header/anthropic/messages", req: call("/v1/messages", "router-header-claude", messages), logs: 1},
		{name: "header/anthropic/responses", req: call("/v1/responses", "router-header-claude", `,"num_retries":0`+responses), logs: 1},
		{name: "environment", req: call("/v1/responses", "router-environment", responses), replies: []reply{jsonReply(openAIText)}, logs: 1},
	})
}
