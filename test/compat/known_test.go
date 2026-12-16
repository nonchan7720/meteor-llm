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
	// tests are the tests (name prefixes) the difference is known in; empty for every test.
	tests []string
}

// proxyTests are the tests of the LLM routes.
var proxyTests = []string{"TestNative/", "TestCrossFormat/", "TestProxyEdges/", "TestBedrockClaude/", "TestBedrockConverse/"}

var known = []knownDiff{
	{
		reason: "the response names the upstream model, LiteLLM the model the client asked for",
		paths:  []string{"$.body.model", "$.body[*].data.response.model", "$.body[*].data.message.model"},
	},
	{
		reason: "LiteLLM adds the requested model to every event of a Responses stream",
		paths:  []string{"$.body[*].data.model"},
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
		paths: []string{"$.body.error.*"},
		tests: proxyTests,
	},
	{
		reason: "retries: LiteLLM retries a rate limit (num_retries 2); the router is not ported yet",
		paths:  []string{"$.upstream[*]"},
	},
	{
		reason: "LiteLLM sends stream=false upstream for a Messages call that does not stream, the " +
			"token-counting beta header with count_tokens and litellm_count_source in its answer",
		paths: []string{"$.upstream[*].body.stream", "$.upstream[*].header.anthropic-beta", "$.body.litellm_count_source"},
	},
	{
		reason: "response headers: deployment id (LiteLLM hashes the params), model group/name/api base, " +
			"retry and fallback counts, timeout, security headers, stream cache headers, and which " +
			"provider headers are passed",
		paths: []string{
			"$.header.x-litellm-model-id", "$.header.x-litellm-model-group", "$.header.x-litellm-model-name",
			"$.header.x-litellm-model-api-base", "$.header.x-litellm-attempted-fallbacks",
			"$.header.x-litellm-attempted-retries", "$.header.x-litellm-timeout",
			"$.header.content-security-policy", "$.header.x-content-type-options", "$.header.x-frame-options",
			"$.header.cache-control", "$.header.x-accel-buffering", "$.header.llm_provider-*",
			"$.header.retry-after",
		},
	},
	{
		reason: "cost tracking is not ported (response_cost is 0 and spend is not tracked; a Responses stream " +
			"through a chat backend carries no usage.cost)",
		paths: []string{"$.header.x-litellm-response-cost*", "$.header.x-litellm-key-spend", "$.body[*].data.response.usage.cost"},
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
			"(Claude 4.5 and later); meteor-llm sends the ttl the client asked for and lets Bedrock answer",
		paths: []string{"$.upstream[*].body.messages[*].content[*].cache_control.ttl"},
		tests: []string{"TestBedrockClaude/"},
	},
	{
		reason: "Bedrock: LiteLLM adjusts the betas by model and request (the tool search beta only with " +
			"deferred tools, interleaved thinking, structured outputs, context management, compaction); " +
			"meteor-llm maps the client's anthropic-beta through LiteLLM's table alone",
		paths: []string{"$.upstream[*].body.anthropic_beta"},
		tests: []string{"TestBedrockClaude/"},
	},
	{
		reason: "Bedrock: LiteLLM re-serializes the usage of message_delta with zero cache token counts",
		paths:  []string{"$.body[*].data.usage.cache_creation_input_tokens", "$.body[*].data.usage.cache_read_input_tokens"},
		tests:  []string{"TestBedrockClaude/"},
	},
	{
		reason: "the StandardLoggingPayload differs from LiteLLM's (fields, usage shape, messages, ids, tags)",
		paths:  []string{"$.log*"},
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
	field := at[strings.LastIndex(at, ".")+1:]
	if slices.Contains(k.absent, field) {
		return field
	}
	return ""
}

func (k knownDiff) in(test string) bool {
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
