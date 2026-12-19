package cost_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
)

// TestStrippedRecordPricesAsTheCall: a record stripped of what pricing does not read, sent as JSON
// and read back, prices each golden case as the whole call does, to the last bit.
func TestStrippedRecordPricesAsTheCall(t *testing.T) {
	t.Parallel()
	cases, raws := loadGolden(t)
	for i, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			api := cost.ResponsesAPI
			if c.API == "messages" {
				api = cost.MessagesAPI
			}
			r := cost.Record{API: api, Provider: c.Provider, Models: []string{str(c.Response["model"]), c.Model},
				Request: c.Request, Response: c.Response}
			if c.APIBase != nil {
				r.APIBase = *c.APIBase
			}
			if c.Region != nil {
				r.Region = *c.Region
			}
			p := cost.Pricer{Map: cost.Default(), Adjustments: c.adjustments(t, raws[i])}
			want, wantOK := p.Price(r)
			data, err := json.Marshal(r.Strip())
			if err != nil {
				t.Fatal(err)
			}
			var back cost.Record
			dec := json.NewDecoder(bytes.NewReader(data))
			dec.UseNumber()
			if err := dec.Decode(&back); err != nil {
				t.Fatal(err)
			}
			got, gotOK := p.Price(back)
			if gotOK != wantOK || !reflect.DeepEqual(got, want) {
				t.Errorf("stripped %v %+v\n    whole %v %+v", gotOK, got, wantOK, want)
			}
		})
	}
}

func TestStripDropsTheContent(t *testing.T) {
	t.Parallel()
	r := cost.Record{
		Request: map[string]any{"input": "secret prompt", "service_tier": "flex",
			"tools": []any{map[string]any{"type": "function", "name": "f"}, map[string]any{"type": "web_search", "search_context_size": "high", "filters": "x"}}},
		Response: map[string]any{"model": "gpt-4o", "usage": map[string]any{"input_tokens": 1},
			"output": []any{map[string]any{"type": "message", "content": "secret answer"}, map[string]any{"type": "web_search_call", "action": "q"}}},
	}
	data, _ := json.Marshal(r.Strip())
	for _, secret := range []string{"secret", "function", "filters", "action"} {
		if strings.Contains(string(data), secret) {
			t.Errorf("%s kept: %s", secret, data)
		}
	}
	want := `{"api":"responses","provider":"","request":{"service_tier":"flex","tools":[{"search_context_size":"high","type":"web_search"}]},` +
		`"response":{"model":"gpt-4o","output":[{"type":"web_search_call"}],"usage":{"input_tokens":1}}}`
	if string(data) != want {
		t.Errorf("got  %s\nwant %s", data, want)
	}
}

func TestRecordPricesTheDeploymentsOwnPrices(t *testing.T) {
	t.Parallel()
	r := cost.Record{API: cost.MessagesAPI, Provider: "anthropic", Models: []string{"x"}, Deployment: "d",
		Prices:   map[string]any{"input_cost_per_token": 1.0, "output_cost_per_token": 2.0},
		Response: map[string]any{"usage": map[string]any{"input_tokens": 3, "output_tokens": 4}}}
	if p, ok := cost.DefaultPricer().Price(r); !ok || p.Cost != 11 {
		t.Errorf("%v %+v", ok, p)
	}
}
