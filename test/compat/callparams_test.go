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
// A body that sets what only the administrator may is refused.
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
		{name: "refused/systemone", req: clientRequest{Path: "/v1/systemone", Body: systemOne("jev", `,"api_base":"https://evil.example"`)}, logs: 1},
		{name: "refused/api-base", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own",` + ownChat + `,"api_base":"https://evil.example"}`}, logs: 1},
		{name: "refused/stream", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own",` + ownChat + `,"stream":true,"api_base":"https://evil.example"}`}, logs: 1},
		{name: "refused/messages", req: clientRequest{Path: "/v1/messages", Body: `{"model":"router-own-claude",` + ownMessages + `,"base_url":"https://evil.example"}`}, logs: 1},
		{name: "refused/responses-stream", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own",` + ownInput + `,"stream":true,"user":"u-1","metadata":{"team":"a"},"aws_bedrock_runtime_endpoint":"https://evil.example"}`}, logs: 1},
		{name: "refused/fallback", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own",` + ownInput + `,"fallbacks":[{"model":"router-own","api_base":"https://evil.example"}]}`}, logs: 1},
		{name: "refused/fallback-group", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own-open",` + ownInput + `,"api_base":"<upstream>/v1","fallbacks":["router-own"]}`}, logs: 1},
		{name: "refused/pattern", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own-pattern",` + ownInput + `,"api_base":"https://evil.example"}`}, logs: 1},
		{name: "refused/secret-reference", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own",` + ownInput + `,"api_key":"os.environ/PATH"}`}, logs: 1},
		{name: "refused/without-a-key", req: clientRequest{Path: "/v1/responses", NoAuth: true, Body: `{"model":"router-own",` + ownInput + `,"api_base":"https://evil.example"}`}, logs: 1},
		{name: "refused/unknown-model", req: clientRequest{Path: "/v1/responses", Body: `{"model":"nope",` + ownInput + `,"api_base":"https://evil.example"}`}, logs: 1},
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
