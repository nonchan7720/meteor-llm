package translate

import (
	"encoding/json"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// The errors a translation fails with. Each carries the status LiteLLM answers the same failure
// with and the class of the exception LiteLLM raises for it (which the logs report); the message is
// meteor-llm's own.

// DropParamsHint ends the message of a parameter the other API has no equivalent for.
const DropParamsHint = "Set `drop_params: true` (under `litellm_settings`, or on the model) to drop unsupported parameters instead."

// BadRequest is a request the translation cannot serve (400).
func BadRequest(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError", Detail: message}
}

// UnsupportedParams is a request parameter the other API has no equivalent for (400).
func UnsupportedParams(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "UnsupportedParamsError", Detail: message}
}

// Internal is a failure inside the translation of a call to a provider, a malformed provider
// response among them: LiteLLM answers it 500, as a connection error.
func Internal(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusInternalServerError, Class: "APIConnectionError", Detail: message}
}

// ServerError is a request LiteLLM's proxy fails on before any provider is involved (a field of an
// unexpected JSON type, for one): it answers 500.
func ServerError(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusInternalServerError, Detail: message}
}

// InvalidReasoningEffort refuses a reasoning_effort that is none of OpenAI's levels (400).
func InvalidReasoningEffort(effort any) error {
	shown, err := json.Marshal(effort)
	if err != nil {
		shown = []byte("a value that is not JSON")
	}
	return BadRequest("reasoning_effort must be one of minimal, low, medium, high, xhigh, max or none, got " + string(shown))
}

// RefuseThread refuses a message thread on a provider that keeps none. A thread to continue cannot
// be served (404, as LiteLLM answers it); a new one is served without the thread only with drop, so
// RefuseThread is nil then. LiteLLM's Messages handler refuses either before it prepares the
// provider's parameters, a new thread before its log names the provider.
func RefuseThread(provider string, continues, drop bool) error {
	if continues {
		return &hook.HTTPError{StatusCode: http.StatusNotFound, Class: "NotFoundError", Refused: hook.RefusedBeforeParams,
			Details: map[string]any{"error_code": "thread_not_found"},
			Detail:  provider + " does not support message threads, so this thread cannot be continued. Send the full conversation instead."}
	}
	if drop {
		return nil
	}
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError", Refused: hook.RefusedBeforeProvider,
		Details: map[string]any{"error_code": "thread_unsupported_request"},
		Detail:  provider + " does not support message threads. Send the request without thread. " + DropParamsHint}
}
