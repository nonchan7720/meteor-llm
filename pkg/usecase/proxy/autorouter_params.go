package proxy

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"

	"github.com/nonchan7720/meteor-llm/pkg/domain/complexityrouter"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/chatparams"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/effortlevels"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/openaichat"
)

// outputLimitFields are a request's output limits, by API (OUTPUT_TOKEN_CEILING_PARAMS).
var outputLimitFields = []string{"max_tokens", "max_completion_tokens", "max_output_tokens"}

// outputLimits are the output limits the client sent, under the names it gave them, as whole
// numbers (_stamp_client_output_ceiling, read by stamped_client_ceiling); a value that is no limit
// is left out.
func outputLimits(body map[string]any) map[string]any {
	limits := map[string]any{}
	for _, k := range outputLimitFields {
		if n, ok := complexityrouter.OutputCap(body[k]); ok {
			limits[k] = json.Number(strconv.FormatFloat(n, 'f', 0, 64))
		}
	}
	return limits
}

// reroute prepares the call for a model group its fallbacks reach, as LiteLLM's pre-routing hook
// does before the router picks a deployment (of an order tier too): the request gets the client's
// own output limits back (see restoreLimits), and what the last routing told of the call is
// forgotten. When the group is an auto router, that one routes the call in its turn, over the
// parameters the first one's tier left: reroute returns the group it chose. The classifier's cost
// the client is told stays the first routing's (LiteLLM reads it from the request the proxy keeps).
//
// The hook does not run when LiteLLM's router goes on from a stream that failed once it was opened
// (recover_stream), before or after its output: those fallbacks keep the tier's limit and are told
// as the first routing's, and an auto router among them has no deployment to serve them.
func (c *call) reroute(ctx context.Context, h http.Header, group string) (string, error) {
	if c.recovering {
		if c.s.autoRouters[group] != nil {
			// a fallback that refused the call
			c.stream.attempts++
			return "", badRequest(fmt.Sprintf(
				"model=%s is a complexity router: it routes no fallback of a stream that failed", group))
		}
		return "", nil
	}
	c.req.Body = maps.Clone(c.req.Body)
	c.restoreLimits()
	c.req.RoutingDecision = nil
	for _, k := range routerHeaders {
		h.Del(k)
	}
	d, err := c.routeTo(ctx, h, group)
	if d == nil || err != nil {
		return "", err
	}
	return d.Group, nil
}

// restoreLimits puts the client's own output limits back in place of a tier's: none when it sent
// none (_restore_client_output_ceiling). Everything else the tier pinned or removed stays as it is,
// for LiteLLM's attempts share one request: a fallback gets the tier's temperature and reasoning
// effort, not the client's.
func (c *call) restoreLimits() {
	if c.limits == nil {
		return
	}
	dropLimits(c.req.Body)
	maps.Copy(c.req.Body, c.limits)
}

func dropLimits(body map[string]any) {
	for _, k := range outputLimitFields {
		delete(body, k)
	}
}

// recovers reports whether LiteLLM's router goes on from the failure err of an attempt in a walk of
// its own (recover_stream), which the pre-routing hook does not see: a stream's that the provider
// opened.
func (c *call) recovers(err error) bool {
	return isStreamFailure(err)
}

// tierParams are the parameters a tier pins on the call it sends to a group, without the reasoning effort that no
// deployment of the group takes, unless the tier or the call allows it (_tier_params_the_target_accepts). Of the
// other parameters, and of other providers than OpenAI, nothing is left out.
func (c *call) tierParams(group string, params map[string]any) map[string]any {
	effort, ok := params["reasoning_effort"]
	allows := func(m any) bool {
		return slices.Contains(chatparams.Allowed(map[string]any{"allowed_openai_params": m}), "reasoning_effort")
	}
	if !ok || allows(params["allowed_openai_params"]) || allows(c.req.Body["allowed_openai_params"]) {
		return params
	}
	found := false
	for _, d := range c.s.deployments.All() {
		if d.ModelName != group {
			continue
		}
		found = true
		if d.Provider != llm.ProviderOpenAI || allows(d.AllowedOpenAIParams) || openaichat.TakesEffort(d.UpstreamModel,
			cmp.Or(d.ParamsBaseModel, d.BaseModel), effort, func(model string) ([]string, bool) {
				if level, ok := effortlevels.Level(effort); ok && effortlevels.Of(d).Declares(level) {
					return nil, false // the deployment's own levels have it
				}
				return c.s.capabilities.ListedEfforts(model)
			}) {
			return params
		}
	}
	if !found {
		return params
	}
	params = maps.Clone(params)
	delete(params, "reasoning_effort")
	return params
}

// pinTierParams lays the tier's parameters over the request (_pin_tier_params): the output limit
// under the API's name, whichever the tier gives it (max_output_tokens for the Responses API,
// max_tokens for the others), which replaces the client's limits, and a reasoning effort, which
// replaces the client's thinking and efforts.
func pinTierParams(ct hook.CallType, body, params map[string]any) {
	if len(params) == 0 {
		return
	}
	params = deepCopy(params)
	name := "max_tokens"
	if ct == hook.CallTypeResponses {
		name = "max_output_tokens"
	}
	for _, k := range append([]string{name}, outputLimitFields...) {
		if limit, ok := params[k]; ok {
			dropLimits(params)
			params[name] = limit
			dropLimits(body)
			break
		}
	}
	if _, ok := params["reasoning_effort"]; ok {
		delete(body, "thinking")
		for _, k := range []string{"output_config", "reasoning"} {
			if m, ok := body[k].(map[string]any); ok {
				m = maps.Clone(m)
				delete(m, "effort")
				body[k] = m
				if len(m) == 0 {
					delete(body, k)
				}
			}
		}
	}
	maps.Copy(body, params)
}
