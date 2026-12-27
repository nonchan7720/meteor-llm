// Package responsesparams maps the parameters of a Responses API request for the model an OpenAI or
// Azure deployment serves, as litellm.responses() does before it sends and logs them: the deployment's
// own reasoning effort levels (resolve_deployment_reasoning_effort), the parameters Azure does not serve
// (_check_valid_arg), then OpenAIResponsesAPIConfig.map_openai_params_for_deployment
// (llms/openai/responses/transformation.py) and its Azure variants, in the release
// pkg/domain/cost/testdata/gen/litellm.env pins. What a model takes comes from the model cost map
// (cost.Capabilities).
package responsesparams

import (
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/effortlevels"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// Options are how Map treats a request.
type Options struct {
	// Capabilities say what the models take.
	Capabilities *cost.Capabilities
	// DropParams leaves out what the model does not take, instead of refusing the request.
	DropParams bool
	// Allowed are the names in the call's allowed_openai_params: never refused as unsupported, and sent
	// as they are when the mapping leaves them out.
	Allowed []string
	// StreamOptions are the call's own, whether the Responses API has them or not: sent when allowed.
	StreamOptions any
}

// minOutputTokens is the least max_output_tokens OpenAI takes (OPENAI_RESPONSES_API_MIN_MAX_OUTPUT_TOKENS).
const minOutputTokens = 16

// dropHint ends the messages of what the models do not take.
const dropHint = "To drop unsupported params set `litellm.drop_params = True`"

// Map is the request body with the parameters the deployment d is sent; body holds no null field
// (nativeparams.Responses), and is not changed.
func Map(body map[string]any, d llm.Deployment, o Options) (map[string]any, error) {
	r := &request{params: maps.Clone(body), azure: d.Provider == llm.ProviderAzure, caps: o.Capabilities, drop: o.DropParams, allowed: o.Allowed}
	r.model = strings.TrimPrefix(r.caps.Aliased(string(d.Provider), d.UpstreamModel), "responses/")
	r.levels = effortlevels.Of(d)
	r.roundEffort()
	asked := maps.Clone(r.params)
	if err := r.mapParams(); err != nil {
		return nil, err
	}
	// apply_openai_param_overrides
	if o.StreamOptions != nil {
		asked["stream_options"] = o.StreamOptions
	}
	for _, k := range r.allowed {
		if v, ok := asked[k]; ok && r.params[k] == nil {
			r.params[k] = v
		}
	}
	return r.params, nil
}

// mapParams maps the parameters as the provider's config does.
func (r *request) mapParams() error {
	if r.azure {
		reasons := r.azureReasons()
		if err := r.checkAzure(reasons); err != nil || reasons {
			// AzureOpenAIOSeriesResponsesAPIConfig maps nothing but the temperature
			return err
		}
	}
	return r.mapOpenAI()
}

type request struct {
	params map[string]any
	// model is the deployment's, with LiteLLM's Azure routes (gpt5_series/, ...), which pick its family
	model string
	azure bool
	// levels are the reasoning effort levels the deployment declares; nil when it declares none
	levels *effortlevels.Levels
	caps   *cost.Capabilities
	drop   bool
	// allowed are the parameters the call allows
	allowed []string
}

// azureReasons is whether LiteLLM takes an Azure deployment for an o-series model
// (ProviderConfigManager's AzureOpenAIOSeriesResponsesAPIConfig): it is routed as one, or its name is
// that of a model that reasons and is no GPT.
func (r *request) azureReasons() bool {
	lower := strings.ToLower(r.model)
	return strings.Contains(lower, "o_series") || !strings.Contains(lower, "gpt") && r.caps.ReasonsByName(r.model)
}

// checkAzure refuses the parameters Azure does not serve: context_management (compaction), and the
// temperature of an o-series model. When the call drops parameters, LiteLLM's check lets them pass and
// its o-series mapping takes the temperature out; nothing takes context_management out, so it is sent
// all the same, for Azure to answer.
func (r *request) checkAzure(reasons bool) error {
	// in the order of litellm.responses()'s arguments
	names := []string{"temperature", "context_management"}
	if !reasons {
		names = names[1:]
	}
	var unsupported []string
	for _, k := range names {
		if v, ok := r.params[k]; ok && !slices.Contains(r.allowed, k) {
			unsupported = append(unsupported, pytext.Repr(k)+": "+pytext.Repr(v))
		}
	}
	if len(unsupported) > 0 && !r.drop {
		return translate.UnsupportedParams("LlmProviders.AZURE does not support parameters: {" + strings.Join(unsupported, ", ") + "}, for model=" + r.model +
			". To drop these, set `litellm.drop_params=True` or for proxy:\n\n`litellm_settings:\n drop_params: true`\n")
	}
	if r.drop && reasons {
		delete(r.params, "temperature")
	}
	return nil
}

// mapOpenAI is map_openai_params_for_deployment.
func (r *request) mapOpenAI() error {
	if v, ok := r.params["temperature"]; ok && !r.azure && r.drop && !isOne(v) && r.isOSeries() {
		delete(r.params, "temperature")
	}
	if v, ok := r.params["max_output_tokens"]; ok && belowMinimum(v) {
		r.params["max_output_tokens"] = minOutputTokens
	}
	if !r.azure && r.effort() != nil && !r.caps.AcceptsReasoning(r.model) {
		if !r.drop {
			return translate.UnsupportedParams(r.model + " doesn't support `reasoning.effort` (its model cost map entry lacks `supports_reasoning`). " + dropHint)
		}
		delete(r.params, "reasoning")
	}
	if !r.isGPT5() {
		return nil
	}
	return r.mapGPT5()
}

// mapGPT5 holds a GPT-5 model's request to what the model takes: a reasoning effort its row does not
// turn off, and no temperature or top_p unless it does not reason.
func (r *request) mapGPT5() error {
	name := r.lookupName()
	if level, ok := r.effort().(string); ok && !r.levels.Declares(level) && r.caps.DisablesEffort(name, level) {
		if !r.drop {
			return translate.UnsupportedParams("reasoning.effort=" + level + " is not supported for " + r.model + ". " + dropHint)
		}
		r.setEffort("")
	}
	effort := r.effort()
	idle := r.caps.SupportsEffort(name, "none") && (effort == "none" || effort == nil && r.caps.DefaultsToNone(name))
	if idle {
		return nil
	}
	if v, ok := r.params["temperature"]; ok && !isOne(v) {
		if !r.drop {
			return translate.UnsupportedParams(r.model + " doesn't support temperature=" + pytext.Str(v) + " while reasoning is active. Only temperature=1 is supported " +
				"unless reasoning.effort resolves to 'none', either set explicitly on the request or declared as the model's default_reasoning_effort. " + dropHint)
		}
		delete(r.params, "temperature")
	}
	if _, ok := r.params["top_p"]; ok {
		if !r.drop {
			return translate.UnsupportedParams(r.model + " only supports top_p when reasoning.effort resolves to 'none', " +
				"either set explicitly on the request or declared as the model's default_reasoning_effort. " + dropHint)
		}
		delete(r.params, "top_p")
	}
	return nil
}

// lastSegment is the model without the namespaces before it.
func (r *request) lastSegment() string { return r.model[strings.LastIndex(r.model, "/")+1:] }

// isOSeries is whether the model is one of OpenAI's o-series (is_model_o_series_model).
func (r *request) isOSeries() bool {
	m := r.lastSegment()
	return len(m) > 1 && m[0] == 'o' && m[1] >= '0' && m[1] <= '9' && r.caps.OpenAICatalog(m)
}

// isGPT5 is whether the model is of OpenAI's GPT-5 family or a later one (_is_gpt_5_model), or its
// chat-latest: a model of another namespace is not, but on Azure, where the name is the deployment's.
func (r *request) isGPT5() bool {
	series := (strings.Contains(r.model, "gpt-5") || strings.Contains(r.model, "gpt-6")) && !strings.Contains(r.lastSegment(), "gpt-5-chat")
	if r.azure {
		return series || cost.IsChatLatest(r.model) || strings.Contains(r.model, "gpt5_series")
	}
	namespace, _, ok := strings.Cut(r.model, "/")
	return series && (!ok || namespace == "openai") ||
		cost.IsChatLatest(r.model) && r.caps.OpenAICatalog(strings.TrimPrefix(r.model, "openai/"))
}

// lookupName is the name the cost map has the model under (_model_map_lookup_name).
func (r *request) lookupName() string {
	if !r.azure {
		return r.model
	}
	if name, ok := strings.CutPrefix(r.model, "gpt5_series/"); ok {
		return "azure/" + name
	}
	if strings.HasPrefix(r.model, "azure/") {
		return r.model
	}
	if name, ok := strings.CutPrefix(r.model, "azure_ai/"); ok {
		if r.caps.Has(r.model) {
			return r.model
		}
		return "azure/" + name
	}
	return "azure/" + r.model
}

// effort is the request's reasoning.effort, nil for none.
func (r *request) effort() any {
	reasoning, _ := jsonvalue.Object(r.params["reasoning"])
	return reasoning["effort"]
}

// setEffort replaces the request's reasoning effort, "" to leave it out: a reasoning that asks for
// nothing else goes with it.
func (r *request) setEffort(level string) {
	reasoning, ok := jsonvalue.Object(r.params["reasoning"])
	if !ok {
		// LiteLLM takes a bare level for a reasoning too
		if level == "" {
			delete(r.params, "reasoning")
		} else {
			r.params["reasoning"] = level
		}
		return
	}
	reasoning = maps.Clone(reasoning)
	delete(reasoning, "effort")
	if level != "" {
		reasoning["effort"] = level
	}
	if len(reasoning) == 0 {
		delete(r.params, "reasoning")
		return
	}
	r.params["reasoning"] = reasoning
}

// roundEffort replaces a reasoning effort the deployment does not declare by the one it is sent
// (resolve_deployment_reasoning_effort); LiteLLM takes a bare level for a reasoning too.
func (r *request) roundEffort() {
	if rounded, _ := r.levels.Round(r.params["reasoning"], r.drop); rounded != nil {
		r.params["reasoning"] = rounded
	} else {
		delete(r.params, "reasoning")
	}
}

// isOne is Python's v == 1.
func isOne(v any) bool {
	f, ok := jsonvalue.Float(v)
	return ok && f == 1 || v == true
}

// belowMinimum is whether v is a count of output tokens below the least OpenAI takes. Python's True is
// the integer 1.
func belowMinimum(v any) bool {
	if !jsonvalue.IsInt(v) {
		return v == true
	}
	n, ok := jsonvalue.Integer(v)
	return ok && 0 < n && n < minOutputTokens
}
