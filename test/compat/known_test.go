//go:build compat

package compat_test

import "sync"

// knownDiff is a difference from LiteLLM that is known: either a bug still to fix or a decision.
// Every case is checked against all of them; a fix removes its entry, so the harness then guards it.
type knownDiff struct {
	reason string
	paths  []string
}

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
		reason: "cost tracking is not ported (response_cost is 0 and spend is not tracked)",
		paths:  []string{"$.header.x-litellm-response-cost*", "$.header.x-litellm-key-spend"},
	},
	{
		reason: "LiteLLM internals with no meaning for meteor-llm (callback timing, which core served)",
		paths:  []string{"$.header.x-litellm-callback-duration-ms", "$.header.x-litellm-rust"},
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

// allowedKnown drops the known differences and counts them.
func allowedKnown(diffs []string) []string {
	var out []string
	for _, d := range diffs {
		matched := false
		for _, k := range known {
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
	}
	return out
}
