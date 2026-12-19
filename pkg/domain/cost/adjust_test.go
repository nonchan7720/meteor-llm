package cost

import "testing"

// The cases are LiteLLM's own (rust/crates/cost/src/adjust.rs and crates/fnmatch), which it checked
// against CPython's fnmatch.

func discounts(rules ...any) Adjustments {
	var a Adjustments
	for i := 0; i < len(rules); i += 2 {
		a.Discounts = append(a.Discounts, Discount{Key: rules[i].(string), Fraction: rules[i+1].(float64)})
	}
	return a
}

func TestDiscountResolvesExactThenMostLiteralGlobThenProvider(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		rules Adjustments
		key   AdjustmentKey
		want  float64
		found bool
	}{
		{"provider only", discounts("anthropic", 0.1), AdjustmentKey{"anthropic", "claude-opus-4-8", ""}, 0.1, true},
		{"another provider", discounts("openai", 0.1), AdjustmentKey{"anthropic", "claude-opus-4-8", ""}, 0, false},
		{"exact beats glob", discounts("anthropic/claude-*", 0.2, "anthropic/claude-opus-4-8", 0.3),
			AdjustmentKey{"anthropic", "claude-opus-4-8", ""}, 0.3, true},
		{"longer literal glob wins", discounts("anthropic", 0.1, "anthropic/claude-*", 0.2, "anthropic/claude-opus-*", 0.25),
			AdjustmentKey{"anthropic", "claude-opus-4-8", ""}, 0.25, true},
		{"equal globs keep the first written", discounts("anthropic/claude-?pus*", 0.2, "anthropic/claude-o?us*", 0.25),
			AdjustmentKey{"anthropic", "claude-opus-4-8", ""}, 0.2, true},
		{"bracket class counts no literal", discounts("anthropic/claude-[op]*", 0.2, "anthropic/claude-o*", 0.25),
			AdjustmentKey{"anthropic", "claude-opus-4-8", ""}, 0.25, true},
		{"unmatched glob falls back to provider", discounts("anthropic", 0.1, "anthropic/claude-haiku-*", 0.5),
			AdjustmentKey{"anthropic", "claude-opus-4-8", ""}, 0.1, true},
		{"repeated provider prefix is stripped", discounts("bedrock/claude-*", 0.4),
			AdjustmentKey{"bedrock", "bedrock/bedrock/claude-opus-5", ""}, 0.4, true},
		{"a slashless glob skips prefixed names", discounts("bedrock/*", 0.4),
			AdjustmentKey{"bedrock", "bedrock/us-east-1/claude-opus-5", "us-east-1"}, 0.4, true},
		{"region segment is stripped for exact keys", discounts("bedrock/claude-opus-5", 0.4),
			AdjustmentKey{"bedrock", "bedrock/us-east-1/claude-opus-5", "us-east-1"}, 0.4, true},
		{"no provider", discounts("anthropic", 0.1), AdjustmentKey{}, 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, found := c.rules.discount(c.key)
			if got != c.want || found != c.found {
				t.Errorf("discount %v, %v; want %v, %v", got, found, c.want, c.found)
			}
		})
	}
}

func TestLiteralLengthCountsPlainCharacters(t *testing.T) {
	t.Parallel()
	for pattern, want := range map[string]int{
		"claude-*": 7, "claude-?": 7, "[ab]c": 1, "[!a]c": 1, "[]a]c": 1, "[abc": 4,
	} {
		if got := literalLength(pattern); got != want {
			t.Errorf("literalLength(%q) = %d, want %d", pattern, got, want)
		}
	}
}

func TestFnmatch(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, pattern string
		want          bool
	}{
		{"admin", "admin", true},
		{"Admin", "admin", false},
		{"admin-eu", "admin", false},
		{"adm", "admin", false},
		{"", "", true},
		{"a", "", false},
		{"a\n", "a", false},
		{"axb", "a.b", false},
		{"us/claude", "*claude", true},
		{"claude-opus", "claude-?pus", true},
		{"gpt-4o", "gpt-[0-9]o", true},
		{"gpt-xo", "gpt-[!a-z]o", false},
		{"]x", "[]]x", true},
		{"[abc", "[abc", true},
		{"aXbYc", "a*b*c", true},
		{"abcbd", "a*bd", true},
	} {
		if got := fnmatch(c.name, c.pattern); got != c.want {
			t.Errorf("fnmatch(%q, %q) = %v, want %v", c.name, c.pattern, got, c.want)
		}
	}
}

func TestMarginAddsItsPercentAndFixedAmount(t *testing.T) {
	t.Parallel()
	ptr := func(f float64) *float64 { return &f }
	for _, c := range []struct {
		name                 string
		margin               Margin
		cost, percent, fixed float64
		total                float64
	}{
		{"percent", Margin{Percentage: ptr(0.1)}, 11, 0.1, 0, 1},
		{"fixed only", Margin{Fixed: ptr(0.5)}, 10.5, 0, 0.5, 0.5},
		{"percent and fixed", Margin{Percentage: ptr(0.1), Fixed: ptr(0.5)}, 11.5, 0.1, 0.5, 1.5},
		{"ignored", Margin{}, 10, 0, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.margin.Key = "anthropic"
			got := Adjustments{Margins: []Margin{c.margin}}.Adjust(10, AdjustmentKey{Provider: "anthropic"})
			if got.Cost != c.cost || got.MarginPercent != c.percent || got.MarginFixed != c.fixed || got.MarginTotal != c.total {
				t.Errorf("%+v", got)
			}
		})
	}
	a := Adjustments{Margins: []Margin{{Key: "anthropic", Percentage: ptr(0.2)}, {Key: "global", Percentage: ptr(0.5)}}}
	for provider, want := range map[string]float64{"anthropic": 12, "openai": 15, "": 15} {
		if got := a.Adjust(10, AdjustmentKey{Provider: provider}).Cost; got != want {
			t.Errorf("%q: %v, want %v", provider, got, want)
		}
	}
}

func TestMarginAppliesToTheDiscountedCost(t *testing.T) {
	t.Parallel()
	half := 0.1
	a := discounts("anthropic", 0.5)
	a.Margins = []Margin{{Key: "global", Percentage: &half}}
	got := a.Adjust(10, AdjustmentKey{Provider: "anthropic", Model: "claude-opus-4-8"})
	if got.Cost != 5.5 || got.DiscountPercent != 0.5 || got.DiscountAmount != 5 || got.MarginTotal != 0.5 {
		t.Errorf("%+v", got)
	}
	got = discounts("openai", 0.5).Adjust(10, AdjustmentKey{Provider: "anthropic", Model: "claude"})
	if got != (Adjusted{Cost: 10}) {
		t.Errorf("unmatched discount: %+v", got)
	}
}
