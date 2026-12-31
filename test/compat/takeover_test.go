//go:build compat

package compat_test

import (
	"strconv"
	"strings"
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
	// a stream whose pings come alone, after its content_block_start
	pings := streamReply(strings.Replace(anthropicStream, anthropicPing,
		"compat:stall 200ms\n\n"+anthropicPing+"compat:stall 200ms\n\n", 1))
	// the group falls back on another, whose own fallback is the group
	nested := func(req clientRequest, a, b, c string) clientRequest {
		req.Body = strings.TrimSuffix(req.Body, "}") + `,"fallbacks":[{"` + a + `":["` + b + `","` + c + `"]},{"` + b + `":["` + a + `"]}]}`
		return req
	}
	refused := reply{Status: 500, ContentType: "application/json", Body: `{"error":{"message":"boom","type":"api_error"}}`}
	claudeRefused := reply{Status: 500, ContentType: "application/json", Body: `{"type":"error","error":{"type":"api_error","message":"boom"}}`}
	claudeLimited := reply{Status: 429, ContentType: "application/json", Body: `{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`}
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
		{
			// the fallback answered with a stream: its failure is the end of the call, whatever
			// becomes of its retry and its fallbacks, and the group's next fallback is not asked
			name:    "messages/fallback-first-retry-refused",
			req:     nested(messages("router-early-claude", 1), "router-early-claude", "router-cut-claude", "claude-sonnet"),
			replies: []reply{claudeStarted, claudeStarted, claudeFirst, claudeRefused, streamReply(anthropicStream)},
			logs:    4,
		},
		{
			name:    "messages/fallback-started-retry-refused",
			req:     nested(messages("router-early-claude", 1), "router-early-claude", "router-cut-claude", "claude-sonnet"),
			replies: []reply{claudeStarted, claudeStarted, claudeStarted, claudeRefused, streamReply(anthropicStream)},
			logs:    4,
		},
		{
			name:    "messages/fallback-started-retry-limited",
			req:     nested(messages("router-early-claude", 1), "router-early-claude", "router-cut-claude", "claude-sonnet"),
			replies: []reply{claudeStarted, claudeStarted, claudeStarted, claudeLimited, streamReply(anthropicStream)},
			logs:    4,
		},
		{
			name:    "responses/fallback-retry-refused",
			req:     nested(responses("router-early", 1), "router-early", "router-early-solo", "router-backup"),
			replies: []reply{refused, refused, held, refused, streamReply(openAIStream)},
			logs:    1,
		},
		{
			name:    "responses/fallback-first-retry-refused",
			req:     nested(responses("router-early", 1), "router-early", "router-early-solo", "router-backup"),
			replies: []reply{refused, refused, first, refused, streamReply(openAIStream)},
			logs:    1,
		},
		{
			// a Responses stream's frame that is not JSON is skipped, here behind its last event
			name:    "messages/malformed-frame",
			req:     messages("gpt-native", 0),
			replies: []reply{streamReply(openAIStream + "data: {bad\n\n")},
			logs:    1,
		},
		{
			name:    "messages/malformed-frame-only",
			req:     messages("gpt-native", 0),
			replies: []reply{streamReply("data: {bad\n\n")},
			logs:    1,
		},
		{
			// a ping that comes alone goes out at once, ahead of the content_block_start held
			name:    "messages/ping-alone",
			req:     messages("router-early-claude", 0),
			replies: []reply{pings},
			logs:    1,
		},
		{
			name:    "messages/ping-together",
			req:     messages("router-early-claude", 0),
			replies: []reply{streamReply(anthropicStream)},
			logs:    1,
		},
		{
			name:    "messages/fallback-ping-alone",
			req:     messages("router-early-claude", 1),
			replies: times(2, claudeFirst, pings),
			logs:    3,
		},
		{
			// read frame by frame: a retry of the fallback could still fall back
			name:    "messages/fallback-ping-nested",
			req:     nested(messages("router-early-claude", 0), "router-early-claude", "router-cut-claude", "claude-sonnet"),
			replies: times(1, claudeFirst, streamReply(anthropicStream)),
			logs:    2,
		},
	})
}
