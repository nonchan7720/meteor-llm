package proxy

import (
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// misconfigured is the failure of a call to d for an extra_headers or base_model of another type than it must
// be, before it is sent, or nil. LiteLLM serves a deployment with one and its calls fail where they first use
// it, each API at another place and so with another error. No error shows the value: LiteLLM's shows a header's
// in some, and it may be a key.
func misconfigured(d llm.Deployment, ct hook.CallType, stream bool) error {
	if d.BadExtraHeaders == nil && d.BadBaseModel == "" {
		return nil
	}
	fail := func(status int, class, message string) error {
		return &hook.ServiceError{Service: string(d.Provider), StatusCode: status, Class: class, Message: "litellm." + class + ": " + message}
	}
	// what LiteLLM's proxy makes of an attribute that is missing (AttributeError)
	invalid := func(typ, attribute string) error {
		return &hook.ServiceError{Service: string(d.Provider), StatusCode: http.StatusBadRequest, Class: "APIConnectionError",
			Message: "Invalid request format: litellm.APIConnectionError: '" + typ + "' object has no attribute '" + attribute + "'"}
	}
	messages := ct == hook.CallTypeAnthropicMessages
	chat := ct == hook.CallTypeCompletion
	// the APIs with a request of their own; the others go through litellm.completion
	openAI := d.Provider == llm.ProviderOpenAI
	azure := d.Provider == llm.ProviderAzure
	converse := d.API(ct) == llm.ProviderBedrockConverse
	native := messages && d.API(ct) == llm.ProviderAnthropic

	if typ := d.BadBaseModel; typ != "" {
		switch {
		case openAI && !chat, azure && !chat && !messages, native:
			// it is not read
		case openAI:
			return fail(http.StatusInternalServerError, "APIConnectionError", "APIConnectionError: OpenAIException - argument of type '"+typ+"' is not iterable")
		case azure:
			return fail(http.StatusInternalServerError, "APIConnectionError", "AzureException APIConnectionError - argument of type '"+typ+"' is not iterable")
		case messages:
			return fail(http.StatusInternalServerError, "APIConnectionError", "'"+typ+"' object has no attribute 'startswith'")
		case converse:
			return invalid(typ, "startswith")
		default:
			return invalid(typ, "lower")
		}
	}

	h := d.BadExtraHeaders
	switch {
	case h == nil:
		return nil
	case h.Empty:
		number := h.Type == "int" || h.Type == "float" || h.Type == "bool"
		if openAI && chat || native || number && (chat || messages && !openAI) {
			return fail(http.StatusInternalServerError, "APIConnectionError", "'"+h.Type+"' object is not a mapping")
		}
		return nil
	case h.BadName:
		if messages || openAI && chat {
			return fail(http.StatusInternalServerError, "APIConnectionError", "'"+h.Type+"' object has no attribute 'lower'")
		}
		return invalid(h.Type, "lower")
	case h.Header == "":
		return fail(http.StatusInternalServerError, "APIConnectionError", "'"+h.Type+"' object is not a mapping")
	}
	message := "Header value must be str or bytes, not <class '" + h.Type + "'>"
	switch {
	case native && strings.HasPrefix(h.Type, "datetime."):
		return fail(http.StatusInternalServerError, "APIConnectionError", "unsupported type "+strings.TrimPrefix(h.Type, "datetime."))
	case native:
		return fail(http.StatusBadRequest, "BadRequestError", "invalid extra_headers: header "+h.Header+" must be a string, got "+h.Type)
	case openAI:
		return fail(http.StatusInternalServerError, "InternalServerError", "InternalServerError: OpenAIException - "+message)
	case azure:
		return fail(http.StatusInternalServerError, "APIError", "AzureException APIError - "+message)
	case d.Provider == llm.ProviderBedrock && converse && !stream:
		return fail(http.StatusInternalServerError, "APIConnectionError", message)
	case d.Provider == llm.ProviderBedrock:
		return fail(http.StatusServiceUnavailable, "ServiceUnavailableError", "BedrockException - "+message)
	}
	return fail(http.StatusInternalServerError, "InternalServerError", "AnthropicException - "+message+". Handle with `litellm.InternalServerError`.")
}
