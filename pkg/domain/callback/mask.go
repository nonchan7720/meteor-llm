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
	// maxMaskDepth is DEFAULT_MAX_RECURSE_DEPTH_SENSITIVE_DATA_MASKER.
	maxMaskDepth = 10
)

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

// masked is v, the value of a parameter name, with the secrets in it masked. The credentials of an
// endpoint's URL are taken out too, which LiteLLM logs (see redactedURL).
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
	if len(r) <= 2*maskedEnds {
		return strings.Repeat("*", len(r))
	}
	return string(r[:maskedEnds]) + strings.Repeat("*", len(r)-2*maskedEnds) + string(r[len(r)-maskedEnds:])
}
