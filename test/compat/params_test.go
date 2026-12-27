//go:build compat

package compat_test

import (
	"net/http"
	"strings"
	"testing"
)

// ownedParams are keyword arguments LiteLLM owns, from each of its roots (LiteLLMOptions,
// ConnectionSettings, InternalState, the agentic loop's, KWARG_ARTIFACTS and INTERNAL_KWARG_PREFIX),
// and fields LiteLLM does not know: none of the first reaches a provider or the log.
const ownedParams = `"fastest_response":true,"complete_response":true,"ensure_alternating_roles":true,` +
	`"user_continue_message":{"role":"user","content":"go on"},"supports_system_message":true,"rpm":5,"tpm":7,"weight":2,` +
	`"order":1,"silent_model":"x","ttl":30,"id":"owned-id","merge_reasoning_content_in_choices":true,` +
	`"enable_json_schema_validation":true,"stream_chunk_size":5,"keepalive_seconds":3,"verbose":false,` +
	`"roles":{"user":{"pre_message":"x"}},"bos_token":"<s>","hf_model_name":"x","search_tool_name":"x",` +
	`"disable_add_transform_inline_image_block":true,"thought_signature_in_tool_call_id":true,` +
	`"log_client_error_tracebacks":false,"region_name":"eu","ssl_verify":true,"preset_cache_key":"k",` +
	`"completion_call_id":"c","data_residency":"eu","cache_key":"ck","stream_response":{},"fallback_depth":0,` +
	`"attempted_targets":[],"async_call":true,"text_completion":false,"model_alias_map":{},"max_agentic_loops":3,` +
	`"_litellm_owned":1,"use_client":true,"model_config":{},` +
	`"_complexity_router_unknown":1,"_private_unknown":1,"unknown_field":"keep","top_k":3`

// ownedStreamParams are ownedParams without those that change how LiteLLM streams (and fail its stream).
var ownedStreamParams = strings.NewReplacer(`"complete_response":true,`, "", `"stream_response":{},`, "",
	`"stream_chunk_size":5,`, "").Replace(ownedParams)

// clientMetadata is metadata of every kind: OpenAI takes string values alone, but hidden_params;
// Anthropic its user_id alone; the router clears its own stamps.
const clientMetadata = `"metadata":{"user_id":"u-1","_complexity_router_return_raw_model_name":"yes",` +
	`"_session_deployment_affinity_ttl":"5","_x":"y","plain":"z","num":1,"obj":{"a":"b"},"hidden_params":"h"}`

// sensitiveSchema has properties named as credentials are.
const sensitiveSchema = `{"type":"object","properties":{"api_key":{"type":"string"},"city":{"type":"string"},"headers":{"type":"object"},"token":{"type":"string"}},"required":["city"]}`

// TestLiteLLMParams: the fields a provider gets, and the parameters the call logs, are those LiteLLM
// sends and logs. A provider of the call's own API (Responses on OpenAI and Azure, Messages on
// Anthropic) gets the fields that API names alone; a translated call passes the fields that are no
// OpenAI parameter on to the provider; LiteLLM's own keyword arguments reach neither. A
// translated call is logged with the parameters of the request LiteLLM translated.
func TestLiteLLMParams(t *testing.T) {
	pr := mainPair(t)
	converseStreamReply := reply{Status: http.StatusOK, ContentType: converseStreamType, Body: converseStream}
	responses := func(name, model, fields string, r reply) compatCase {
		return compatCase{name: name, logs: 1, replies: []reply{r},
			req: clientRequest{Path: "/v1/responses", Body: `{"model":"` + model + `","input":"Say hello",` + fields + `}`}}
	}
	messages := func(name, model, fields string, r reply) compatCase {
		return compatCase{name: name, logs: 1, replies: []reply{r}, req: clientRequest{Path: "/v1/messages",
			Body: `{"model":"` + model + `","max_tokens":256,"messages":[{"role":"user","content":"Say hello"}],` + fields + `}`}}
	}
	chat := func(name, model, fields string, r reply) compatCase {
		return compatCase{name: name, logs: 1, replies: []reply{r}, req: clientRequest{Path: "/v1/chat/completions",
			Body: `{"model":"` + model + `","messages":[{"role":"user","content":"Say hello"}],` + fields + `}`}}
	}
	pr.runCases(t, []compatCase{
		// the Responses API on OpenAI and Azure
		responses("responses/owned", "gpt-native", ownedParams, jsonReply(openAIText)),
		responses("responses/owned-stream", "gpt-native", `"stream":true,`+ownedStreamParams, streamReply(openAIStream)),
		responses("responses/azure-owned", "gpt-azure", ownedParams, jsonReply(openAIText)),
		responses("responses/null", "gpt-native", `"temperature":null,"top_p":0.5`, jsonReply(openAIText)),
		// fields of other APIs, and those the Responses API has that LiteLLM does not name
		responses("responses/other-fields", "gpt-native", `"conversation":"conv_1","max_tokens":100,"stop":["x"],"n":1`, jsonReply(openAIText)),
		// an extra_body that is no object fails the call, once its parameters are mapped
		responses("responses/extra-body-no-object", "gpt-native", `"num_retries":0,"temperature":0.3,"extra_body":"x"`, jsonReply(openAIText)),
		responses("responses/extra-body-no-object-azure", "gpt-azure", `"num_retries":0,"max_output_tokens":4,"extra_body":[1]`, jsonReply(openAIText)),
		responses("responses/extra-body-no-object-stream", "gpt-native", `"num_retries":0,"stream":true,"extra_body":1`, streamReply(openAIStream)),
		responses("responses/extra-body-empty", "gpt-native", `"extra_body":[]`, jsonReply(openAIText)),
		messages("messages-to-openai/extra-body-no-object", "gpt-native", `"num_retries":0,"extra_body":"x"`, jsonReply(openAIText)),
		responses("responses/extra-body", "gpt-native", `"extra_body":{"foo":1,"temperature":0.3}`, jsonReply(openAIText)),
		// a chat reasoning_effort is the reasoning of a request without one (on Azure: gpt-native's model is
		// not known to reason, so an effort is refused there, see TestResponsesParams)
		responses("responses/reasoning-effort", "gpt-azure", `"reasoning_effort":"low"`, jsonReply(openAIText)),
		responses("responses/reasoning-effort-stream", "gpt-azure", `"stream":true,"reasoning":null,"reasoning_effort":"low"`, streamReply(openAIStream)),
		responses("responses/reasoning-effort-object", "gpt-azure", `"reasoning_effort":{"effort":"low","summary":"auto"}`, jsonReply(openAIText)),
		responses("responses/reasoning-and-effort", "gpt-azure", `"reasoning":{"effort":"high"},"reasoning_effort":"low"`, jsonReply(openAIText)),
		responses("responses/metadata", "gpt-native", clientMetadata, jsonReply(openAIText)),
		responses("responses/metadata-stream", "gpt-native", `"stream":true,`+clientMetadata, streamReply(openAIStream)),
		responses("responses/metadata-raw-model", "gpt-native",
			`"metadata":{"user_id":"u-1","_complexity_router_return_raw_model_name":true,"plain":"z"}`, jsonReply(openAIText)),
		responses("responses/metadata-empty", "gpt-native", `"metadata":{}`, jsonReply(openAIText)),
		// OpenAI takes 16 entries: the first the client sent
		responses("responses/metadata-17", "gpt-native", `"metadata":{"k17":"a","k02":"a","k03":"a","k04":"a","k05":"a",`+
			`"k06":"a","k07":"a","k08":"a","k09":"a","k10":"a","k11":"a","k12":"a","k13":"a","k14":"a","k15":"a","k16":"a","k01":"a"}`,
			jsonReply(openAIText)),
		responses("responses/metadata-routing-stamps", "gpt-native", `"metadata":{"routing_decision":"a",`+
			`"_autorouter_baseline_route":"b","_consumed_request_tags":"c","_session_deployment_affinity_conversation":"d",`+
			`"_session_deployment_affinity_ttl":"e","plain":"z"}`, jsonReply(openAIText)),
		// what the proxy owns of the client's metadata, LiteLLM drops before it logs or sends it
		responses("responses/metadata-proxy-owned", "gpt-native", `"metadata":{"user_api_key_alias":"a",`+
			`"applied_guardrails":"b","_failover_excluded_ids":"c","max_agentic_loops":"d","plain":"z"}`, jsonReply(openAIText)),
		chat("chat/metadata-proxy-owned", "gpt-mini-chat", `"metadata":{"user_api_key_alias":"a",`+
			`"applied_guardrails":"b","routing_decision":"c","_autorouter_baseline_route":"d","plain":"z"}`, jsonReply(openAIChatText)),
		messages("messages/metadata-proxy-owned", "claude-native", `"metadata":{"user_id":"u","user_api_key_alias":"a",`+
			`"routing_decision":"c","_autorouter_baseline_route":"d"}`, jsonReply(anthropicText)),

		// the Messages API on Anthropic
		messages("messages/owned", "claude-native", ownedParams, jsonReply(anthropicText)),
		messages("messages/owned-stream", "claude-native", `"stream":true,`+ownedStreamParams, streamReply(anthropicStream)),
		messages("messages/null", "claude-native", `"temperature":null,"top_p":0.5`, jsonReply(anthropicText)),
		messages("messages/other-fields", "claude-native", `"stop":["x"],"n":1`, jsonReply(anthropicText)),
		// what an Anthropic model does not take is refused, or left out with drop_params
		messages("messages/speed", "claude-native", `"speed":"fast"`, jsonReply(anthropicText)),
		messages("messages/speed-dropped", "claude-native", `"speed":"fast","top_k":5,"drop_params":true`, jsonReply(anthropicText)),
		messages("messages/temperature", "claude-opus", `"temperature":0.5`, jsonReply(anthropicText)),
		messages("messages/temperature-one", "claude-opus", `"temperature":1`, jsonReply(anthropicText)),
		messages("messages/top-k", "claude-opus", `"top_k":5`, jsonReply(anthropicText)),
		messages("messages/sampling-dropped", "claude-opus", `"speed":"fast","temperature":0.5,"top_p":0.9,"top_k":5,"drop_params":true`, jsonReply(anthropicText)),
		// LiteLLM does not send extra_body on the Messages API
		messages("messages/extra-body", "claude-native", `"extra_body":{"foo":1,"temperature":0.3}`, jsonReply(anthropicText)),
		messages("messages/metadata", "claude-native", clientMetadata, jsonReply(anthropicText)),
		messages("messages/metadata-stream", "claude-native", `"stream":true,`+clientMetadata, streamReply(anthropicStream)),
		messages("messages/metadata-without-user", "claude-native", `"metadata":{"plain":"z"}`, jsonReply(anthropicText)),
		messages("messages/metadata-null", "claude-native", `"metadata":null`, jsonReply(anthropicText)),
		messages("messages/bedrock-invoke-owned", "claude-bedrock", ownedParams, jsonReply(anthropicText)),

		// the Responses API through LiteLLM's bridge to Chat Completions
		responses("responses-to-anthropic/owned", "claude-native", ownedParams, jsonReply(anthropicText)),
		responses("responses-to-anthropic/owned-stream", "claude-native", `"stream":true,`+ownedStreamParams,
			streamReply(anthropicStream)),
		responses("responses-to-anthropic/metadata", "claude-native", clientMetadata, jsonReply(anthropicText)),
		responses("responses-to-anthropic/metadata-stream", "claude-native", `"stream":true,`+clientMetadata,
			streamReply(anthropicStream)),
		// Chat Completions parameters the bridge passes on are mapped
		responses("responses-to-anthropic/chat-params", "claude-native", `"stop":["x"],"max_tokens":100`,
			jsonReply(anthropicText)),
		responses("responses-to-anthropic/extra-body", "claude-native", `"extra_body":{"foo":1}`, jsonReply(anthropicText)),
		// to Converse it is one more field of the model's
		responses("responses-to-converse/extra-body", "nova-bedrock", `"extra_body":{"foo":1}`, jsonReply(converseText)),
		responses("responses-to-converse/extra-body-empty", "nova-bedrock", `"extra_body":{}`, jsonReply(converseText)),
		responses("responses-to-converse/extra-body-null", "nova-bedrock", `"extra_body":null`, jsonReply(converseText)),
		// what LiteLLM builds of the request, its extra_body cannot set, nor raise its max_tokens
		responses("responses-to-anthropic/extra-body-guarded", "claude-native",
			`"extra_body":{"model":"m2","system":"s","messages":[],"tools":[],"stream":true,"foo":1}`, jsonReply(anthropicText)),
		responses("responses-to-anthropic/extra-body-guarded-dropped", "claude-native",
			`"drop_params":true,"extra_body":{"model":"m2","system":"s","messages":[],"tools":[],"stream":true,"foo":1}`, jsonReply(anthropicText)),
		responses("responses-to-anthropic/extra-body-max-tokens", "claude-native", `"max_output_tokens":10,"extra_body":{"max_tokens":11}`,
			jsonReply(anthropicText)),
		responses("responses-to-anthropic/extra-body-max-tokens-dropped", "claude-native",
			`"drop_params":true,"max_output_tokens":10,"extra_body":{"max_tokens":11}`, jsonReply(anthropicText)),
		responses("responses-to-anthropic/extra-body-max-tokens-lower", "claude-native",
			`"max_output_tokens":10,"extra_body":{"max_tokens":9}`, jsonReply(anthropicText)),
		responses("responses-to-anthropic/extra-body-no-object", "claude-native", `"extra_body":"x"`, jsonReply(anthropicText)),
		responses("responses-to-anthropic/null", "claude-native", `"unknown_field":null,"top_k":null`, jsonReply(anthropicText)),
		// a thinking is mapped to what the model takes
		responses("responses-to-anthropic/thinking", "claude-native", `"thinking":{"type":"adaptive"},"max_output_tokens":1500`, jsonReply(anthropicText)),
		responses("responses-to-anthropic/thinking-legacy", "claude-opus", `"thinking":{"type":"enabled","budget_tokens":3000}`, jsonReply(anthropicText)),
		// a context_management is mapped to Anthropic's edits, of which Bedrock takes the compactions alone
		responses("responses-to-anthropic/context-management", "claude-native", `"context_management":[{"type":"compaction","compact_threshold":1000}]`,
			jsonReply(anthropicText)),
		responses("responses-to-anthropic/context-edits", "claude-native",
			`"context_management":{"edits":[{"type":"compact_20260112"},{"type":"clear_tool_uses_20250919"}]}`, jsonReply(anthropicText)),
		responses("responses-converse/nova-context-management", "nova-bedrock", `"context_management":[{"type":"compaction"}]`, jsonReply(converseText)),
		responses("responses-converse/nova-context-management-dropped", "nova-bedrock", `"drop_params":true,"context_management":[{"type":"compaction"}]`,
			jsonReply(converseText)),
		responses("responses-converse/web-search", "claude-bedrock", `"tools":[{"type":"web_search"},`+
			`{"type":"function","name":"f","parameters":{"type":"object","properties":{}}}]`, jsonReply(converseText)),
		responses("responses-converse/web-search-alone", "claude-bedrock", `"tools":[{"type":"web_search_preview"}],"tool_choice":"required"`, jsonReply(converseText)),
		responses("responses-converse/untranslatable-dropped", "nova-bedrock", `"max_tool_calls":3,"drop_params":true`, jsonReply(converseText)),
		// what the call allows is sent beside what it is mapped to
		responses("responses-to-anthropic/allowed", "claude-native",
			`"seed":3,"stop":["x"],"max_tool_calls":3,"service_tier":"auto","allowed_openai_params":["seed","stop","max_tool_calls","service_tier"]`,
			jsonReply(anthropicText)),
		responses("responses-to-anthropic/allowed-tier", "claude-native", `"service_tier":"flex","allowed_openai_params":["service_tier"]`, jsonReply(anthropicText)),
		responses("responses-converse/allowed", "nova-bedrock",
			`"drop_params":true,"seed":3,"top_p":0.5,"thinking":{"type":"enabled","budget_tokens":1024},"allowed_openai_params":"seed top_p thinking"`,
			jsonReply(converseText)),
		responses("responses-converse/allowed-stream", "nova-bedrock", `"stream":true,"seed":3,"allowed_openai_params":{"seed":1}`, converseStreamReply),
		// what the deployment allows counts for the calls that say nothing of it
		chat("chat/deployment-allowed", "gpt-5-allowed", `"temperature":0.5`, jsonReply(openAIChatText)),
		chat("chat/deployment-allowed-null", "gpt-5-allowed", `"temperature":0.5,"allowed_openai_params":null`, jsonReply(openAIChatText)),
		responses("responses/deployment-allowed", "gpt-5-allowed", `"temperature":0.5`, jsonReply(openAIText)),
		messages("messages-to-openai/deployment-allowed", "gpt-5-allowed", `"temperature":0.5`, jsonReply(openAIText)),
		// a system is passed on, and logged before the messages; not on OpenAI
		responses("responses-to-anthropic/system", "claude-native", `"instructions":"i","system":"Be brief"`, jsonReply(anthropicText)),
		responses("responses-converse/system", "nova-bedrock", `"system":[{"type":"text","text":"Be brief"}]`, jsonReply(converseText)),
		responses("responses/system", "gpt-native", `"system":"Be brief"`, jsonReply(openAIText)),
		chat("chat/openai-system", "gpt-mini-chat", `"system":"Be brief"`, jsonReply(openAIChatText)),
		messages("messages/system-empty", "claude-native", `"system":""`, jsonReply(anthropicText)),
		// a Responses field the bridge cannot translate is refused, unless the call drops it
		responses("responses-to-anthropic/untranslatable", "claude-native", `"max_tool_calls":3`, jsonReply(anthropicText)),
		responses("responses-to-anthropic/untranslatable-dropped", "claude-native", `"max_tool_calls":3,"drop_params":true`,
			jsonReply(anthropicText)),
		responses("responses-converse/claude-owned", "claude-bedrock", ownedParams, jsonReply(converseText)),
		responses("responses-converse/nova-owned-stream", "nova-bedrock", `"stream":true,`+ownedStreamParams,
			converseStreamReply),
		responses("responses-converse/metadata", "nova-bedrock", clientMetadata, jsonReply(converseText)),

		// the Messages API through LiteLLM's translations
		// the effort of an output_config or a thinking is one the model takes
		messages("messages-to-openai/effort-bare", "gpt-5", `"output_config":{"effort":"max"}`, jsonReply(openAIText)),
		messages("messages-to-openai/effort-default-none", "gpt-51", `"output_config":{"effort":"high"}`, jsonReply(openAIText)),
		messages("messages-to-openai/effort-no-reasoning", "gpt-native", `"output_config":{"effort":"high"}`, jsonReply(openAIText)),
		messages("messages-to-openai/effort-unknown-dropped", "gpt-5", `"output_config":{"effort":"turbo"},"drop_params":true`, jsonReply(openAIText)),
		messages("messages-to-openai/effort-levels", "gpt-levels", `"output_config":{"effort":"medium"}`, jsonReply(openAIText)),
		messages("messages-to-openai/adaptive", "gpt-5", `"thinking":{"type":"adaptive"}`, jsonReply(openAIText)),
		messages("messages-to-openai/thinking-disabled", "gpt-5", `"thinking":{"type":"disabled"}`, jsonReply(openAIText)),
		messages("messages-to-openai/budget-below-effort", "gpt-o3", `"thinking":{"type":"enabled","budget_tokens":1024},"output_config":{"effort":"high"}`,
			jsonReply(openAIText)),
		messages("messages-to-openai/reasoning-effort", "gpt-5", `"reasoning_effort":"low"`, jsonReply(openAIText)),
		messages("messages-to-openai/owned", "gpt-native", ownedParams, jsonReply(openAIText)),
		messages("messages-to-azure-chat/owned", "gpt-azure", ownedParams, jsonReply(azureChatText)),
		messages("messages-converse/owned", "nova-bedrock", ownedParams, jsonReply(converseText)),
		messages("messages-converse/allowed", "nova-bedrock", `"top_p":0.5,"allowed_openai_params":["top_p"]`, jsonReply(converseText)),

		// what is logged of a translated call: not its credentials, nor a schema's property named as one
		responses("responses-to-anthropic/credentials", "claude-native", `"stream":false,"prompt_cache_key":"k","tools":[{"type":"mcp",`+
			`"server_label":"m","server_url":"https://mcp.example/sse","authorization":"compat-mcp-token","headers":{"X-Key":"compat-mcp-key"}}]`,
			jsonReply(anthropicText)),
		responses("responses-to-anthropic/sensitive-names", "claude-native", `"tools":[{"type":"function","name":"f","parameters":`+sensitiveSchema+
			`}],"text":{"format":{"type":"json_schema","name":"x","schema":`+sensitiveSchema+`}}`, jsonReply(anthropicText)),
		// refused once the parameters are checked, before the provider is known
		responses("responses-to-anthropic/hosted-choice", "claude-native", `"tools":[{"type":"function","name":"f","parameters":{}}],`+
			`"tool_choice":{"type":"web_search"}`, jsonReply(anthropicText)),
		responses("responses-converse/nova-mcp", "nova-bedrock", `"tools":[{"type":"mcp","server_label":"m","server_url":"https://mcp.example/sse",`+
			`"authorization":"compat-mcp-token"}]`, jsonReply(converseText)),
		responses("responses-converse/nova-mcp-dropped", "nova-bedrock", `"drop_params":true,"tools":[{"type":"mcp","server_label":"m",`+
			`"server_url":"https://mcp.example/sse"},{"type":"function","name":"f","parameters":{}}],"tool_choice":{"type":"mcp","server_label":"m"}`,
			jsonReply(converseText)),
		// the response's tools have null for what the request's leave out, unless one is no tool of the API
		responses("responses-converse/nova-tools", "nova-bedrock", `"tools":[{"type":"function","name":"f","parameters":{}},{"type":"custom","name":"c"},`+
			`{"type":"namespace","name":"n","description":"d","tools":[{"type":"function","name":"g","parameters":{}}]}]`, jsonReply(converseText)),
		responses("responses-to-anthropic/undeclared-tool", "claude-native", `"tools":[{"type":"function","name":"f","parameters":{}},`+
			`{"type":"function","name":"g","parameters":{},"strict":"x"}]`, jsonReply(anthropicText)),
		messages("messages-to-openai/credentials", "gpt-native", `"mcp_servers":[{"type":"url","name":"m","url":"https://mcp.example/sse",`+
			`"authorization_token":"compat-mcp-token"}]`, jsonReply(openAIText)),
		messages("messages-to-openai/sensitive-names", "gpt-native", `"tools":[{"name":"f","input_schema":`+sensitiveSchema+`}]`, jsonReply(openAIText)),

		// the Chat Completions API: an OpenAI or Azure call logs its OpenAI parameters (the others go
		// in its extra_body)
		chat("chat/openai-owned", "gpt-mini-chat", ownedParams, jsonReply(openAIChatText)),
		chat("chat/openai-owned-stream", "gpt-mini-chat", `"stream":true,`+ownedStreamParams, streamReply(openAIChatStream)),
		chat("chat/azure-owned", "gpt-azure", ownedParams, jsonReply(azureChatText)),
		chat("chat/openai-null", "gpt-mini-chat", `"temperature":null,"top_p":0.5,"unknown_field":null`, jsonReply(openAIChatText)),
		chat("chat/openai-metadata", "gpt-mini-chat", clientMetadata, jsonReply(openAIChatText)),
		chat("chat/converse-owned", "nova-bedrock", ownedParams, jsonReply(converseText)),
		// the log leaves out what is named as a credential
		chat("chat/openai-sensitive-names", "gpt-mini-chat", `"prompt_cache_key":"k","response_format":{"type":"json_schema","json_schema":{"name":"x",`+
			`"schema":`+sensitiveSchema+`}}`, jsonReply(openAIChatText)),
		chat("chat/converse-allowed", "nova-bedrock", `"seed":3,"stop":["x"],"reasoning_effort":"low","allowed_openai_params":["seed","stop","reasoning_effort"]`,
			jsonReply(converseText)),

		// the built-in tools of a call are logged as the client asked for them (standard_built_in_tools_params)
		responses("built-in-tools/responses", "gpt-native", `"tools":[`+searchTools+`]`, jsonReply(openAIText)),
		responses("built-in-tools/responses-stream", "gpt-native", `"stream":true,"tools":[`+searchTools+`]`, streamReply(openAIStream)),
		responses("built-in-tools/responses-azure", "gpt-azure", `"tools":[{"type":"web_search_preview"}]`, jsonReply(openAIText)),
		responses("built-in-tools/responses-failed", "gpt-native", `"tools":[`+searchTools+`]`,
			reply{Status: http.StatusBadRequest, ContentType: "application/json", Body: `{"error":{"message":"bad","type":"invalid_request_error"}}`}),
		responses("built-in-tools/responses-options", "gpt-native", `"web_search_options":{"search_context_size":"low"},"tools":[`+searchTools+`]`, jsonReply(openAIText)),
		responses("built-in-tools/responses-to-anthropic", "claude-native", `"tools":[{"type":"web_search","search_context_size":"low"}]`, jsonReply(anthropicText)),
		responses("built-in-tools/responses-converse", "nova-bedrock", `"tools":[{"type":"web_search"}]`, jsonReply(converseText)),
		messages("built-in-tools/messages", "claude-native", `"tools":[{"type":"web_search_20250305","name":"web_search"}]`, jsonReply(anthropicText)),
		messages("built-in-tools/messages-to-openai", "gpt-native", `"tools":[{"type":"web_search_20250305","name":"web_search","search_context_size":"low"}]`, jsonReply(openAIText)),
		chat("built-in-tools/chat-converse", "nova-bedrock", `"web_search_options":{"search_context_size":"low"}`, jsonReply(converseText)),
		chat("built-in-tools/chat-function", "gpt-mini-chat", `"tools":[{"type":"function","function":{"name":"web_search","parameters":{}}}]`, jsonReply(openAIChatText)),
	})
}

// searchTools are the built-in tools of the Responses API that search.
const searchTools = `{"type":"web_search","user_location":{"type":"approximate","country":"JP"}},` +
	`{"type":"file_search","vector_store_ids":["vs_1"]}`

// TestResponsesParams: the parameters of a Responses call are those LiteLLM's
// map_openai_params_for_deployment (llms/openai/responses/transformation.py) sends the deployment's
// model, sent and logged, and what the model does not take is refused, or dropped under drop_params.
// Package responsesparams has every model's cases; these are one a rule, through the proxy.
func TestResponsesParams(t *testing.T) {
	pr := mainPair(t)
	body := func(model, fields string) clientRequest {
		return clientRequest{Path: "/v1/responses", Body: `{"model":"` + model + `","input":"Say hello",` + fields + `}`}
	}
	sent := func(name, model, fields string) compatCase {
		return compatCase{name: name, logs: 1, replies: []reply{jsonReply(openAIText)}, req: body(model, fields)}
	}
	refused := func(name, model, fields string) compatCase {
		return compatCase{name: name, logs: 1, req: body(model, fields)}
	}
	messages := func(name, model, fields string, replies ...reply) compatCase {
		return compatCase{name: name, logs: 1, replies: replies,
			req: clientRequest{Path: "/v1/messages", Body: `{"model":"` + model + `","max_tokens":2048,"messages":[{"role":"user","content":"Say hello"}],` + fields + `}`}}
	}
	const drop = `,"drop_params":true`
	pr.runCases(t, []compatCase{
		// an effort, on a model not known to reason
		refused("effort/refused", "gpt-native", `"reasoning":{"effort":"low"}`),
		refused("effort/refused-stream", "gpt-native", `"stream":true,"reasoning":{"effort":"low"}`),
		refused("effort/refused-chat-param", "gpt-native", `"reasoning_effort":"low"`),
		sent("effort/dropped", "gpt-native", `"reasoning":{"effort":"low","summary":"auto"},"temperature":0.2`+drop),
		sent("effort/none-given", "gpt-native", `"reasoning":{"effort":null,"summary":"auto"}`),
		refused("effort/not-in-extra-body", "gpt-native", `"reasoning":{"effort":"low"},"extra_body":{"reasoning":{"effort":"high"}}`),
		{name: "effort/dropped-stream", logs: 1, replies: []reply{streamReply(openAIStream)},
			req: body("gpt-native", `"stream":true,"reasoning":{"effort":"low"}`+drop)},
		// the levels a deployment declares
		sent("levels/declared", "gpt-levels", `"reasoning":{"effort":"low"}`),
		sent("levels/rounded", "gpt-levels", `"reasoning":{"effort":"medium","summary":"auto"}`),
		sent("levels/default", "gpt-levels", `"reasoning":{"effort":"default"}`),
		sent("levels/none", "gpt-levels", `"reasoning":{"effort":"none"}`),
		sent("levels/none-dropped", "gpt-levels", `"reasoning":{"effort":"none"}`+drop),
		// the GPT-5 models: the levels their row turns off, temperature and top_p while they reason
		sent("gpt-5/effort", "gpt-5", `"reasoning":{"effort":"minimal"},"temperature":1`),
		refused("gpt-5/effort-refused", "gpt-5", `"reasoning":{"effort":"xhigh"}`),
		sent("gpt-5/effort-dropped", "gpt-5", `"reasoning":{"effort":"xhigh","summary":"auto"}`+drop),
		refused("gpt-5/temperature", "gpt-5", `"temperature":0.2`),
		refused("gpt-5/top-p", "gpt-5", `"top_p":0.9`),
		sent("gpt-5/sampling-dropped", "gpt-5", `"temperature":0.2,"top_p":0.9`+drop),
		sent("gpt-5/sampling-not-reasoning", "gpt-51", `"temperature":0.2,"top_p":0.9`),
		refused("gpt-5/sampling-reasoning", "gpt-51", `"temperature":0.2,"reasoning":{"effort":"low"}`),
		// the o-series
		sent("o-series/temperature", "gpt-o3", `"temperature":0.2,"reasoning":{"effort":"low"}`),
		sent("o-series/temperature-dropped", "gpt-o3", `"temperature":0.2`+drop),
		// the least max_output_tokens OpenAI takes
		sent("max-output-tokens/raised", "gpt-native", `"max_output_tokens":5`),
		sent("max-output-tokens/zero", "gpt-native", `"max_output_tokens":0`),
		sent("max-output-tokens/extra-body", "gpt-native", `"max_output_tokens":5,"extra_body":{"max_output_tokens":6}`),
		sent("stream-options", "gpt-native", `"stream_options":{"include_usage":true,"include_obfuscation":false}`),
		// Azure's, which has the o-series refuse a temperature
		refused("azure/gpt-5-temperature", "gpt-azure-5", `"temperature":0.2`),
		sent("azure/gpt-5-dropped", "gpt-azure-5", `"temperature":0.2,"reasoning":{"effort":"none"},"max_output_tokens":5`+drop),
		refused("azure/o-series-temperature", "gpt-azure-o3", `"temperature":0.2`),
		sent("azure/o-series-temperature-dropped", "gpt-azure-o3", `"temperature":0.2,"max_output_tokens":5`+drop),
		// the Messages API translated to the Responses API
		messages("messages/refused", "gpt-5", `"temperature":0.2`),
		messages("messages/dropped", "gpt-5", `"temperature":0.2`+drop, jsonReply(openAIText)),
		messages("messages/thinking", "gpt-native", `"thinking":{"type":"enabled","budget_tokens":1024}`),
		messages("messages/thinking-dropped", "gpt-native", `"thinking":{"type":"enabled","budget_tokens":1024}`+drop, jsonReply(openAIText)),
		messages("messages/thinking-rounded", "gpt-levels", `"thinking":{"type":"enabled","budget_tokens":1024}`, jsonReply(openAIText)),
	})
}
