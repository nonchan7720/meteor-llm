package proxy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/complexityrouter"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/decisions"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// autoRouter is the router of an auto_router/complexity_router model group: it routes each call to
// the model group of the call's tier, as LiteLLM's complexity router does.
type autoRouter struct {
	*complexityrouter.Router
	// classifier answers the classifier's System One calls, which name group: the proxy's router and
	// the deployment the config names, or on TypeSafe directly a router of the classifier's own
	// deployment. deployments are those the calls are picked from.
	classifier  *router.Router
	group       string
	deployments *llm.Deployments
	// direct: the classifier is TypeSafe, asked directly
	direct bool
}

// typeSafeInputLimits are the longest System One request TypeSafe takes (max_question_tokens),
// and with its long-context header (typesafe-danger-zone-long-context: true).
const (
	typeSafeInputLimit     = 32768
	typeSafeLongInputLimit = 262144
)

// classifierGroup names the model group of a router's own TypeSafe deployment, which no client can
// name.
func classifierGroup(name string) string { return "auto_router/" + name + "/classifier" }

// buildAutoRouters makes the router of each auto_router/complexity_router model group (its first
// deployment's).
func (s *Proxy) buildAutoRouters() {
	for _, d := range s.deployments.All() {
		if d.ComplexityRouter == nil || s.autoRouters[d.ModelName] != nil {
			continue
		}
		cfg, err := complexityrouter.ParseConfig(d.ComplexityRouter.Config, d.ComplexityRouter.DefaultModel)
		if err != nil {
			// the config refused it when it was loaded: the model group routes nowhere
			continue
		}
		if s.autoRouters == nil {
			s.autoRouters = map[string]*autoRouter{}
		}
		ar := &autoRouter{classifier: s.router, deployments: s.deployments}
		env := complexityrouter.Env{OutputCeiling: s.outputCeiling, TierOrder: d.ComplexityRouter.TierOrder}
		if s.asksServers() {
			env.Baseline = s.savingsLookups
		}
		if s.tokens != nil {
			env.CountTokens = s.tokens.Count
		}
		if j := cfg.Jev; j != nil {
			ar.group, env.Targets = j.DeploymentName, s.classifierTargets(j.DeploymentName)
			if j.DeploymentName == "" {
				ar.direct = true
				ar.group = classifierGroup(d.ModelName)
				own := llm.Deployment{ModelName: ar.group, ID: ar.group, Provider: llm.ProviderTypeSafe, UpstreamModel: j.Model,
					APIBase: j.APIBase, APIKey: j.APIKey, Timeout: j.Timeout}
				settings := router.DefaultSettings()
				settings.NumRetries, settings.MaxFallbacks, settings.DisableCooldowns = 0, 0, true
				// the settings are LiteLLM's defaults, which are valid
				ar.classifier, _ = router.New([]llm.Deployment{own}, settings)
				ar.deployments = llm.NewDeployments([]llm.Deployment{own})
				limit := typeSafeInputLimit
				env.Targets = []complexityrouter.Target{{Model: j.Model, MaxTokens: &limit}}
			}
			env.Classify = func(ctx context.Context, q complexityrouter.Question) (*complexityrouter.Answer, error) {
				return s.classify(ctx, ar, q)
			}
		}
		ar.Router = complexityrouter.New(d.ModelName, cfg, env)
		s.autoRouters[d.ModelName] = ar
	}
}

// classifierTargets are the deployments of group, the classifier's, with the longest request each
// takes (jev_input_targets): TypeSafe's limit (with its long-context header, the longer one) and
// model_info's max_input_tokens, the smaller of the two; unknown for a localjev deployment without
// max_input_tokens.
func (s *Proxy) classifierTargets(group string) []complexityrouter.Target {
	var out []complexityrouter.Target
	for _, d := range s.deployments.All() {
		if d.ModelName != group {
			continue
		}
		t := complexityrouter.Target{Model: d.UpstreamModel}
		var limit *int
		if d.Provider == llm.ProviderTypeSafe {
			n := typeSafeInputLimit
			for k, v := range d.ExtraHeaders {
				if strings.EqualFold(k, decisions.DangerZonePrefix+"long-context") && strings.EqualFold(strings.TrimSpace(v), "true") {
					n = typeSafeLongInputLimit
				}
			}
			limit = &n
		}
		if m := d.MaxInputTokens; m != nil && *m > 0 && (limit == nil || *m < *limit) {
			limit = m
		}
		t.MaxTokens = limit
		out = append(out, t)
	}
	return out
}

// outputCeiling is the longest output every deployment of group gives (_group_output_ceiling): the
// least of their max_output_tokens, false when one has none.
func (s *Proxy) outputCeiling(group string) (int, bool) {
	least, found := 0, false
	for _, d := range s.deployments.All() {
		if d.ModelName != group {
			continue
		}
		limit := s.outputLimit(d)
		if limit == nil {
			return 0, false
		}
		if !found || *limit < least {
			least, found = *limit, true
		}
	}
	return least, found
}

// outputLimit is the max_output_tokens of a deployment (_deployment_limit): model_info's integer,
// else that of the router's model info of the deployment (router_model_info): get_model_info of
// its litellm_params.model, or of an Azure deployment with a base model (model_info's, else
// litellm_params') that base model under azure/, with model_info's value in place of the row's
// (one that is no integer is no limit). A limit general_settings.cost_map gives that model comes
// before the catalog's, as a row registered in LiteLLM's cost map would. An unmapped model has none.
func (s *Proxy) outputLimit(d llm.Deployment) *int {
	if d.MaxOutputTokens != nil {
		return d.MaxOutputTokens
	}
	if v, ok := d.ConfiguredModelInfo["max_output_tokens"]; ok && v != nil {
		return nil
	}
	model := litellmModel(d)
	if base := cmp.Or(infoBaseModel(d), d.ParamsBaseModel); d.Provider == llm.ProviderAzure && base != "" {
		model = "azure/" + strings.TrimPrefix(base, "azure/")
	}
	if limit := s.costs.SetOutputLimit(string(d.Provider), model); limit != nil {
		return limit
	}
	info, ok := s.catalog().Lookup(model)
	if !ok {
		return nil
	}
	return cost.IntLimit(info.MaxOutputTokens)
}

// parentKey carries the call an auto router classifies, for its classifier's call.
type parentKey struct{}

// classify asks the classifier the question for the call in ctx: a System One call to the
// classifier's model group, made for the call as LiteLLM's router makes it (adecisions with no
// retries or fallbacks). It runs none of the proxy's checks, which the call passed; it is logged as
// a call of its own in the call's trace and model group, and charged to the call's key.
func (s *Proxy) classify(ctx context.Context, ar *autoRouter, q complexityrouter.Question) (*complexityrouter.Answer, error) {
	parent, _ := ctx.Value(parentKey{}).(*call)
	if parent == nil {
		return nil, errors.New("no call to classify")
	}
	body := q.Request(ar.group)
	body = append(body[:len(body)-1], `,"num_retries":0,"disable_fallbacks":true}`...)
	// the call is logged with the route of the call it is made for
	c := s.newCall(CallInput{
		CallType: hook.CallTypeSystemOne, Route: parent.in.Route, Body: body, Header: parent.in.Header,
		Host: parent.in.Host, Auth: parent.in.Auth, RequesterIP: parent.in.RequesterIP,
	})
	c.classifies, c.classifier, c.question = parent, ar, &q
	c.req.TraceID = parent.traceID()
	c.scopes = parent.scopes
	sink := &discardSink{header: http.Header{}}
	if err := c.run(ctx, sink); err != nil {
		c.log(ctx, err)
		return nil, classifierError(ctx, err, ar.direct)
	}
	if !ar.direct {
		// the classifier's router reads the info of the group that answered as the call ends
		_ = s.groupInfoLookups(ctx, c.deployment.ModelName)
	}
	ans := &complexityrouter.Answer{Body: sink.body, Provider: string(c.deployment.Provider)}
	if p, ok := c.cost(); ok {
		ans.Cost = &p.Cost
	}
	return ans, nil
}

// classifierError is the exception the classifier's call failed with, as LiteLLM names it: a
// timeout, the HTTP status error of a direct call to TypeSafe, or the router's error.
func classifierError(ctx context.Context, err error, direct bool) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return &complexityrouter.ClassifierError{Class: "TimeoutError", Timeout: true, Err: err}
	}
	if _, ok := errors.AsType[*hook.ServiceError](err); ok && direct {
		return &complexityrouter.ClassifierError{Class: "HTTPStatusError", Err: err}
	}
	class := router.FailureOf(err).Class
	if class == "" {
		class = "Exception"
	}
	return &complexityrouter.ClassifierError{Class: class, Err: err}
}

// router is the router the call goes through: an auto router's classifier call goes through the
// classifier's.
func (c *call) router() *router.Router {
	if c.classifier != nil {
		return c.classifier.classifier
	}
	return c.s.router
}

// deployments are the deployments the call is picked from.
func (c *call) deployments() *llm.Deployments {
	if c.classifier != nil {
		return c.classifier.deployments
	}
	return c.s.deployments
}

// traceID is the trace of the call (litellm_trace_id).
func (c *call) traceID() string {
	if c.req.TraceID != "" {
		return c.req.TraceID
	}
	return c.req.CallID
}

// classifierLog makes p the log of an auto router's classifier call as LiteLLM's router logs its
// adecisions call: in the model group of the call it is made for, with the question as its message,
// and none of the client's tags or headers.
func (c *call) classifierLog(p *callback.StandardLoggingPayload) {
	p.CallType = "adecisions"
	p.ModelGroup = c.classifies.req.Model
	if c.question != nil && p.Messages != nil {
		p.Messages = []any{map[string]any{"role": "user", "content": c.question.LogContent()}}
	}
	p.RequestTags = []string{}
	p.Metadata.RequesterCustomHeaders = nil
	if c.classifier.direct && p.Status == callback.StatusSuccess {
		c.passThroughLog(p)
	}
	if c.classifies.in.CallType != hook.CallTypeCompletion {
		// LiteLLM's classifier call carries the parent's metadata, which only a Chat Completions
		// request keeps under the key the row's requester_metadata is read from
		p.Metadata.RequesterMetadata = nil
	}
}

// passThroughLog shapes the row of an answered classifier call on TypeSafe as LiteLLM's: its
// classifier's client posts to TypeSafe under the pass-through logging, which logs no call type,
// api_base, call id, messages, guardrails or cost breakdown, and the model TypeSafe answered with.
func (c *call) passThroughLog(p *callback.StandardLoggingPayload) {
	p.CallType, p.APIBase, p.LiteLLMCallID = "", "", ""
	p.CostBreakdown, p.Messages = nil, nil
	p.HiddenParams.LiteLLMModelName, p.HiddenParams.LiteLLMOverheadTimeMs = "", nil
	p.Metadata.AppliedGuardrails = nil
	p.BuiltInToolsParams.Null = true
	if model, _ := c.response["model"].(string); model != "" {
		p.Model = string(llm.ProviderTypeSafe) + "/" + model
	}
}

// discardSink keeps what a call writes, for a call made for another.
type discardSink struct {
	header http.Header
	body   []byte
}

func (d *discardSink) Header() http.Header         { return d.header }
func (d *discardSink) WriteHeader(int)             {}
func (d *discardSink) Write(p []byte) (int, error) { d.body = append(d.body, p...); return len(p), nil }
func (d *discardSink) Flush()                      {}

// autoRoute routes a call to an auto router's model group (LiteLLM's pre-routing hook): the
// router decides the model group of the call's tier, the tier's parameters are laid over the
// request, and the headers tell the client how it was routed.
func (c *call) autoRoute(ctx context.Context, w Sink) error {
	if c.sys != nil || c.internal || c.classifies != nil {
		return nil
	}
	ar := c.s.autoRouters[c.req.Model]
	if ar == nil {
		return nil
	}
	req := complexityrouter.Request{Surface: surfaceOf(c.in.CallType), Body: c.req.Body,
		UserAgent: c.in.Header.Get("User-Agent"), RequestClass: c.in.Header.Get("X-Claude-Code-Request-Class")}
	d := ar.Route(context.WithValue(ctx, parentKey{}, c), req)
	if d == nil {
		return badRequest(fmt.Sprintf("model=%s is a complexity router: the request has no conversation to route", c.req.Model))
	}
	c.routedGroup = d.Group
	c.rawModelName = ar.Config.ReturnRawModelName
	c.req.RoutingDecision = d.Record
	c.tierFields = pinTierParams(c.in.CallType, c.req.Body, d.Params)
	if dep, ok := c.s.deployments.Find(d.Group); ok {
		c.deployment = dep
	}
	if c.holder != nil && c.holder.ModelName == d.Group && c.s.router.PinsResponses(d.Group) {
		// the routed group holds the previous response: the call stays on its deployment, as
		// LiteLLM's router pins it within the group it routes to when that group's calls are pinned
		c.deployment, c.pinned = *c.holder, c.holder.ID
	}
	h := w.Header()
	if d.Tier != "" {
		h.Set("x-litellm-complexity-router-tier", d.Tier)
	}
	h.Set("x-litellm-complexity-router-cause", d.Cause)
	if d.Score != nil {
		h.Set("x-litellm-complexity-router-score", pytext.FloatRepr(*d.Score))
	}
	if effort, ok := d.Params["reasoning_effort"]; ok {
		h.Set("x-litellm-complexity-router-reasoning-effort", pytext.Str(effort))
	}
	if d.ClassifierCost != nil {
		h.Set("x-litellm-classifier-cost", pytext.FloatRepr(*d.ClassifierCost))
	}
	return nil
}

// routerHeaders are the headers that tell how an auto router routed the call; a fallback's answer
// keeps only the classifier's cost, as LiteLLM's does.
var routerHeaders = []string{"x-litellm-complexity-router-tier", "x-litellm-complexity-router-cause",
	"x-litellm-complexity-router-score", "x-litellm-complexity-router-reasoning-effort"}

// groupOf is the model group an attempt on a deployment of group is logged in: an auto router's,
// for an attempt of the group it routed to, as LiteLLM logs it; group for any other.
func (c *call) groupOf(group string) string {
	if c.routedGroup != "" && group == c.routedGroup {
		return c.req.Model
	}
	return group
}

// surfaceOf is the API a call of the type is in, for the router.
func surfaceOf(ct hook.CallType) complexityrouter.Surface {
	switch ct {
	case hook.CallTypeResponses:
		return complexityrouter.SurfaceResponses
	case hook.CallTypeAnthropicMessages:
		return complexityrouter.SurfaceMessages
	}
	return complexityrouter.SurfaceChat
}

// pinTierParams lays the tier's parameters over the request (_pin_tier_params): the output limit
// under the API's name (max_output_tokens for the Responses API), which replaces the caller's
// limits, and a reasoning effort, which replaces the caller's thinking and efforts. It returns the
// fields of the body that are the tier's now.
func pinTierParams(ct hook.CallType, body, params map[string]any) map[string]any {
	if len(params) == 0 {
		return nil
	}
	params = deepCopy(params)
	if limit, ok := params["max_tokens"]; ok && ct == hook.CallTypeResponses {
		delete(params, "max_tokens")
		params["max_output_tokens"] = limit
	}
	for _, k := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
		if _, ok := params[k]; ok {
			delete(body, "max_tokens")
			delete(body, "max_completion_tokens")
			delete(body, "max_output_tokens")
			break
		}
	}
	if _, ok := params["reasoning_effort"]; ok {
		delete(body, "thinking")
		for _, k := range []string{"output_config", "reasoning"} {
			if m, ok := body[k].(map[string]any); ok {
				delete(m, "effort")
			}
		}
	}
	maps.Copy(body, params)
	return params
}

// answersAsAsked reports whether the response names the model the client asked for
// (_override_openai_response_model): a Chat Completions call's, and an auto router's, which answers
// as itself unless it returns the routed model's own name; not when a fallback served the call.
func (c *call) answersAsAsked() bool {
	switch {
	case c.servedGroup != "":
		return false
	case c.routedGroup != "":
		return !c.rawModelName
	}
	return c.in.CallType == hook.CallTypeCompletion
}

// rawRouted reports whether the call is an auto router's that returns the routed model's own name
// (return_raw_model_name), which LiteLLM's proxy stamps on no answer of the call.
func (c *call) rawRouted() bool { return c.routedGroup != "" && c.rawModelName }

// bridgeModel is the model a translated answer names: the one the client asked for, which LiteLLM's
// proxy stamps on the answer, except on an auto router's call of rawRouted or served by a fallback,
// which keeps the name LiteLLM's translation gives it: the model the provider answered with (resp),
// else, on a stream (no resp), the deployment's model.
func (c *call) bridgeModel(resp map[string]any) string {
	if !c.rawRouted() && (c.routedGroup == "" || c.servedGroup == "") {
		return c.req.Model
	}
	if model, _ := resp["model"].(string); model != "" {
		return model
	}
	return c.deployment.UpstreamModel
}

// replayModel is the model a replayed stream names: the one the client asked for, which LiteLLM's
// proxy stamps on a stream, else ("") the one stored.
func (c *call) replayModel() string {
	if c.rawRouted() {
		return ""
	}
	return c.req.Model
}

// asRouter is a stream event of an auto router's call, sent by an attempt on a deployment of group,
// as the client gets it: naming the router in place of the routed model as LiteLLM restamps it
// (_restamp_streaming_chunk_model), on a Chat Completions chunk's model, the response of a Responses
// event, and a Messages message_start's message; an attempt of a fallback (another group) names its
// group, as LiteLLM names a fallback's stream (x-litellm-model-group). False when the event names no
// other model, and on a call of rawRouted.
func (c *call) asRouter(group string, data []byte) ([]byte, bool) {
	if c.routedGroup == "" || c.rawModelName || !bytes.Contains(data, []byte(`"model"`)) {
		return nil, false
	}
	target := c.req.Model
	if group != c.routedGroup {
		target = group
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var ev map[string]any
	if dec.Decode(&ev) != nil || ev == nil {
		return nil, false
	}
	named := ev
	switch c.in.CallType {
	case hook.CallTypeResponses:
		named, _ = ev["response"].(map[string]any)
	case hook.CallTypeAnthropicMessages:
		if ev["type"] != "message_start" {
			return nil, false
		}
		named, _ = ev["message"].(map[string]any)
	}
	if model, ok := named["model"]; !ok || model == nil || model == target {
		return nil, false
	}
	named["model"] = target
	out, err := json.Marshal(ev)
	return out, err == nil
}
