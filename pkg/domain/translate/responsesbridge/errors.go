package responsesbridge

import (
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// rbDropParamsHint is LiteLLM's DROP_UNSUPPORTED_PARAMS_HINT.
const rbDropParamsHint = "To drop unsupported params, set `litellm.drop_params = True`, " +
	"or `drop_params: true` under `litellm_settings` in the proxy config."

// rbInvalidRequest is a request the bridge cannot serve: a 400 carrying an OpenAI-style error
// object. param names the offending field ("" for none).
func rbInvalidRequest(message, param string) error {
	var p any
	if param != "" {
		p = param
	}
	return &hook.HTTPError{
		StatusCode: http.StatusBadRequest,
		Detail: map[string]any{"error": map[string]any{
			"message": message,
			"type":    "invalid_request_error",
			"param":   p,
			"code":    nil,
		}},
	}
}

// rbExcluded rejects a feature this port leaves out (see the package documentation).
func rbExcluded(feature, param string) error {
	return rbInvalidRequest(feature+" is not supported when a Responses API request is served through the Chat Completions bridge.", param)
}
