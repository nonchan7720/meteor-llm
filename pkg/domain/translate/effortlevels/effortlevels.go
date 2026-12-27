// Package effortlevels rounds a call's reasoning effort to the levels its deployment declares (its model_info's
// reasoning_effort_levels), as LiteLLM does before it maps the call's parameters
// (litellm/litellm_core_utils/reasoning_effort_capability.py, in the release
// pkg/domain/cost/testdata/gen/litellm.env pins).
package effortlevels

import (
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// strengths are the reasoning effort levels from the weakest (REASONING_EFFORT_STRENGTH_ORDER); none is
// the off switch and no strength.
var strengths = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

// providerDefault is the level that asks for the provider's own (DEFAULT_REASONING_EFFORT): it is never
// sent to a deployment that declares its levels.
const providerDefault = "default"

// Levels are the reasoning effort levels a deployment declares. A nil *Levels is of a deployment that
// declares none, whose calls are sent the effort they ask for.
type Levels struct {
	declared []string
	// down rounds to the next weaker level, not to the next stronger one
	down bool
}

// Of are the levels the deployment d declares, nil when it declares none: only its own model_info counts,
// not the model cost map's.
func Of(d llm.Deployment) *Levels {
	declared, ok := cost.EffortLevels(d.Info["reasoning_effort_levels"])
	if !ok {
		return nil
	}
	return &Levels{declared: declared, down: roundsDown(d)}
}

// roundsDown is whether the deployment rounds a reasoning effort down (its model_info's
// reasoning_effort_rounding, else litellm_settings'); LiteLLM rounds up unless told otherwise.
func roundsDown(d llm.Deployment) bool {
	for _, v := range []any{d.Info["reasoning_effort_rounding"], d.EffortRounding} {
		s, _ := v.(string)
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "down":
			return true
		case "up":
			return false
		}
	}
	return false
}

// Declares is whether level is one of the levels.
func (l *Levels) Declares(level string) bool { return l != nil && slices.Contains(l.declared, level) }

// Round is requested, a level or an object with one as its effort, with the level the deployment is sent
// (resolve_deployment_reasoning_effort): the nearest one it declares; one that is no strength as it is,
// or none when the call drops parameters. It is nil when nothing is left to send. sends is whether a level
// is sent to a deployment that declares any, which then takes a reasoning effort whatever its model does.
func (l *Levels) Round(requested any, drop bool) (value any, sends bool) {
	level, ok := Level(requested)
	if l == nil || !ok {
		return requested, false
	}
	sent := ""
	if level != providerDefault {
		sent = l.nearest(level)
	}
	if drop && !slices.Contains(l.declared, sent) {
		sent = ""
	}
	sends = sent != "" && len(l.declared) > 0
	if sent == level {
		return requested, sends
	}
	o, isObject := jsonvalue.Object(requested)
	if !isObject {
		if sent == "" {
			return nil, false
		}
		return sent, sends
	}
	o = maps.Clone(o)
	delete(o, "effort")
	if sent != "" {
		o["effort"] = sent
	}
	if len(o) == 0 {
		return nil, false
	}
	return o, sends
}

// Level is the level a reasoning effort asks for, itself or its effort (_requested_level).
func Level(requested any) (string, bool) {
	if o, ok := jsonvalue.Object(requested); ok {
		requested = o["effort"]
	}
	level, ok := requested.(string)
	return level, ok
}

// nearest is nearest_declared_reasoning_effort.
func (l *Levels) nearest(level string) string {
	var ranked []int
	for i, s := range strengths {
		if slices.Contains(l.declared, s) {
			ranked = append(ranked, i)
		}
	}
	strength := slices.Index(strengths, level)
	if strength < 0 || len(ranked) == 0 {
		return level
	}
	if l.down {
		for _, i := range slices.Backward(ranked) {
			if i <= strength {
				return strengths[i]
			}
		}
		return strengths[ranked[0]]
	}
	for _, i := range ranked {
		if i >= strength {
			return strengths[i]
		}
	}
	return strengths[ranked[len(ranked)-1]]
}

// Settle rounds what the Chat Completions parameters chat say of reasoning, for a call to model
// (resolve_chat_reasoning): its reasoning_effort, the effort of its output_config, and a thinking. The budget
// of a thinking is the effort of a call that asks for none, and a thinking is left out beside an effort,
// unless the model takes both. A reasoning_effort sent to a deployment for having declared its levels is
// allowed where its model does not take one (reasoning_effort_needs_allowing).
func (l *Levels) Settle(chat map[string]any, model translate.ChatModel, drop bool) error {
	if l == nil {
		return nil
	}
	effort, sends := l.Round(chat["reasoning_effort"], drop)
	explicit := keeps(chat["reasoning_effort"], effort)
	var output any
	config, ok := jsonvalue.Object(chat["output_config"])
	if ok {
		output, _ = l.Round(config, drop)
		put(chat, "output_config", output)
	}
	if thinking := chat["thinking"]; thinking != nil {
		adapted, adaptive, err := adapt(thinking, model, drop)
		if err != nil {
			return err
		}
		reads := adapted != nil || slices.Contains(model.Supported, "thinking")
		switch {
		case !explicit && !keeps(config, output):
			budget := adaptive
			if !reads {
				if budget, err = fromThinking(thinking, drop); err != nil {
					return err
				}
			}
			effort, sends = l.Round(orNil(budget), drop)
			switch {
			case budget == "":
			case effort == "none", adapted == nil:
				thinking = nil
			case effort == nil:
				thinking = adapted
			}
		case !reads:
			thinking = nil
			if !explicit {
				level, _ := Level(output)
				effort, sends = l.Round(orNil(level), drop)
			}
		case adapted != nil && asksDefault(chat["reasoning_effort"], config, explicit):
			thinking = adapted
		}
		put(chat, "thinking", thinking)
	}
	put(chat, "reasoning_effort", effort)
	if sends && !slices.Contains(model.Supported, "reasoning_effort") {
		chatparams.Allow(chat, "reasoning_effort")
	}
	return nil
}

// adapt is thinking in the adaptive form model takes it in, with the effort of its budget; nil for a model
// that takes it as it is, or not at all (with_adaptive_thinking_as_effort).
func adapt(thinking any, model translate.ChatModel, drop bool) (adapted any, effort string, err error) {
	if model.AdaptThinking == nil {
		return nil, "", nil
	}
	params := map[string]any{"thinking": thinking}
	if err := model.AdaptThinking(params, drop); err != nil {
		return nil, "", err
	}
	config, ok := jsonvalue.Object(params["output_config"])
	if !ok {
		return nil, "", nil
	}
	effort, _ = config["effort"].(string)
	return params["thinking"], effort, nil
}

// asksDefault is whether the effort that counts, the explicit reasoning_effort or else the output_config's,
// is the provider's own default.
func asksDefault(effort, config any, explicit bool) bool {
	if !explicit {
		effort = config
	}
	level, _ := Level(effort)
	return level == providerDefault
}

// settles are the parameters Settle reads and sets.
var settles = []string{"reasoning_effort", "thinking", "output_config"}

// Reasoning are the parameters of chat that Settle settles.
func Reasoning(chat map[string]any) map[string]any {
	settled := map[string]any{}
	for _, k := range settles {
		if v, ok := chat[k]; ok {
			settled[k] = v
		}
	}
	return settled
}

// Log puts settled, the Reasoning of a call, in the place of those parameters of params.
func Log(params, settled map[string]any) {
	for _, k := range settles {
		delete(params, k)
	}
	maps.Copy(params, settled)
}

// keeps is whether the effort requested still counts once it is resolved (keeps_effort): one the call
// drops does not, so a thinking decides it; the provider's default does, though no level is sent for it.
func keeps(requested, resolved any) bool {
	level, ok := Level(requested)
	_, left := Level(resolved)
	return ok && (level == providerDefault || left)
}

// fromThinking is the effort of an enabled thinking's budget, "" for a thinking that has none
// (reasoning_effort_from_thinking_silently).
func fromThinking(thinking any, drop bool) (string, error) {
	t, _ := jsonvalue.Object(thinking)
	if t["type"] != "enabled" {
		return "", nil
	}
	budget, ok := t["budget_tokens"]
	if !ok {
		budget = 0
	}
	n, isNumber := jsonvalue.Float(budget)
	if _, isBool := budget.(bool); isBool || !isNumber {
		if drop {
			return "", nil
		}
		return "", translate.UnsupportedParams("thinking.budget_tokens must be a number, got " + jsonvalue.JSONType(budget) +
			". " + translate.DropParamsHint)
	}
	switch {
	case n >= 4096:
		return "high", nil
	case n >= 2048:
		return "medium", nil
	case n >= 1024:
		return "low", nil
	}
	return "minimal", nil
}

func orNil(level string) any {
	if level == "" {
		return nil
	}
	return level
}

func put(m map[string]any, k string, v any) {
	if v == nil {
		delete(m, k)
		return
	}
	m[k] = v
}
