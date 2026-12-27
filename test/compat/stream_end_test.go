//go:build compat

package compat_test

import (
	"regexp"
	"slices"
	"testing"
)

// streamDrop is the event a stream breaks off at: the connection is closed without its end.
const streamDrop = "compat:drop"

// reportedFailure is a provider's Responses event that reports a failure.
func reportedFailure(kind, err string) string {
	if kind == "failed" {
		return `data: {"type":"response.failed","sequence_number":6,"response":{"id":"resp_up","object":"response",` +
			`"created_at":1765000000,"status":"failed","model":"gpt-upstream","output":[],"error":` + err + `}}` + "\n\n"
	}
	return `data: {"type":"error","sequence_number":6,"error":` + err + "}\n\n"
}

// responsesEndCases are calls with the request req whose provider's Responses stream ends in another way
// than with its last event: closed or broken off early, after an error without a type, or without
// usage; one the provider refuses in another attempt too.
func responsesEndCases(prefix string, req clientRequest) []compatCase {
	usage := regexp.MustCompile(`,"usage":\{.*\}(\}\})`)
	ends := []struct {
		name, stream string
		// tries is how often the call is made: a stream that failed before its output is tried again
		tries int
	}{
		{"empty", "", 2},
		{"early/created", cutStream(openAIStream, 2, ""), 2},
		{"early/text", cutStream(openAIStream, 6, ""), 1},
		{"early/text-done", cutStream(openAIStream, 9, ""), 1},
		{"dropped/nothing", streamDrop, 2},
		{"dropped/created", brokenStream(openAIStream, 2, streamDrop), 2},
		{"dropped/completed", brokenStream(openAIStream, 10, streamDrop), 1},
		{"done/first", "data: [DONE]\n\n" + openAIStream, 2},
		{"done/text", cutStream(openAIStream, 6, "data: [DONE]\n\n"), 1},
		{"done/completed", openAIStream + "data: [DONE]\n\n", 1},
		{"unreadable", brokenStream(openAIStream, 3, "data: {nope\n\ndata: [1]\n\ndata: null"), 1},
		{"untyped-error/first", `data: {"error":{"message":"boom","type":"server_error"}}` + "\n\n", 2},
		{"untyped-error/rate-limit", `data: {"error":{"message":"slow","code":"rate_limit_exceeded"}}` + "\n\n", 2},
		{"untyped-error/text", cutStream(openAIStream, 6, `data: {"error":"boom"}`+"\n\n"), 1},
		{"error/created", cutStream(openAIStream, 2, reportedFailure("error", `{"code":"server_error","message":"boom"}`)), 2},
		{"error/text", cutStream(openAIStream, 6, reportedFailure("error", `{"code":"server_error","message":"boom"}`)), 1},
		{"failed/created", cutStream(openAIStream, 2, reportedFailure("failed", `{"code":"server_error","message":"boom"}`)), 2},
		{"failed/text", cutStream(openAIStream, 6, reportedFailure("failed", `{"code":"server_error","message":"boom"}`)), 1},
		{"no-usage", usage.ReplaceAllString(openAIStream, "$1"), 1},
	}
	var cases []compatCase
	add := func(name string, replies ...reply) {
		cases = append(cases, compatCase{name: prefix + name, req: req, replies: replies, logs: 1})
	}
	for _, e := range ends {
		var replies []reply
		for range e.tries {
			replies = append(replies, streamReply(e.stream))
		}
		add(e.name, replies...)
	}
	add("refused-then-dropped", serverError, droppedCreated)
	add("dropped-then-refused", droppedCreated, serverError)
	return cases
}

var (
	serverError    = reply{Status: 500, Body: `{"error":{"message":"boom","type":"server_error"}}`}
	droppedCreated = streamReply(brokenStream(openAIStream, 2, streamDrop))
)

// chatEnds are streams LiteLLM reads as chat streams that end in another way than whole: stream is a
// whole one, whose start, first text and finish are events start, text and finish; replied makes the
// provider's reply of one.
type chatEnds struct {
	stream              string
	start, text, finish int
	replied             func(string) reply
	// empty is how often a stream without an event is tried, begun one that only began
	empty, begun int
	// more are the cases of the provider alone
	more []chatEnd
}

// chatEnd is one of them: tried is how often the call is made with num_retries 1, each with a log of
// its own.
type chatEnd struct {
	name, stream string
	tried        int
}

var (
	anthropicEnds = chatEnds{
		stream: anthropicStream, start: 1, text: 4, finish: 7, replied: streamReply, empty: 1, begun: 2,
		more: []chatEnd{
			{"error/start", cutStream(anthropicStream, 1, anthropicOverloaded), 2},
			{"error/text", cutStream(anthropicStream, 4, anthropicOverloaded), 1},
			{"error/finished", cutStream(anthropicStream, 7, anthropicOverloaded), 1},
			{"unreadable", brokenStream(anthropicStream, 4, "data: {no"), 1},
		},
	}
	converseEnds = chatEnds{
		stream: converseStream, start: 1, text: 2, finish: 5, empty: 2, begun: 1,
		replied: func(s string) reply { return reply{Status: 200, ContentType: converseStreamType, Body: s} },
		more: []chatEnd{
			{"no-payload/one", brokenStream(converseStream, 2, "event: ping\ndata: "), 1},
			{"no-payload/all", "event: ping\ndata: ", 2},
			{"no-payload/known", "event: messageStart\ndata: ", 1},
		},
	}
	azureChatEnds = chatEnds{
		stream: azureChatStream, start: 2, text: 3, finish: 5, replied: streamReply, empty: 1, begun: 2,
		more: []chatEnd{
			{"error/start", cutStream(azureChatStream, 2, `data: {"error":{"message":"boom","code":"server_error"}}`+"\n\n"), 2},
			{"error/text", cutStream(azureChatStream, 3, `data: {"error":{"message":"boom"}}`+"\n\n"), 1},
			{"unreadable", brokenStream(azureChatStream, 3, "data: {no"), 1},
			{"done/text", cutStream(azureChatStream, 3, "data: [DONE]\n\n"), 1},
		},
	}
)

const anthropicOverloaded = "event: error\n" + `data: {"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}` + "\n\n"

// chatEndCases are calls with the request req (num_retries 1) of a provider whose streams end as e's.
func chatEndCases(prefix string, req clientRequest, e chatEnds) []compatCase {
	ends := append([]chatEnd{
		{"empty", "", e.empty},
		{"early/start", cutStream(e.stream, e.start, ""), e.begun},
		{"early/text", cutStream(e.stream, e.text, ""), 1},
		{"early/finished", cutStream(e.stream, e.finish, ""), 1},
		{"dropped/nothing", streamDrop, 2},
		{"dropped/start", brokenStream(e.stream, e.start, streamDrop), 2},
		{"dropped/text", brokenStream(e.stream, e.text, streamDrop), 1},
		{"dropped/finished", brokenStream(e.stream, e.finish, streamDrop), 1},
	}, e.more...)
	var cases []compatCase
	for _, end := range ends {
		c := compatCase{name: prefix + end.name, req: req, logs: end.tried}
		if req.Path == "/v1/responses" && end.tried == 1 && slices.Contains([]string{"empty", "early/start", "no-payload/known"}, end.name) {
			// a chat stream without a chunk has no response to log
			c.logs = 0
		}
		for range end.tried {
			c.replies = append(c.replies, e.replied(end.stream))
		}
		cases = append(cases, c)
	}
	return cases
}

// TestStreamEnd compares how a Responses call ends whose provider's stream ends early (see
// responsesEndCases; TestCrossFormat has them for a Messages call).
func TestStreamEnd(t *testing.T) {
	pr := mainPair(t)
	cases := responsesEndCases("responses/", clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-native","input":"Say hello","stream":true,"num_retries":1}`})
	fallback := clientRequest{Path: "/v1/responses", Body: `{"model":"gpt-native","input":"Say hello","stream":true,"num_retries":0,"fallbacks":["claude-native"]}`}
	cases = append(cases,
		compatCase{name: "responses/fallback/dropped", req: fallback, replies: []reply{droppedCreated, streamReply(streamDrop)}, logs: 1},
		compatCase{name: "responses/fallback/refused", req: fallback, replies: []reply{droppedCreated, serverError}, logs: 1},
	)
	pr.runCases(t, cases)
}
