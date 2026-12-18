package converse

import (
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// cvDropParamsHint is LiteLLM's DROP_UNSUPPORTED_PARAMS_HINT.
const cvDropParamsHint = "To drop unsupported params, set `litellm.drop_params = True`, " +
	"or `drop_params: true` under `litellm_settings` in the proxy config."

// Errors carry the status and the message LiteLLM's proxy returns for the exception LiteLLM raises
// (str(e) of the mapped litellm exception).

// cvBadRequest is litellm.BadRequestError.
func cvBadRequest(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "litellm.BadRequestError: " + message}
}

// cvUnsupported is litellm.UnsupportedParamsError.
func cvUnsupported(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "litellm.UnsupportedParamsError: " + message}
}

// cvInternal is what litellm.completion's exception mapping makes of an exception that is not a
// litellm one (a ValueError, a KeyError, ...): an APIConnectionError with status 500. LiteLLM appends
// the Python traceback to that message; the port leaves it out.
func cvInternal(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusInternalServerError, Detail: "litellm.APIConnectionError: " + message}
}
