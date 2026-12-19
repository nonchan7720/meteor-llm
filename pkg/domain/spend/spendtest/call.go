package spendtest

import (
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/domain/spend"
)

// Call is a call of the scopes that costs amount, as the default pricer prices it: one input token
// of a deployment whose own price of an input token is amount.
func Call(amount float64, scopes ...spend.Scope) spend.Call {
	return spend.Call{ID: "call", At: time.Now(), Scopes: scopes, Record: cost.Record{
		API: cost.ResponsesAPI, Provider: "openai", Models: []string{"m"}, Deployment: "d",
		Prices:   map[string]any{"input_cost_per_token": amount},
		Response: map[string]any{"usage": map[string]any{"input_tokens": 1, "output_tokens": 0, "total_tokens": 1}},
	}}
}
