package threads

import (
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// The error bodies LiteLLM raises are Anthropic error bodies written as JSON text, the detail of the
// exception: the Messages API answers them as they are, the OpenAI-format routes as the message.

// notFoundCode and unsupportedCode are the error_code of the details, which Anthropic's SDKs branch on.
const (
	notFoundCode    = "thread_not_found"
	unsupportedCode = "thread_unsupported_request"
)

func errorBody(errorType, message, code string) string {
	body := `{"type": "error", "error": {"type": ` + pytext.Dumps(errorType) + `, "message": ` + pytext.Dumps(message)
	if code != "" {
		body += `, "details": {"error_code": ` + pytext.Dumps(code) + `}`
	}
	return body + "}}"
}

// notOwned refuses a thread the caller may not continue: another's, or one nobody is known to own (404).
func notOwned() error {
	return &hook.HTTPError{StatusCode: http.StatusNotFound, Class: "HTTPException", Refused: hook.RefusedByHook, Detail: errorBody("not_found_error",
		"message thread not found for this key. Send the full conversation to start a new thread", notFoundCode)}
}

// notComparable refuses a comparison with a message another caller owns (403).
func notComparable() error {
	return &hook.HTTPError{StatusCode: http.StatusForbidden, Class: "HTTPException", Refused: hook.RefusedByHook, Detail: errorBody("permission_error",
		"diagnostics.previous_message_id names a message another key created. Send previous_message_id null to start a new comparison", "")}
}

// Refuse refuses thread, the thread of a Messages request, on a provider that keeps none (provider as
// LiteLLM names it), nil without one. A thread to continue cannot be served there (404); a new one is
// served without the thread only with drop, so Refuse is nil then. LiteLLM's Messages handler refuses
// either before it prepares the provider's parameters, a new thread before its log names the provider.
func Refuse(provider string, thread any, drop bool) error {
	switch {
	case thread == nil:
		return nil
	case Continues(thread):
		return &hook.HTTPError{StatusCode: http.StatusNotFound, Class: "NotFoundError", Refused: hook.RefusedBeforeParams,
			Detail: errorBody("not_found_error", "message threads are not supported for provider "+provider+
				", so this thread cannot be continued. Send the full conversation to start over", notFoundCode)}
	case drop:
		return nil
	}
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError", Refused: hook.RefusedBeforeProvider,
		Detail: errorBody("invalid_request_error", "message threads are not supported for provider "+provider+
			". Send the request without thread, or set drop_params to serve it without a server-side thread", unsupportedCode)}
}
