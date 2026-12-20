package openaichat

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
)

// encryptedContentHelp is the help LiteLLM adds to OpenAI's refusal of encrypted content another
// organization made (_map_openai_exception).
const encryptedContentHelp = "\n\n" +
	" This error occurs when load balancing Responses API across deployments with different API keys.\n" +
	"   Encrypted content is tied to the organization that created it and cannot be decrypted by other organizations.\n\n" +
	"   Solution: Enable 'encrypted_content_affinity' to route follow-up requests to the correct deployment:\n\n" +
	"   router_settings:\n" +
	"     enable_pre_call_checks: true\n" +
	"     optional_pre_call_checks:\n" +
	"       - encrypted_content_affinity\n\n" +
	"   Learn more: https://docs.litellm.ai/docs/response_api#encrypted-content-affinity-multi-region-load-balancing"

// timeoutPhrases are the texts exception_type takes for a timeout of any provider.
var timeoutPhrases = []string{"Request Timeout Error", "Request timed out", "Timed out generating response",
	"The read operation timed out"}

// contextWindowPhrases are ExceptionCheckers.is_error_str_context_window_exceeded's known texts.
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

var (
	bare429   = regexp.MustCompile(`\b429\b`)
	rateLimit = regexp.MustCompile(`rate[\s_\-]*limit`)
)

// sdkError is the openai SDK's APIStatusError for an error response
// (_make_status_error_from_response): its message ("Error code: <status> - <repr of the body>",
// or the body's text when it is not JSON) and its body (the body's "error", else the body) when
// that is an object, which is all LiteLLM's OpenAIError keeps of it.
type sdkError struct {
	message string
	body    *orderedObject
}

func newSDKError(status int, text string) sdkError {
	text = strings.TrimSpace(text)
	decoded, err := decodeOrdered(text)
	if err != nil {
		if text == "" {
			return sdkError{message: "Error code: " + strconv.Itoa(status)}
		}
		return sdkError{message: text}
	}
	e := sdkError{message: "Error code: " + strconv.Itoa(status) + " - " + reprOrdered(decoded)}
	if obj, ok := decoded.(orderedObject); ok {
		data := any(obj)
		if inner, ok := obj.get("error"); ok {
			data = inner
		}
		if inner, ok := data.(orderedObject); ok {
			e.body = &inner
		}
	}
	return e
}

// providerMessage is get_error_message's message of the error, else the SDK's message.
func (e sdkError) providerMessage() string {
	if e.body != nil {
		top, _ := e.body.get("message")
		if s, ok := top.(string); ok && s != "" {
			return s
		}
		if truthy(top) {
			return dumpsOrdered(*e.body)
		}
		if nested, ok := e.body.get("error"); ok {
			if obj, ok := nested.(orderedObject); ok {
				if m, ok := obj.get("message"); ok {
					if s, ok := m.(string); ok {
						return s
					}
				}
			}
		}
	}
	return e.message
}

// cyberPolicy reports whether the error's code is "cyber_policy" (_openai_cyber_policy_body).
func (e sdkError) cyberPolicy() bool {
	if e.body == nil {
		return false
	}
	errValue := any(*e.body)
	if inner, ok := e.body.get("error"); ok {
		errValue = inner
	}
	obj, ok := errValue.(orderedObject)
	if !ok {
		return false
	}
	code, _ := obj.get("code")
	return code == "cyber_policy"
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case orderedObject:
		return len(x.keys) > 0
	case []any:
		return len(x) > 0
	case string:
		return x != ""
	case bool:
		return x
	}
	if n, ok := v.(interface{ String() string }); ok {
		f, err := strconv.ParseFloat(n.String(), 64)
		return err != nil || f != 0
	}
	return true
}

// MapError is the status, LiteLLM exception class and message of OpenAI's Chat Completions error
// response with status and body, as LiteLLM's exception_type and _map_openai_exception
// (litellm/litellm_core_utils/exception_mapping_utils.py) raise it for the openai SDK's
// APIStatusError: the message is the exception's, "litellm.<class>: [<class>: ]OpenAIException -
// <OpenAI's message>".
func MapError(status int, body string) (int, string, string) {
	e := newSDKError(status, body)
	errorStr := e.message
	for _, phrase := range timeoutPhrases {
		if strings.Contains(errorStr, phrase) {
			return http.StatusRequestTimeout, "Timeout",
				"litellm.Timeout: APITimeoutError - Request timed out. Error_str: " + errorStr
		}
	}
	if e.cyberPolicy() {
		// str() of LiteLLM's OpenAIError is the SDK's message; the provider is spelt from
		// custom_llm_provider here.
		return status, "ContentPolicyViolationError",
			"litellm.BadRequestError: litellm.ContentPolicyViolationError: ContentPolicyViolationError: OpenaiException - " + errorStr
	}
	message := strings.ReplaceAll(e.providerMessage(), "openai.OpenAIError", "openai.openaiError")
	detail := "OpenAIException - " + message
	lower := strings.ToLower(errorStr)
	has := func(s string) bool { return strings.Contains(errorStr, s) }
	switch {
	case isRateLimit(errorStr, status):
		return http.StatusTooManyRequests, "RateLimitError", "litellm.RateLimitError: RateLimitError: " + detail
	case isContextWindowExceeded(errorStr):
		return status, "ContextWindowExceededError",
			"litellm.ContextWindowExceededError: litellm.BadRequestError: ContextWindowExceededError: " + detail
	case has("invalid_request_error") && has("model_not_found"):
		return status, "NotFoundError", "litellm.NotFoundError: " + detail
	case has("A timeout occurred"):
		return http.StatusRequestTimeout, "Timeout", "litellm.Timeout: " + detail
	case has("invalid_request_error") && has("content_policy_violation"),
		has("Invalid prompt") && has("violating our usage policy"),
		strings.Contains(lower, "request was rejected as a result of the safety system"):
		return status, "ContentPolicyViolationError",
			"litellm.BadRequestError: litellm.ContentPolicyViolationError: ContentPolicyViolationError: " + detail
	case has("invalid_encrypted_content") || has("could not be verified"):
		return status, "BadRequestError", "litellm.BadRequestError: " + detail + encryptedContentHelp
	case has("invalid_request_error") && !has("Incorrect API key provided"):
		switch status {
		case http.StatusUnauthorized:
			return status, "AuthenticationError", "litellm.AuthenticationError: " + detail
		case http.StatusForbidden:
			return status, "PermissionDeniedError", "litellm.PermissionDeniedError: " + detail
		case http.StatusNotFound:
			return status, "NotFoundError", "litellm.NotFoundError: " + detail
		}
		return status, "BadRequestError", "litellm.BadRequestError: " + detail
	case has("Web server is returning an unknown error") || has("The server had an error processing your request."):
		return http.StatusInternalServerError, "InternalServerError", "litellm.InternalServerError: " + detail
	case has("Request too large"):
		return http.StatusTooManyRequests, "RateLimitError", "litellm.RateLimitError: RateLimitError: " + detail
	}
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return status, "BadRequestError", "litellm.BadRequestError: " + detail
	case http.StatusUnauthorized:
		return status, "AuthenticationError", "litellm.AuthenticationError: AuthenticationError: " + detail
	case http.StatusForbidden:
		return status, "PermissionDeniedError", "litellm.PermissionDeniedError: " + detail
	case http.StatusNotFound:
		return status, "NotFoundError", "litellm.NotFoundError: NotFoundError: " + detail
	case http.StatusRequestTimeout:
		return status, "Timeout", "litellm.Timeout: Timeout Error: " + detail
	case http.StatusTooManyRequests:
		return status, "RateLimitError", "litellm.RateLimitError: RateLimitError: " + detail
	case http.StatusInternalServerError:
		return status, "InternalServerError", "litellm.InternalServerError: InternalServerError: " + detail
	case http.StatusBadGateway:
		return status, "BadGatewayError", "litellm.BadGatewayError: BadGatewayError: " + detail
	case http.StatusServiceUnavailable:
		return status, "ServiceUnavailableError", "litellm.ServiceUnavailableError: ServiceUnavailableError: " + detail
	case http.StatusGatewayTimeout:
		return status, "Timeout", "litellm.Timeout: Timeout Error: " + detail
	}
	return status, "APIError", "litellm.APIError: APIError: " + detail
}

// isRateLimit is ExceptionCheckers.is_error_str_rate_limit: a bare 429 (when the status is 429),
// "rate limit" in any spelling, or Mistral's capacity message.
func isRateLimit(errorStr string, status int) bool {
	if bare429.MatchString(errorStr) && status == http.StatusTooManyRequests {
		return true
	}
	lower := strings.ToLower(errorStr)
	return rateLimit.MatchString(lower) || strings.Contains(lower, "service tier capacity exceeded")
}

// isContextWindowExceeded is ExceptionCheckers.is_error_str_context_window_exceeded.
func isContextWindowExceeded(errorStr string) bool {
	lower := strings.ToLower(errorStr)
	if strings.Contains(lower, "string_above_max_length") {
		return false
	}
	if strings.Contains(lower, "invalid 'user'") && strings.Contains(lower, "string too long") {
		return false
	}
	for _, s := range contextWindowPhrases {
		if strings.Contains(lower, s) {
			return true
		}
	}
	if strings.Contains(lower, "current length is") && strings.Contains(lower, "while limit is") {
		return true
	}
	if strings.Contains(lower, "maximum input length is") && strings.Contains(lower, "tokens") {
		return true
	}
	return strings.Contains(lower, "input too long:") && strings.Contains(lower, "input tokens, limit is")
}
