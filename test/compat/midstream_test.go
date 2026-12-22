//go:build compat

package compat_test

import (
	"net/http"
	"strings"
	"testing"
)

// openAIStreamError is the error event a Responses stream fails with on the provider's side.
const openAIStreamError = `event: error
data: {"type":"error","sequence_number":5,"code":"server_error","message":"The server had an error while processing your request.","param":null}`

// openAIStreamRateLimited is the error event of a Responses stream cut by a rate limit.
const openAIStreamRateLimited = `event: error
data: {"type":"error","sequence_number":5,"code":"rate_limit_exceeded","message":"Rate limit reached for requests","param":null}`

// anthropicStreamOverloaded is the error event of a Messages stream the provider could not finish.
const anthropicStreamOverloaded = `event: error
data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`

// anthropicPing is a Messages stream's keepalive, sent on its own.
const anthropicPing = "event: ping\ndata: {\"type\": \"ping\"}\n\n"

// openAIStreamBackup is the stream of the group a cut stream falls back to.
var openAIStreamBackup = strings.NewReplacer(
	"resp_up_3", "resp_up_9", "msg_up_3", "msg_up_9",
	`"delta":"Hello"`, `"delta":" and"`, `"delta":" from upstream."`, `"delta":" goodbye."`,
	"Hello from upstream.", " and goodbye.", "gpt-upstream", "gpt-backup",
).Replace(openAIStream)

// anthropicStreamBackup is the Messages stream of the group a cut stream falls back to.
var anthropicStreamBackup = strings.NewReplacer(
	"msg_up_3", "msg_up_9", `"text":"Hello"`, `"text":"Goodbye"`,
).Replace(anthropicStream)

// cutStream is the first n events of stream, then tail, where the provider stops.
func cutStream(stream string, n int, tail string) string {
	events := strings.Split(strings.TrimSpace(stream), "\n\n")
	return strings.Join(append(events[:n:n], tail), "\n\n") + "\n\n"
}

// TestRouterMidStream compares a stream that fails once it started. Before any output, the call is
// retried or falls back as if the deployment had refused it. After output, a Responses stream that
// already streamed text continues on a fallback, asked to go on where the text stopped; a Messages
// stream is never continued.
func TestRouterMidStream(t *testing.T) {
	pr := mainPair(t)
	const responsesInput = `"input":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0`
	const messagesInput = `"max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],"stream":true,"num_retries":0`
	pr.runCases(t, []compatCase{
		{
			// before any output, the stream's events are held: the fallback's answer the client
			// gets is the fallback's alone
			name: "responses/before-output",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 2, openAIStreamError)), streamReply(openAIStreamBackup)},
			logs:    2,
			raced:   continuedModel("router-cut", "router-backup"),
		},
		{
			name: "responses/before-output-no-fallback",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `}`},
			replies: []reply{streamReply(cutStream(openAIStream, 2, openAIStreamError))},
			logs:    1,
		},
		{
			name: "responses/before-output-fallback-fails",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 2, openAIStreamError)),
				streamReply(cutStream(openAIStreamBackup, 2, openAIStreamError))},
			logs: 1,
		},
		{
			name: "responses/after-text-fallback-fails",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 5, openAIStreamError)),
				streamReply(cutStream(openAIStreamBackup, 2, openAIStreamError))},
			logs: 1,
		},
		{
			// the fallback refuses the continuation: the stream ends with the cut
			name: "responses/after-text-fallback-refuses",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 5, openAIStreamError)),
				errorReply(http.StatusInternalServerError, openAIError500, nil)},
			logs: 1,
		},
		{
			// the fallback answers the continuation without a stream
			name: "responses/after-text-fallback-not-streamed",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 5, openAIStreamError)), jsonReply(openAIText)},
			logs:    1,
		},
		{
			// the fallback's stream is cut after text too: it continues one fallback further
			name: "responses/after-text-twice",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"fallbacks":["router-backup","router-cut-claude"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 5, openAIStreamError)),
				streamReply(cutStream(openAIStreamBackup, 5, openAIStreamError)), streamReply(anthropicStreamBackup)},
			logs:  2,
			raced: continuedModel("router-cut", "router-backup"),
		},
		{
			name: "responses/before-output-retried",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-retry","input":"hi","stream":true}`},
			replies: []reply{streamReply(cutStream(openAIStream, 2, openAIStreamError)), streamReply(openAIStreamBackup)},
			logs:    2,
		},
		{
			// after text, the fallback is asked to continue the text
			name: "responses/after-text",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 5, openAIStreamError)), streamReply(openAIStreamBackup)},
			logs:    2,
			raced:   continuedModel("router-cut", "router-backup"),
		},
		{
			name: "responses/after-text-rate-limited",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 6, openAIStreamRateLimited)), streamReply(openAIStreamBackup)},
			logs:    2,
			raced:   continuedModel("router-cut", "router-backup"),
		},
		{
			// the output the text took is taken off the limit the continuation gets
			name: "responses/after-text-limited",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"max_output_tokens":100,"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 5, openAIStreamError)), streamReply(openAIStreamBackup)},
			logs:    2,
			raced:   continuedModel("router-cut", "router-backup"),
		},
		{
			name: "responses/after-text-instructions",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut","input":"Say hello","instructions":"Be brief","stream":true,"num_retries":0,"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 6, openAIStreamError)), streamReply(openAIStreamBackup)},
			logs:    2,
			raced:   continuedModel("router-cut", "router-backup"),
		},
		{
			// a Claude fallback continues its own prefilled answer
			name: "responses/after-text-to-claude",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"fallbacks":["router-cut-prefill"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 5, openAIStreamError)), streamReply(anthropicStreamBackup)},
			logs:    2,
			raced:   continuedModel("router-cut", "router-cut-prefill"),
		},
		{
			name: "responses/after-text-no-fallback",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `}`},
			replies: []reply{streamReply(cutStream(openAIStream, 5, openAIStreamError))},
			logs:    1,
		},
		{
			// output without text: there is nothing to continue
			name: "responses/after-output-without-text",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 4, openAIStreamError)), streamReply(openAIStreamBackup)},
			logs:    1,
		},
		{
			name: "responses/after-tool-call",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"tools":[` + weatherToolOpenAI + `],"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(openAIStreamFunctionCall, 3, openAIStreamError)), streamReply(openAIStreamBackup)},
			logs:    1,
		},
		{
			// a structured answer cannot be continued as text
			name: "responses/after-text-json-schema",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"text":{"format":{"type":"json_schema","name":"a","schema":{"type":"object"}}},"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 5, openAIStreamError)), streamReply(openAIStreamBackup)},
			logs:    1,
		},
		{
			// a native stream whose connection drops after output is not continued
			name: "responses/dropped-after-text",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 5, "compat:drop")), streamReply(openAIStreamBackup)},
			logs:    1,
		},
		{
			// translated from a chat deployment, a dropped connection is continued
			name: "responses-to-anthropic/dropped-after-text",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut-claude",` + responsesInput + `,"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(anthropicStream, 4, "compat:drop")), streamReply(openAIStreamBackup)},
			logs:    2,
			raced:   continuedModel("router-cut-claude", "router-backup"),
		},
		{
			name: "messages/before-content",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"router-cut-claude",` + messagesInput + `,"fallbacks":["router-client-fallback"]}`},
			replies: []reply{streamReply(cutStream(anthropicStream, 2, anthropicStreamOverloaded)), streamReply(anthropicStreamBackup)},
			logs:    2,
		},
		{
			// with nothing to take over, the stream is the provider's as it came
			name: "messages/before-content-no-fallback",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"router-cut-claude",` + messagesInput + `}`},
			replies: []reply{streamReply(cutStream(anthropicStream, 2, anthropicStreamOverloaded))},
			logs:    1,
		},
		{
			name: "messages/before-content-fallback-fails",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"router-cut-claude",` + messagesInput + `,"fallbacks":["router-client-fallback"]}`},
			replies: []reply{streamReply(cutStream(anthropicStream, 2, anthropicStreamOverloaded)),
				streamReply(cutStream(anthropicStreamBackup, 2, anthropicStreamOverloaded))},
			logs: 2,
		},
		{
			// a keepalive went out before the failure: the answer has started, and the fallback's
			// refusal ends it
			name: "messages/ping-then-fallback-refuses",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"router-cut-claude",` + messagesInput + `,"fallbacks":["router-client-fallback"]}`},
			replies: []reply{streamReply(anthropicPing + "compat:stall 300ms\n\n" + cutStream(anthropicStream, 1, anthropicStreamOverloaded)),
				errorReply(http.StatusInternalServerError, anthropicError500, nil)},
			logs: 2,
		},
		{
			// the fallback refuses: the client gets the error the stream was cut for
			name: "messages/before-content-fallback-refuses",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"router-cut-claude",` + messagesInput + `,"fallbacks":["router-client-fallback"]}`},
			replies: []reply{streamReply(cutStream(anthropicStream, 2, anthropicStreamOverloaded)),
				errorReply(http.StatusInternalServerError, anthropicError500, nil)},
			logs: 2,
		},
		{
			name: "responses/before-output-fallback-refuses",
			req: clientRequest{Path: "/v1/responses",
				Body: `{"model":"router-cut",` + responsesInput + `,"fallbacks":["router-backup"]}`},
			replies: []reply{streamReply(cutStream(openAIStream, 2, openAIStreamError)),
				errorReply(http.StatusInternalServerError, openAIError500, nil)},
			logs: 1,
		},
		{
			name: "messages/dropped-before-content",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"router-cut-claude",` + messagesInput + `,"fallbacks":["router-client-fallback"]}`},
			replies: []reply{streamReply(cutStream(anthropicStream, 2, "compat:drop")), streamReply(anthropicStreamBackup)},
			logs:    2,
		},
		{
			// after content, the provider's error reaches the client: nothing is continued
			name: "messages/after-content",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"router-cut-claude",` + messagesInput + `,"fallbacks":["router-client-fallback"]}`},
			replies: []reply{streamReply(cutStream(anthropicStream, 4, anthropicStreamOverloaded)), streamReply(anthropicStreamBackup)},
			logs:    1,
		},
		{
			name: "messages/dropped-after-content",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"router-cut-claude",` + messagesInput + `,"fallbacks":["router-client-fallback"]}`},
			replies: []reply{streamReply(cutStream(anthropicStream, 4, "compat:drop")), streamReply(anthropicStreamBackup)},
			logs:    1,
		},
	})
}

// continuedModel is the model LiteLLM logs for a Responses stream asked of the group asked and answered or
// continued by the group fallback once it was cut: one or the other, as its event loop has it. The proxy sets
// the model the log names (client_facing_stream_model) to the model it stamps each event with. It
// knows of the fallback only from an event's hidden params, which of a Responses stream's events only
// response.completed has, and the task logging the call is started before that event reaches it.
func continuedModel(asked, fallback string) map[string][]string {
	return map[string][]string{"$.log[1].response.model": {asked, fallback}}
}
