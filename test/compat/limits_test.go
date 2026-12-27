//go:build compat

package compat_test

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// TestLimitHeaders: what is left this minute of the limits of the model group that served the call
// (x-ratelimit-*), which every answer tells and no failure does. The proxies here share nothing; what
// they share in Redis and how each kind of call counts, TestRouterWideUsage compares.
func TestLimitHeaders(t *testing.T) {
	pr := mainPair(t)
	const stream = `,"stream":true`
	responses := func(group, more string) clientRequest {
		return clientRequest{Path: "/v1/responses", Body: `{"model":"` + group + `","input":"hi","num_retries":0` + more + `}`}
	}
	messages := func(group, more string) clientRequest {
		return clientRequest{Path: "/v1/messages", Body: `{"model":"` + group + `","max_tokens":20,"messages":[{"role":"user","content":"hi"}],"num_retries":0` + more + `}`}
	}
	chat := func(group, more string) clientRequest {
		return clientRequest{Path: "/v1/chat/completions", Body: `{"model":"` + group + `","messages":[{"role":"user","content":"hi"}],"num_retries":0` + more + `}`}
	}
	stored := func(method, id, suffix string) clientRequest {
		return clientRequest{Method: method, Path: "/v1/responses/" + llm.EncodeResponseID("openai", id, "resp_up_1") + suffix}
	}
	// provided is r with the rate limits the provider tells of its own
	provided := func(r reply) reply {
		r.Header = maps.Clone(providerHeaders)
		return r
	}
	e500 := errorReply(http.StatusInternalServerError, openAIError500, nil)
	partly := func(r reply) reply {
		r.Header = map[string]string{"X-Ratelimit-Limit-Requests": "777", "X-Ratelimit-Remaining-Tokens": "555"}
		return r
	}
	// each case goes on from the counts of those before it, whose logs it waits for
	for _, c := range []compatCase{
		{name: "responses", req: responses("router-limits-openai", ""), replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "responses/stream", req: responses("router-limits-openai", stream), replies: []reply{streamReply(openAIStream)}, logs: 1},
		{name: "chat", req: chat("router-limits-openai", ""), replies: []reply{jsonReply(openAIChatText)}, logs: 1},
		{name: "chat/stream", req: chat("router-limits-openai", stream), replies: []reply{streamReply(openAIChatStream)}, logs: 1},
		{name: "messages-to-openai", req: messages("router-limits-openai", ""), replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "messages-to-openai/stream", req: messages("router-limits-openai", stream), replies: []reply{streamReply(openAIStream)}, logs: 1},
		{name: "failure", req: responses("router-limits-openai", ""), replies: []reply{errorReply(http.StatusBadRequest, openAIError400, nil)}, logs: 1},
		{name: "failure/stream", req: responses("router-limits-openai", stream), replies: []reply{e500}, logs: 1},
		{name: "failure/in-a-stream", req: responses("router-limits-openai", stream), replies: []reply{streamReply(cutStream(openAIStream, 2, openAIStreamError))}, logs: 1},
		{name: "after-the-failures", req: responses("router-limits-openai", ""), replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "claude/messages", req: messages("router-limits-claude", ""), replies: []reply{jsonReply(anthropicText)}, logs: 1},
		{name: "claude/messages/stream", req: messages("router-limits-claude", stream), replies: []reply{streamReply(anthropicStream)}, logs: 1},
		{name: "claude/responses", req: responses("router-limits-claude", ""), replies: []reply{jsonReply(anthropicText)}, logs: 1},
		{name: "claude/responses/stream", req: responses("router-limits-claude", stream), replies: []reply{streamReply(anthropicStream)}, logs: 1},
		// a provider's own limits stay, each header by itself
		{name: "provider/responses", req: responses("router-limits-openai", ""), replies: []reply{partly(jsonReply(openAIText))}, logs: 1},
		{name: "provider/chat", req: chat("router-limits-openai", ""), replies: []reply{partly(jsonReply(openAIChatText))}, logs: 1},
		{name: "provider/chat/stream", req: chat("router-limits-openai", stream), replies: []reply{partly(streamReply(openAIChatStream))}, logs: 1},
		{name: "provider/claude/messages", req: messages("router-limits-claude", ""), replies: []reply{provided(jsonReply(anthropicText))}, logs: 1},
		{name: "provider/claude/messages/stream", req: messages("router-limits-claude", stream), replies: []reply{provided(streamReply(anthropicStream))}, logs: 1},
		{name: "provider/claude/responses", req: responses("router-limits-claude", ""), replies: []reply{provided(jsonReply(anthropicText))}, logs: 1},
		{name: "requests-only", req: messages("router-limits-claude-rpm", ""), replies: []reply{jsonReply(anthropicText)}, logs: 1},
		{name: "fallback", req: responses("router-limits-claude-rpm", `,"fallbacks":["router-limits-backup"]`), replies: []reply{e500, jsonReply(openAIText)}, logs: 2},
		{name: "fallback/stream", req: responses("router-limits-claude-rpm", stream+`,"fallbacks":["router-limits-backup"]`), replies: []reply{e500, streamReply(openAIStream)}, logs: 2},
		{name: "tiers", req: responses("router-limits-tiers", ""), replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "tiers/second", req: responses("router-limits-tiers", ""), replies: []reply{e500, jsonReply(openAIText)}, logs: 2},
		{name: "model-info", req: responses("router-limits-info", ""), replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "model-info/of-another-deployment", req: responses("router-limits-info-shared", ""), replies: []reply{jsonReply(openAIText)}, logs: 1},
		// an auto router's own limits, which no call counts against
		{name: "auto-router", req: responses("router-limits-smart", ""), replies: []reply{jsonReply(openAIText)}, logs: 1},
		{name: "auto-router/stream", req: chat("router-limits-smart", stream), replies: []reply{streamReply(openAIChatStream)}, logs: 1},
		// a stored response's id names the deployment that made it, or a group
		{name: "stored/deployment", req: stored(http.MethodGet, "router-limits-openai-1", ""), replies: []reply{jsonReply(openAIText)}},
		{name: "stored/group", req: stored(http.MethodGet, "router-limits-info", ""), replies: []reply{jsonReply(openAIText)}},
		{name: "stored/group/not-found", req: stored(http.MethodGet, "router-limits-info", ""), replies: slices.Repeat([]reply{errorReply(http.StatusNotFound, openAIError400, nil)}, 2)},
		{name: "stored/group/cancel", req: stored(http.MethodPost, "router-limits-info", "/cancel"), replies: []reply{jsonReply(openAIText)}},
	} {
		withinAMinute()
		pr.compareHeaders(t, []compatCase{c})
	}
}
