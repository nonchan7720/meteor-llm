package llm

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// statusOverloaded is Anthropic's status of an overloaded API.
const statusOverloaded = 529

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
// decides by it whether to retry and which fallbacks apply. body is the text LiteLLM reads: the
// response's, or that of the error the openai SDK makes of it.
func ProviderErrorClass(p Provider, status int, body string) string {
	class, _ := MapProviderError(p, status, body)
	return class
}

// MapProviderError is ProviderErrorClass with the status of LiteLLM's exception, which the client, the
// router and the logs get. It is the provider's, but for an error whose text says what it is: a rate
// limit is a 429 whatever status the provider gave it.
func MapProviderError(p Provider, status int, body string) (string, int) {
	switch p {
	case ProviderAzure, ProviderTypeSafe:
	case ProviderAnthropic:
		class := providerErrorClass(p, status, body)
		switch {
		case class == "BadRequestError" && status == http.StatusRequestEntityTooLarge:
			status = http.StatusBadRequest
		case class == "InternalServerError" && status < http.StatusInternalServerError:
			status = http.StatusInternalServerError
		case class == "InternalServerError" && anthropicOverloaded(body):
			status = statusOverloaded
		}
		return class, status
	default:
		if class, mapped := openAIErrorClass(status, body); class != "" {
			return class, mapped
		}
	}
	return providerErrorClass(p, status, body), status
}

// openAIErrorClass is what LiteLLM's _map_openai_exception reads from the text of an error, and the
// status of the exception; "" when the status tells the class.
func openAIErrorClass(status int, text string) (string, int) {
	lower := strings.ToLower(text)
	invalid := strings.Contains(text, "invalid_request_error")
	switch {
	case rateLimited(lower, status):
		return "RateLimitError", http.StatusTooManyRequests
	case contextWindowExceeded(lower):
		return "ContextWindowExceededError", status
	case invalid && strings.Contains(text, "model_not_found"):
		return "NotFoundError", status
	case strings.Contains(text, "A timeout occurred"):
		return "Timeout", http.StatusRequestTimeout
	case invalid && strings.Contains(text, "content_policy_violation"),
		strings.Contains(text, "Invalid prompt") && strings.Contains(text, "violating our usage policy"),
		strings.Contains(lower, "request was rejected as a result of the safety system"):
		return "ContentPolicyViolationError", status
	case strings.Contains(text, "invalid_encrypted_content"), strings.Contains(text, "could not be verified"):
		return "BadRequestError", status
	case invalid && !strings.Contains(text, "Incorrect API key provided"):
		switch status {
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			return StatusClass(status), status
		}
		return "BadRequestError", status
	case strings.Contains(text, "Web server is returning an unknown error"),
		strings.Contains(text, "The server had an error processing your request."):
		return "InternalServerError", http.StatusInternalServerError
	case strings.Contains(text, "Request too large"):
		return "RateLimitError", http.StatusTooManyRequests
	case strings.Contains(text, "Mistral API raised a streaming error"):
		return "APIError", http.StatusInternalServerError
	}
	return "", 0
}

// providerErrorClass is the class of an error whose text is Anthropic's or Azure's to read, or whose
// status tells it.
func providerErrorClass(p Provider, status int, body string) string {
	lower := strings.ToLower(body)
	switch p {
	case ProviderAzure:
		return azureErrorClass(status, body, lower)
	case ProviderTypeSafe:
		// exception_type's mapping by status, which maps 422 as a bad request and 529 to no class of
		// its own
		switch status {
		case http.StatusUnprocessableEntity:
			return "BadRequestError"
		case 529:
			return "APIError"
		}
	case ProviderAnthropic:
		switch {
		case strings.Contains(body, "prompt is too long"), strings.Contains(body, "prompt: length"), contextWindowExceeded(lower):
			return "ContextWindowExceededError"
		case anthropicOverloaded(body):
			return "InternalServerError"
		case strings.Contains(body, "content filtering policy"):
			return "ContentPolicyViolationError"
		case status == http.StatusPaymentRequired:
			return "PaymentRequiredError"
		case status == statusOverloaded:
			return "InternalServerError"
		case status > http.StatusInternalServerError && StatusClass(status) == "InternalServerError":
			return "APIError"
		case status < http.StatusInternalServerError && slices.Contains([]string{"APIError", "UnprocessableEntityError"}, StatusClass(status)):
			// any other 4xx is a bad request
			return "BadRequestError"
		}
	case ProviderOpenAI:
		switch {
		case status == http.StatusUnprocessableEntity:
			return "BadRequestError"
		case status > http.StatusInternalServerError && StatusClass(status) == "InternalServerError":
			return "APIError"
		}
	}
	return StatusClass(status)
}

// anthropicOverloaded is whether an Anthropic error says the API is overloaded, whatever its status.
func anthropicOverloaded(body string) bool {
	return strings.Contains(body, "overloaded_error") || strings.Contains(body, "Overloaded")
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
	`"code": "context_length_exceeded"`,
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
	return strings.Contains(lower, "current length is") && strings.Contains(lower, "while limit is") ||
		strings.Contains(lower, "maximum input length is") && strings.Contains(lower, "tokens") ||
		strings.Contains(lower, "input too long:") && strings.Contains(lower, "input tokens, limit is")
}

// azureContentPolicyPhrases are the messages of Azure's content filter (LiteLLM's
// ExceptionCheckers.is_azure_content_policy_violation_error), lowercased.
var azureContentPolicyPhrases = []string{
	"content_policy_violation",
	"responsibleaipolicyviolation",
	"the response was filtered due to the prompt triggering azure openai's content management",
	"your task failed as a result of our safety system",
	"the model produced invalid content",
	"content_filter_policy",
	"your request was rejected as a result of our safety system",
}

// azureErrorClass is LiteLLM's _map_azure_exception: what the body says, then the status. Unlike
// OpenAI's mapping it reads no rate limit from the body, and a status it does not name (403, 500,
// ...) is an APIError.
func azureErrorClass(status int, body, lower string) string {
	code := azureErrorCode(body)
	switch {
	case strings.Contains(body, "Internal server error"):
		return "InternalServerError"
	case strings.Contains(body, "DeploymentNotFound"):
		return "NotFoundError"
	case code == "content_policy_violation" || containsAny(lower, azureContentPolicyPhrases):
		return "ContentPolicyViolationError"
	case code == "invalid_encrypted_content" || strings.Contains(body, "could not be verified"):
		return "BadRequestError"
	case status == http.StatusBadRequest && (code == "context_length_exceeded" || contextWindowExceeded(lower)):
		return "ContextWindowExceededError"
	}
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "BadRequestError"
	case http.StatusUnauthorized:
		return "AuthenticationError"
	case http.StatusNotFound:
		return "NotFoundError"
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "Timeout"
	case http.StatusTooManyRequests:
		return "RateLimitError"
	case http.StatusBadGateway:
		return "BadGatewayError"
	case http.StatusServiceUnavailable:
		return "ServiceUnavailableError"
	}
	return "APIError"
}

// azureErrorCode is the code of an Azure error body: error.code ("content_policy_violation" when
// its inner error is a ResponsibleAIPolicyViolation), else the body's own code.
func azureErrorCode(body string) string {
	var v map[string]any
	if json.Unmarshal([]byte(body), &v) != nil {
		return ""
	}
	e, ok := v["error"].(map[string]any)
	if !ok {
		code, _ := v["code"].(string)
		return code
	}
	code, _ := e["code"].(string)
	if code != "content_policy_violation" {
		inner, ok := e["inner_error"].(map[string]any)
		if !ok {
			inner, _ = e["innererror"].(map[string]any)
		}
		if c, _ := inner["code"].(string); c == "ResponsibleAIPolicyViolation" {
			return "content_policy_violation"
		}
	}
	return code
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
