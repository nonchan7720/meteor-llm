package responsesbridge

import (
	"encoding/json"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// invalidRequest is a request the bridge cannot serve: a 400 naming the offending field in param
// ("" for none).
func invalidRequest(message, param string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError", Detail: message, Param: param}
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
func excluded(feature, param string) error {
	return invalidRequest(feature+" is not supported when a Responses API request is served through the Chat Completions bridge.", param)
}
