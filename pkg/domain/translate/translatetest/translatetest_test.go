package translatetest_test

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/translatetest"
)

func TestPythonisms(t *testing.T) {
	t.Parallel()
	for _, msg := range []string{
		"litellm.BadRequestError: x",
		"'dict' object has no attribute 'get'",
		"'NoneType' object is not iterable",
		"Expecting value: line 1 column 1 (char 0)",
		"thinking.budget_tokens must be a number, got None",
		"set `litellm.drop_params = True`",
		"BedrockException - bad",
		"Enable 'litellm.modify_params=True'",
	} {
		if len(translatetest.Pythonisms(msg)) == 0 {
			t.Errorf("%q: no Python wording found", msg)
		}
	}
	for _, msg := range []string{
		"thinking.budget_tokens must be a number, got string",
		"messages[0].content: expected an array, got null",
		"None of the tools is supported.",
	} {
		if p := translatetest.Pythonisms(msg); len(p) > 0 {
			t.Errorf("%q: found %q", msg, p)
		}
	}
}
