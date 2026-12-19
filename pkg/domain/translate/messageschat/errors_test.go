package messageschat

import (
	"errors"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/translatetest"
)

// The failures the golden cases do not reach keep LiteLLM's status and say what is wrong in meteor-llm's words.
func TestErrorsOutsideTheGoldenCases(t *testing.T) {
	t.Parallel()
	longName := make([]any, maxToolNameLength+1)
	_, nameErr := truncateAnyToolName("tool_choice.name", longName)
	_, argsErr := parseToolCallArguments(`not json`, "get_weather")
	for _, tc := range []struct {
		err    error
		status int
		says   string
	}{
		{nameErr, 400, "tool_choice.name: expected a string, got array"},
		{argsErr, 500, `the arguments of the call of tool "get_weather" are not valid JSON`},
	} {
		he, ok := errors.AsType[*hook.HTTPError](tc.err)
		if !ok {
			t.Fatalf("want an HTTP error, got %v", tc.err)
		}
		msg, _ := he.MessageAndFields()
		if he.StatusCode != tc.status || !strings.Contains(msg, tc.says) {
			t.Errorf("%d %s, want %d saying %s", he.StatusCode, msg, tc.status, tc.says)
		}
		if p := translatetest.Pythonisms(msg); len(p) > 0 {
			t.Errorf("%s says %q", msg, p)
		}
	}
}
