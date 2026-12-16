package converse

import "strings"

// contextWindowMarkers are the texts LiteLLM reads a Bedrock error as an exceeded context window by.
var contextWindowMarkers = []string{
	"too many tokens", "expected maxLength:", "Input is too long", "prompt is too long",
	"prompt: length: 1..", "Too many input tokens",
}

// MapError is LiteLLM's exception mapping (exception_type with custom_llm_provider "bedrock") of a
// BedrockError with status and message: the status of the exception it raises, its class name and
// str(), "litellm.<class>: BedrockException ...". The rewrite of an invalid model identifier into a
// 404 and the credential errors raised before a request is sent are not covered.
func MapError(status int, message string) (int, string, string) {
	switch {
	case containsAny(message, contextWindowMarkers...):
		return status, "ContextWindowExceededError",
			"litellm.ContextWindowExceededError: litellm.BadRequestError: BedrockException: Context Window Error - " + message
	case strings.Contains(message, "Conversation blocks and tool result blocks cannot be provided in the same turn."):
		return badRequest(status, message+"\n. Enable 'litellm.modify_params=True' (for PROXY do: "+
			"`litellm_settings::modify_params: True`) to insert a dummy assistant message and fix this error.")
	case strings.Contains(message, "Malformed input request"):
		return badRequest(status, message)
	case strings.Contains(message, "A conversation must start with a user message."):
		return badRequest(status, message+"\n. Pass in default user message via `completion(..,user_continue_message=)` "+
			"or enable `litellm.modify_params=True`.\nFor Proxy: do via `litellm_settings::modify_params: True` or "+
			"user_continue_message under `litellm_params`")
	case containsAny(message, "Unable to locate credentials", "The security token included in the request is invalid"):
		return status, "AuthenticationError", "litellm.AuthenticationError: BedrockException Invalid Authentication - " + message
	case strings.Contains(message, "AccessDeniedException"):
		return status, "PermissionDeniedError", "litellm.PermissionDeniedError: BedrockException PermissionDeniedError - " + message
	case containsAny(message, "throttlingException", "ThrottlingException"):
		return 429, "RateLimitError", "litellm.RateLimitError: BedrockException: Rate Limit Error - " + message
	case containsAny(message, "Connect timeout on endpoint URL", "timed out"):
		return 408, "Timeout", "litellm.Timeout: BedrockException: Timeout Error - " + message
	case strings.Contains(message, "Could not process image") && status == 500:
		return 500, "InternalServerError", "litellm.InternalServerError: BedrockException - " + message
	}
	class, mapped := "BadRequestError", status
	switch status {
	case 401:
		class = "AuthenticationError"
	case 402:
		class = "PaymentRequiredError"
	case 403:
		class = "PermissionDeniedError"
	case 404:
		class = "NotFoundError"
	case 408:
		class = "Timeout"
	case 429:
		class = "RateLimitError"
	case 500:
		class, mapped = "ServiceUnavailableError", 503
	case 502:
		class = "BadGatewayError"
	case 503:
		class = "ServiceUnavailableError"
	case 504:
		class = "Timeout"
	}
	return mapped, class, "litellm." + class + ": BedrockException - " + message
}

func badRequest(status int, message string) (int, string, string) {
	return status, "BadRequestError", "litellm.BadRequestError: BedrockException - " + message
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
