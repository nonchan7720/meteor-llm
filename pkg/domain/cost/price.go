package cost

import "strings"

// Usage is what a call bills (LiteLLM's BilledUsage, for the tokens priced here): the prompt's
// tokens, split into those read fresh (Text), read from the cache and written to it (by lifetime),
// and the output's, of which Reasoning are reasoning tokens billed apart from the text.
type Usage struct {
	// PromptTokens is the whole prompt, the cache included: it picks the price band.
	PromptTokens int64
	Text         int64
	CacheRead    int64
	// ExplicitCacheRead is set when the cache read is of a cache the caller created.
	ExplicitCacheRead bool
	// CacheWrite is written for the default lifetime (5 minutes), CacheWrite1h for an hour,
	// CacheWrite12h for 12 hours.
	CacheWrite, CacheWrite1h, CacheWrite12h int64
	Output                                  int64
	Reasoning                               int64
	// WebSearches is the web searches the provider ran for the call, billed at SearchContext's
	// price (medium when empty).
	WebSearches   int64
	SearchContext string
}

// Call is how a call was served, which picks among the row's prices.
type Call struct {
	Tier Tier
	// Speed is the speed the provider answered at ("fast" is uplifted), InferenceGeo where it ran.
	Speed        string
	InferenceGeo string
	// Residency is OpenAI's data residency of the endpoint the call went to: eu, us or fedramp.
	Residency string
}

// Cost is a call's price in USD.
type Cost struct {
	Prompt, Completion, WebSearch float64
}

// Total is the call's whole price.
func (c Cost) Total() float64 { return c.Prompt + c.Completion + c.WebSearch }

// Price prices u on the row, as LiteLLM's pricing core does (calculate.rs): each quantity at the rate
// the call's tier and prompt band pick (see quote), summed by group in LiteLLM's order, then each
// side uplifted for the residency, the speed and the geo the call names.
func (r *Row) Price(u Usage, call Call) Cost {
	q := quote{r: r, tier: call.Tier, prompt: u.PromptTokens}
	cacheReadMeter := cacheRead
	if u.ExplicitCacheRead {
		cacheReadMeter = explicitCacheRead
	}
	prompt := q.sum(
		[]charge{{textInput, u.Text}},
		[]charge{{cacheReadMeter, u.CacheRead}},
		[]charge{{cacheWrite, u.CacheWrite}, {cacheWrite1h, u.CacheWrite1h}, {cacheWrite12h, u.CacheWrite12h}},
	)
	completion := q.sum(
		[]charge{{textOutput, u.Output}},
		[]charge{{reasoning, u.Reasoning}},
	)
	for _, m := range r.uplifts(call) {
		prompt *= m
		completion *= m
	}
	out := Cost{Prompt: prompt, Completion: completion}
	if u.WebSearches > 0 && r.search != nil {
		size := call.searchSize(u.SearchContext)
		out.WebSearch = r.search[size] * float64(u.WebSearches)
	}
	return out
}

func (Call) searchSize(size string) string {
	switch size {
	case "low", "medium", "high":
		return size
	}
	return "medium"
}

// uplifts are the row's multipliers the call picks, in the order LiteLLM applies them: residency,
// FedRAMP, speed, geo.
func (r *Row) uplifts(call Call) []float64 {
	var out []float64
	residency := strings.ToLower(call.Residency)
	if m, ok := r.residency[residency]; ok && (residency == "eu" || residency == "us") {
		out = append(out, m)
	}
	if residency == "fedramp" && r.fedramp != 0 {
		out = append(out, r.fedramp)
	}
	if call.Speed == "fast" && r.speed != 0 {
		out = append(out, r.speed)
	}
	if geo := strings.ToLower(call.InferenceGeo); geo != "" {
		if m, ok := r.geo[geo]; ok {
			out = append(out, m)
		}
	}
	return out
}

type charge struct {
	m meter
	n int64
}

// quote picks the rate of each meter for a call (LiteLLM's Quote).
type quote struct {
	r      *Row
	tier   Tier
	prompt int64
}

// sum is the price of the groups of charges: each group summed, then the groups, as LiteLLM adds
// them (a meter the row has no rate for adds nothing).
func (q quote) sum(groups ...[]charge) float64 {
	total := 0.0
	for _, g := range groups {
		sub := 0.0
		for _, c := range g {
			if c.n == 0 {
				continue
			}
			if rate, ok := q.rate(c.m); ok {
				sub += rate * float64(c.n)
			}
		}
		total += sub
	}
	return total
}

// rate is the price of one unit of m, with the fallbacks LiteLLM's Quote::rate takes when the row
// lists none.
func (q quote) rate(m meter) (float64, bool) {
	switch m {
	case textInput:
		return q.listed(m)
	case textOutput:
		return q.textOutput()
	case reasoning:
		return q.reasoning()
	case cacheRead:
		if rate, ok := q.listed(cacheRead); ok {
			return rate, true
		}
		return q.rate(textInput)
	case explicitCacheRead:
		if rate, ok := q.listed(explicitCacheRead); ok {
			return rate, true
		}
		return q.rate(cacheRead)
	case cacheWrite:
		if rate, ok := q.listed(cacheWrite); ok {
			return rate, true
		}
		return q.rate(textInput)
	case cacheWrite1h, cacheWrite12h:
		if _, rate, ok := q.highest(m, func(w when) bool { return w.tier == q.tier || w.band == 0 }); ok {
			return rate, true
		}
		return q.rate(cacheWrite)
	}
	return q.base(m, Standard)
}

// textOutput is the text output rate; a free base rate yields to the image output rate, if any.
func (q quote) textOutput() (float64, bool) {
	w, rate, ok := q.highest(textOutput, func(when) bool { return true })
	if ok && (w.band != 0 || rate != 0) {
		return rate, true
	}
	if img, ok := q.base(imageOutput, q.tier); ok {
		return img, true
	}
	if img, ok := q.base(imageOutput, Standard); ok {
		return img, true
	}
	return rate, ok
}

// reasoning is the reasoning token rate, else the output rate. A standard reasoning rate does not
// apply in a tier whose output the row prices.
func (q quote) reasoning() (float64, bool) {
	_, tierPricesOutput := q.base(textOutput, q.tier)
	tierPricesOutput = tierPricesOutput && q.tier != Standard
	w, rate, ok := q.highest(reasoning, func(when) bool { return true })
	if ok && (!tierPricesOutput || w != (when{})) {
		return rate, true
	}
	return q.rate(textOutput)
}

func (q quote) base(m meter, tier Tier) (float64, bool) {
	rate, ok := q.r.prices[priceKey{m: m, w: when{tier: tier}}]
	return rate, ok
}

func (q quote) listed(m meter) (float64, bool) {
	_, rate, ok := q.highest(m, func(when) bool { return true })
	return rate, ok
}

// highest is the rate of m in the highest band the prompt reaches, the call's tier before the
// standard one within a band.
func (q quote) highest(m meter, counts func(when) bool) (when, float64, bool) {
	var (
		best  when
		rate  float64
		found bool
	)
	for k, p := range q.r.prices {
		w := k.w
		if k.m != m || (w.tier != q.tier && w.tier != Standard) || !counts(w) || !q.reaches(w.band) {
			continue
		}
		if !found || w.band > best.band || (w.band == best.band && w.tier == q.tier && best.tier != q.tier) {
			best, rate, found = w, p, true
		}
	}
	return best, rate, found
}

// reaches is whether the prompt is in the band: above its floor.
func (q quote) reaches(band int64) bool {
	return band == 0 || q.prompt > band
}
