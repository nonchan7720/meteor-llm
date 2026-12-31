package proxy

import (
	"cmp"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/shared/keylock"
)

// callLookups are what LiteLLM's router keeps of the model info lookups it makes for calls (see
// cost.Catalog.Ask), so that each is made as often as LiteLLM makes it. LiteLLM sends a lookup
// synchronously on its event loop, where every call waits for it; here only the calls that would make
// the same lookup do, so that a server that does not answer holds up those of its models alone, and
// they wait no longer than their client does.
type callLookups struct {
	// judging and asking are held through the judgement of a group and the lookup of a deployment
	judging, asking keylock.Map
	// mu guards the maps, and is never held through a lookup
	mu sync.Mutex
	// judged are the model groups the waiver has judged (the router's _zero_cost_cache, which keeps
	// every verdict a group's info gave): their group's info is not merged again
	judged map[string]bool
	// deployments are the deployments whose model info the router has looked up, by deployment
	// and the model looked up (_core_cached_deployment_model_info(id, model_name), an lru_cache
	// without bound, which keeps what did not raise)
	deployments map[string]bool
}

// has is whether m, one of the maps, has key.
func (l *callLookups) has(m map[string]bool, key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return m[key]
}

func (l *callLookups) keep(m map[string]bool, key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	m[key] = true
}

// asksServers is whether the proxy asks the model info servers at all (WithModelInfoServers).
func (s *Proxy) asksServers() bool { return s.modelInfoServers != nil }

// judgeZeroCost is the lookups of is_model_cost_zero(model), which the proxy's auth runs on a
// client's call's model before the call is sent (request_skips_budget_checks), and the router on
// the model group of each fallback it sends a call to (allow_fallback): the router merges the
// group's info (see groupInfoLookups). A model that names no group is judged with no lookup, and
// nothing is kept of it: a client may name any. The verdict only waives budgets of a model whose zero
// prices are configured, never what a server answers, and this proxy has no waiver: the lookups are
// all there is of it.
func (s *Proxy) judgeZeroCost(ctx context.Context, model string) {
	if !s.asksServers() {
		return
	}
	if _, ok := s.deployments.Find(model); !ok || s.calls.has(s.calls.judged, model) {
		return
	}
	unlock, err := s.calls.judging.Lock(ctx, model)
	if err != nil {
		return
	}
	defer unlock()
	if s.calls.has(s.calls.judged, model) {
		return
	}
	if s.groupInfoLookups(ctx, model) != nil {
		// not all were made: the next call judges the group
		return
	}
	s.calls.keep(s.calls.judged, model)
}

// groupInfoLookups are the lookups of the router's info of a model group (_set_model_group_info),
// which it reads when a call it served ends (finish_async: the remaining usage of the group that
// served it, for the response's rate limit headers), as it does when it judges the group. A
// client's call reads the group its auth or a fallback judged, whose lookups are kept; an auto
// router's classifier call and a LocalJev deployment's chat calls are judged by nothing, and read
// their own. The info is merged from each of the group's deployments', which the router looks up once
// (_core_cached_deployment_model_info) as get_model_info(model_info.base_model, else
// litellm_params.model). The error is ctx's, when it ended while another call made one of them.
func (s *Proxy) groupInfoLookups(ctx context.Context, group string) error {
	if !s.asksServers() {
		return nil
	}
	for _, d := range s.deployments.All() {
		if d.ModelName != group {
			continue
		}
		name := infoBaseModel(d)
		if name == "" {
			name = litellmModel(d)
		}
		if err := s.askDeployment(ctx, d.ID, name); err != nil {
			return err
		}
	}
	return nil
}

// askDeployment is the router's lookup of model for the deployment id (none: ""), once while it does
// not raise. The error is ctx's, when it ended while another call made the lookup.
func (s *Proxy) askDeployment(ctx context.Context, id, model string) error {
	key := id + "\x00" + model
	if s.calls.has(s.calls.deployments, key) {
		return nil
	}
	unlock, err := s.calls.asking.Lock(ctx, key)
	if err != nil {
		return err
	}
	defer unlock()
	if s.calls.has(s.calls.deployments, key) {
		return nil
	}
	answered, err := s.catalog().Ask(ctx, model)
	if answered {
		s.calls.keep(s.calls.deployments, key)
	}
	return err
}

// savingsLookups are the lookups of an auto router's savings baseline (resolve_baseline), which
// its first routing decision derives (see complexityrouter.Env.Baseline): each deployment of the
// groups, in the config's order, is priced on a reference request by its model info
// (deployment_model_info(id, model, cached=True)) under its model qualified by its provider
// (canonical_model: model_info.base_model, else litellm_params.base_model, else
// litellm_params.model), and a group that names no deployment under its own name. The baseline is
// the dearest; a model whose prices a server answers prices nothing and is none.
func (s *Proxy) savingsLookups(groups []string) {
	// they are made once, for every call to come: whichever client waits for them
	ctx := context.Background()
	if !s.asksServers() {
		return
	}
	for _, group := range groups {
		found := false
		for _, d := range s.deployments.All() {
			if d.ModelName != group {
				continue
			}
			found = true
			model := cmp.Or(infoBaseModel(d), d.ParamsBaseModel, litellmModel(d))
			if model = canonicalModel(model, d.ParamsProvider); cost.RuntimeLookup(model) {
				_ = s.askDeployment(ctx, d.ID, model)
			}
		}
		if model := canonicalModel(group, ""); !found && cost.RuntimeLookup(model) {
			_ = s.askDeployment(ctx, "", model)
		}
	}
}

// canonicalModel is canonical_model(model, provider) for the models whose info a server answers:
// get_llm_provider's provider/model, the provider the deployment names (custom_llm_provider) in
// place of the model's prefix when it names one.
func canonicalModel(model, provider string) string {
	if provider == "" {
		return model
	}
	return provider + "/" + strings.TrimPrefix(model, provider+"/")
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
// base model is pricingBase's. A deployment priced with its own prices (custom_pricing) is priced
// with no base model, as a LocalJev call is (the cost of its chat calls). What the server answers
// is never priced: its row prices nothing, so the pricing provider stays the deployment's.
func (c *call) askCostBase(ctx context.Context, d llm.Deployment, cached bool) {
	if !c.s.asksServers() || c.refused || len(d.Prices) > 0 || d.Provider == llm.ProviderLocalJev {
		return
	}
	switch c.in.CallType {
	case hook.CallTypeCompletion, hook.CallTypeResponses, hook.CallTypeAnthropicMessages, hook.CallTypeSystemOne:
	default:
		return
	}
	if base := c.pricingBase(d, cached); cost.RuntimeLookup(base) {
		_, _ = c.s.catalog().Ask(ctx, base)
	}
}

// pricingBase is the base model a call's answer on d is priced under (get_base_model_from_metadata):
// the call's litellm_params.base_model, which the router passes on a chat completion and on an auto
// router's classifier call alone, else model_info.base_model; a cached answer, as LiteLLM prices it,
// has only the metadata's. What a hit is charged is this proxy's own: a share of what the provider's
// answer would have cost, so it is priced as an answer that is not cached. "" for none.
func (c *call) pricingBase(d llm.Deployment, cached bool) string {
	if !cached && (c.in.CallType == hook.CallTypeCompletion || c.classifies != nil) && d.ParamsBaseModel != "" {
		return d.ParamsBaseModel
	}
	return infoBaseModel(d)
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
