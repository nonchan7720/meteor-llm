package translate_test

import (
	"errors"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
)

// Each error answers with LiteLLM's status and names LiteLLM's class, with the message as given.
func TestErrorsCarryStatusAndClass(t *testing.T) {
	for _, tc := range []struct {
		err    error
		status int
		class  string
	}{
		{translate.BadRequest("m"), 400, "BadRequestError"},
		{translate.UnsupportedParams("m"), 400, "UnsupportedParamsError"},
		{translate.Internal("m"), 500, "APIConnectionError"},
		{translate.ServerError("m"), 500, ""},
	} {
		he, ok := errors.AsType[*hook.HTTPError](tc.err)
		if !ok || he.StatusCode != tc.status || he.Class != tc.class || he.Detail != "m" {
			t.Errorf("%#v, want %d %q", tc.err, tc.status, tc.class)
		}
	}
}
