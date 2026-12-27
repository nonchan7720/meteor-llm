//go:build compat

package compat_test

import "testing"

// TestFailedResponse compares Responses streams the provider ends with an error of its own, a failed
// response or an error event: whether another deployment is tried, the failure the client gets, and the
// exception and the code of the log.
func TestFailedResponse(t *testing.T) {
	pr := mainPair(t)
	req := clientRequest{Path: "/v1/responses", Body: `{"model":"router-early","input":"hi","stream":true,"num_retries":1}`}
	failed := func(err string) string {
		return "event: response.failed\ndata: {\"type\":\"response.failed\",\"sequence_number\":2,\"response\":{\"id\":\"resp_up\"," +
			"\"object\":\"response\",\"created_at\":1765000000,\"status\":\"failed\",\"model\":\"gpt-upstream\",\"output\":[],\"error\":" + err + "}}\n\n"
	}
	event := func(err string) string {
		return "event: error\ndata: {\"type\":\"error\",\"sequence_number\":2,\"error\":" + err + "}\n\n"
	}
	var cases []compatCase
	add := func(name, event string, tries int) {
		stream := streamReply(cutStream(openAIStream, 2, event))
		c := compatCase{name: name, req: req, logs: 1}
		for range tries {
			c.replies = append(c.replies, stream)
		}
		cases = append(cases, c)
	}
	for _, e := range []struct {
		name, err string
		tries     int
	}{
		{"server-error", `{"code":"server_error","message":"boom"}`, 2},
		{"rate-limit", `{"code":"rate_limit_exceeded","message":"boom"}`, 2},
		{"quota", `{"code":"insufficient_quota","message":"boom"}`, 2},
		{"flex", `{"code":"flex_unavailable","message":"boom"}`, 2},
		{"unknown-code", `{"code":"odd","message":"boom"}`, 2},
		{"unknown-code-rate-limit", `{"code":"odd","type":"rate_limit_error","message":"boom"}`, 2},
		{"unknown-code-quota", `{"code":"odd","type":"insufficient_quota","message":"boom"}`, 2},
		{"type-quota", `{"type":"insufficient_quota","message":"boom"}`, 2},
		{"status-type-quota", `{"code":"500","type":"insufficient_quota","message":"boom"}`, 2},
		{"type-invalid", `{"type":"invalid_request_error","message":"boom"}`, 1},
		{"no-code", `{"message":"boom"}`, 2},
		{"type-rate-limit", `{"type":"rate_limit_error","message":"boom"}`, 2},
		{"prompt", `{"code":"invalid_prompt","message":"boom"}`, 1},
		{"policy", `{"code":"content_policy_violation","message":"boom"}`, 1},
		{"model", `{"code":"model_not_found","message":"boom"}`, 1},
		// fields of other types than OpenAI's
		{"type-number", `{"code":"odd","type":429,"message":"boom"}`, 2},
		{"message-number", `{"code":"server_error","message":5}`, 2},
		{"text", `"boom"`, 2},
	} {
		add("failed/"+e.name, failed(e.err), e.tries)
		if e.name != "no-code" {
			add("error/"+e.name, event(e.err), e.tries)
		}
	}
	add("failed/no-error", failed("null"), 2)
	// an error event of the Messages API whose error has no type is none for LiteLLM
	for name, err := range map[string]string{
		"type-number": `{"type":429,"message":"boom"}`, "no-type": `{"message":"boom"}`, "text": `"boom"`,
	} {
		cases = append(cases, compatCase{
			name: "messages/" + name, logs: 1,
			req:     clientRequest{Path: "/v1/messages", Body: `{"model":"claude-native","max_tokens":64,"messages":[{"role":"user","content":"hi"}],"stream":true}`},
			replies: []reply{streamReply(cutStream(anthropicStream, 4, event(err)))},
		})
	}
	pr.runCases(t, cases)
}
