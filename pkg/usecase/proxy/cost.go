package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// WithSpend counts the cost of each call against the scopes its headers name (see spend.Headers),
// and refuses a call whose scope spent its budget, with tracker.
func WithSpend(tracker *spend.Tracker, headers spend.Headers) Option {
	return func(s *Proxy) { s.spend, s.spendHeaders = tracker, headers }
}

// WithCostMap prices the calls with m instead of LiteLLM's cost map (cost.Default).
func WithCostMap(m *cost.Map) Option { return func(s *Proxy) { s.costs = m } }

// WithCostAdjustments discounts and marks up the cost of each call (litellm_settings'
// cost_discount_config and cost_margin_config).
func WithCostAdjustments(a cost.Adjustments) Option { return func(s *Proxy) { s.adjustments = a } }

// budget reads the scopes the call's headers name and refuses the call when one spent its budget,
// as LiteLLM's BudgetExceededError does.
func (c *call) budget(ctx context.Context) error {
	if c.s.spend == nil {
		return nil
	}
	scopes, err := c.costScopes()
	if err != nil {
		return err
	}
	c.scopes = scopes
	if err := c.s.spend.Check(ctx, scopes); err != nil {
		if exceeded, ok := errors.AsType[*spend.ExceededError](err); ok {
			return &hook.ProxyError{StatusCode: http.StatusBadRequest, Type: "budget_exceeded",
				Class: "BudgetExceededError", Message: exceeded.Error()}
		}
		return err
	}
	return nil
}

// costScopes are the scopes the call counts against: its key's (see spend.Binding), and those its
// headers name that the key lets them name.
func (c *call) costScopes() ([]spend.Scope, error) {
	named, err := c.s.spendHeaders.Scopes(c.in.Header)
	if err != nil {
		return nil, &hook.ProxyError{StatusCode: http.StatusBadRequest, Type: "bad_request_error", Message: err.Error()}
	}
	binding, err := spend.BindingOf(c.in.Auth.KeyMetadata)
	if err != nil {
		return nil, &hook.ProxyError{StatusCode: http.StatusInternalServerError, Type: "internal_server_error",
			Message: "the key's cost scopes cannot be read: " + err.Error()}
	}
	scopes, err := binding.Apply(named)
	if err != nil {
		return nil, &hook.ProxyError{StatusCode: http.StatusForbidden, Type: "auth_error", Message: err.Error()}
	}
	return scopes, nil
}

// cost is what the call's response cost, as LiteLLM's completion_cost prices it (discounted and
// marked up, and itemized): false when the response reports no usage, or neither states its cost
// nor names a model a price is known for.
func (c *call) cost() (cost.Priced, bool) {
	return c.price(c.billed())
}

// billed is the call's response as it is priced: by the usage of the Chat Completions response it was
// translated from, when the bridge tells it, as the translation leaves out what LiteLLM itemizes (the
// reasoning tokens).
func (c *call) billed() (cost.Record, bool) {
	r, ok := c.record(c.response)
	if ok && c.chatUsage != nil {
		r.API, r.Response = cost.ChatAPI, map[string]any{"usage": c.chatUsage}
	}
	return r, ok
}

// priceOf prices resp, a response of the call in the client's format.
func (c *call) priceOf(resp map[string]any) (cost.Priced, bool) {
	return c.price(c.record(resp))
}

func (c *call) price(r cost.Record, ok bool) (cost.Priced, bool) {
	if !ok {
		return cost.Priced{}, false
	}
	priced, ok := cost.Pricer{Map: c.s.costs, Adjustments: c.s.adjustments}.Price(r)
	if !ok && c.cache.hit {
		// LiteLLM costs a hit nothing without pricing it, whether its model has a price or not
		return cost.Priced{}, true
	}
	return priced, ok
}

// api is the API the call is priced as.
func (c *call) api() cost.API {
	switch c.in.CallType {
	case hook.CallTypeAnthropicMessages:
		return cost.MessagesAPI
	case hook.CallTypeCompletion:
		return cost.ChatAPI
	}
	return cost.ResponsesAPI
}

// record is resp, a response of the call in the client's format, as the call is priced: false when
// nothing of it is (the call was refused before it was sent, or nothing prices calls).
func (c *call) record(resp map[string]any) (cost.Record, bool) {
	return c.recordOf(resp, c.cache.hit)
}

// recordOf is record, of a response served from the cache when cached: LiteLLM prices a hit afresh,
// not by the cost the stored answer was given.
func (c *call) recordOf(resp map[string]any, cached bool) (cost.Record, bool) {
	if resp == nil || c.refused || c.s.costs == nil {
		return cost.Record{}, false
	}
	if cached {
		resp = withUsageCost(resp, nil)
	}
	api := c.api()
	d := c.deployment
	// after the model the deployment serves (its base model), the one the provider says answered (a
	// translated response names the model asked for), else the one it was sent
	var models []string
	switch model, _ := resp["model"].(string); {
	case c.answeredModel != "":
		// the model the provider answered with, before the response was given the client's
		models = append(models, c.answeredModel)
	case model != "" && c.bridge == nil:
		models = append(models, model)
	}
	models = append(models, d.UpstreamModel)
	if c.billStamped {
		// the bill written into the usage is not what the provider stated (upstream_usage_cost)
		resp = withUsageCost(resp, c.upstreamCost)
	}
	req := c.req.Body
	if c.continued != nil {
		req = c.continued
	}
	if d.Provider == llm.ProviderAnthropic && api == cost.MessagesAPI {
		sent := req
		if mapped := c.sentRequest(); mapped != nil {
			sent = mapped
		}
		resp = withRequestedSpeed(resp, sent["speed"])
	}
	r := cost.Record{
		API: api, Provider: string(d.Provider), Models: models, BaseModel: d.BaseModel, Request: req, Response: resp, APIBase: c.apiBase(),
	}
	if !c.req.Stream {
		// LiteLLM prices the answer of a Responses API call as of the provider the model's name begins with
		r.Provider = string(d.ErrorProvider(c.in.CallType))
	}
	if len(d.Prices) > 0 {
		r.Deployment, r.Prices = d.ID, d.Prices
	}
	// the chat calls of the call's LocalJev attempts, billed as they were priced; a LocalJev answer
	// has no price of its own
	r.Settled = c.localJev.settled()
	if d.Provider == llm.ProviderLocalJev {
		r.Models, r.BaseModel, r.Deployment, r.Prices = nil, "", "", nil
	}
	if d.Provider == llm.ProviderBedrock {
		r.Region = d.AWS.Region
	}
	r.Charge = c.hitShare()
	return r, true
}

// withRequestedSpeed is resp, a response of Anthropic's Messages API, billed at the speed the client asked
// for when its usage reports none (_served_with_requested_speed).
func withRequestedSpeed(resp map[string]any, requested any) map[string]any {
	usage, ok := resp["usage"].(map[string]any)
	if _, asked := requested.(string); !asked || !ok {
		return resp
	}
	if _, reported := usage["speed"].(string); reported {
		return resp
	}
	usage, resp = maps.Clone(usage), maps.Clone(resp)
	usage["speed"], resp["usage"] = requested, usage
	return resp
}

// withUsageCost is resp with the cost of its usage replaced by cost (left out when nil).
func withUsageCost(resp map[string]any, cost any) map[string]any {
	usage, ok := resp["usage"].(map[string]any)
	if !ok {
		return resp
	}
	usage = maps.Clone(usage)
	if cost == nil {
		delete(usage, "cost")
	} else {
		usage["cost"] = cost
	}
	resp = maps.Clone(resp)
	resp["usage"] = usage
	return resp
}

// costHeaders sets the x-litellm-response-cost headers of a priced response, as LiteLLM's proxy
// answers a call it priced before it answered (one not streamed).
func (c *call) costHeaders(h http.Header) {
	priced, ok := c.cost()
	if !ok {
		return
	}
	setHeaders(h, priced.Headers())
}

// streamCostHeaders sets the cost headers of a stream that starts: none when nothing can price the deployment's calls
// (see cost.Map.Unmapped).
func (c *call) streamCostHeaders(h http.Header) {
	if d := c.deployment; d.AzureModel && len(d.Prices) == 0 && c.s.costs != nil && c.s.costs.Unmapped(d.UpstreamModel, d.BaseModel) {
		return
	}
	setHeaders(h, cost.StreamHeaders())
}

func setHeaders(h http.Header, headers []cost.Header) {
	for _, kv := range headers {
		h.Set(kv.Name, kv.Value)
	}
}

// priced sets the cost of the call's response in its log (once): a success's, and the cost of a
// response the client left before it ended (the provider bills it whole). A success no price is
// known for is logged with a breakdown of zeros. A failure is logged with no cost, as LiteLLM's; a
// stream's (counted, the usage it had so far) with the breakdown of what it used.
//
// The cost a call's scopes are charged is what the provider billed: a priced log's, and a whole
// response the proxy answered with an error all the same (a post_call hook refused it), and the
// chat calls of the call's LocalJev attempts, whether the call failed or not.
func (c *call) priced(p *callback.StandardLoggingPayload, counted *callback.CountedUsage, err error) {
	if c.costed || c.unbilled() {
		return
	}
	var gone *clientGone
	if err != nil && !errors.As(err, &gone) {
		if c.streamFailed {
			p.CostBreakdown = c.countedBreakdown(counted)
		}
		if c.whole {
			c.charge()
		}
		c.chargeSettled()
		return
	}
	priced, ok := c.cost()
	if !ok {
		c.chargeSettled()
		p.CostBreakdown = cost.UnpricedBreakdown()
		return
	}
	c.costed = true
	p.ResponseCost, p.HiddenParams.ResponseCost = priced.Cost, priced.Cost
	p.CostBreakdown = priced.Breakdown()
	c.charge()
}

// charge hands the call's response to the tracker, once, to count what it cost against the call's
// scopes: the tracker prices it, as the call was priced.
func (c *call) charge() {
	if c.charged || c.s.spend == nil {
		return
	}
	r, ok := c.billed()
	if !ok {
		return
	}
	c.charged = true
	if id, ok := backgroundID(c.response); ok && !c.s.background.add(id) {
		// charged already: by the stream that made it, or by an earlier read
		return
	}
	c.hand(r)
}

// chargeSettled counts against the call's scopes what the chat calls of its LocalJev attempts cost,
// when the call has no response that is charged with them (it failed, or the client left before
// it was answered): their providers billed them all the same.
func (c *call) chargeSettled() {
	settled := c.localJev.settled()
	if c.charged || c.s.spend == nil || c.s.costs == nil || c.refused || settled == nil {
		return
	}
	c.charged = true
	c.hand(cost.Record{API: c.api(), Settled: settled})
}

// hand hands r, a response of the call, to the tracker.
func (c *call) hand(r cost.Record) {
	c.s.spend.Record(spend.Call{ID: c.req.CallID, At: time.Now(), Session: spend.SessionOf(c.in.Header),
		Scopes: c.scopes, Record: r.Strip()})
}

// unbilled is whether the call reads or manages a stored response, which LiteLLM prices at zero:
// the usage it reports is that of the call that made the response. A background response is the
// exception, as its create billed nothing: its read is priced.
func (c *call) unbilled() bool {
	switch c.in.CallType {
	case hook.CallTypeGetResponses, hook.CallTypeDeleteResponses, hook.CallTypeCancelResponses, hook.CallTypeListInputItems:
		_, background := backgroundID(c.response)
		return !background
	}
	return false
}

// backgroundID is the provider's id of resp, a response made with background=true.
func backgroundID(resp map[string]any) (string, bool) {
	if inner, ok := resp["response"].(map[string]any); ok {
		resp = inner
	}
	id, _ := resp["id"].(string)
	if resp["background"] != true || id == "" {
		return "", false
	}
	return llm.OriginalResponseID(id), true
}

// countedBreakdown is the cost breakdown LiteLLM logs for a stream that failed: what the usage it
// counted so far (none: nothing) would cost, all zeros when no price is known.
func (c *call) countedBreakdown(u *callback.CountedUsage) *cost.Breakdown {
	priced, ok := c.priceCounted(u)
	if !ok {
		return cost.UnpricedBreakdown()
	}
	return priced.Breakdown()
}

// chargeCut counts against the call's scopes what u, the usage of a stream a fallback took over
// after it sent text, cost on the deployment that streamed it: the provider billed it as the
// fallback's answer is billed.
func (c *call) chargeCut(u *callback.CountedUsage) {
	if c.s.spend == nil {
		return
	}
	if r, ok := c.record(countedResponse(c.in.CallType, u)); ok {
		c.hand(r)
	}
}

// priceCounted prices u, the usage the proxy counted of a stream of the call, on the call's
// deployment.
func (c *call) priceCounted(u *callback.CountedUsage) (cost.Priced, bool) {
	return c.priceOf(countedResponse(c.in.CallType, u))
}

// countedResponse is a response of the call type whose usage is u, the usage the proxy counted of a
// stream; nil for none.
func countedResponse(ct hook.CallType, u *callback.CountedUsage) map[string]any {
	if u == nil {
		return nil
	}
	var usage map[string]any
	switch ct {
	case hook.CallTypeAnthropicMessages:
		usage = map[string]any{
			"input_tokens": u.Prompt - u.CacheRead - u.CacheWrite, "output_tokens": u.Completion,
			"cache_read_input_tokens": u.CacheRead, "cache_creation_input_tokens": u.CacheWrite,
		}
	case hook.CallTypeCompletion:
		usage = map[string]any{
			"prompt_tokens": u.Prompt, "completion_tokens": u.Completion, "total_tokens": u.Prompt + u.Completion,
			"prompt_tokens_details": map[string]any{"cached_tokens": u.CacheRead, "cache_write_tokens": u.CacheWrite},
		}
	default:
		usage = map[string]any{
			"input_tokens": u.Prompt, "output_tokens": u.Completion, "total_tokens": u.Prompt + u.Completion,
			"input_tokens_details": map[string]any{"cached_tokens": u.CacheRead, "cache_write_tokens": u.CacheWrite},
		}
	}
	return map[string]any{"usage": usage}
}

// stampCost writes what the call cost into the usage of a Responses stream's last event
// (response.completed, response.incomplete or response.failed), as LiteLLM's
// stamp_responses_usage_cost does, or of a Chat Completions stream's usage chunk: the client reads the bill (usage.cost) the log records. An event
// whose response is not priced, or priced at 0, is left as it is; the cost is written as orjson
// writes a float.
func (c *call) stampCost(data []byte) []byte {
	if !bytes.Contains(data, []byte(`"usage"`)) {
		return data
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var ev map[string]any
	if dec.Decode(&ev) != nil {
		return data
	}
	resp := ev
	if c.in.CallType == hook.CallTypeCompletion {
		// a Chat Completions stream's usage chunk (_stamp_usage_cost)
		if choices, _ := ev["choices"].([]any); len(choices) > 0 {
			return data
		}
	} else {
		switch ev["type"] {
		case "response.completed", "response.incomplete", "response.failed":
		default:
			return data
		}
		resp, _ = ev["response"].(map[string]any)
	}
	usage, _ := resp["usage"].(map[string]any)
	if usage == nil {
		return data
	}
	priced, ok := c.priceOf(resp)
	if _, reported := usage["cost"].(json.Number); !ok || priced.Cost <= 0 && !reported {
		// a bill of 0 is written only over a cost the provider stated
		return data
	}
	if c.in.CallType == hook.CallTypeCompletion {
		c.billStamped, c.upstreamCost = true, usage["cost"]
	}
	usage["cost"] = json.Number(pytext.OrjsonFloat(priced.Cost))
	out, err := translate.Marshal(ev)
	if err != nil {
		return data
	}
	return out
}
