package cost_test

import (
	"encoding/json"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
)

// A cache hit is charged a share of its price: none by default (LiteLLM's), or the price it would
// have cost; the record carries the share to wherever it is priced.
func TestChargedShare(t *testing.T) {
	t.Parallel()
	r := cost.Record{
		API: cost.ChatAPI, Provider: "openai", Models: []string{"gpt-4o"},
		Response: map[string]any{"usage": map[string]any{"prompt_tokens": json.Number("1000"), "completion_tokens": json.Number("1000")}},
	}
	p := cost.Pricer{Adjustments: cost.Adjustments{}}
	full, ok := p.Price(r)
	if !ok || full.Cost == 0 {
		t.Fatalf("Price = %+v, %v", full, ok)
	}
	for _, share := range []float64{0, 0.5, 1} {
		r := r
		r.Charge = &share
		// the share survives the record's wire form
		b, err := json.Marshal(r.Strip())
		if err != nil {
			t.Fatal(err)
		}
		var back cost.Record
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatal(err)
		}
		got, ok := p.Price(back)
		if !ok || got.Cost != full.Cost*share || got.Input != full.Input*share || got.Output != full.Output*share {
			t.Errorf("share %v: %+v, want %v of %+v", share, got, share, full)
		}
	}
}
