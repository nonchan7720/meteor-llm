//go:build compat

package compat_test

import (
	"net/http"
	"testing"
)

// Jev's answers to the complexity router's tier question.
const (
	jevTierComplex = `{"model":"jev-1.14.0","answers":{"tier":{"type":"choice","choice":"COMPLEX","probabilities":{"COMPLEX":0.7,"SIMPLE":0.3},"confidence":0.6}},` +
		`"usage":{"input_tokens":1000,"output_tokens":3}}`
	jevTierSimple = `{"model":"jev-1.14.0","answers":{"tier":{"type":"choice","choice":"SIMPLE","probabilities":{"SIMPLE":0.9,"MEDIUM":0.1},"confidence":0.8}},` +
		`"usage":{"input_tokens":800,"output_tokens":3}}`
	jevTierReasoning = `{"model":"jev-1.14.0","answers":{"tier":{"type":"choice","choice":"REASONING","probabilities":{"REASONING":0.8,"COMPLEX":0.2},"confidence":0.7}},` +
		`"usage":{"input_tokens":900,"output_tokens":3}}`
	jevTierUnknown = `{"model":"jev-1.14.0","answers":{"tier":{"type":"choice","choice":"HUGE","probabilities":{"HUGE":1.0}}},` +
		`"usage":{"input_tokens":800,"output_tokens":3}}`
	jevTierError = `{"error":{"message":"overloaded"}}`
)

// TestComplexityRouter sends calls to LiteLLM's complexity router (auto_router/complexity_router
// with classifier_type jev): the classifier's System One call, the routed call, the answer, the
// headers and the logs of both calls are compared with LiteLLM's.
func TestComplexityRouter(t *testing.T) {
	pr := mainPair(t)
	pr.runCases(t, append([]compatCase{
		{
			// Jev classifies through the typesafe deployment; the routed call gets the tier model's
			// output limit in place of the caller's
			name: "chat/deployment",
			req: clientRequest{Path: "/v1/chat/completions",
				Body: `{"model":"smart","messages":[{"role":"system","content":"You are terse."},{"role":"user","content":"design a retry system"}],"max_tokens":100}`},
			replies: []reply{jsonReply(jevTierComplex), jsonReply(openAIChatText)},
			logs:    2,
		},
		{
			name: "chat/conversation",
			req: clientRequest{Path: "/v1/chat/completions",
				Body: `{"model":"smart","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"hello"},{"role":"user","content":"what is 2+2"}]}`},
			replies: []reply{jsonReply(jevTierSimple), jsonReply(openAIChatText)},
			logs:    2,
		},
		{
			name:    "responses/deployment",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"smart","input":"design a retry system","max_output_tokens":50}`},
			replies: []reply{jsonReply(jevTierComplex), jsonReply(openAIText)},
			logs:    2,
		},
		{
			// the Messages API's system prompt is not quoted to the classifier
			name: "messages/deployment",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"smart","max_tokens":20,"system":"be brief","messages":[{"role":"user","content":[{"type":"text","text":"design a retry system"}]}]}`},
			replies: []reply{jsonReply(jevTierComplex), jsonReply(openAIText)},
			logs:    2,
		},
		{
			// each chunk names the alias the client asked for
			name: "chat/stream",
			req: clientRequest{Path: "/v1/chat/completions",
				Body: `{"model":"smart","messages":[{"role":"user","content":"design a retry system"}],"stream":true,"stream_options":{"include_usage":true}}`},
			replies: []reply{jsonReply(jevTierComplex), streamReply(openAIChatStream)},
			logs:    2,
		},
		{
			name:    "responses/stream",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"smart","input":"design a retry system","stream":true}`},
			replies: []reply{jsonReply(jevTierComplex), streamReply(openAIStream)},
			logs:    2,
		},
		{
			name:    "chat/direct",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"smart-direct","messages":[{"role":"user","content":"design a retry system"}]}`},
			replies: []reply{jsonReply(jevTierComplex), jsonReply(openAIChatText)},
			logs:    2,
		},
		{
			// the client's danger-zone headers are not sent to the classifier (through a deployment or
			// directly), only to a System One call the client makes
			name: "chat/classifier-headers",
			req: clientRequest{Path: "/v1/chat/completions", Header: map[string]string{"typesafe-danger-zone-long-context": "true"},
				Body: `{"model":"smart","messages":[{"role":"user","content":"design a retry system"}]}`},
			replies: []reply{jsonReply(jevTierComplex), jsonReply(openAIChatText)},
			logs:    2,
		},
		{
			name: "chat/direct/classifier-headers",
			req: clientRequest{Path: "/v1/chat/completions", Header: map[string]string{"typesafe-danger-zone-long-context": "true"},
				Body: `{"model":"smart-direct","messages":[{"role":"user","content":"design a retry system"}]}`},
			replies: []reply{jsonReply(jevTierComplex), jsonReply(openAIChatText)},
			logs:    2,
		},
		{
			// the classifier's failure falls back to the heuristic scorer
			name:    "chat/classifier-fails",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"smart","messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{errorReply(http.StatusInternalServerError, jevTierError, nil), jsonReply(openAIChatText)},
			logs:    2,
		},
		{
			name:    "chat/unknown-tier",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"smart","messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{jsonReply(jevTierUnknown), jsonReply(openAIChatText)},
			logs:    2,
		},
		{
			name:    "chat/escalation",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"smart","messages":[{"role":"user","content":"LITELLM ESCALATE hi"}]}`},
			replies: []reply{jsonReply(jevTierSimple), jsonReply(openAIChatText)},
			logs:    2,
		},
		{
			// Claude Code's auxiliary calls go to the cheapest tier, unclassified
			name: "chat/housekeeping",
			req: clientRequest{Path: "/v1/chat/completions", Header: map[string]string{"x-claude-code-request-class": "auxiliary"},
				Body: `{"model":"smart","messages":[{"role":"user","content":"design a retry system"}]}`},
			replies: []reply{jsonReply(openAIChatText)},
			logs:    1,
		},
		{
			name:    "chat/heuristic",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"smart-heuristic","messages":[{"role":"user","content":"prove that the algorithm terminates, step by step"}]}`},
			replies: []reply{jsonReply(openAIChatText)},
			logs:    1,
		},
		{
			// the tier's group fails: its fallback serves the call, whose answer keeps the provider's
			// model name, and whose stream names the fallback's group
			name: "chat/fallback",
			req:  clientRequest{Path: "/v1/chat/completions", Body: `{"model":"smart","messages":[{"role":"user","content":"hi"}],"num_retries":0}`},
			replies: []reply{jsonReply(jevTierSimple), errorReply(http.StatusInternalServerError, openAIError500, nil),
				jsonReply(openAIChatText)},
			logs: 3,
		},
		{
			name: "chat/fallback/stream",
			req: clientRequest{Path: "/v1/chat/completions",
				Body: `{"model":"smart","messages":[{"role":"user","content":"hi"}],"num_retries":0,"stream":true,"stream_options":{"include_usage":true}}`},
			replies: []reply{jsonReply(jevTierSimple), errorReply(http.StatusInternalServerError, openAIError500, nil),
				streamReply(openAIChatStream)},
			logs: 3,
		},
		{
			// LiteLLM retries no attempt on the group the router routed to, however many deployments
			// it has: a failure the group has no fallback for answers the call
			name:    "chat/routed/unretried",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"smart","messages":[{"role":"user","content":"design a retry system"}],"num_retries":1}`},
			replies: []reply{jsonReply(jevTierComplex), errorReply(http.StatusInternalServerError, openAIError500, nil)},
			logs:    2,
		},
		{
			name:    "chat/routed/unretried/pair",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"smart-pair","messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{jsonReply(jevTierSimple), errorReply(http.StatusInternalServerError, openAIError500, nil)},
			logs:    2,
		},
		{
			// the routed group's next order is a fallback step, retried as LiteLLM retries it
			name: "chat/routed/unretried/order",
			req:  clientRequest{Path: "/v1/chat/completions", Body: `{"model":"smart-order","messages":[{"role":"user","content":"hi"}],"num_retries":1}`},
			replies: []reply{jsonReply(jevTierSimple), errorReply(http.StatusInternalServerError, openAIError500, nil),
				errorReply(http.StatusInternalServerError, openAIError500, nil), errorReply(http.StatusInternalServerError, openAIError500, nil),
				jsonReply(openAIChatText)},
			logs: 2,
		},
		{
			// the fallback is retried as the router retries any group
			name: "chat/fallback/retried",
			req:  clientRequest{Path: "/v1/chat/completions", Body: `{"model":"smart","messages":[{"role":"user","content":"hi"}]}`},
			replies: []reply{jsonReply(jevTierSimple), errorReply(http.StatusInternalServerError, openAIError500, nil),
				errorReply(http.StatusInternalServerError, openAIError500, nil), errorReply(http.StatusInternalServerError, openAIError500, nil),
				jsonReply(openAIChatText)},
			logs: 3,
		},
		{
			// the fallback's stream could still be retried (the tier's is not): it starts the client's
			// before the router returns it, and tells the routing no more than one it returned does
			name: "chat/fallback/stream/held",
			req: clientRequest{Path: "/v1/chat/completions",
				Body: `{"model":"smart","messages":[{"role":"user","content":"hi"}],"num_retries":1,"stream":true,"stream_options":{"include_usage":true}}`},
			replies: []reply{jsonReply(jevTierSimple), errorReply(http.StatusInternalServerError, openAIError500, nil),
				errorReply(http.StatusInternalServerError, openAIError500, nil), streamReply(openAIChatStream)},
			logs: 3,
		},
		{
			name: "responses/fallback/stream",
			req:  clientRequest{Path: "/v1/responses", Body: `{"model":"smart","input":"hi","num_retries":0,"stream":true}`},
			replies: []reply{jsonReply(jevTierSimple), errorReply(http.StatusInternalServerError, openAIError500, nil),
				streamReply(openAIStream)},
			logs: 3,
		},
		{
			// a fallback's answer keeps the provider's model name; its Messages stream names the router,
			// as every Messages stream names the model asked for (max_tokens is the tier's own: these compare
			// the names)
			name: "messages/fallback",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"smart","max_tokens":16000,"messages":[{"role":"user","content":"hi"}],"num_retries":0,"fallbacks":["claude-native"]}`},
			replies: []reply{jsonReply(jevTierReasoning), errorReply(http.StatusInternalServerError, anthropicError500, nil),
				jsonReply(anthropicText)},
			logs: 3,
		},
		{
			name: "messages/fallback/stream",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"smart","max_tokens":16000,"messages":[{"role":"user","content":"hi"}],"num_retries":0,"fallbacks":["claude-native"],"stream":true}`},
			replies: []reply{jsonReply(jevTierReasoning), errorReply(http.StatusInternalServerError, anthropicError500, nil),
				streamReply(anthropicStream)},
			logs: 3,
		},
		{
			name: "raw/messages/fallback/stream",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"smart-raw","max_tokens":16000,"messages":[{"role":"user","content":"hi"}],"num_retries":0,"fallbacks":["claude-native"],"stream":true}`},
			replies: []reply{jsonReply(jevTierReasoning), errorReply(http.StatusInternalServerError, anthropicError500, nil),
				streamReply(anthropicStream)},
			logs: 3,
		},
		{
			// a router that returns the raw model name leaves the routed model's own name on the
			// answer, translated or not, streamed or not
			name:    "raw/chat",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"smart-raw","messages":[{"role":"user","content":"design a retry system"}]}`},
			replies: []reply{jsonReply(jevTierComplex), jsonReply(openAIChatText)},
			logs:    2,
		},
		{
			name: "raw/chat/stream",
			req: clientRequest{Path: "/v1/chat/completions",
				Body: `{"model":"smart-raw","messages":[{"role":"user","content":"design a retry system"}],"stream":true,"stream_options":{"include_usage":true}}`},
			replies: []reply{jsonReply(jevTierComplex), streamReply(openAIChatStream)},
			logs:    2,
		},
		{
			name: "raw/messages",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"smart-raw","max_tokens":20,"messages":[{"role":"user","content":[{"type":"text","text":"design a retry system"}]}]}`},
			replies: []reply{jsonReply(jevTierComplex), jsonReply(openAIText)},
			logs:    2,
		},
		{
			name: "raw/messages/stream",
			req: clientRequest{Path: "/v1/messages",
				Body: `{"model":"smart-raw","max_tokens":20,"stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"design a retry system"}]}]}`},
			replies: []reply{jsonReply(jevTierComplex), streamReply(openAIStream)},
			logs:    2,
		},
		{
			name:    "raw/responses",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"smart-raw","input":"design a retry system","max_output_tokens":50}`},
			replies: []reply{jsonReply(jevTierReasoning), jsonReply(anthropicText)},
			logs:    2,
		},
		{
			name:    "raw/responses/stream",
			req:     clientRequest{Path: "/v1/responses", Body: `{"model":"smart-raw","input":"design a retry system","stream":true}`},
			replies: []reply{jsonReply(jevTierReasoning), streamReply(anthropicStream)},
			logs:    2,
		},
		{
			// a conversation with no user turn goes to the default model
			name:    "chat/no-ask",
			req:     clientRequest{Path: "/v1/chat/completions", Body: `{"model":"smart","messages":[{"role":"system","content":"s"},{"role":"assistant","content":"a"}]}`},
			replies: []reply{jsonReply(openAIChatText)},
			logs:    1,
		},
	}, routedFallbackCases...))
}
