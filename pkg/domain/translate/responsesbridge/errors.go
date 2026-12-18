package responsesbridge

import (
	"encoding/json"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
)

// rbInvalidRequest is a request the bridge cannot serve: a 400 naming the offending field in param
// ("" for none).
func rbInvalidRequest(message, param string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Class: "BadRequestError", Detail: message, Param: param}
}

// rbDescribe is a request value as a message quotes it: its JSON text.
func rbDescribe(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "an unprintable value"
	}
	return string(b)
}

// rbExcluded rejects a feature this port leaves out (see the package documentation).
func rbExcluded(feature, param string) error {
	return rbInvalidRequest(feature+" is not supported when a Responses API request is served through the Chat Completions bridge.", param)
}
