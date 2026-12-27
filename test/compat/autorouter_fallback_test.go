//go:build compat

package compat_test

import "net/http"

// errorTimes is n replies of an OpenAI server error, then the replies given.
func errorTimes(n int, then ...reply) []reply {
	var out []reply
	for range n {
		out = append(out, errorReply(http.StatusInternalServerError, openAIError500, nil))
	}
	return append(out, then...)
}

// openAIChatStreamError is a Chat Completions stream that fails on its first event.
const openAIChatStreamError = `data: {"error":{"message":"The server had an error while processing your request.","type":"server_error","param":null,"code":500}}` + "\n\n"

// routedFallbackCases are the calls of a complexity router whose tier fails: what its fallbacks get
// of the parameters the tier pinned (smart-pinned pins an output limit of 8000 and a temperature; a
// call harder than a greeting, a reasoning effort too), and a fallback that is a router itself
// (smart-next). They are compared in TestComplexityRouter.
var routedFallbackCases = []compatCase{
	{
		// a fallback gets the client's own output limits back, under each name it gave them, and
		// keeps the tier's temperature
		name: "pinned/chat",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"max_completion_tokens":30,"temperature":0.9,"num_retries":0}`},
		replies: errorTimes(1, jsonReply(openAIChatText)),
		logs:    2,
	},
	{
		// a client that set no limit has none on the fallback
		name: "pinned/chat/unlimited",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"hi"}],"num_retries":0}`},
		replies: errorTimes(1, jsonReply(openAIChatText)),
		logs:    2,
	},
	{
		// the tier's reasoning effort stays in place of the client's on the fallback
		name: "pinned/chat/effort",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"prove that the algorithm terminates, step by step"}],"max_tokens":20,"reasoning_effort":"high","num_retries":0}`},
		replies: errorTimes(1, jsonReply(openAIChatText)),
		logs:    2,
	},
	{
		name: "pinned/chat/stream",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"num_retries":0,"stream":true,"stream_options":{"include_usage":true}}`},
		replies: errorTimes(1, streamReply(openAIChatStream)),
		logs:    2,
	},
	{
		// each retry of the fallback too
		name: "pinned/chat/retried",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"num_retries":1,"fallbacks":[{"tier-pinned":["tier-next"]}]}`},
		replies: errorTimes(2, jsonReply(openAIChatText)),
		logs:    2,
	},
	{
		// a fallback's own parameters win over the client's and the tier's, and stay for the next
		// one; the log has them
		name: "pinned/chat/own-params",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"num_retries":0,` +
				`"fallbacks":[{"tier-pinned":[{"model":"tier-next","temperature":0.7},{"model":"router-backup","max_tokens":77}]}]}`},
		replies: errorTimes(2, jsonReply(openAIChatText)),
		logs:    2,
	},
	{
		name: "pinned/chat/context-window",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"num_retries":0,"context_window_fallbacks":[{"tier-pinned":["tier-next"]}]}`},
		replies: []reply{errorReply(http.StatusBadRequest, openAIContextWindow, nil), jsonReply(openAIChatText)},
		logs:    2,
	},
	{
		name: "pinned/chat/content-policy",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"num_retries":0,"content_policy_fallbacks":[{"tier-pinned":["tier-next"]}]}`},
		replies: []reply{errorReply(http.StatusBadRequest,
			`{"error":{"message":"Your request was rejected by our safety system.","type":"invalid_request_error","param":null,"code":"content_policy_violation"}}`, nil),
			jsonReply(openAIChatText)},
		logs: 2,
	},
	{
		// the routed group's next order is a fallback too, and a limit is given back as a whole number
		name: "pinned/chat/order",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-order","messages":[{"role":"user","content":"hi"}],"max_tokens":"30","num_retries":0}`},
		replies: append([]reply{jsonReply(jevTierSimple)}, errorTimes(1, jsonReply(openAIChatText))...),
		logs:    3,
	},
	{
		// a chain keyed by the router's name serves the group it routed to when the group has none
		name: "pinned/chat/keyed-by-router",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"num_retries":0,"fallbacks":[{"smart-pinned":["tier-next"]}]}`},
		replies: errorTimes(1, jsonReply(openAIChatText)),
		logs:    2,
	},
	{
		name:    "pinned/responses",
		req:     clientRequest{Path: "/v1/responses", Body: `{"model":"smart-pinned","input":"hi","max_output_tokens":20,"num_retries":0}`},
		replies: errorTimes(1, jsonReply(openAIText)),
		logs:    2,
	},
	{
		name:    "pinned/responses/stream",
		req:     clientRequest{Path: "/v1/responses", Body: `{"model":"smart-pinned","input":"hi","max_output_tokens":20,"num_retries":0,"stream":true}`},
		replies: errorTimes(1, streamReply(openAIStream)),
		logs:    2,
	},
	{
		// a stream cut after text: the fallback that goes on keeps the tier's limit, less the output
		name: "pinned/responses/cut",
		req:  clientRequest{Path: "/v1/responses", Body: `{"model":"smart-pinned","input":"hi","max_output_tokens":20,"num_retries":0,"stream":true}`},
		replies: []reply{streamReply(cutStream(openAIStream, 5, openAIStreamError)),
			streamReply(openAIStreamBackup)},
		logs: 2,
	},
	{
		// a chat stream that fails on its first event is an attempt that failed: the next fallback of
		// the tier's chain serves the call, with the client's limit
		name: "pinned/chat/first-event",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"num_retries":0,"stream":true,"stream_options":{"include_usage":true},` +
				`"fallbacks":[{"tier-pinned":["router-backup","tier-next"]}]}`},
		replies: errorTimes(1, streamReply(openAIChatStreamError), streamReply(openAIChatStream)),
		logs:    2,
	},
	{
		// a fallback whose stream was opened goes on along its own chain, not back to the tier's: that
		// is no chain of the fallback's, nor of the group the client asked for
		name: "pinned/responses/opened",
		req: clientRequest{Path: "/v1/responses",
			Body: `{"model":"smart-pinned","input":"hi","max_output_tokens":20,"num_retries":0,"stream":true,"fallbacks":[{"tier-pinned":["router-backup","tier-next"]},{"router-backup":["gpt-native"]}]}`},
		replies: append(errorTimes(1, streamReply(cutStream(openAIStreamBackup, 1, openAIStreamError))), errorTimes(1, streamReply(openAIStream))...),
		logs:    1,
	},
	{
		// the Messages API on an Anthropic deployment, whose requests are not translated
		name: "pinned/messages",
		req: clientRequest{Path: "/v1/messages",
			Body: `{"model":"smart","max_tokens":20,"messages":[{"role":"user","content":"design a retry system"}],"num_retries":0,"fallbacks":[{"tier-reasoning":["claude-native"]}]}`},
		replies: []reply{jsonReply(jevTierReasoning), errorReply(http.StatusInternalServerError, anthropicError500, nil), jsonReply(anthropicText)},
		logs:    3,
	},
	{
		// a fallback that is a router routes the call again: its tier's limit against the client's,
		// its parameters over the first tier's; the answer and the log tell its decision
		name: "router/chat",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"num_retries":0,"fallbacks":[{"tier-pinned":["smart-next"]}]}`},
		replies: errorTimes(1, jsonReply(openAIChatText)),
		logs:    2,
	},
	{
		name: "router/chat/lowered",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"hi"}],"max_tokens":5000,"num_retries":0,"fallbacks":[{"tier-pinned":["smart-next"]}]}`},
		replies: errorTimes(1, jsonReply(openAIChatText)),
		logs:    2,
	},
	{
		name: "router/chat/stream",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"num_retries":0,"stream":true,"stream_options":{"include_usage":true},` +
				`"fallbacks":[{"tier-pinned":["smart-next"]}]}`},
		replies: errorTimes(1, streamReply(openAIChatStream)),
		logs:    2,
	},
	{
		// its tier is not retried, and has the fallbacks keyed by its name
		name: "router/chat/fails",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"num_retries":1,` +
				`"fallbacks":[{"tier-pinned":["smart-next"]},{"smart-next":["router-backup"]}]}`},
		replies: errorTimes(2, jsonReply(openAIChatText)),
		logs:    2,
	},
	{
		// a router whose classifier asks Jev asks it again for the fallback
		name: "router/chat/classified",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"smart-pinned","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"num_retries":0,"fallbacks":[{"tier-pinned":["smart"]}]}`},
		replies: errorTimes(1, jsonReply(jevTierComplex), jsonReply(openAIChatText)),
		logs:    3,
	},
	{
		// a group that is no router falls back to one
		name: "router/chat/from-group",
		req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"tier-pinned","messages":[{"role":"user","content":"hi"}],"max_tokens":20,"num_retries":0,"fallbacks":[{"tier-pinned":["smart-next"]}]}`},
		replies: errorTimes(1, jsonReply(openAIChatText)),
		logs:    2,
	},
	{
		// the row of the classifier's call names the deployment whose failure the router serves; its
		// cost is not told, as the first group had no classifier
		name: "router/messages",
		req: clientRequest{Path: "/v1/messages",
			Body: `{"model":"claude-native","max_tokens":20,"messages":[{"role":"user","content":"design a retry system"}],"num_retries":0,"fallbacks":[{"claude-native":["smart"]}]}`},
		replies: []reply{errorReply(http.StatusInternalServerError, anthropicError500, nil), jsonReply(jevTierReasoning), jsonReply(anthropicText)},
		logs:    3,
	},
	{
		name: "router/responses",
		req: clientRequest{Path: "/v1/responses",
			Body: `{"model":"smart-pinned","input":"hi","max_output_tokens":20,"num_retries":0,"fallbacks":[{"tier-pinned":["smart-next"]}]}`},
		replies: errorTimes(1, jsonReply(openAIText)),
		logs:    2,
	},
}
