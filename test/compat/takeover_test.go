//go:build compat

package compat_test

import (
	"strconv"
	"testing"
)

// TestRouterStreamTakeover compares streams that fail before their output, each taken over by a
// retry or a fallback: the router's headers the client gets (LiteLLM's stream wrappers pass them on
// in their own way), the event that ends a stream whose every attempt failed, and what a Messages
// stream taken over sends.
func TestRouterStreamTakeover(t *testing.T) {
	pr := mainPair(t)
	// a Responses stream whose first event is the failure, and one that sent lifecycle events first
	first := streamReply(cutStream(openAIStream, 0, openAIStreamError))
	held := streamReply(cutStream(openAIStream, 2, openAIStreamError))
	// a Messages stream whose first frame is the failure, and one that sent its message_start first
	claudeFirst := streamReply(cutStream(anthropicStream, 0, anthropicStreamOverloaded))
	claudeStarted := streamReply(cutStream(anthropicStream, 1, anthropicStreamOverloaded))
	times := func(n int, r reply, then ...reply) []reply {
		out := make([]reply, 0, n+len(then))
		for range n {
			out = append(out, r)
		}
		return append(out, then...)
	}
	responses := func(model string, retries int) clientRequest {
		return clientRequest{Path: "/v1/responses",
			Body: `{"model":"` + model + `","input":"hi","stream":true,"num_retries":` + strconv.Itoa(retries) + `}`}
	}
	messages := func(model string, retries int) clientRequest {
		return clientRequest{Path: "/v1/messages", Body: `{"model":"` + model + `","max_tokens":64,` +
			`"messages":[{"role":"user","content":"hi"}],"stream":true,"num_retries":` + strconv.Itoa(retries) + `}`}
	}
	pr.runCases(t, []compatCase{
		{
			name:    "responses/retried",
			req:     responses("router-early", 2),
			replies: times(1, first, streamReply(openAIStream)),
			logs:    2,
		},
		{
			// the failure, the first event, reaches the client through no wrapper: the headers are the
			// first retry's, and the response.failed names a response of the proxy's own
			name:    "responses/all-fail",
			req:     responses("router-early", 2),
			replies: times(3, first),
			logs:    1,
		},
		{
			name:    "responses/all-fail-3",
			req:     responses("router-early", 3),
			replies: times(4, first),
			logs:    1,
		},
		{
			// the held events of the last stream go up through every wrapper: the headers are the
			// last retry's
			name:    "responses/held-all-fail",
			req:     responses("router-early", 2),
			replies: times(3, held),
			logs:    1,
		},
		{
			// the group's retry count reaches the fallback's headers
			name:    "responses/fallback",
			req:     responses("router-early-solo", 2),
			replies: times(3, first, streamReply(openAIStream)),
			logs:    2,
		},
		{
			name:    "responses/fallback-retried",
			req:     responses("router-early-solo", 3),
			replies: times(5, first, streamReply(openAIStream)),
			logs:    2,
		},
		{
			// the fallback's failure goes up through no wrapper: no fallback is counted
			name:    "responses/fallback-all-fail",
			req:     responses("router-early-solo", 1),
			replies: times(4, first),
			logs:    1,
		},
		{
			name:    "responses/fallback-held-all-fail",
			req:     responses("router-early-solo", 1),
			replies: times(4, held),
			logs:    1,
		},
		{
			name:    "responses/fallback-no-retries-all-fail",
			req:     responses("router-early-solo", 0),
			replies: times(2, first),
			logs:    1,
		},
		{
			// a retry keeps the fallbacks of the first stream's headers
			name:    "messages/retried",
			req:     messages("router-early-claude", 2),
			replies: times(1, claudeFirst, streamReply(anthropicStream)),
			logs:    2,
		},
		{
			// the fallback may only be retried: its message_start goes out at once, and its ping
			// stays behind the frames before it
			name:    "messages/fallback",
			req:     messages("router-early-claude", 2),
			replies: times(3, claudeFirst, streamReply(anthropicStream)),
			logs:    4,
		},
		{
			name:    "messages/fallback-retried",
			req:     messages("router-early-claude", 2),
			replies: times(4, claudeFirst, streamReply(anthropicStream)),
			logs:    5,
		},
		{
			name:    "messages/fallback-1",
			req:     messages("router-early-claude", 1),
			replies: times(2, claudeFirst, streamReply(anthropicStream)),
			logs:    3,
		},
		{
			// the fallback sent its message_start before it failed; its retry's is dropped
			name:    "messages/fallback-started-retried",
			req:     messages("router-early-claude", 1),
			replies: times(2, claudeFirst, claudeStarted, streamReply(anthropicStream)),
			logs:    4,
		},
		{
			// a stream only a retry may take over sends its message_start at once, and with it the
			// headers
			name:    "messages/retry-only-started",
			req:     messages("router-cut-claude", 1),
			replies: times(1, claudeStarted, streamReply(anthropicStream)),
			logs:    2,
		},
		{
			name:    "messages/retry-only-first",
			req:     messages("router-cut-claude", 1),
			replies: times(1, claudeFirst, streamReply(anthropicStream)),
			logs:    2,
		},
	})
}
