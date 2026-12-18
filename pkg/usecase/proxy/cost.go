package proxy

import (
	"context"
	"errors"
	"net/http"

	"github.com/nonchan7720/meteor-llm/pkg/domain/callback"
	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

// WithSpend counts the cost of each call against the scopes its headers name (see spend.Headers),
// and refuses a call whose scope spent its budget, with tracker.
func WithSpend(tracker *spend.Tracker, headers spend.Headers) Option {
	return func(s *Proxy) { s.spend, s.spendHeaders = tracker, headers }
}

// WithCostMap prices the calls with m instead of LiteLLM's cost map (cost.Default).
func WithCostMap(m *cost.Map) Option { return func(s *Proxy) { s.costs = m } }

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

// cost is what the call's response cost, as LiteLLM's completion_cost prices it: false when the
// response reports no usage or no price is known for the model.
func (c *call) cost() (float64, bool) {
	if c.response == nil || c.refused || c.s.costs == nil {
		return 0, false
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
	if model, _ := c.response["model"].(string); model != "" && c.bridge == nil {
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
	return c.s.costs.ResponseCost(cost.Input{
		API: api, Provider: string(d.Provider), Models: models, Row: row,
		Request: req, Response: c.response, APIBase: c.apiBase(),
	})
}

// priced sets the cost of the call's response in its log, and counts it against the call's scopes
// (once): a success's, and the cost of a response the client left before it ended (the provider
// bills it whole). A failure is logged with no cost, as LiteLLM's.
func (c *call) priced(p *callback.StandardLoggingPayload, err error) {
	if c.costed {
		return
	}
	var gone *clientGone
	if err != nil && !errors.As(err, &gone) {
		return
	}
	amount, ok := c.cost()
	if !ok {
		return
	}
	c.costed = true
	p.ResponseCost, p.HiddenParams.ResponseCost = amount, amount
	if c.s.spend != nil {
		c.s.spend.Record(c.scopes, amount)
	}
}
