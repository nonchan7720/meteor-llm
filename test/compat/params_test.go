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

// TestLiteLLMParams: the fields a provider gets, and the parameters the call logs, are those LiteLLM
// sends and logs. A provider of the call's own API (Responses on OpenAI and Azure, Messages on
// Anthropic) gets the fields that API names alone; a translated call passes the fields that are no
// OpenAI parameter on to the provider; LiteLLM's own keyword arguments reach neither. The calls
// whose logged parameters are the translated request's compare no log (see known).
func TestLiteLLMParams(t *testing.T) {
	pr := mainPair(t)
	unlogged := map[string]int{"litellm": 1, "meteor-llm": 1}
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
	translated := func(c compatCase) compatCase {
		c.logs, c.drain = 0, unlogged
		return c
	}
	// a call refused while it is translated is logged with its limit under the client's name, as any
	// translated call; LiteLLM had mapped it to max_tokens before it refused the call
	refusedLimit := func(c compatCase) compatCase {
		c.allow = []string{"$.log[0].model_parameters.max_output_tokens", "$.log[0].model_parameters.max_tokens"}
		return c
	}
	pr.runCases(t, []compatCase{
		// the Responses API on OpenAI and Azure
		responses("responses/owned", "gpt-native", ownedParams, jsonReply(openAIText)),
		responses("responses/owned-stream", "gpt-native", `"stream":true,`+ownedStreamParams, streamReply(openAIStream)),
		responses("responses/azure-owned", "gpt-azure", ownedParams, jsonReply(openAIText)),
		responses("responses/null", "gpt-native", `"temperature":null,"top_p":0.5`, jsonReply(openAIText)),
		// fields of other APIs, and those the Responses API has that LiteLLM does not name
		responses("responses/other-fields", "gpt-native", `"conversation":"conv_1","max_tokens":100,"stop":["x"],"n":1`, jsonReply(openAIText)),
		responses("responses/extra-body", "gpt-native", `"extra_body":{"foo":1,"temperature":0.3}`, jsonReply(openAIText)),
		// a chat reasoning_effort is the reasoning of a request without one (on Azure: LiteLLM's router puts
		// gpt-native's model in the cost map without supports_reasoning, so it refuses an effort there,
		// which meteor-llm does not: OpenAIResponsesAPIConfig.supports_reasoning_param)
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
		// LiteLLM does not send extra_body on the Messages API
		messages("messages/extra-body", "claude-native", `"extra_body":{"foo":1,"temperature":0.3}`, jsonReply(anthropicText)),
		messages("messages/metadata", "claude-native", clientMetadata, jsonReply(anthropicText)),
		messages("messages/metadata-stream", "claude-native", `"stream":true,`+clientMetadata, streamReply(anthropicStream)),
		messages("messages/metadata-without-user", "claude-native", `"metadata":{"plain":"z"}`, jsonReply(anthropicText)),
		messages("messages/metadata-null", "claude-native", `"metadata":null`, jsonReply(anthropicText)),
		translated(messages("messages/bedrock-invoke-owned", "claude-bedrock", ownedParams, jsonReply(anthropicText))),

		// the Responses API through LiteLLM's bridge to Chat Completions
		translated(responses("responses-to-anthropic/owned", "claude-native", ownedParams, jsonReply(anthropicText))),
		translated(responses("responses-to-anthropic/owned-stream", "claude-native", `"stream":true,`+ownedStreamParams,
			streamReply(anthropicStream))),
		translated(responses("responses-to-anthropic/metadata", "claude-native", clientMetadata, jsonReply(anthropicText))),
		translated(responses("responses-to-anthropic/metadata-stream", "claude-native", `"stream":true,`+clientMetadata,
			streamReply(anthropicStream))),
		// Chat Completions parameters the bridge passes on are mapped
		translated(responses("responses-to-anthropic/chat-params", "claude-native", `"stop":["x"],"max_tokens":100`,
			jsonReply(anthropicText))),
		translated(responses("responses-to-anthropic/extra-body", "claude-native", `"extra_body":{"foo":1}`, jsonReply(anthropicText))),
		// what LiteLLM builds of the request, its extra_body cannot set, nor raise its max_tokens
		responses("responses-to-anthropic/extra-body-guarded", "claude-native",
			`"extra_body":{"model":"m2","system":"s","messages":[],"tools":[],"stream":true,"foo":1}`, jsonReply(anthropicText)),
		translated(responses("responses-to-anthropic/extra-body-guarded-dropped", "claude-native",
			`"drop_params":true,"extra_body":{"model":"m2","system":"s","messages":[],"tools":[],"stream":true,"foo":1}`, jsonReply(anthropicText))),
		refusedLimit(responses("responses-to-anthropic/extra-body-max-tokens", "claude-native",
			`"max_output_tokens":10,"extra_body":{"max_tokens":11}`, jsonReply(anthropicText))),
		translated(responses("responses-to-anthropic/extra-body-max-tokens-dropped", "claude-native",
			`"drop_params":true,"max_output_tokens":10,"extra_body":{"max_tokens":11}`, jsonReply(anthropicText))),
		translated(responses("responses-to-anthropic/extra-body-max-tokens-lower", "claude-native",
			`"max_output_tokens":10,"extra_body":{"max_tokens":9}`, jsonReply(anthropicText))),
		responses("responses-to-anthropic/extra-body-no-object", "claude-native", `"extra_body":"x"`, jsonReply(anthropicText)),
		translated(responses("responses-to-anthropic/null", "claude-native", `"unknown_field":null,"top_k":null`, jsonReply(anthropicText))),
		// a Responses field the bridge cannot translate is refused, unless the call drops it
		responses("responses-to-anthropic/untranslatable", "claude-native", `"max_tool_calls":3`, jsonReply(anthropicText)),
		translated(responses("responses-to-anthropic/untranslatable-dropped", "claude-native", `"max_tool_calls":3,"drop_params":true`,
			jsonReply(anthropicText))),
		translated(responses("responses-converse/claude-owned", "claude-bedrock", ownedParams, jsonReply(converseText))),
		translated(responses("responses-converse/nova-owned-stream", "nova-bedrock", `"stream":true,`+ownedStreamParams,
			converseStreamReply)),
		translated(responses("responses-converse/metadata", "nova-bedrock", clientMetadata, jsonReply(converseText))),

		// the Messages API through LiteLLM's translations
		translated(messages("messages-to-openai/owned", "gpt-native", ownedParams, jsonReply(openAIText))),
		translated(messages("messages-to-azure-chat/owned", "gpt-azure", ownedParams, jsonReply(azureChatText))),
		translated(messages("messages-converse/owned", "nova-bedrock", ownedParams, jsonReply(converseText))),

		// the Chat Completions API: an OpenAI or Azure call logs its OpenAI parameters (the others go
		// in its extra_body)
		chat("chat/openai-owned", "gpt-mini-chat", ownedParams, jsonReply(openAIChatText)),
		chat("chat/openai-owned-stream", "gpt-mini-chat", `"stream":true,`+ownedStreamParams, streamReply(openAIChatStream)),
		chat("chat/azure-owned", "gpt-azure", ownedParams, jsonReply(azureChatText)),
		chat("chat/openai-null", "gpt-mini-chat", `"temperature":null,"top_p":0.5,"unknown_field":null`, jsonReply(openAIChatText)),
		chat("chat/openai-metadata", "gpt-mini-chat", clientMetadata, jsonReply(openAIChatText)),
		translated(chat("chat/converse-owned", "nova-bedrock", ownedParams, jsonReply(converseText))),
	})
}
