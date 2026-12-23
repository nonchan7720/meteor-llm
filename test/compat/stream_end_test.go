//go:build compat

package compat_test

import (
	"regexp"
	"testing"
)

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
