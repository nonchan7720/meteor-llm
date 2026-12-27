package callback

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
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
	if slices.Contains(toolParams, k) {
		return maskedTool(k, v)
	}
	return v
}

func maskedTool(name string, v any) any {
	switch v := v.(type) {
	case string:
		switch {
		case credential(name) && !endpoint(name):
			return redacted
		case name == "url" || endpoint(name):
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

// toolParams are the parameters that hold tools or servers with credentials of their own (maskedTool).
var toolParams = []string{"tools", "mcp_servers", "container"}

// masked is v, the value of a parameter name, with the secrets in it masked. The headers' (see
// headerParams), a tool's (maskedTool) and those of any URL (maskedURLs) are too, which LiteLLM logs.
func masked(name string, v any, depth int) any {
	switch v := v.(type) {
	case string:
		switch {
		case credential(name) && !endpoint(name):
			return maskedSecret(v)
		case endpoint(name):
			return maskedURL(v)
		}
		return maskedURLs(v)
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
			if slices.Contains(toolParams, k) {
				item = maskedTool(k, item)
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

// readable are parameters llm.IsCredentialField knows whose text is no secret: a region, and the names of
// model groups in a list of fallbacks.
var readable = []string{"aws_region_name", "vertex_location", "vertex_ai_location", "fallbacks", "context_window_fallbacks", "content_policy_fallbacks"}

// credential is whether the text of a parameter of this name may be a secret.
func credential(name string) bool {
	return sensitive(name) || llm.IsCredentialField(name) && !slices.Contains(readable, name)
}

// endpoint is whether a parameter of this name holds the URL of an endpoint, which is logged without its
// credentials. The URL of a webhook is one itself.
func endpoint(name string) bool {
	return name == "api_base" || name == "base_url" || strings.HasSuffix(name, "_endpoint") ||
		strings.HasSuffix(name, "_url") && !strings.HasSuffix(name, "webhook_url")
}

// textURL is a URL in a text, wholeURL a text that is one.
var (
	textURL  = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://\S+`)
	wholeURL = regexp.MustCompile(`^\s*[a-zA-Z][a-zA-Z0-9+.-]*:/`)
)

// maskedURLs is s, a text, with the credentials of the URLs in it masked. A URL may be written with a
// space in it: a text that starts with one is taken for one.
func maskedURLs(s string) string {
	if wholeURL.MatchString(s) {
		return maskedURL(s)
	}
	return textURL.ReplaceAllStringFunc(s, maskedURL)
}

// maskedURL is redactedURL without the value of any other parameter either, as its name may not tell a
// credential, but an API's version.
func maskedURL(u string) string {
	return urlQuery.ReplaceAllStringFunc(redactedURL(u), func(param string) string {
		name, _, ok := strings.Cut(param, "=")
		if !ok || name[1:] == "api-version" || name[1:] == "api_version" {
			return param
		}
		return name + "=" + redacted
	})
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
