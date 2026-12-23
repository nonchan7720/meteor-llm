package config_test

import (
	"reflect"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
)

func TestCostAdjustmentsKeepTheirOrder(t *testing.T) {
	t.Parallel()
	cfg, err := config.Parse([]byte(`litellm_settings:
  cost_discount_config:
    openai/gpt-5*: 0.1
    openai: 5e-2
    anthropic: true
    bedrock: "0.2"
    azure: a tenth
  cost_margin_config:
    openai: 0.1
    anthropic: {percentage: 0.05, fixed_amount: 1}
    bedrock: "0.1"
    azure: {percentage: "0.1", fixed_amount: 1e-3}
    global: {fixed_amount: 0.25}
`))
	if err != nil {
		t.Fatal(err)
	}
	f := func(v float64) *float64 { return &v }
	want := cost.Adjustments{
		// what is no number is left out
		Discounts: []cost.Discount{{Key: "openai/gpt-5*", Fraction: 0.1}, {Key: "openai", Fraction: 0.05}, {Key: "anthropic", Fraction: 1}, {Key: "bedrock", Fraction: 0.2}},
		Margins: []cost.Margin{
			{Key: "openai", Percentage: f(0.1)},
			{Key: "anthropic", Percentage: f(0.05), Fixed: f(1)},
			// adds nothing, but bedrock has its margin
			{Key: "bedrock"},
			{Key: "azure", Percentage: f(0.1), Fixed: f(0.001)},
			{Key: "global", Fixed: f(0.25)},
		},
	}
	if got := cfg.CostAdjustments(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	if got := (&config.Config{}).CostAdjustments(); len(got.Discounts)+len(got.Margins) != 0 {
		t.Errorf("no config: %+v", got)
	}
}
