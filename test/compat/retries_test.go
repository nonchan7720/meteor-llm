//go:build compat

package compat_test

import (
	"net/http"
	"testing"
)

// TestRetryCounts compares a request num_retries that is no count of retries, which LiteLLM's retry
// loop reads without casting it: answered at once it is never read; read after a failure, a value
// that is no number raises in the failure's place, while the fallbacks still serve the call.
func TestRetryCounts(t *testing.T) {
	pr := mainPair(t)
	fail := errorReply(http.StatusInternalServerError, openAIError500, nil)
	ok := jsonReply(openAIText)
	body := func(model, n string) string {
		return `{"model":"` + model + `","input":"hi","num_retries":` + n + `}`
	}
	var cases []compatCase
	for _, v := range []struct {
		name, n string
		// retried is a value that counts a retry: the failure is retried on the other deployment
		retried bool
	}{
		{name: "string", n: `"x"`}, {name: "digits", n: `"2"`}, {name: "fraction", n: `1.5`},
		{name: "float-whole", n: `1.0`}, {name: "float-zero", n: `0.0`}, {name: "negative", n: `-1`},
		{name: "negative-fraction", n: `-1.5`}, {name: "true", n: `true`, retried: true}, {name: "false", n: `false`},
		{name: "list", n: `[]`}, {name: "object", n: `{}`},
	} {
		logs := 1
		if v.retried {
			logs = 2
		}
		cases = append(cases,
			compatCase{name: v.name + "/answered", req: clientRequest{Path: "/v1/responses", Body: body("router-uncounted", v.n)},
				replies: []reply{ok}, logs: 1},
			compatCase{name: v.name + "/failed-once", req: clientRequest{Path: "/v1/responses", Body: body("router-uncounted", v.n)},
				replies: []reply{fail, ok}, logs: logs},
			compatCase{name: v.name + "/fallback", req: clientRequest{Path: "/v1/responses", Body: body("router-uncounted-solo", v.n)},
				replies: []reply{fail, ok}, logs: 2},
		)
	}
	stream := `{"model":"router-uncounted","input":"hi","stream":true,"num_retries":"x"}`
	cases = append(cases,
		compatCase{name: "string/stream-answered", req: clientRequest{Path: "/v1/responses", Body: stream},
			replies: []reply{streamReply(openAIStream)}, logs: 1},
		compatCase{name: "string/stream-failed-once", req: clientRequest{Path: "/v1/responses", Body: stream},
			replies: []reply{fail, streamReply(openAIStream)}, logs: 1},
		// a stream that failed before its output is retried as if no num_retries was given, also when the
		// retry fails before its stream starts (the attempt whose stream was cut is not logged)
		compatCase{name: "string/stream-cut-then-failed", req: clientRequest{Path: "/v1/responses", Body: stream},
			replies: []reply{streamReply(cutStream(openAIStream, 2, openAIStreamError)), fail, streamReply(openAIStream)}, logs: 2},
	)
	pr.runCases(t, cases)
}
