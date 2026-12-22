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
	})
}
