//go:build compat

package compat_test

import (
	"net/http"
	"testing"
)

const (
	// ownParams is what a call may bring of its own: credentials, headers and timeouts.
	ownParams = `"api_key":"sk-own-secret","extra_headers":{"x-custom":"own"},"organization":"org-own","timeout":20,"stream_timeout":20,` +
		`"aws_access_key_id":"AKIDOWN","aws_secret_access_key":"own-secret","aws_session_token":"own-token"`
	// ignoredParams are those of them that change nothing of an OpenAI or Anthropic call.
	ignoredParams = `"timeout":20,"stream_timeout":20,"aws_access_key_id":"AKIDOWN","aws_secret_access_key":"own-secret","aws_session_token":"own-token"`
	ownChat       = `"messages":[{"role":"user","content":"hi"}],"num_retries":0`
	ownMessages   = `"max_tokens":20,` + ownChat
	ownInput      = `"input":"hi","num_retries":0`
)

// TestCallParams compares what a call does with credentials, headers, an endpoint and timeouts of its
// own, in the body or in what a fallback overrides: they are the call's, never a field of the request
// the provider gets nor of a log. A body that sets what only the administrator may is refused.
func TestCallParams(t *testing.T) {
	pr := mainPair(t)
	failed, claudeFailed := errorReply(http.StatusInternalServerError, openAIError500, nil), errorReply(http.StatusInternalServerError, anthropicError500, nil)
	badKey := errorReply(http.StatusUnauthorized, `{"error":{"message":"Incorrect API key provided","type":"invalid_request_error","param":null,"code":null}}`, nil)
	hop := func(model string) string { return `,"fallbacks":[{"model":"` + model + `",` + ownParams + `}]}` }
	ignoredHop := func(model string) string { return `,"fallbacks":[{"model":"` + model + `",` + ignoredParams + `}]}` }
	pr.runCases(t, []compatCase{
		{name: "ignored/chat", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own",` + ownChat + ignoredHop("router-own")},
			replies: []reply{failed, jsonReply(openAIChatText)}, logs: 2},
		{name: "ignored/responses", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own",` + ownInput + `,"organization":"org-own"` + ignoredHop("router-own")},
			replies: []reply{failed, jsonReply(openAIText)}, logs: 2},
		{name: "ignored/messages", req: clientRequest{Path: "/v1/messages", Body: `{"model":"router-own-claude",` + ownMessages + `,"organization":"org-own"` + ignoredHop("router-own-claude")},
			replies: []reply{claudeFailed, jsonReply(anthropicText)}, logs: 2},
		{name: "body/chat", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own",` + ownChat + `,` + ownParams + `}`},
			replies: []reply{jsonReply(openAIChatText)}, logs: 1},
		{name: "body/chat-azure", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own-azure",` + ownChat + `,` + ownParams + `}`},
			replies: []reply{jsonReply(openAIChatText)}, logs: 1},
		{name: "body/responses", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own",` + ownInput + `,` + ownParams + `}`},
			replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "body/responses-azure", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own-azure",` + ownInput + `,` + ownParams + `}`},
			replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "body/messages", req: clientRequest{Path: "/v1/messages", Body: `{"model":"router-own-claude",` + ownMessages + `,` + ownParams + `}`},
			replies: []reply{jsonReply(anthropicText)}, logs: 1},
		{name: "body/router-settings", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own",` + ownChat + `,"router_settings_override":{"fallbacks":[{"router-own":[{"model":"router-own","api_key":"sk-own-secret"}]}]}}`},
			replies: []reply{jsonReply(openAIChatText)}, logs: 1},
		{name: "body/invalid-headers", req: clientRequest{Path: "/v1/messages", Body: `{"model":"router-own-claude",` + ownMessages + `,"extra_headers":{"x-custom":1}}`}, logs: 1},
		{name: "body/no-key", req: clientRequest{Path: "/v1/messages", Body: `{"model":"router-own-claude",` + ownMessages + `,"api_key":null}`}, replies: []reply{jsonReply(anthropicText)}, logs: 1},
		{name: "body/headers", req: clientRequest{Path: "/v1/messages", Body: `{"model":"router-own-claude",` + ownMessages + `,"headers":{"x-custom":"own","x-team":"own"}}`},
			replies: []reply{jsonReply(anthropicText)}, logs: 1},
		{name: "body/extra-body", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own",` + ownInput + `,"extra_body":{"zed":1}}`},
			replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "fallback/chat", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own",` + ownChat + hop("router-own")},
			replies: []reply{failed, jsonReply(openAIChatText)}, logs: 2},
		{name: "fallback/responses", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own",` + ownInput + hop("router-own-azure")},
			replies: []reply{failed, jsonReply(openAIText)}, logs: 2},
		{name: "fallback/messages", req: clientRequest{Path: "/v1/messages", Body: `{"model":"router-own-claude",` + ownMessages + hop("router-own-claude")},
			replies: []reply{claudeFailed, jsonReply(anthropicText)}, logs: 2},
		// the administrator's fallback, with an endpoint of its own too
		{name: "fallback/config-chat", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own-hop",` + ownChat + `}`},
			replies: []reply{failed, jsonReply(openAIChatText)}, logs: 2},
		{name: "fallback/config-responses", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own-hop",` + ownInput + `}`},
			replies: []reply{failed, jsonReply(openAIText)}, logs: 2},
		{name: "open/api-base", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own-open",` + ownInput + `,"api_key":"sk-own-secret","api_base":"<upstream>/own/v1"}`},
			replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "open/pattern", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own-pattern",` + ownInput + `,"api_base":"<upstream>/own/v1"}`},
			replies: []reply{jsonReply(openAIText)}, logs: 1},
		// two calls the client's own key failed leave the deployment to the third
		{name: "health/own-key", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own-health",` + ownChat + `,"api_key":"sk-own-secret"}`},
			replies: []reply{badKey}, logs: 1},
		{name: "health/own-key-again", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own-health",` + ownChat + `,"api_key":"sk-own-secret"}`},
			replies: []reply{badKey}, logs: 1},
		{name: "health/deployment", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own-health",` + ownChat + `}`},
			replies: []reply{jsonReply(openAIChatText)}, logs: 1},
		// a deployment without a key fails, or sends none, whatever the call sets
		{name: "keyless/chat", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own-keyless",` + ownChat + `}`}, logs: 1},
		{name: "keyless/chat-timeout", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own-keyless",` + ownChat + `,"timeout":20}`}, logs: 1},
		{name: "keyless/responses", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own-keyless",` + ownInput + `}`},
			replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "keyless/chat-anthropic", req: clientRequest{Path: "/v1/chat/completions", Body: `{"model":"router-own-claude-keyless",` + ownChat + `}`}, logs: 1},
		{name: "keyless/responses-anthropic", req: clientRequest{Path: "/v1/responses", Body: `{"model":"router-own-claude-keyless",` + ownInput + `}`}, logs: 1},
		{name: "keyless/messages", req: clientRequest{Path: "/v1/messages", Body: `{"model":"router-own-claude-keyless",` + ownMessages + `}`}, logs: 1},
		{name: "body/systemone", req: clientRequest{Path: "/v1/systemone", Body: systemOne("jev", `,`+ownParams)}, replies: []reply{jsonReply(jevAnswer)}, logs: 1},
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
