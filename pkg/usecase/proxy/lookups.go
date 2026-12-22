package proxy

import (
	"encoding/json"
	"strconv"
	"strings"
	"sync"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// callLookups are what LiteLLM's router keeps of the model info lookups it makes for calls (see
// cost.Catalog.Ask), so that each is made as often as LiteLLM makes it.
type callLookups struct {
	// mu is held through a judgement of the zero-cost budget waiver, which runs to its end on
	// LiteLLM's event loop with nothing else running meanwhile
	mu sync.Mutex
	// judged are the models the waiver has judged (the router's _zero_cost_cache, which keeps
	// every verdict a group's info gave): their group's info is not merged again
	judged map[string]bool
	// deployments are the deployments whose model info the router has looked up
	// (_core_cached_deployment_model_info, an lru_cache without bound, which keeps what did not
	// raise)
	deployments map[string]bool
}

// asksServers is whether the proxy asks the model info servers at all (WithModelInfoServers).
func (s *Proxy) asksServers() bool { return s.modelInfoServers != nil }

// judgeZeroCost is the lookups of is_model_cost_zero(model), which the proxy's auth runs on a
// call's model before the call is sent (request_skips_budget_checks), and the router on the
// model group of each fallback it sends the call to: the router merges the group's info
// (_set_model_group_info) from each deployment's, which it looks up once
// (_core_get_deployment_model_info) as get_model_info(model_info.base_model, else
// litellm_params.model). A model that names no group is judged with no lookup. The verdict only
// waives budgets of a model whose zero prices are configured, never what a server answers, and
// this proxy has no waiver: the lookups are all there is of it.
func (s *Proxy) judgeZeroCost(model string) {
	if !s.asksServers() {
		return
	}
	s.calls.mu.Lock()
	defer s.calls.mu.Unlock()
	if s.calls.judged[model] {
		return
	}
	s.calls.judged[model] = true
	for _, d := range s.deployments.All() {
		if d.ModelName != model || s.calls.deployments[d.ID] {
			continue
		}
		name := infoBaseModel(d)
		if name == "" {
			name = litellmModel(d)
		}
		if s.catalog().Ask(name) {
			s.calls.deployments[d.ID] = true
		}
	}
}

// infoBaseModel is the deployment's model_info.base_model ("" for none).
func infoBaseModel(d llm.Deployment) string {
	base, _ := d.ConfiguredModelInfo["base_model"].(string)
	return base
}

// litellmModel is the deployment's litellm_params.model, as the router registers it.
func litellmModel(d llm.Deployment) string {
	return string(d.Provider) + "/" + d.UpstreamModel
}

// askCostBase is completion_cost's lookup of the base model d's answer is priced under, once the
// answer is in hand (a stream's first chunk; a cached answer as it is served):
// _base_model_pricing_provider asks get_model_info(base_model) for the model's own row when the
// deployment's provider has no rates for it, which it has none of for a model of a provider whose
// server is asked (the cost map rows of ollama and lemonade models are their own providers'). The
// base model is the call's litellm_params.base_model, which the router passes on a chat
// completion alone, else model_info.base_model (get_base_model_from_metadata); a cached answer
// has only the metadata's. A deployment priced with its own prices (custom_pricing) is priced
// with no base model. What the server answers is never priced: its row prices nothing, so the
// pricing provider stays the deployment's.
func (c *call) askCostBase(d llm.Deployment, cached bool) {
	if !c.s.asksServers() || c.refused || len(d.Prices) > 0 {
		return
	}
	switch c.in.CallType {
	case hook.CallTypeCompletion, hook.CallTypeResponses, hook.CallTypeAnthropicMessages:
	default:
		return
	}
	base := infoBaseModel(d)
	if c.in.CallType == hook.CallTypeCompletion && !cached && d.ParamsBaseModel != "" {
		base = d.ParamsBaseModel
	}
	if cost.RuntimeLookup(base) {
		c.s.catalog().Ask(base)
	}
}

// inheritanceLookups are the lookups of the router's startup: deployment_model_cost_payload asks
// get_model_info for the base model a custom-priced deployment inherits rates from
// (cost_map_backend_model: model_info.base_model, else litellm_params.base_model, else
// litellm_params.model), before the registration changes the cost map's version: no later lookup
// finds what they asked. A deployment that names the provider to price it under asks under that
// provider, which is a server's only for ollama and lemonade, none of this proxy's providers. The
// rates the server answers are none, so nothing is inherited of them.
func (s *Proxy) inheritanceLookups() {
	for _, d := range s.deployments.All() {
		if d.PricingProvider != "" || !cost.InheritsRates(d.Prices, d.ConfiguredModelInfo) {
			continue
		}
		backend := infoBaseModel(d)
		if backend == "" {
			backend = d.ParamsBaseModel
		}
		if backend == "" {
			backend = litellmModel(d)
		}
		if cost.RuntimeLookup(backend) {
			s.catalog().AskUncached(backend)
		}
	}
}

// budgetModel is the model the proxy's auth judges for the zero-cost budget waiver: the first of
// the body's models (get_model_from_request's candidates, the body's model, else its
// target_model_names, each a name, a comma-separated list of them or a list), as
// is_model_cost_zero stops at the first that is not free, which a group whose prices a server
// answers never is. "" for none.
func budgetModel(body map[string]any) string {
	names := modelCandidates(body["model"])
	if !truthy(body["model"]) {
		names = append(names, modelCandidates(body["target_model_names"])...)
	}
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// modelCandidates is _append_model_candidates of a value: the names it holds, an item that is no
// string read as Python's str() of it. An item whose str() this proxy does not write (a float, an
// object, a list) is a name no group has.
func modelCandidates(v any) []string {
	if v == nil {
		return nil
	}
	items, ok := v.([]any)
	if !ok {
		items = []any{v}
	}
	var out []string
	for _, item := range items {
		switch item := item.(type) {
		case nil:
		case string:
			for name := range strings.SplitSeq(item, ",") {
				if name = strings.TrimFunc(name, pyIsSpace); name != "" {
					out = append(out, name)
				}
			}
		case bool:
			out = append(out, map[bool]string{true: "True", false: "False"}[item])
		case json.Number:
			if n, err := strconv.ParseInt(item.String(), 10, 64); err == nil {
				out = append(out, strconv.FormatInt(n, 10))
			} else {
				out = append(out, unnamed)
			}
		default:
			out = append(out, unnamed)
		}
	}
	return out
}

// unnamed stands for a model candidate no group is named (a group's name is a string with no
// NUL).
const unnamed = "\x00"

// pyIsSpace is str.isspace of one character: Unicode's white space and the ASCII separators
// U+001C to U+001F.
func pyIsSpace(r rune) bool {
	switch {
	case r >= 0x1c && r <= 0x1f:
		return true
	case r == '\t' || r == '\n' || r == '\v' || r == '\f' || r == '\r' || r == ' ' || r == 0x85 || r == 0xa0:
		return true
	case r == 0x1680 || (r >= 0x2000 && r <= 0x200a) || r == 0x2028 || r == 0x2029 || r == 0x202f || r == 0x205f || r == 0x3000:
		return true
	}
	return false
}

// truthy is Python's truth of a JSON value.
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	case json.Number:
		f, err := v.Float64()
		return err != nil || f != 0
	}
	return true
}
