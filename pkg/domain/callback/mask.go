package callback

import (
	"maps"
	"slices"
	"strings"
)

// sensitiveWords are the words that make a parameter's name one of a secret
// (_DEFAULT_SENSITIVE_PATTERNS), but in a name that is a cost's (input_cost_per_token).
var sensitiveWords = []string{"password", "secret", "key", "token", "auth", "authorization", "cookie", "credential", "credentials",
	"access", "private", "certificate", "fingerprint", "tenancy"}

const (
	// maskedEnds is how many characters of a secret stay at either end of it.
	maskedEnds = 4
	// minMasked is the length of the shortest secret that keeps its ends: they would tell too much of a
	// shorter one. LiteLLM masks one of up to twice maskedEnds characters whole.
	minMasked = 32
	// maxMaskDepth is DEFAULT_MAX_RECURSE_DEPTH_SENSITIVE_DATA_MASKER.
	maxMaskDepth = 10
)

// headerParams are the parameters that hold headers to send: the value of each is masked, whatever its
// name, as it may be a secret. LiteLLM masks those whose name is one of a secret.
var headerParams = []string{"headers", "extra_headers", "default_headers"}

// toolSchemas are the fields of a tool that describe it to the model: a parameter named for a secret is
// none.
var toolSchemas = []string{"parameters", "input_schema", "function", "custom", "format", "output_schema"}

// redacted replaces the credentials of a tool (LiteLLM's REDACTED).
const redacted = "REDACTED"

// maskedParameter is the model parameter k, set to v, as it is logged: the tools and the MCP servers of a
// call carry the credentials the provider is to call them with. LiteLLM takes out an entry's authorization,
// authorization_token and headers (_without_entry_credentials); here go those deeper in it and in its URLs
// too (a container's domain_secrets).
func maskedParameter(k string, v any) any {
	if k == "tools" || k == "mcp_servers" || k == "container" {
		return maskedTool(k, v)
	}
	return v
}

func maskedTool(name string, v any) any {
	switch v := v.(type) {
	case string:
		switch {
		case sensitive(name):
			return redacted
		case name == "url" || strings.HasSuffix(name, "_url"):
			return redactedURL(v)
		}
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			switch {
			case slices.Contains(toolSchemas, k):
				out[k] = item
			case slices.Contains(headerParams, k), k == "authorization", k == "authorization_token", name == "domain_secrets" && k == "value":
				out[k] = redacted
			default:
				out[k] = maskedTool(k, item)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = maskedTool(name, item)
		}
		return out
	}
	return v
}

// maskedHeaders is v, headers, with every string in it masked.
func maskedHeaders(v any) any {
	switch v := v.(type) {
	case string:
		return maskedSecret(v)
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, item := range v {
			out[k] = maskedHeaders(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = maskedHeaders(item)
		}
		return out
	}
	return v
}

// maskedDecision is the routing decision d as it is logged: with the parameters of its tier, which
// may hold a deployment's credentials, masked as LiteLLM's mask_credentials_in_payload does.
func maskedDecision(d map[string]any) map[string]any {
	params, ok := d["tier_litellm_params"]
	if !ok {
		return d
	}
	d = maps.Clone(d)
	d["tier_litellm_params"] = masked("", params, 0)
	return d
}

// masked is v, the value of a parameter name, with the secrets in it masked. The headers' (see
// headerParams) and the credentials of an endpoint's URL (see redactedURL) are too, which LiteLLM logs.
func masked(name string, v any, depth int) any {
	switch v := v.(type) {
	case string:
		switch {
		case sensitive(name):
			return maskedSecret(v)
		case name == "api_base" || name == "base_url":
			return redactedURL(v)
		}
	case map[string]any:
		if depth >= maxMaskDepth {
			return "REDACTED"
		}
		out := make(map[string]any, len(v))
		for k, item := range v {
			if slices.Contains(headerParams, k) {
				out[k] = maskedHeaders(item)
				continue
			}
			out[k] = masked(k, item, depth+1)
		}
		return out
	case []any:
		if depth >= maxMaskDepth {
			return "REDACTED"
		}
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = masked(name, item, depth+1)
		}
		return out
	}
	return v
}

func sensitive(name string) bool {
	words := strings.Split(strings.ReplaceAll(strings.ToLower(name), "-", "_"), "_")
	return !slices.Contains(words, "cost") && slices.ContainsFunc(words, func(w string) bool { return slices.Contains(sensitiveWords, w) })
}

func maskedSecret(s string) string {
	r := []rune(s)
	// the scheme of an Authorization is no part of the secret
	if len([]rune(s[strings.LastIndex(s, " ")+1:])) < minMasked {
		return strings.Repeat("*", len(r))
	}
	return string(r[:maskedEnds]) + strings.Repeat("*", len(r)-2*maskedEnds) + string(r[len(r)-maskedEnds:])
}
