package proxy

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// misconfigured is the failure of a call to d for an extra_headers or base_model of another type than it must
// be, before it is sent, or nil. LiteLLM serves a deployment with one and its calls fail where they first use
// it, each API at another place and so with another error. No error shows the value: LiteLLM's shows a header's
// in some, and it may be a key. prepared is whether LiteLLM has prepared the request when it fails.
func misconfigured(d llm.Deployment, ct hook.CallType, stream bool) (prepared bool, err error) {
	h := d.BadExtraHeaders
	if h == nil && d.BadBaseModel == "" {
		return false, nil
	}
	serviceError := func(status int, class, message string) *hook.ServiceError {
		return &hook.ServiceError{Service: string(d.Provider), StatusCode: status, Class: class, Message: message}
	}
	fail := func(status int, class, message string) error {
		return serviceError(status, class, "litellm."+class+": "+message)
	}
	// refused is err as of a call LiteLLM refuses before it names the provider
	refused := func(err *hook.ServiceError) error {
		err.Refused = hook.RefusedBeforeProvider
		return err
	}
	// refuse is the failure of a call LiteLLM refuses before it names the provider
	refuse := func(status int, class, message string) error {
		return refused(serviceError(status, class, "litellm."+class+": "+message))
	}
	// invalid is what LiteLLM's proxy makes of an attribute that is missing (AttributeError): a bad request,
	// logged as a server error
	invalid := func(typ, attribute string) *hook.ServiceError {
		err := serviceError(http.StatusBadRequest, "APIConnectionError",
			"Invalid request format: litellm.APIConnectionError: '"+typ+"' object has no attribute '"+attribute+"'")
		err.Code = strconv.Itoa(http.StatusInternalServerError)
		return err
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
			return false, refuse(http.StatusInternalServerError, "APIConnectionError", "APIConnectionError: OpenAIException - argument of type '"+typ+"' is not iterable")
		case azure:
			return false, refuse(http.StatusInternalServerError, "APIConnectionError", "AzureException APIConnectionError - argument of type '"+typ+"' is not iterable")
		case messages:
			return false, refuse(http.StatusInternalServerError, "APIConnectionError", "'"+typ+"' object has no attribute 'startswith'")
		case converse:
			return false, refused(invalid(typ, "startswith"))
		default:
			return false, refused(invalid(typ, "lower"))
		}
	}

	switch {
	case h == nil:
		return false, nil
	case h.Empty:
		number := h.Type == "int" || h.Type == "float" || h.Type == "bool"
		if openAI && chat && !number {
			// the SDK refuses it, with the request at hand
			return true, fail(http.StatusInternalServerError, "InternalServerError", "InternalServerError: OpenAIException - '"+h.Type+"' object is not a mapping")
		}
		if openAI && chat || native || number && (chat || messages && !openAI) {
			return false, refuse(http.StatusInternalServerError, "APIConnectionError", "'"+h.Type+"' object is not a mapping")
		}
		return false, nil
	case h.BadName:
		// what the log says it would have been sent to
		url := d.APIBase
		if openAI && messages || ct == hook.CallTypeResponses && d.Provider != llm.ProviderAnthropic {
			url = ""
		}
		failed := invalid(h.Type, "lower")
		switch {
		case native:
			return false, refuse(http.StatusInternalServerError, "APIConnectionError", "'"+h.Type+"' object has no attribute 'lower'")
		case messages || openAI && chat:
			failed = serviceError(http.StatusInternalServerError, "APIConnectionError", "litellm.APIConnectionError: '"+h.Type+"' object has no attribute 'lower'")
		}
		if azure && ct != hook.CallTypeResponses {
			failed.Class = "APIError"
			failed.Message = strings.Replace(failed.Message, "litellm.APIConnectionError: ", "litellm.APIError: AzureException APIError - ", 1)
		}
		return false, &llm.RequestError{URL: url, Err: failed}
	case h.Header == "":
		return false, refuse(http.StatusInternalServerError, "APIConnectionError", "'"+h.Type+"' object is not a mapping")
	}
	message := "Header value must be str or bytes, not <class '" + h.Type + "'>"
	switch {
	case native && strings.HasPrefix(h.Type, "datetime."):
		return false, refuse(http.StatusInternalServerError, "APIConnectionError", "unsupported type "+strings.TrimPrefix(h.Type, "datetime."))
	case native:
		return false, refuse(http.StatusBadRequest, "BadRequestError", "invalid extra_headers: header "+h.Header+" must be a string, got "+h.Type)
	case openAI:
		return true, fail(http.StatusInternalServerError, "InternalServerError", "InternalServerError: OpenAIException - "+message)
	case azure:
		return true, fail(http.StatusInternalServerError, "APIError", "AzureException APIError - "+message)
	case d.Provider == llm.ProviderBedrock && converse && !stream:
		return true, fail(http.StatusInternalServerError, "APIConnectionError", message)
	case d.Provider == llm.ProviderBedrock:
		return true, fail(http.StatusServiceUnavailable, "ServiceUnavailableError", "BedrockException - "+message)
	}
	return true, fail(http.StatusInternalServerError, "InternalServerError", "AnthropicException - "+message+". Handle with `litellm.InternalServerError`.")
}
