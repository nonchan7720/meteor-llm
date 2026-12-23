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

// APIError is a call LiteLLM's client for the provider fails on before it sends it: LiteLLM answers it 500,
// as an error of the provider's API.
func APIError(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusInternalServerError, Class: "APIError", Detail: message}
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
