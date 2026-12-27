//go:build compat

package compat_test

import (
	"slices"
	"strings"
	"sync"
)

// knownDiff is a difference from LiteLLM that is known: either a bug still to fix or a decision.
// Every case is checked against all of them; a fix removes its entry, so the harness then guards it.
type knownDiff struct {
	reason string
	paths  []string
	// absent are fields, at any depth, that only LiteLLM has.
	absent []string
	// within limits absent to the fields under this path (e.g. "$.log["); empty for anywhere.
	within string
	// tests are the tests (name prefixes) the difference is known in; empty for every test.
	tests []string
	// except are the tests (name prefixes) the difference is not known in, of those tests covers.
	except []string
	// meteor is the value meteor-llm has at paths (JSON), when the difference is known only for it.
	meteor string
}

// proxyTests are the tests of the LLM routes.
var proxyTests = []string{"TestNative/", "TestCrossFormat/", "TestProxyEdges/", "TestBedrockClaude/", "TestBedrockConverse/", "TestAzure/"}

var known = []knownDiff{
	{
		reason: "a complexity router's decision does not name its deployment's config (router_config_id, " +
			"router_config_fingerprint): LiteLLM's id is its own hash of the deployment, and its fingerprint " +
			"a hash of its stored definition",
		paths: []string{"$.log[*].metadata.routing_decision.router_config_id", "$.log[*].metadata.routing_decision.router_config_fingerprint"},
		tests: []string{"TestComplexityRouter/", "TestResponseCache/router", "TestResponseCache/responses-router-stream"},
	},
	{
		reason: "a cached response is the virtual key's that made the call: another key's call is a miss, which " +
			"calls the provider; LiteLLM serves one key's response to every key",
		paths: []string{"$.upstream*", "$.header*"},
		tests: []string{"TestResponseCachePerKey/per-key"},
	},
	{
		// the owner's decision: what a guardrail masked is masked in every log
		reason: "the text of a request that a guardrail masked is logged as the guardrail left it; LiteLLM logs the original " +
			"of a masked during_call, Responses or apply_guardrail request",
		// a Chat Completions case has a system message before the text
		paths: []string{"$.log[0].messages[0].content*", "$.log[0].messages[1].content*"},
		tests: []string{
			"TestGuardrails/responses/pre/input-maskme", "TestGuardrails/responses/during/input-maskme",
			"TestGuardrails/chat/during/input-maskme", "TestGuardrails/messages/during/input-maskme",
			"TestGuardrailCalls/apply/maskme", "TestGuardrailCalls/apply/response",
			"TestGuardrailCalls/responses/during/quoted", "TestGuardrailCalls/chat/during/quoted", "TestGuardrailCalls/messages/during/quoted",
			"TestGuardrailLogs/responses/maskme", "TestGuardrailLogs/responses/stream-maskme", "TestGuardrailLogs/chat/maskme",
			"TestGuardrailLogs/chat/stream-maskme", "TestGuardrailLogs/messages/maskme", "TestGuardrailLogs/messages/stream-maskme",
		},
	},
	{
		// the owner's decision: what a guardrail masked is masked in every log
		reason: "a word that a guardrail masks in the name of a tool of a request's call, for which the request is refused, is " +
			"masked in the log; LiteLLM logs the original",
		paths:  []string{"$.log[0].messages[1].tool_calls[0].function.name"},
		tests:  []string{"TestGuardrailTools/chat/name"},
		meteor: `"[REDACTED]"`,
	},
	{
		// the owner's decision: what a guardrail masked is masked in every log
		reason: "the same for a word in the name of an argument",
		paths:  []string{"$.log[0].messages[1].tool_calls[0].function.arguments", "$.log[0].messages[1].arguments"},
		tests:  []string{"TestGuardrailTools/chat/key", "TestGuardrailTools/responses/key"},
		meteor: `"{\"[REDACTED]\":\"v\"}"`,
	},
	{
		// the owner's decision: what a guardrail masked is masked in every log
		reason: "the same for a word in the name of an argument",
		paths:  []string{"$.log[0].messages[1].content[0].input.MASKME", "$.log[0].messages[1].content[0].input.[REDACTED]"},
		tests:  []string{"TestGuardrailTools/messages/key"},
	},
	{
		// the owner's decision: the text of a refused call is in no log and in no answer
		reason: "the texts of a tool call that is refused, as a guardrail's mask cannot be written back to it, are " +
			"[blocked by guardrail] in the error and in the log; LiteLLM tells them as Bedrock gave them back",
		paths: []string{
			"$.log[0].guardrail_information[0].guardrail_response.output[*].text",
			"$.log[0].guardrail_information[0].guardrail_response.outputs[*].text",
			"$.body.error.provider_specific_fields.bedrock_guardrail_response",
			"$.body[0].data.error.provider_specific_fields.bedrock_guardrail_response",
		},
		tests: []string{
			"TestGuardrailTools/chat/answer-values", "TestGuardrailTools/chat/answer-text", "TestGuardrailTools/chat/answer-twice", "TestGuardrailTools/chat/answer-key",
			"TestGuardrailTools/chat/stream-values", "TestGuardrailTools/chat/stream-text", "TestGuardrailTools/chat/stream-twice", "TestGuardrailTools/chat/stream-key",
			"TestGuardrailTools/responses/answer-values", "TestGuardrailTools/responses/answer-text", "TestGuardrailTools/responses/answer-twice", "TestGuardrailTools/responses/answer-key",
			"TestGuardrailTools/responses/stream-values", "TestGuardrailTools/responses/stream-text", "TestGuardrailTools/responses/stream-twice", "TestGuardrailTools/responses/stream-key",
			"TestGuardrailTools/messages/answer-values", "TestGuardrailTools/messages/answer-key", "TestGuardrailTools/messages/stream-values", "TestGuardrailTools/messages/stream-key",
			"TestGuardrailTools/chat/key", "TestGuardrailTools/chat/name", "TestGuardrailTools/responses/key", "TestGuardrailTools/messages/key",
		},
		meteor: `"[blocked by guardrail]"`,
	},
	{
		// the owner's decision: what a guardrail masked is masked in every log
		reason: "the text of a document that a guardrail would mask, for which the request is refused, is masked in the log; " +
			"LiteLLM logs the original",
		paths: []string{"$.log[0].messages[0].content[0].source.data"},
		tests: []string{"TestGuardrails/messages/pre/document-mask"},
	},
	{
		// the owner's decision: what a guardrail masked is masked in every event of a stream
		reason: "a Responses stream that a post_call guardrail masks has the masked text in all its events; LiteLLM's has " +
			"it in the last event alone, unless mask_response_content is set",
		paths: []string{"$.body[*].data.delta", "$.body[*].data.text", "$.body[*].data.part.text",
			"$.body[*].data.item.content[*].text", "$.body[*].data.item.summary[*].text"},
		tests: []string{"TestGuardrails/responses/post/stream-mask", "TestGuardrails/responses/post/stream-reasoning-mask"},
	},
	{
		// the owner's decision: what a guardrail masked is masked in every event of a stream
		reason: "a Messages stream that a post_call guardrail masks is made again from the masked answer; LiteLLM's is " +
			"relayed as the provider sent it, unless mask_response_content is set",
		paths: []string{"$.body[*"},
		tests: []string{"TestGuardrails/messages/post/stream-mask", "TestGuardrails/messages/post/stream-reasoning-mask"},
	},
	{
		// the owner's decision D38; a stream blocked so, and a request, LiteLLM does not log as a failure
		reason: "a whole answer that a post_call guardrail replaces with its reply (disable_exception_on_block) is " +
			"logged as the success the client gets; LiteLLM logs it as a failure (ModifyResponseException)",
		paths: []string{"$.log[0].status", "$.log[0].status_fields.llm_api_status", "$.log[0].error_str",
			"$.log[0].error_information.error_class", "$.log[0].error_information.normalized_error",
			"$.log[0].hidden_params.litellm_overhead_time_ms"},
		tests: []string{"TestGuardrails/responses/soft-post/block", "TestGuardrails/chat/soft-post/block", "TestGuardrails/messages/soft-post/block"},
	},
	{
		reason: "a Messages stream the provider ends with an error event, relayed as it came, is logged as the " +
			"failure it is; LiteLLM logs it as a success (with the output tokens of its text alone)",
		paths: []string{"$.log[0].status", "$.log[0].status_fields.llm_api_status", "$.log[0].error_information.*",
			"$.log[0].error_str", "$.log[0].hidden_params.litellm_overhead_time_ms", "$.log[0].stream",
			"$.log[0].completion_tokens", "$.log[0].total_tokens", "$.log[0].metadata.usage_object.*"},
		tests: []string{"TestRouterMidStream/messages/before-content-no-fallback", "TestRouterMidStream/messages/after-content"},
	},
	{
		reason: "usage-based-routing-v2: a deployment with rpm N takes N calls a minute; LiteLLM's selection " +
			"leaves it out once N-1 are counted (rpm + 1 >= N), one call short of what its own pre-call check admits",
		paths: []string{"$.responses[1].*", "$.upstream[1]"},
		tests: []string{"TestRouterLoad/usage/rpm"},
	},
	{
		reason: "max_parallel_requests: a deployment's slot is held until its stream ends, as LiteLLM holds it " +
			"for a chat stream; LiteLLM gives it back once a Responses or Messages stream starts, so the limit " +
			"only bounds how many of those start (its own slots.py says it should not)",
		paths: []string{"$.responses[1].*", "$.upstream[1]"},
		tests: []string{"TestRouterLoad/max-parallel/stream"},
	},
	{
		reason: "meteor-llm masks a header named for a token, a secret or a key (X-Auth-Token, X-Access-Token) " +
			"in the logged headers; LiteLLM logs it as it came",
		paths:  []string{"$.log[*].metadata.requester_custom_headers.*"},
		tests:  []string{"TestProxyEdges/headers/credentials"},
		meteor: `"***REDACTED***"`,
	},
	{
		reason: "the response names the upstream model, LiteLLM the model the client asked for",
		paths:  []string{"$.body.model", "$.body[*].data.response.model", "$.body[*].data.message.model"},
		// the names a complexity router's answers give are compared
		except: []string{"TestComplexityRouter/", "TestResponseCache/router", "TestResponseCache/responses-router-stream"},
	},
	{
		reason: "LiteLLM adds the requested model to every event of a Responses stream",
		paths:  []string{"$.body[*].data.model"},
		// a Chat Completions chunk's model is compared on a complexity router's stream
		except: []string{"TestComplexityRouter/chat/", "TestComplexityRouter/raw/chat/", "TestResponseCache/router"},
	},
	{
		reason: "LiteLLM re-serializes responses through its own types: fields the provider left out appear " +
			"as null in a response, and null fields are dropped from stream events",
		paths: []string{
			"$.body.output[*].phase", "$.body.output[*].namespace", "$.body.tools[*].defer_loading",
			"$.body.tools[*].strict", "$.body.usage.cost", "$.body.usage.input_tokens_details.*",
			"$.body.usage.output_tokens_details.*", "$.body.provider_specific_fields",
			"$.body[*].data.part.logprobs", "$.body[*].data.response.error",
			"$.body[*].data.response.incomplete_details", "$.body[*].data.response.instructions",
			"$.body[*].data.response.max_output_tokens", "$.body[*].data.response.previous_response_id",
			"$.body[*].data.response.reasoning", "$.body[*].data.response.store",
			"$.body[*].data.response.temperature", "$.body[*].data.response.top_p",
			"$.body[*].data.response.truncation", "$.body[*].data.response.usage",
			"$.body[*].data.response.user",
		},
	},
	{
		reason: "errors: LiteLLM wraps a provider's error (litellm.<Class>: <Provider>Exception - ..., " +
			"code = status, provider_specific_fields), prefixes the route to an invalid model name and " +
			"words invalid JSON and a key that matches nothing without a database differently",
		paths: []string{"$.body.error.code", "$.body.error.param", "$.body.error.provider_specific_fields*", "$.body.error.details*", "$.body.error.litellm_error_type"},
		tests: append(slices.Clone(proxyTests), "TestRouter/", "TestRetryCounts/", "TestComplexityRouter/chat/routed/"),
	},
	{
		reason: "LiteLLM sends stream=false upstream for a Messages call that does not stream",
		paths:  []string{"$.upstream[*].body.stream"},
	},
	{
		reason: "LiteLLM sends the token-counting beta header with count_tokens and litellm_count_source in its answer",
		paths:  []string{"$.upstream[*].header.anthropic-beta", "$.body.litellm_count_source"},
		tests:  []string{"TestNative/messages/count-tokens"},
	},
	{
		reason: "response headers: deployment id (LiteLLM hashes the params), model group/name/api base, " +
			"retry and fallback counts, timeout, security headers, stream cache headers, and which " +
			"provider headers are passed",
		paths: []string{
			"$.header.x-litellm-model-id", "$.header.x-litellm-model-group", "$.header.x-litellm-model-name",
			"$.header.x-litellm-model-api-base", "$.header.x-litellm-timeout",
			"$.header.content-security-policy", "$.header.x-content-type-options", "$.header.x-frame-options",
			"$.header.cache-control", "$.header.x-accel-buffering", "$.header.llm_provider-*",
		},
	},
	{
		reason: "a key's spend is not sent: the proxy counts spend by the cost keys a client names instead",
		paths:  []string{"$.header.x-litellm-key-spend"},
	},
	{
		reason: "the model cost map is not ported: LiteLLM lists a model it knows with its context window " +
			"and mode on /v1/models",
		paths: []string{"$.body.data[*].max_input_tokens", "$.body.data[*].max_output_tokens", "$.body.data[*].mode"},
	},
	{
		reason: "LiteLLM internals with no meaning for meteor-llm (callback timing, which core served)",
		paths:  []string{"$.header.x-litellm-callback-duration-ms", "$.header.x-litellm-rust"},
	},
	{
		reason: "keys here carry no models, budgets, limits, spend, rotation, organization, project, " +
			"permissions, router settings or guardrails, and are no session or JWT keys: LiteLLM's fields " +
			"for those are not shown",
		absent: []string{
			"access_group_ids", "agent_id", "aliases", "allowed_cache_controls", "allowed_model_region",
			"allowed_passthrough_routes", "allowed_routes", "allowed_vector_store_indexes", "api_key", "auto_rotate",
			"budget_duration", "budget_fallbacks", "budget_id", "budget_limits", "budget_reset_at", "config",
			"created_by_user", "customer_hierarchy", "default_estimated_output_tokens",
			"default_estimated_output_tokens_per_model", "denied_passthrough_routes", "disable_global_guardrails",
			"enable_prompt_caching", "end_user_budget_id", "end_user_id", "end_user_max_budget",
			"end_user_model_max_budget", "end_user_model_rpm_limit", "end_user_model_tpm_limit",
			"end_user_object_permission", "end_user_rpm_limit", "end_user_tpd_limit", "end_user_tpm_limit",
			"enforced_params", "guardrails", "is_session_token", "jwt_claims", "jwt_key_mappings", "key_id",
			"key_rotation_at", "key_type", "last_active", "last_refreshed_at", "last_rotation_at",
			"litellm_budget_table", "litellm_organization_table", "litellm_project_table", "max_budget",
			"max_parallel_requests", "mcp_rpm_limit", "model_max_budget", "model_rpm_limit", "model_spend",
			"model_tpm_limit", "models", "object_permission", "object_permission_id", "org_id", "organization_alias",
			"organization_id", "organization_max_budget", "organization_metadata", "organization_rpm_limit",
			"organization_tpm_limit", "parent_otel_span", "permissions", "policies", "project_alias", "project_id",
			"project_metadata", "prompts", "request_route", "rotation_count", "rotation_interval", "router_settings",
			"rpm_limit", "rpm_limit_per_model", "rpm_limit_type", "settings_updated_at", "soft_budget",
			"soft_budget_cooldown", "spend", "tag_rpm_limit", "tags", "team_alias", "team_blocked", "team_max_budget",
			"team_member", "team_member_rpm_limit", "team_member_spend", "team_member_tpm_limit", "team_metadata",
			"team_model_aliases", "team_model_max_budget", "team_models", "team_object_permission",
			"team_object_permission_id", "team_rpm_limit", "team_soft_budget", "team_spend", "team_tpd_limit",
			"team_tpm_limit", "throttle_on_budget_exceeded", "total_spend", "tpd_limit", "tpm_limit",
			"tpm_limit_per_model", "tpm_limit_type", "user", "user_email", "user_max_budget",
			"user_model_max_budget", "user_role", "user_rpm_limit", "user_spend", "user_tpm_limit",
		},
		tests: []string{"TestKeys/"},
	},
	{
		reason: "Bedrock: LiteLLM keeps a cache_control ttl only on the models its cost map says take one " +
			"(Claude 4.5 and later), and drops it from the messages it logs too (it edits them in place); " +
			"meteor-llm sends the ttl the client asked for, lets Bedrock answer, and logs it",
		paths: []string{"$.upstream[*].body.messages[*].content[*].cache_control.ttl",
			"$.log[*].messages[*].content[*].cache_control.ttl"},
		tests: []string{"TestBedrockClaude/"},
	},
	{
		reason: "Bedrock: a chunk with NaN or Infinity, which Python's json reads and JSON cannot hold, is relayed " +
			"by LiteLLM (as Python writes it back) and the call logged as a success; meteor-llm ends the stream " +
			"with an error and logs the failure",
		paths: []string{"$.body[3]*", "$.body[4]*", "$.body[5]*", "$.body[6]*",
			"$.log[0].status", "$.log[0].status_fields.llm_api_status", "$.log[0].error_information.*",
			"$.log[0].error_str", "$.log[0].hidden_params.litellm_overhead_time_ms", "$.log[0].stream",
			"$.log[0].completion_tokens", "$.log[0].total_tokens", "$.log[0].metadata.usage_object.*"},
		tests: []string{"TestBedrockClaude/messages/stream-nan-chunk"},
	},
	{
		reason: "Bedrock: a stream event that is not the JSON object it should be fails LiteLLM's decoder with a " +
			"Python exception (JSONDecodeError, AttributeError, TypeError), which it logs as it is: with no " +
			"error code or provider; meteor-llm logs the provider's failure",
		paths: []string{"$.log[0].error_information.error_class", "$.log[0].error_information.error_code",
			"$.log[0].error_information.llm_provider", "$.log[0].error_information.normalized_error"},
		tests: []string{
			"TestBedrockClaude/messages/stream-undecodable-chunk", "TestBedrockClaude/messages/stream-truncated-chunk",
			"TestBedrockClaude/messages/stream-array-chunk", "TestBedrockClaude/messages/stream-extra-data-chunk",
			"TestBedrockClaude/messages/stream-string-chunk", "TestBedrockClaude/messages/stream-number-chunk",
			"TestBedrockClaude/messages/stream-null-chunk", "TestBedrockClaude/messages/stream-undecodable-first",
			"TestBedrockConverse/responses-nova/stream-undecodable-event", "TestBedrockConverse/messages-nova/stream-undecodable-event",
			"TestBedrockConverse/responses-nova/stream-array-event", "TestBedrockConverse/messages-nova/stream-array-event",
			"TestBedrockConverse/messages-nova/stream-string-event", "TestBedrockConverse/messages-nova/stream-null-event",
			"TestBedrockConverse/messages-nova/stream-number-event", "TestBedrockConverse/messages-nova/stream-bool-event",
			"TestBedrockConverse/messages-nova/stream-broken-event",
		},
	},
	{
		reason: "a thread to continue on a provider that keeps none is refused with LiteLLM's NotFoundError; its " +
			"proxy logs the HTTPException it raises the 404 again as (with no provider)",
		paths: []string{"$.log[0].error_information.error_class", "$.log[0].error_information.llm_provider"},
		tests: []string{"TestBedrockClaude/messages/refused-thread-continue"},
	},
	{
		reason: "Bedrock InvokeModel: LiteLLM logs the messages with the output schema it inlined into the last user " +
			"turn (it edits them in place); meteor-llm logs the messages the client sent",
		paths: []string{"$.log[*].messages[*].content"},
		tests: []string{"TestBedrockClaude/messages/deep-output-schema"},
	},
	{
		reason: "a parameter dropped for the client (Claude Code) on a call that is not translated stays in the " +
			"logged model_parameters, which are the client's; LiteLLM logs the parameters it sent",
		paths: []string{"$.log[*].model_parameters.speed"},
		tests: []string{"TestDropParams/messages-bedrock-invoke/speed-claude-code"},
	},
	{
		reason: "the logging payload has no cost, budget, organization, project, team, routing, batch, " +
			"prompt-management or model-map tracking: LiteLLM's fields for those are not logged",
		within: "$.log[",
		absent: []string{
			"autorouter_baseline_observation", "autorouter_savings", "autorouter_savings_estimate",
			"cost_finalized", "error_budget_entity_id", "error_budget_entity_type", "error_budget_limit",
			"error_budget_spend", "error_cooldown_deployments", "error_provider_request_id",
			"error_rate_limit_category", "error_rate_limit_type", "additional_headers", "batch_failed_requests",
			"batch_models", "batch_successful_requests", "claude_subscription_usage", "cold_storage_object_key",
			"kubernetes_pod_routing", "mcp_tool_call_metadata", "prompt_management_metadata",
			"spend_logs_metadata", "team_alias", "team_id", "cost", "used_client_oauth_token",
			"user_api_key_auth_metadata", "user_api_key_budget_reset_at", "user_api_key_customer_budget_scopes",
			"user_api_key_customer_hierarchy", "user_api_key_customer_member_alias",
			"user_api_key_customer_member_id", "user_api_key_customer_org_alias", "user_api_key_customer_org_id",
			"user_api_key_customer_team_alias", "user_api_key_customer_team_id", "user_api_key_max_budget",
			"user_api_key_org_alias", "user_api_key_org_id", "user_api_key_project_alias",
			"user_api_key_project_id", "user_api_key_spend", "user_api_key_team_alias",
			"user_api_key_team_max_budget", "user_api_key_team_spend", "user_api_key_user_email",
			"user_api_key_user_max_budget", "user_api_key_user_spend", "vector_store_request_metadata",
			"model_map_information", "request_model_access_groups", "response_cost_failure_debug_info",
			"zero_cost_diagnostic",
		},
	},
	{
		reason: "response_cost is priced as LiteLLM's completion_cost (pkg/domain/cost), from the usage of the " +
			"response in the client's format: a translated call, a failure LiteLLM still prices, and the prices " +
			"package cost does not port (audio, images, discounts, margins) differ",
		paths: []string{"$.log[*].response_cost", "$.log[*].hidden_params.response_cost"},
	},
	{
		reason: "a deployment without model_info.id is named by its model name, LiteLLM's by a hash of its " +
			"params; LiteLLM leaves the hidden params' copy of it and of the api_base unset on most routes",
		paths: []string{"$.log[*].model_id", "$.log[*].hidden_params.model_id", "$.log[*].hidden_params.api_base"},
	},
	{
		reason: "the response is logged as the client got it; LiteLLM logs it in its own types (a chat " +
			"completion for the Messages API)",
		paths: []string{"$.log[*].response.*"},
	},
	{
		reason: "the usage is logged with the counts every provider has; LiteLLM's further fields depend on " +
			"which of its translations read the provider's usage",
		paths: []string{
			"$.log[*].metadata.usage_object.prompt_tokens_details.text_tokens",
			"$.log[*].metadata.usage_object.completion_tokens_details.text_tokens",
			"$.log[*].metadata.usage_object.completion_tokens_details.accepted_prediction_tokens",
			"$.log[*].metadata.usage_object.completion_tokens_details.rejected_prediction_tokens",
			"$.log[*].metadata.usage_object.prompt_tokens_details.cache_creation_tokens",
			"$.log[*].metadata.usage_object.prompt_tokens_details.cache_write_tokens",
			"$.log[*].metadata.usage_object.cache_creation_input_tokens",
			"$.log[*].metadata.usage_object.cache_read_input_tokens",
			"$.log[*].metadata.usage_object.service_tier", "$.log[*].metadata.usage_object.inference_geo",
			"$.log[*].metadata.usage_object.iterations", "$.log[*].metadata.usage_object.speed",
		},
	},
	{
		reason: "a translated call is logged with the request the client sent; LiteLLM logs the one it " +
			"translated for the provider",
		paths: []string{"$.log[*].messages*", "$.log[*].model_parameters.*"},
		tests: []string{"TestCrossFormat/", "TestBedrockConverse/", "TestAzure/messages/", "TestDropParams/messages-to-openai/",
			"TestDropParams/responses-to-anthropic/", "TestDropParams/responses-nova/",
			"TestRouter/retry/stream-before-output", "TestRouter/fallback/from-request",
			"TestRouterMidStream/responses/after-text-to-claude", "TestRouterMidStream/responses/after-text-twice",
			"TestRouterMidStream/responses-to-anthropic/dropped-after-text", "TestResponseCache/responses-anthropic",
			"TestResponseCache/responses-bedrock", "TestResponseCache/messages-azure"},
	},
	{
		reason: "a complexity router's call translated for its tier (from the Messages API, or to an Anthropic " +
			"deployment) is logged with the request the client sent; LiteLLM logs the one it translated for the " +
			"provider. The classifier's row (log[1], after the routed call's by model) is compared",
		paths: []string{"$.log[0].messages*", "$.log[0].model_parameters.*"},
		tests: []string{"TestComplexityRouter/messages/", "TestComplexityRouter/raw/messages", "TestComplexityRouter/raw/responses",
			"TestResponseCache/router-messages"},
	},
	{
		reason: "Azure Chat Completions: the usage is logged from the Messages usage the answer was translated to, " +
			"with its token details; LiteLLM logs those of Azure's usage, none when Azure sends none",
		paths: []string{"$.log[*].metadata.usage_object.prompt_tokens_details",
			"$.log[*].metadata.usage_object.completion_tokens_details"},
		tests: []string{"TestAzure/messages/"},
	},
	{
		reason: "Azure: a model routed to the Responses API (azure/responses/...) gets the Messages API through " +
			"the Messages-to-Responses translation LiteLLM has for OpenAI; LiteLLM's completion bridges its chat " +
			"translation to the Responses API instead, which asks for no encrypted reasoning and ends the " +
			"stream's message_delta without stop_sequence",
		paths: []string{"$.upstream[*].body.include", "$.body[*].data.delta.stop_sequence"},
		tests: []string{"TestAzure/messages/stream"},
	},
	{
		reason: "Bedrock: the logged api_base is the deployment's endpoint, LiteLLM's the URL of the model's operation",
		paths:  []string{"$.log[*].api_base"},
		tests: []string{"TestBedrockClaude/", "TestBedrockConverse/", "TestDropParams/responses-nova/",
			"TestDropParams/messages-bedrock-invoke/", "TestChatCompletions/bedrock-", "TestResponseCache/responses-bedrock"},
	},
	{
		reason: "LiteLLM logs cache_hit false on some routes and null on others; meteor-llm has no cache",
		paths:  []string{"$.log[*].cache_hit"},
	},
	{
		reason: "the error's traceback is Python's; meteor-llm has none to log",
		paths:  []string{"$.log[*].error_information.traceback"},
	},
	{
		reason: "Bedrock: LiteLLM drops cache_control's scope from the logged messages; meteor-llm logs the request as sent",
		paths:  []string{"$.log[*].messages[*].content[*].cache_control.scope"},
		tests:  []string{"TestBedrockClaude/"},
	},
}

// knownUsed counts, per known path, the differences it accounted for.
var (
	knownMu   sync.Mutex
	knownUsed = map[string]int{}
)

// allowedKnown drops the differences known in the test and counts them.
func allowedKnown(test string, diffs []string) []string {
	var out []string
	for _, d := range diffs {
		matched := false
		for _, k := range known {
			if !k.in(test) {
				continue
			}
			if f := k.absentField(d); f != "" {
				knownMu.Lock()
				knownUsed["absent "+f]++
				knownMu.Unlock()
				matched = true
			}
			if k.meteor != "" && !strings.HasSuffix(d, " meteor="+k.meteor) {
				continue
			}
			for _, p := range k.paths {
				if len(allowed([]string{d}, []string{p})) == 0 {
					knownMu.Lock()
					knownUsed[p]++
					knownMu.Unlock()
					matched = true
				}
			}
		}
		if !matched {
			out = append(out, d)
		}
	}
	return out
}

// absentField is the field of k.absent that d is the absence of on meteor-llm's side, or "".
func (k knownDiff) absentField(d string) string {
	at, rest, _ := strings.Cut(d, ": ")
	if !strings.HasPrefix(rest, "only litellm=") {
		return ""
	}
	if !strings.HasPrefix(at, k.within) {
		return ""
	}
	field := at[strings.LastIndex(at, ".")+1:]
	if slices.Contains(k.absent, field) {
		return field
	}
	return ""
}

func (k knownDiff) in(test string) bool {
	for _, prefix := range k.except {
		if strings.HasPrefix(test, prefix) {
			return false
		}
	}
	if len(k.tests) == 0 {
		return true
	}
	for _, prefix := range k.tests {
		if strings.HasPrefix(test, prefix) {
			return true
		}
	}
	return false
}

// staleKnown lists the known paths no case differed on: a fix made them pass, so they have to go.
func staleKnown() []string {
	knownMu.Lock()
	defer knownMu.Unlock()
	var out []string
	for _, k := range known {
		for _, p := range k.paths {
			if knownUsed[p] == 0 {
				out = append(out, p+" ("+k.reason+")")
			}
		}
		for _, f := range k.absent {
			if knownUsed["absent "+f] == 0 {
				out = append(out, f+" ("+k.reason+")")
			}
		}
	}
	return out
}
