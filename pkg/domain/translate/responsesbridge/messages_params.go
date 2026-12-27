package responsesbridge

import (
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// speedModels are the models the cost map says take Anthropic's speed (supports_speed), by their exact
// id (_get_exact_model_capability).
var speedModels = []string{
	"claude-opus-4-6", "claude-opus-4-6-20260205", "claude-opus-4-8", "claude-opus-5", "claude-opus-5-5",
	"claude-fable-5-2", "claude-mythos-5-2",
}

// CheckMessagesParams takes the parameters model does not take out of body, a Messages API request to
// Anthropic itself, with drop, or refuses the first of them (get_requested_anthropic_messages_optional_param):
// speed, and the sampling parameters of a model that removed them. It returns the names of those it
// took out.
func CheckMessagesParams(model string, body map[string]any, drop bool) (dropped []string, err error) {
	unsupported := func(param, value, hint string) error {
		if !drop {
			return translate.UnsupportedParams(model + " does not support " + param + "=" + value + ". " +
				hint + translate.DropParamsHint)
		}
		delete(body, param)
		dropped = append(dropped, param)
		return nil
	}
	if v, ok := body["speed"]; ok && !slices.Contains(speedModels, model) {
		if err := unsupported("speed", pytext.Repr(v), ""); err != nil {
			return nil, err
		}
	}
	if supportsSamplingParams(model) {
		return dropped, nil
	}
	for _, param := range []string{"temperature", "top_p", "top_k"} {
		v, ok := body[param]
		if !ok {
			continue
		}
		hint := ""
		if param == "temperature" {
			if f, ok := jsonvalue.Float(v); ok && f == 1 || v == true {
				continue
			}
			hint = "Only temperature=1 is supported. "
		}
		if err := unsupported(param, pytext.Str(v), hint); err != nil {
			return nil, err
		}
	}
	return dropped, nil
}
