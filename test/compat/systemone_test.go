//go:build compat

package compat_test

import (
	"net/http"
	"strings"
	"testing"
)

// A System One call: a support ticket, with a question of each type Jev answers.
const (
	jevState     = `"Customer wrote: I was charged twice for order #4411 and want one charge refunded today."`
	jevQuestions = `{"is_refund_request":{"type":"noul","instructions":"Is the customer asking for a refund?"},` +
		`"urgency":{"type":"choice","instructions":"How urgent is this?","criteria":{"low":"can wait a week","high":"needs action today"}},` +
		`"frustration":{"type":"score","instructions":"How frustrated is the customer?","criteria":["calm","mildly annoyed","angry"]}}`
)

// TypeSafe's answers, as its System One API sends them.
const (
	jevAnswer = `{"model":"jev-1.14.0","answers":{` +
		`"is_refund_request":{"type":"noul","noul":0.9},` +
		`"urgency":{"type":"choice","choice":"high","confidence":0.5,"probabilities":{"low":0.25,"high":0.75}},` +
		`"frustration":{"type":"score","score":1.0,"confidence":0.4,"legend":{"0":"calm","1":"mildly annoyed","2":"angry"},"probabilities":{"0":0.25,"1":0.5,"2":0.25}}},` +
		`"usage":{"input_tokens":1000,"output_tokens":3}}`
	// a legend as a list, an answer to no question asked, the provider's cost and its own fields
	jevAnswerLegendList = `{"model":"jev-1.14.0","answers":{` +
		`"frustration":{"type":"score","score":1.2,"confidence":0.3,"legend":["calm","mildly annoyed","angry"],"probabilities":{"0":0.2,"1":0.4,"2":0.4,"7":0.1}},` +
		`"extra_answer":{"type":"noul","noul":0.1}},"usage":{"input_tokens":10,"output_tokens":0,"cost":0.001},"request_id":"abc"}`
	jevAnswerNoConfidence = `{"model":"jev","answers":{"urgency":{"type":"choice","choice":"low","probabilities":{"low":0.6,"high":0.4}}}}`
	jevAnswerBadShape     = `{"answers":"nope"}`
	jevAnswerNoUsage      = `{"answers":{"is_refund_request":{"type":"noul","noul":0.7}}}`
	jevAnswerWrongType    = `{"model":"jev","answers":{"is_refund_request":{"type":"choice","choice":"a","confidence":1,"probabilities":{"a":1}}}}`
	jevAnswerOne          = `{"model":"jev-latest","answers":{"q":{"type":"noul","noul":0.25}},"usage":{"input_tokens":42,"output_tokens":1}}`
)

// systemOne is a System One body for model with the given fields after the state and questions.
func systemOne(model, rest string) string {
	return `{"model":"` + model + `","state":` + jevState + `,"questions":` + jevQuestions + rest + `}`
}

// TestSystemOne sends TypeSafe's System One API (POST /v1/systemone) to TypeSafe deployments
// (typesafe/jev-*), as LiteLLM's asystemone sends it: what reaches the upstream, the answer and its
// log are compared with LiteLLM's.
func TestSystemOne(t *testing.T) {
	pr := mainPair(t)
	pr.runCases(t, []compatCase{
		{
			name:    "answer",
			req:     clientRequest{Path: "/v1/systemone", Body: systemOne("jev", "")},
			replies: []reply{jsonReply(jevAnswer)},
			logs:    1,
		},
		{
			// stream asks for nothing: the answer is JSON. LiteLLM logs no success for it, meteor-llm logs it
			// (docs/systemone.md), so the logs are not compared; meteor-llm's is waited for, so it does not
			// reach the next case
			name:    "stream",
			req:     clientRequest{Path: "/v1/systemone", Body: systemOne("jev", `,"stream":true`)},
			replies: []reply{jsonReply(jevAnswer)},
			drain:   map[string]int{"meteor-llm": 1},
		},
		{
			name:    "no-v1-prefix",
			req:     clientRequest{Path: "/systemone", Body: systemOne("jev", "")},
			replies: []reply{jsonReply(jevAnswer)},
			logs:    1,
		},
		{
			// an api_base that ends with /v1 reaches the same path
			name:    "api-base-v1",
			req:     clientRequest{Path: "/v1/systemone", Body: systemOne("jev-v1", "")},
			replies: []reply{jsonReply(jevAnswer)},
			logs:    1,
		},
		{
			// a state that is an object, a question's own field (sent on), non-ASCII text (logged escaped)
			name: "state-object",
			req: clientRequest{Path: "/v1/systemone", Body: `{"model":"jev","state":{"ticket":"料理が冷たかった"},` +
				`"questions":{"q":{"type":"noul","criteria":{"true":"yes","false":null},"foo":1}}}`},
			replies: []reply{jsonReply(jevAnswerOne)},
			logs:    1,
		},
		{
			// fields of no question are not sent on; the user is the log's end user
			name:    "extra-fields",
			req:     clientRequest{Path: "/v1/systemone", Body: systemOne("jev", `,"temperature":0.2,"metadata":{"a":"b"},"user":"u-1","model_info":{"id":"x"}`)},
			replies: []reply{jsonReply(jevAnswer)},
			logs:    1,
		},
		{
			name:    "legend-list",
			req:     clientRequest{Path: "/v1/systemone", Body: systemOne("jev", "")},
			replies: []reply{jsonReply(jevAnswerLegendList)},
			logs:    1,
		},
		{
			name:    "no-usage",
			req:     clientRequest{Path: "/v1/systemone", Body: systemOne("jev", "")},
			replies: []reply{jsonReply(jevAnswerNoUsage)},
			logs:    1,
		},
		{
			// an answer of another type than its question's is dropped
			name:    "wrong-type-answer",
			req:     clientRequest{Path: "/v1/systemone", Body: systemOne("jev", "")},
			replies: []reply{jsonReply(jevAnswerWrongType)},
			logs:    1,
		},
		{
			name:    "choice-with-one-criterion",
			req:     clientRequest{Path: "/v1/systemone", Body: `{"model":"jev","state":"x","questions":{"q":{"type":"choice","criteria":{"a":null}}}}`},
			replies: []reply{jsonReply(jevAnswerOne)},
			logs:    1,
		},
		{
			// extra_headers of the request are sent on, and the danger-zone headers of the client
			name: "extra-headers",
			req: clientRequest{Path: "/v1/systemone", Header: map[string]string{"typesafe-danger-zone-long-context": "true"},
				Body: systemOne("jev", `,"extra_headers":{"x-custom":" v "}`)},
			replies: []reply{jsonReply(jevAnswer)},
			logs:    1,
		},
		{
			name: "assets",
			req: clientRequest{Path: "/v1/systemone", Body: systemOne("jev-images",
				`,"assets":{"photo":{"type":"image","format":"png","data_base64":"iVBORw0KGgo="}}`)},
			replies: []reply{jsonReply(jevAnswer)},
			logs:    1,
		},
		{
			name: "box",
			req: clientRequest{Path: "/v1/systemone", Body: `{"model":"jev-images","state":"photo","questions":{"b":{"type":"box","instructions":"the mug"}},` +
				`"assets":{"photo":{"type":"image","format":"png","data_base64":"iVBORw0KGgo="}}}`},
			replies: []reply{jsonReply(`{"model":"jev-1.14.0","answers":{"b":{"type":"box","box":{"top":1,"bottom":2,"left":3,"right":4},"confidence":0.9}},"usage":{"input_tokens":5,"output_tokens":0}}`)},
			logs:    1,
		},
		{
			// an extra header and a client's danger-zone one whose names differ in case alone are both sent:
			// the extra one opts in to the assets
			name: "headers-differing-in-case",
			req: clientRequest{Path: "/v1/systemone", Header: map[string]string{"typesafe-danger-zone-images": "false"},
				Body: systemOne("jev", `,"extra_headers":{"Typesafe-Danger-Zone-Images":"true"},`+
					`"assets":{"photo":{"type":"image","format":"png","data_base64":"iVBORw0KGgo="}}`)},
			replies: []reply{jsonReply(jevAnswer)},
			logs:    1,
		},
		{
			// what the deployment drops; a question the provider cannot answer leaves the others
			name:    "drop-params",
			req:     clientRequest{Path: "/v1/systemone", Body: systemOne("jev-drop", `,"images":["data:image/png;base64,iVBORw0KGgo="]`)},
			replies: []reply{jsonReply(jevAnswer)},
			logs:    1,
		},
	})
}

// TestSystemOneRefused sends System One calls that LiteLLM refuses: before it routes them (which it
// does not log), while it prepares them for the deployment, and for an unknown model.
func TestSystemOneRefused(t *testing.T) {
	pr := mainPair(t)
	pr.runCases(t, []compatCase{
		{name: "missing-state", req: clientRequest{Path: "/v1/systemone", Body: `{"model":"jev","questions":` + jevQuestions + `}`}},
		{name: "empty-questions", req: clientRequest{Path: "/v1/systemone", Body: `{"model":"jev","state":"x","questions":{}}`}},
		{name: "questions-list", req: clientRequest{Path: "/v1/systemone", Body: `{"model":"jev","state":"x","questions":[{"type":"noul","instructions":"x"}]}`}},
		{name: "noul-without-instructions", req: clientRequest{Path: "/v1/systemone", Body: `{"model":"jev","state":"x","questions":{"q":{"type":"noul"}}}`}},
		{name: "choice-without-criteria", req: clientRequest{Path: "/v1/systemone", Body: `{"model":"jev","state":"x","questions":{"q":{"type":"choice","criteria":{}}}}`}},
		{name: "score-11-levels", req: clientRequest{Path: "/v1/systemone", Body: `{"model":"jev","state":"x","questions":{"q":{"type":"score","criteria":["0","1","2","3","4","5","6","7","8","9","10"]}}}`}},
		{name: "unknown-type", req: clientRequest{Path: "/v1/systemone", Body: `{"model":"jev","state":"x","questions":{"q":{"type":"predicate","instructions":"x"}}}`}},
		{name: "empty-name", req: clientRequest{Path: "/v1/systemone", Body: `{"model":"jev","state":"x","questions":{"":{"type":"noul","instructions":"x"}}}`}},
		{name: "state-number", req: clientRequest{Path: "/v1/systemone", Body: `{"model":"jev","state":5,"questions":` + jevQuestions + `}`}},
		{name: "not-json", req: clientRequest{Path: "/v1/systemone", Body: `{not json`}, logs: 1},
		{name: "array-body", req: clientRequest{Path: "/v1/systemone", Body: `[]`}, logs: 1},
		{name: "null-body", req: clientRequest{Path: "/v1/systemone", Body: `null`}, logs: 1},
		{name: "string-body", req: clientRequest{Path: "/v1/systemone", Body: `"x"`}, logs: 1},
		{name: "missing-model", req: clientRequest{Path: "/v1/systemone", Body: `{"state":` + jevState + `,"questions":` + jevQuestions + `}`}, logs: 1},
		{name: "unknown-model", req: clientRequest{Path: "/v1/systemone", Body: systemOne("nope", "")}, logs: 1},
		{name: "input", req: clientRequest{Path: "/v1/systemone", Body: systemOne("jev", `,"input":"x"`)}, logs: 1},
		{name: "anthropic-deployment", req: clientRequest{Path: "/v1/systemone", Body: systemOne("claude-native", "")}, logs: 1},
		{name: "bedrock-deployment", req: clientRequest{Path: "/v1/systemone", Body: systemOne("nova-bedrock", "")}, logs: 1},
		{name: "assets-without-header", req: clientRequest{Path: "/v1/systemone", Body: systemOne("jev", `,"assets":{"photo":{"type":"image","format":"png","data_base64":"iVBORw0KGgo="}}`)}, logs: 1},
		{name: "box-without-header", req: clientRequest{Path: "/v1/systemone", Body: `{"model":"jev","state":"x","questions":{"b":{"type":"box","instructions":"the mug"}}}`}, logs: 1},
		{name: "box-old-model", req: clientRequest{Path: "/v1/systemone", Body: `{"model":"jev-old","state":"x","questions":{"b":{"type":"box","instructions":"the mug"}}}`}, logs: 1},
		{name: "images", req: clientRequest{Path: "/v1/systemone", Body: systemOne("jev", `,"images":["data:image/png;base64,iVBORw0KGgo="]`)}, logs: 1},
		{name: "bad-extra-header", req: clientRequest{Path: "/v1/systemone", Body: systemOne("jev", `,"extra_headers":{"bad header":"v"}`)}, logs: 1},
		// a key that does not authenticate is refused and logged before the body is checked
		{name: "auth/missing-key", logs: 1, allow: refusedLog, req: clientRequest{Path: "/v1/systemone", NoAuth: true, Body: systemOne("jev", "")}},
		{name: "auth/missing-key-empty-body", logs: 1, allow: refusedLog, req: clientRequest{Path: "/v1/systemone", NoAuth: true, Body: `{}`}},
		{name: "auth/wrong-key-missing-state", logs: 1, allow: refusedLog, req: clientRequest{Path: "/v1/systemone", NoAuth: true,
			Header: map[string]string{"Authorization": "Bearer sk-wrong-key-0123456789"}, Body: `{"model":"jev","questions":` + jevQuestions + `}`}},
	})
}

// TestSystemOneUpstreamErrors answers System One calls with TypeSafe's errors, and with answers
// LiteLLM cannot read: the client's error, the retries and the log are compared.
func TestSystemOneUpstreamErrors(t *testing.T) {
	pr := mainPair(t)
	detail := func(kind, msg string) string {
		return `{"detail":{"error_type":"` + kind + `","message":"` + msg + `"}}`
	}
	var cases []compatCase
	for _, e := range []struct {
		status int
		body   string
		tries  int
	}{
		{http.StatusBadRequest, detail("invalid_request_error", "bad"), 1},
		{http.StatusUnauthorized, detail("authentication_error", "bad key"), 1},
		{http.StatusForbidden, detail("authentication_error", "Must supply an API key!"), 1},
		{http.StatusNotFound, detail("not_found_error", "Model not found"), 1},
		{http.StatusUnprocessableEntity, `{"detail":[{"type":"value_error","loc":["body"],"msg":"bad"}]}`, 1},
		{http.StatusTooManyRequests, detail("rate_limit_error", "slow"), 3},
		{http.StatusInternalServerError, `{"detail":"boom"}`, 3},
		{http.StatusServiceUnavailable, detail("api_error", "backend down"), 3},
		{529, detail("overloaded_error", "busy"), 3},
	} {
		model := "jev-error"
		if e.tries > 1 {
			model = "jev-retry"
		}
		replies := make([]reply, e.tries)
		for i := range replies {
			replies[i] = errorReply(e.status, e.body, nil)
		}
		cases = append(cases, compatCase{
			name:    "upstream-" + http.StatusText(e.status),
			req:     clientRequest{Path: "/v1/systemone", Body: systemOne(model, "")},
			replies: replies,
			logs:    1,
		})
	}
	// a fallback's parameters are laid over the call its group is sent
	cases = append(cases, compatCase{
		name: "fallback-params",
		req: clientRequest{Path: "/v1/systemone", Body: systemOne("jev-error",
			`,"fallbacks":[{"model":"jev","state":"a new state","extra_headers":{"x-hop":"jev"}}]`)},
		replies: []reply{errorReply(http.StatusBadRequest, detail("invalid_request_error", "bad"), nil), jsonReply(jevAnswer)},
		// the failure of the first hop and the success of the fallback
		logs: 2,
	})
	// a fallback's drop_params wins over the body's: the first hop refuses safety_identifier unsent,
	// the fallback drops it
	cases = append(cases, compatCase{
		name: "fallback-drops-params",
		req: clientRequest{Path: "/v1/systemone", Body: systemOne("jev-error",
			`,"safety_identifier":"u","fallbacks":[{"model":"jev","drop_params":true}]`)},
		replies: []reply{jsonReply(jevAnswer)},
		logs:    2,
	})
	// and the other way: the first hop drops it and fails, the fallback refuses it unsent
	cases = append(cases, compatCase{
		name: "fallback-keeps-params",
		req: clientRequest{Path: "/v1/systemone", Body: systemOne("jev-error",
			`,"drop_params":true,"safety_identifier":"u","fallbacks":[{"model":"jev","drop_params":false}]`)},
		replies: []reply{errorReply(http.StatusBadRequest, detail("invalid_request_error", "bad"), nil), jsonReply(jevAnswer)},
		logs:    1,
	})
	for name, body := range map[string]string{
		"not-json": "not json", "no-confidence": jevAnswerNoConfidence, "bad-shape": jevAnswerBadShape,
	} {
		cases = append(cases, compatCase{
			name:    "answer-" + name,
			req:     clientRequest{Path: "/v1/systemone", Body: systemOne("jev-retry", "")},
			replies: []reply{jsonReply(body), jsonReply(body), jsonReply(body)},
			logs:    1,
		})
	}
	for i := range cases {
		cases[i].name = strings.ReplaceAll(strings.ToLower(cases[i].name), " ", "-")
	}
	pr.runCases(t, cases)
}

// TestSystemOneNumbers sends and answers numbers JSON holds and LiteLLM cannot write: one too large
// for a float, which httpx refuses to send, and an integer beyond 64 bits, which orjson fails to
// answer the client with.
func TestSystemOneNumbers(t *testing.T) {
	pr := mainPair(t)
	question := func(state, questions string) string {
		return `{"model":"jev-error","state":` + state + `,"questions":` + questions + `}`
	}
	const plain = `{"q":{"type":"noul","instructions":"x"}}`
	answer := func(rest string) []reply {
		return []reply{jsonReply(`{"model":"jev-latest","answers":{"q":{"type":"noul","noul":0.25}},` + rest + `}`)}
	}
	const usage = `"usage":{"input_tokens":42,"output_tokens":1}`
	ask := clientRequest{Path: "/v1/systemone", Body: question(`"x"`, plain)}
	pr.runCases(t, []compatCase{
		{name: "state-too-large", req: clientRequest{Path: "/v1/systemone", Body: question(`{"n":1e999}`, plain)}, logs: 1},
		{name: "state-too-small", req: clientRequest{Path: "/v1/systemone", Body: question(`{"a":[1,-1e999]}`, plain)}, logs: 1},
		{name: "question-too-large", req: clientRequest{Path: "/v1/systemone", Body: question(`"x"`, `{"q":{"type":"noul","instructions":"x","n":1e999}}`)}, logs: 1},
		{name: "retried", req: clientRequest{Path: "/v1/systemone", Body: strings.Replace(question(`{"n":1e999}`, plain), "jev-error", "jev-retry", 1)}, logs: 1},
		{name: "not-sent", req: clientRequest{Path: "/v1/systemone", Body: strings.TrimSuffix(question(`"x"`, plain), "}") + `,"foo":1e999}`}, replies: answer(usage), logs: 1},
		{name: "state-long-integer", req: clientRequest{Path: "/v1/systemone", Body: question(`{"n":123456789012345678901234567890}`, plain)}, replies: answer(usage), logs: 1},
		{name: "answer-uint64", req: ask, replies: answer(usage + `,"extra":18446744073709551615`), logs: 1},
		{name: "answer-above-uint64", req: ask, replies: answer(usage + `,"extra":18446744073709551616`), logs: 1},
		{name: "answer-below-int64", req: ask, replies: answer(usage + `,"extra":{"a":[-9223372036854775809]}`), logs: 1},
		{name: "answer-int64-min", req: ask, replies: answer(usage + `,"extra":-9223372036854775808`), logs: 1},
		{name: "usage-extra-above-uint64", req: ask, replies: answer(`"usage":{"input_tokens":42,"output_tokens":1,"foo":18446744073709551616}`), logs: 1},
		{name: "usage-cached-above-uint64", req: ask, replies: answer(`"usage":{"input_tokens":42,"output_tokens":1,"cached_tokens":18446744073709551616}`), logs: 1},
		{name: "usage-extra", req: ask, replies: answer(`"usage":{"input_tokens":42,"output_tokens":1,"foo":{"a":[1]},"bar":null}`), logs: 1},
		{name: "usage-extra-cost", req: ask, replies: answer(`"usage":{"input_tokens":42,"output_tokens":1,"foo":1,"cost":0.5}`), logs: 1},
		{name: "usage-cached", req: ask, replies: answer(`"usage":{"input_tokens":42,"output_tokens":1,"cached_tokens":5,"cache_write_tokens":2}`), logs: 1},
		{name: "usage-cached-above-input", req: ask, replies: answer(`"usage":{"input_tokens":42,"output_tokens":1,"cached_tokens":50}`), logs: 1},
		{name: "usage-cache-write-above-uint64", req: ask, replies: answer(`"usage":{"input_tokens":42,"output_tokens":1,"cache_write_tokens":"18446744073709551616"}`), logs: 1},
		{name: "usage-cached-below-int64", req: ask, replies: answer(`"usage":{"input_tokens":0,"output_tokens":1,"cached_tokens":-9223372036854775809}`), logs: 1},
		// LiteLLM's log of it has Infinity, which is no JSON: the receiver cannot read it
		{name: "answer-float-too-large", req: ask, replies: answer(usage + `,"extra":1e999`), drain: map[string]int{"meteor-llm": 1}},
		{name: "dropped-answer-above-uint64", req: ask, replies: []reply{jsonReply(`{"model":"m","answers":{"q":{"type":"noul","noul":0.25},"other":{"type":"noul","noul":1,"n":18446744073709551616}},` + usage + `}`)}, logs: 1},
		{name: "answer-extra-above-uint64", req: ask, replies: []reply{jsonReply(`{"model":"m","answers":{"q":{"type":"noul","noul":0.25,"n":18446744073709551616}},` + usage + `}`)}, logs: 1},
	})
}
