package cost_test

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"reflect"
	"sort"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
)

// goldenCase is a case of testdata/golden.json, which testdata/gen/golden.py writes with the cost
// LiteLLM's completion_cost computes for it.
type goldenCase struct {
	Name     string         `json:"name"`
	API      string         `json:"api"`
	Provider string         `json:"provider"`
	Model    string         `json:"model"`
	Request  map[string]any `json:"request"`
	Response map[string]any `json:"response"`
	APIBase  *string        `json:"api_base"`
	Region   *string        `json:"region"`
	Discount map[string]any `json:"cost_discount_config"`
	Margin   map[string]any `json:"cost_margin_config"`
	Cost     float64        `json:"cost"`
	// Breakdown is the cost_breakdown LiteLLM logs, Headers the x-litellm-response-cost* headers it
	// sends.
	Breakdown map[string]any    `json:"cost_breakdown"`
	Headers   map[string]string `json:"headers"`
}

// adjustments are the case's cost_discount_config and cost_margin_config, in the order LiteLLM
// reads them (the generator writes each config's keys in the order they were written).
func (c goldenCase) adjustments(t *testing.T, raw json.RawMessage) cost.Adjustments {
	t.Helper()
	var a cost.Adjustments
	var orders struct {
		Discount json.RawMessage `json:"cost_discount_config"`
		Margin   json.RawMessage `json:"cost_margin_config"`
	}
	if err := json.Unmarshal(raw, &orders); err != nil {
		t.Fatal(err)
	}
	for _, k := range objectKeys(t, orders.Discount) {
		f, _ := c.Discount[k].(json.Number).Float64()
		a.Discounts = append(a.Discounts, cost.Discount{Key: k, Fraction: f})
	}
	for _, k := range objectKeys(t, orders.Margin) {
		m := cost.Margin{Key: k}
		switch v := c.Margin[k].(type) {
		case json.Number:
			f, _ := v.Float64()
			m.Percentage = &f
		case map[string]any:
			if n, ok := v["percentage"].(json.Number); ok {
				f, _ := n.Float64()
				m.Percentage = &f
			}
			if n, ok := v["fixed_amount"].(json.Number); ok {
				f, _ := n.Float64()
				m.Fixed = &f
			}
		}
		a.Margins = append(a.Margins, m)
	}
	return a
}

// objectKeys are the keys of a JSON object, in order.
func objectKeys(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	if len(raw) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, tok.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func loadGolden(t *testing.T) ([]goldenCase, []json.RawMessage) {
	t.Helper()
	raw, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var cases []goldenCase
	if err := dec.Decode(&cases); err != nil || len(cases) == 0 {
		t.Fatalf("testdata/golden.json: %d cases, %v", len(cases), err)
	}
	var raws []json.RawMessage
	if err := json.Unmarshal(raw, &raws); err != nil {
		t.Fatal(err)
	}
	return cases, raws
}

// TestResponseCostMatchesLiteLLM prices each golden case as the proxy does and expects LiteLLM's
// cost, cost breakdown and cost headers to the last bit.
func TestResponseCostMatchesLiteLLM(t *testing.T) {
	t.Parallel()
	m := cost.Default()
	cases, raws := loadGolden(t)
	for i, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			api := cost.ResponsesAPI
			if c.API == "messages" {
				api = cost.MessagesAPI
			}
			in := cost.Input{
				API: api, Provider: c.Provider, Request: c.Request, Response: c.Response,
				Models: []string{str(c.Response["model"]), c.Model}, Adjustments: c.adjustments(t, raws[i]),
			}
			if c.APIBase != nil {
				in.APIBase = *c.APIBase
			}
			if c.Region != nil {
				in.Region = *c.Region
			}
			p, ok := m.Price(in)
			if p.Cost != c.Cost {
				t.Errorf("cost %v, LiteLLM's %v (diff %g)", p.Cost, c.Cost, math.Abs(p.Cost-c.Cost))
			}
			if !ok {
				if c.Breakdown != nil || len(c.Headers) > 0 {
					t.Errorf("not priced; LiteLLM's breakdown %v", c.Breakdown)
				}
				return
			}
			got := map[string]any{}
			raw, _ := json.Marshal(p.Breakdown())
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			if err := dec.Decode(&got); err != nil {
				t.Fatal(err)
			}
			if !sameFigures(got, c.Breakdown) {
				t.Errorf("breakdown\n got %v\nwant %v", got, c.Breakdown)
			}
			headers := map[string]string{}
			for _, h := range p.Headers() {
				headers[h.Name] = h.Value
			}
			if !reflect.DeepEqual(headers, c.Headers) {
				t.Errorf("headers\n got %v\nwant %v", sorted(headers), sorted(c.Headers))
			}
		})
	}
}

// sameFigures is whether two breakdowns hold the same keys and values, numbers compared as floats.
func sameFigures(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k, av := range a {
		bv, ok := b[k]
		if !ok {
			return false
		}
		an, aNum := av.(json.Number)
		bn, bNum := bv.(json.Number)
		if aNum && bNum {
			af, _ := an.Float64()
			bf, _ := bn.Float64()
			if af != bf {
				return false
			}
			continue
		}
		if !reflect.DeepEqual(av, bv) {
			return false
		}
	}
	return true
}

func sorted(m map[string]string) []string {
	var out []string
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
