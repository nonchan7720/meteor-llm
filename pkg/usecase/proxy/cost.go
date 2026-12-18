package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"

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
	scopes, err := c.s.spendHeaders.Scopes(c.in.Header)
	if err != nil {
		return &hook.ProxyError{StatusCode: http.StatusBadRequest, Type: "bad_request_error", Message: err.Error()}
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

// cost is what the call's response cost, as LiteLLM's completion_cost prices it (discounted and
// marked up, and itemized): false when the response reports no usage, or neither states its cost
// nor names a model a price is known for.
func (c *call) cost() (cost.Priced, bool) {
	return c.priceOf(c.response)
}

// priceOf prices resp, a response of the call in the client's format.
func (c *call) priceOf(resp map[string]any) (cost.Priced, bool) {
	if resp == nil || c.refused || c.s.costs == nil {
		return cost.Priced{}, false
	}
	api := cost.ResponsesAPI
	if c.in.CallType == hook.CallTypeAnthropicMessages {
		api = cost.MessagesAPI
	}
	d := c.deployment
	// the model the deployment serves, else the one the provider says answered (a translated
	// response names the model asked for), else the one it was sent
	var models []string
	if d.BaseModel != "" {
		models = append(models, d.BaseModel)
	}
	if model, _ := resp["model"].(string); model != "" && c.bridge == nil {
		models = append(models, model)
	}
	models = append(models, d.UpstreamModel)
	var row *cost.Row
	if len(d.Prices) > 0 {
		if r := cost.NewRow(d.ID, d.Prices); r.Prices() {
			row = r
		}
	}
	req := c.req.Body
	if c.continued != nil {
		req = c.continued
	}
	in := cost.Input{
		API: api, Provider: string(d.Provider), Models: models, Row: row,
		Request: req, Response: resp, APIBase: c.apiBase(), Adjustments: c.s.adjustments,
	}
	if d.Provider == llm.ProviderBedrock {
		in.Region = d.AWS.Region
	}
	return c.s.costs.Price(in)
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

func setHeaders(h http.Header, headers []cost.Header) {
	for _, kv := range headers {
		h.Set(kv.Name, kv.Value)
	}
}

// priced sets the cost of the call's response in its log, and counts it against the call's scopes
// (once): a success's, and the cost of a response the client left before it ended (the provider
// bills it whole). A success no price is known for is logged with a breakdown of zeros. A failure
// is logged with no cost, as LiteLLM's; a stream's (counted, the usage it had so far) with the
// breakdown of what it used.
func (c *call) priced(p *callback.StandardLoggingPayload, counted *callback.CountedUsage, err error) {
	if c.costed {
		return
	}
	var gone *clientGone
	if err != nil && !errors.As(err, &gone) {
		if c.streamFailed {
			p.CostBreakdown = c.countedBreakdown(counted)
		}
		return
	}
	priced, ok := c.cost()
	if !ok {
		p.CostBreakdown = cost.UnpricedBreakdown()
		return
	}
	c.costed = true
	p.ResponseCost, p.HiddenParams.ResponseCost = priced.Cost, priced.Cost
	p.CostBreakdown = priced.Breakdown()
	if c.s.spend != nil {
		c.s.spend.Record(c.scopes, priced.Cost)
	}
}

// countedBreakdown is the cost breakdown LiteLLM logs for a stream that failed: what the usage it
// counted so far (none: nothing) would cost, all zeros when no price is known.
func (c *call) countedBreakdown(u *callback.CountedUsage) *cost.Breakdown {
	if u == nil {
		return cost.UnpricedBreakdown()
	}
	var usage map[string]any
	if c.in.CallType == hook.CallTypeAnthropicMessages {
		usage = map[string]any{
			"input_tokens": u.Prompt - u.CacheRead - u.CacheWrite, "output_tokens": u.Completion,
			"cache_read_input_tokens": u.CacheRead, "cache_creation_input_tokens": u.CacheWrite,
		}
	} else {
		usage = map[string]any{
			"input_tokens": u.Prompt, "output_tokens": u.Completion, "total_tokens": u.Prompt + u.Completion,
			"input_tokens_details": map[string]any{"cached_tokens": u.CacheRead, "cache_write_tokens": u.CacheWrite},
		}
	}
	priced, ok := c.priceOf(map[string]any{"usage": usage})
	if !ok {
		return cost.UnpricedBreakdown()
	}
	return priced.Breakdown()
}

// stampCost writes what the call cost into the usage of a Responses stream's last event
// (response.completed, response.incomplete or response.failed), as LiteLLM's
// stamp_responses_usage_cost does: the client reads the bill (usage.cost) the log records. An event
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
	switch ev["type"] {
	case "response.completed", "response.incomplete", "response.failed":
	default:
		return data
	}
	resp, _ := ev["response"].(map[string]any)
	usage, _ := resp["usage"].(map[string]any)
	if usage == nil {
		return data
	}
	priced, ok := c.priceOf(resp)
	if _, reported := usage["cost"].(json.Number); !ok || priced.Cost <= 0 && !reported {
		// a bill of 0 is written only over a cost the provider stated
		return data
	}
	usage["cost"] = json.Number(pytext.OrjsonFloat(priced.Cost))
	out, err := translate.Marshal(ev)
	if err != nil {
		return data
	}
	return out
}
