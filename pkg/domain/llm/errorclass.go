package llm

import (
	"net/http"
	"regexp"
	"strings"
)

// StatusClass is the class of LiteLLM's exception for a provider's HTTP status.
func StatusClass(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "BadRequestError"
	case http.StatusUnauthorized:
		return "AuthenticationError"
	case http.StatusForbidden:
		return "PermissionDeniedError"
	case http.StatusNotFound:
		return "NotFoundError"
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "Timeout"
	case http.StatusUnprocessableEntity:
		return "UnprocessableEntityError"
	case http.StatusTooManyRequests:
		return "RateLimitError"
	case http.StatusBadGateway:
		return "BadGatewayError"
	case http.StatusServiceUnavailable:
		return "ServiceUnavailableError"
	}
	if status >= http.StatusInternalServerError {
		return "InternalServerError"
	}
	return "APIError"
}

// ProviderErrorClass is the class LiteLLM gives a provider's error response: what its body says comes
// first (a context window exceeded, a rate limit, a content policy), then its status. The router
// decides by it whether to retry and which fallbacks apply.
func ProviderErrorClass(p Provider, status int, body string) string {
	lower := strings.ToLower(body)
	switch p {
	case ProviderAnthropic:
		switch {
		case strings.Contains(body, "prompt is too long"), strings.Contains(body, "prompt: length"), contextWindowExceeded(lower):
			return "ContextWindowExceededError"
		case strings.Contains(body, "overloaded_error"), strings.Contains(body, "Overloaded"):
			return "InternalServerError"
		case strings.Contains(body, "content filtering policy"):
			return "ContentPolicyViolationError"
		}
	default:
		switch {
		case rateLimited(lower, status):
			return "RateLimitError"
		case contextWindowExceeded(lower):
			return "ContextWindowExceededError"
		case strings.Contains(body, "invalid_request_error") && strings.Contains(body, "model_not_found"):
			return "NotFoundError"
		case strings.Contains(body, "invalid_request_error") && strings.Contains(body, "content_policy_violation"),
			strings.Contains(body, "Invalid prompt") && strings.Contains(body, "violating our usage policy"),
			strings.Contains(lower, "request was rejected as a result of the safety system"):
			return "ContentPolicyViolationError"
		}
	}
	return StatusClass(status)
}

var (
	bare429   = regexp.MustCompile(`\b429\b`)
	rateLimit = regexp.MustCompile(`rate[\s_\-]*limit`)
)

// rateLimited is LiteLLM's is_error_str_rate_limit: a bare 429 counts only on a 429 (a provider
// echoes the request in a validation error, and 429 is an ordinary token).
func rateLimited(lower string, status int) bool {
	return (bare429.MatchString(lower) && status == http.StatusTooManyRequests) || rateLimit.MatchString(lower)
}

// contextWindowPhrases are the messages of a request longer than the model's context window.
var contextWindowPhrases = []string{
	"exceed context limit",
	"this model's maximum context length is",
	"requested token count exceeds the model's maximum context length",
	"string too long. expected a string with maximum length",
	"model's maximum context limit",
	"is longer than the model's context length",
	"input tokens exceed the configured limit",
	"`inputs` tokens + `max_new_tokens` must be",
	"exceeds the available context size",
	"exceeds the maximum number of tokens allowed",
	"prompt is too long",
}

// contextWindowExceeded is LiteLLM's is_error_str_context_window_exceeded, of a lowercased message.
func contextWindowExceeded(lower string) bool {
	if strings.Contains(lower, "string_above_max_length") ||
		strings.Contains(lower, "invalid 'user'") && strings.Contains(lower, "string too long") {
		return false
	}
	for _, p := range contextWindowPhrases {
		if strings.Contains(lower, p) {
			return true
		}
	}
	return strings.Contains(lower, "current length is") && strings.Contains(lower, "while limit is")
}
