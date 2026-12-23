package responsesbridge

import (
	"encoding/json"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// invalidRequest is a request the bridge cannot serve: a 400 whose error names no param, as LiteLLM's
// BadRequestError carries none (the proxy's openai_error_param answers null).
func invalidRequest(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError", Detail: message}
}

// unsupportedOfProvider is an UnsupportedParamsError that names the provider it was raised for.
func unsupportedOfProvider(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "UnsupportedParamsError", NamesProvider: true, Detail: message}
}

// describe is a request value as a message quotes it: its JSON text.
func describe(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "an unprintable value"
	}
	return string(b)
}

// excluded rejects a feature this port leaves out (see the package documentation).
func excluded(feature string) error {
	return invalidRequest(notBridged(feature))
}

func notBridged(feature string) string {
	return feature + " is not supported when a Responses API request is served through the Chat Completions bridge."
}

// previousResponse rejects previous_response_id, whose response nothing stores. It is the one refusal
// whose error names a param: LiteLLM's UnresolvablePreviousResponseError carries it.
func previousResponse() error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError", Param: "previous_response_id",
		Detail: notBridged("previous_response_id")}
}
