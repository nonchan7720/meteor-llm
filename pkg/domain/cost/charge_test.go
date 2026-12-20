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

// A settled price, what other calls made for the call cost, is added to the record's own price, and
// is the price of a record that has none; a cache hit's share applies to both.
func TestSettled(t *testing.T) {
	t.Parallel()
	r := cost.Record{
		API: cost.ChatAPI, Provider: "openai", Models: []string{"gpt-4o"},
		Response: map[string]any{"usage": map[string]any{"prompt_tokens": json.Number("1000"), "completion_tokens": json.Number("1000")}},
	}
	p := cost.Pricer{Adjustments: cost.Adjustments{}}
	own, ok := p.Price(r)
	if !ok {
		t.Fatal("no price")
	}
	settled := cost.Priced{Cost: 0.5, Input: 0.2, Output: 0.3, ServiceTier: "flex"}
	r.Settled = &settled
	b, err := json.Marshal(r.Strip())
	if err != nil {
		t.Fatal(err)
	}
	var back cost.Record
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	got, ok := p.Price(back)
	if !ok || got.Cost != own.Cost+0.5 || got.Input != own.Input+0.2 || got.Output != own.Output+0.3 || got.ServiceTier != "" {
		t.Errorf("priced %+v, want %+v plus %+v", got, own, settled)
	}

	none := cost.Record{API: cost.ChatAPI, Settled: &settled}
	if got, ok := p.Price(none); !ok || got != settled {
		t.Errorf("a record with no price of its own: %+v %v", got, ok)
	}
	half := 0.5
	none.Charge = &half
	if got, ok := p.Price(none); !ok || got.Cost != 0.25 {
		t.Errorf("half of it: %+v %v", got, ok)
	}
}
