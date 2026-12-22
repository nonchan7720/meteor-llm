//go:build compat

package compat_test

import (
	"net/http"
	"testing"
)

const (
	// ignoredParams are the credentials and timeouts a call may bring of its own that change nothing of
	// an OpenAI or Anthropic call.
	ignoredParams = `"timeout":20,"stream_timeout":20,"aws_access_key_id":"AKIDOWN","aws_secret_access_key":"own-secret","aws_session_token":"own-token"`
	ownChat       = `"messages":[{"role":"user","content":"hi"}],"num_retries":0`
	ownMessages   = `"max_tokens":20,` + ownChat
	ownInput      = `"input":"hi","num_retries":0`
)

// TestCallParams compares what a call does with credentials and timeouts of its own, in the body or in
// what a fallback overrides: they are never a field of the request the provider gets nor of a log.
func TestCallParams(t *testing.T) {
	pr := mainPair(t)
	failed, claudeFailed := errorReply(http.StatusInternalServerError, openAIError500, nil), errorReply(http.StatusInternalServerError, anthropicError500, nil)
	ignoredHop := func(model string) string { return `,"fallbacks":[{"model":"` + model + `",` + ignoredParams + `}]}` }
	pr.runCases(t, []compatCase{
		{name: "ignored/chat", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own",` + ownChat + ignoredHop("router-own")},
			replies: []reply{failed, jsonReply(openAIChatText)}, logs: 2},
		{name: "ignored/responses", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own",` + ownInput + `,"organization":"org-own"` + ignoredHop("router-own")},
			replies: []reply{failed, jsonReply(openAIText)}, logs: 2},
		{name: "ignored/messages", req: clientRequest{Path: "/v1/messages", Body: `{"model":"router-own-claude",` + ownMessages + `,"organization":"org-own"` + ignoredHop("router-own-claude")},
			replies: []reply{claudeFailed, jsonReply(anthropicText)}, logs: 2},
		// what LiteLLM lets through on purpose stays here (known_test.go): another provider's credentials in the
		// request, and one in the URL of a call's tool in the log
		{name: "secret/chat", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own-azure-token",` + ownChat + `,"extra_body":{"zed":1,"api_key":"sk-extra-secret"}}`},
			replies: []reply{failed, jsonReply(openAIChatText)}, logs: 2},
		{name: "secret/responses", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own",` + ownInput + `,"extra_body":{"zed":1,"api_key":"sk-extra-secret"}}`},
			replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "secret/tools", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own",` + ownInput + `,"tools":[{"type":"mcp","server_label":"docs",` +
			`"server_url":"https://mcp.example.com/sse?token=url-secret-token","require_approval":"never","authorization":"mcp-secret-token","headers":{"X-Team":"mcp-secret-header"}}]}`},
			replies: []reply{jsonReply(openAIText)}, logs: 1},
		// an extra_body is laid over the request, but for what the proxy routed and checked the call by
		{name: "secret/extra-body", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own",` + ownInput + `,"max_output_tokens":20,` +
			`"extra_body":{"max_output_tokens":30,"model":"other","previous_response_id":"resp_theirs","conversation":"conv_theirs","extra_body":{"zed":1}}}`},
			replies: []reply{jsonReply(openAIText)}, logs: 1},
	})
}
