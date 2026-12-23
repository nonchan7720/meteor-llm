//go:build compat

package compat_test

// Application inference profiles, whose ARN names no model (profile-bedrock*): LiteLLM sends one to
// Converse, or to InvokeModel for the Messages API when its id says "claude", with the capabilities
// of a model it knows nothing of; on the invoke/ route it answers 404, as it cannot tell the
// provider. The cases are run by the tests of each route.

const profileThinking = `"thinking":{"type":"enabled","budget_tokens":1024},`

func profileMessages(model, more string) clientRequest {
	return clientRequest{Path: "/v1/messages",
		Body: `{"model":"` + model + `","max_tokens":2000,` + more + `"messages":[{"role":"user","content":"hi"}]}`}
}

func profileResponses(model, more string) clientRequest {
	return clientRequest{Path: "/v1/responses", Body: `{"model":"` + model + `",` + more + `"input":"hi"}`}
}

func profileChat(model, more string) clientRequest {
	return clientRequest{Path: "/v1/chat/completions", Body: `{"model":"` + model + `",` + more + `"messages":[{"role":"user","content":"hi"}]}`}
}

// claudeProfileCases are the Messages API's, through InvokeModel.
func claudeProfileCases() []compatCase {
	const system = `"system":[{"type":"text","text":"be brief","cache_control":{"type":"ephemeral"}}],`
	answer := []reply{jsonReply(anthropicText)}
	return []compatCase{
		{name: "messages/profile", logs: 1, req: profileMessages("profile-bedrock-claude", ""), replies: answer},
		{name: "messages/profile-thinking", logs: 1, req: profileMessages("profile-bedrock-claude", profileThinking+system), replies: answer},
		{name: "messages/profile-adaptive", logs: 1, replies: answer,
			req: profileMessages("profile-bedrock-claude", `"thinking":{"type":"adaptive"},"output_config":{"effort":"high"},`)},
		{name: "messages/profile-effort", logs: 1, req: profileMessages("profile-bedrock-claude", `"reasoning_effort":"high",`), replies: answer},
		{name: "messages/profile-invoke-route", logs: 1, req: profileMessages("profile-bedrock-invoke-claude", system), replies: answer},
	}
}

// converseProfileCases are the Messages and Responses APIs', through Converse, or refused on the
// invoke/ route: a parameter the route does not take first.
func converseProfileCases() []compatCase {
	answer := []reply{jsonReply(converseText)}
	cases := []compatCase{
		{name: "messages-profile/text", req: profileMessages("profile-bedrock", ""), replies: answer},
		{name: "responses-profile/text", req: profileResponses("profile-bedrock", ""), replies: answer},
		{name: "responses-profile/claude", req: profileResponses("profile-bedrock-claude", ""), replies: answer},
		{name: "messages-invoke-profile/text", req: profileMessages("profile-bedrock-invoke", "")},
		{name: "messages-invoke-profile/stream", req: profileMessages("profile-bedrock-invoke", `"stream":true,`)},
		{name: "messages-invoke-profile/tools", req: profileMessages("profile-bedrock-invoke", `"tools":[{"name":"f","input_schema":{"type":"object"}}],`)},
		{name: "messages-invoke-profile/thinking", req: profileMessages("profile-bedrock-invoke", profileThinking)},
		{name: "messages-invoke-profile/top-k", req: profileMessages("profile-bedrock-invoke", `"top_k":5,`)},
		{name: "messages-invoke-profile/sampling", req: profileMessages("profile-bedrock-invoke", `"stop_sequences":["x"],"temperature":0.5,`)},
		{name: "responses-invoke-profile/text", req: profileResponses("profile-bedrock-invoke", "")},
		{name: "responses-invoke-profile/claude", req: profileResponses("profile-bedrock-invoke-claude", "")},
		{name: "responses-invoke-profile/stream", req: profileResponses("profile-bedrock-invoke", `"stream":true,`)},
		{name: "responses-invoke-profile/tools", req: profileResponses("profile-bedrock-invoke", `"tools":[`+weatherToolOpenAI+`],`)},
	}
	for i := range cases {
		cases[i].logs = 1
	}
	return cases
}

// chatProfileCases are Chat Completions'; the refusal cools the deployment down as Bedrock's own
// 404 does.
func chatProfileCases() []compatCase {
	answer := []reply{jsonReply(converseText)}
	cases := []compatCase{
		{name: "bedrock-profile/text", req: profileChat("profile-bedrock", ""), replies: answer},
		{name: "bedrock-profile/claude", req: profileChat("profile-bedrock-claude", ""), replies: answer},
		{name: "bedrock-invoke-profile/text", req: profileChat("profile-bedrock-invoke", "")},
		{name: "bedrock-invoke-profile/claude", req: profileChat("profile-bedrock-invoke-claude", "")},
		{name: "bedrock-invoke-profile/stream", req: profileChat("profile-bedrock-invoke", `"stream":true,`)},
		{name: "bedrock-invoke-profile/tools", req: profileChat("profile-bedrock-invoke", `"tools":[`+chatWeatherTool+`],`)},
		{name: "bedrock-invoke-profile/params", req: profileChat("profile-bedrock-invoke", `"temperature":0.5,"max_tokens":10,"top_p":0.5,"stop":["x"],`)},
		{name: "bedrock-invoke-profile/seed", req: profileChat("profile-bedrock-invoke", `"seed":3,`)},
		{name: "bedrock-invoke-profile/seed-dropped", req: profileChat("profile-bedrock-invoke", `"seed":3,"drop_params":true,`)},
		{name: "bedrock-invoke-profile/cooldown-refused", req: profileChat("profile-bedrock-cooled", `"seed":3,`)},
		{name: "bedrock-invoke-profile/cooldown-trip", req: profileChat("profile-bedrock-cooled", "")},
		{name: "bedrock-invoke-profile/cooldown", req: profileChat("profile-bedrock-cooled", "")},
	}
	for i := range cases {
		cases[i].logs = 1
	}
	return cases
}
