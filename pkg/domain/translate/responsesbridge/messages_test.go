package responsesbridge

import (
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
)

// The bridge's refusals are worded for the client: they name the field and the value as JSON, and
// suggest drop_params only where it lifts the refusal.
func TestRbRefusalMessages(t *testing.T) {
	_, effortErr := rbMapReasoningEffort("bogus", "claude-3-7-sonnet-20250219")
	_, toolErr := rbParseToolArguments("not json", "lookup")
	_, tierErr := rbMapAnthropicParams("claude-sonnet-4-6", map[string]any{"service_tier": "flex"}, translate.RequestOptions{})
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"unknown effort", effortErr, `reasoning.effort "bogus" is none of minimal, low, medium, high, xhigh, max and none`},
		{"output_config effort", rbValidateOutputConfig("claude-opus-4-6", map[string]any{"output_config": map[string]any{"effort": "huge"}}),
			`reasoning.effort "huge" is none of high, medium, low, xhigh and max`},
		{"tool arguments", toolErr, `the arguments of the call to tool "lookup" are not valid JSON (invalid character 'o' in literal null (expecting 'u')): not json`},
		{"service tier", tierErr, `claude-sonnet-4-6 does not support service_tier "flex": Anthropic takes auto, standard_only, or OpenAI's default ` +
			"(sent as standard_only). " + translate.DropParamsHint},
		{"sampling", rbApplySamplingParam(map[string]any{}, "claude-fable-5", "temperature", 0.5),
			"claude-fable-5 does not support temperature 0.5. Only a temperature of 1 is supported. " + translate.DropParamsHint},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rbTestBadRequest(t, tc.err)
			if got := tc.err.Error(); got != "400: "+tc.want {
				t.Errorf("message\n got %s\nwant 400: %s", got, tc.want)
			}
		})
	}
}
