package converse

import "strings"

// contextWindowMarkers are the texts LiteLLM reads a Bedrock error as an exceeded context window by.
var contextWindowMarkers = []string{
	"too many tokens", "expected maxLength:", "Input is too long", "prompt is too long",
	"prompt: length: 1..", "Too many input tokens",
}

// MapError maps an error response of Bedrock (its status and message) to the status and the class
// of the exception LiteLLM's exception mapping (exception_type with custom_llm_provider "bedrock")
// raises for it, and the message meteor-llm answers with: Bedrock's own, after what kind of failure
// it is. The rewrite of an invalid model identifier into a 404 and the credential errors raised
// before a request is sent are not covered.
func MapError(status int, message string) (int, string, string) {
	switch {
	case containsAny(message, contextWindowMarkers...):
		return status, "ContextWindowExceededError", "Bedrock: the request exceeds the model's context window: " + message
	case containsAny(message, "Conversation blocks and tool result blocks cannot be provided in the same turn.",
		"Malformed input request", "A conversation must start with a user message."):
		return status, "BadRequestError", "Bedrock: " + message
	case containsAny(message, "Unable to locate credentials", "The security token included in the request is invalid"):
		return status, "AuthenticationError", "Bedrock: authentication failed: " + message
	case strings.Contains(message, "AccessDeniedException"):
		return status, "PermissionDeniedError", "Bedrock: access denied: " + message
	case containsAny(message, "throttlingException", "ThrottlingException"):
		return 429, "RateLimitError", "Bedrock: rate limited: " + message
	case containsAny(message, "Connect timeout on endpoint URL", "timed out"):
		return 408, "Timeout", "Bedrock: timed out: " + message
	case strings.Contains(message, "Could not process image") && status == 500:
		return 500, "InternalServerError", "Bedrock: " + message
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
	return mapped, class, "Bedrock: " + message
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
