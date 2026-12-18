package cost

import "strings"

// Usage is what a call bills (LiteLLM's BilledUsage): the prompt's tokens, split into those read
// fresh by modality (Text, Audio, Image, Video), read from the cache (by modality) and written to it
// (by lifetime), and the output's by modality, of which Reasoning are reasoning tokens billed apart
// from the text.
type Usage struct {
	// PromptTokens is the whole prompt, the cache included: it picks the price band.
	PromptTokens int64
	Text         int64
	Audio        int64
	Image        int64
	Video        int64
	// CacheRead is the text (and unclassified) tokens read from the cache, CacheReadAudio and
	// CacheReadImage the audio and image ones.
	CacheRead      int64
	CacheReadAudio int64
	CacheReadImage int64
	// ExplicitCacheRead is set when the cache read is of a cache the caller created.
	ExplicitCacheRead bool
	// CacheWrite is written for the default lifetime (5 or 30 minutes, and writes no lifetime
	// covers), CacheWrite1h for an hour, CacheWrite12h for 12 hours.
	CacheWrite, CacheWrite1h, CacheWrite12h int64
	// Lifetimes are the writes by lifetime as the usage reported them, nil when it reported none
	// (LiteLLM's cache_creation_token_details): the breakdown bills them one by one.
	Lifetimes *Lifetimes
	// Output is the text output; OutputAudio, OutputImage and OutputVideo the other modalities'.
	Output      int64
	OutputAudio int64
	OutputImage int64
	OutputVideo int64
	Reasoning   int64
	// WebSearches is the web searches the provider ran for the call, billed at SearchContext's
	// price (medium when empty).
	WebSearches   int64
	SearchContext string
}

// Lifetimes are cache writes by the lifetime the usage reports them for: Anthropic's 5 minutes and
// 1 hour, OpenAI's 30 minutes and 12 hours.
type Lifetimes struct {
	M5, M30, H1, H12 int64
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

// Cost is a call's price in USD: the prompt's, the completion's and the web searches', and the
// lines LiteLLM itemizes within them (get_token_type_cost_breakdown): what the cache reads and
// writes and the reasoning tokens cost.
type Cost struct {
	Prompt, Completion, WebSearch       float64
	CacheRead, CacheCreation, Reasoning float64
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
		[]charge{
			{cacheReadMeter, u.CacheRead},
			{q.cachedMeter(audioCacheRead, u.ExplicitCacheRead), u.CacheReadAudio},
			{q.cachedMeter(imageCacheRead, u.ExplicitCacheRead), u.CacheReadImage},
		},
		[]charge{{audioInput, u.Audio}},
		[]charge{{imageInput, u.Image}},
		[]charge{{videoInput, u.Video}},
		[]charge{{cacheWrite, u.CacheWrite}, {cacheWrite1h, u.CacheWrite1h}, {cacheWrite12h, u.CacheWrite12h}},
	)
	completion := q.sum(
		[]charge{{textOutput, u.Output}},
		[]charge{{audioOutput, u.OutputAudio}},
		[]charge{{reasoning, u.Reasoning}},
		[]charge{{imageOutput, u.OutputImage}},
		[]charge{{videoOutput, u.OutputVideo}},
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
	out.CacheRead, out.CacheCreation, out.Reasoning = r.lines(q, u, call)
	return out
}

// lines are what the cache reads, the cache writes and the reasoning tokens cost, as LiteLLM's
// get_token_type_cost_breakdown prices them: each count at its rate (get_billed_token_rates), every
// rate uplifted by the residency, FedRAMP, geo and speed multipliers the call names.
func (r *Row) lines(q quote, u Usage, call Call) (read, creation, reason float64) {
	m := 1.0
	for _, f := range r.lineUplifts(call) {
		m *= f
	}
	billed := func(mt meter) float64 {
		rate, _ := q.rate(mt)
		return rate * m
	}
	readRate := billed(cacheRead)
	if u.ExplicitCacheRead {
		readRate = billed(explicitCacheRead)
	}
	audioRate := readRate
	if rate, ok := q.listed(audioCacheRead); ok {
		audioRate = rate * m
	}
	imageRate := readRate
	if rate, ok := q.listed(imageCacheRead); ok {
		imageRate = rate * m
	}
	read = float64(u.CacheRead)*readRate + float64(u.CacheReadAudio)*audioRate + float64(u.CacheReadImage)*imageRate

	writeRate := billed(cacheWrite)
	if l := u.Lifetimes; l != nil {
		unattributed := max(u.CacheWrite-l.M5-l.M30, 0)
		byLifetime := 0.0
		byLifetime += float64(l.M5) * writeRate
		byLifetime += float64(l.M30) * writeRate
		byLifetime += float64(l.H1) * billed(cacheWrite1h)
		byLifetime += float64(l.H12) * billed(cacheWrite12h)
		creation = float64(unattributed)*writeRate + byLifetime
	} else {
		creation = float64(u.CacheWrite+u.CacheWrite1h+u.CacheWrite12h) * writeRate
	}
	reason = float64(u.Reasoning) * billed(reasoning)
	return read, creation, reason
}

// cachedMeter is the meter a cache read of a modality bills on: its own price for an implicit read,
// else the text read's of the same kind (an explicit read has no price by modality).
func (q quote) cachedMeter(m meter, explicit bool) meter {
	if explicit {
		return explicitCacheRead
	}
	if _, ok := q.listed(m); ok {
		return m
	}
	return cacheRead
}

func (Call) searchSize(size string) string {
	switch size {
	case "low", "medium", "high":
		return size
	}
	return "medium"
}

// uplifts are the row's multipliers the call picks, in the order LiteLLM applies them to the totals:
// residency, FedRAMP, speed, geo.
func (r *Row) uplifts(call Call) []float64 {
	out := r.regional(call)
	if m, ok := r.speedUplift(call); ok {
		out = append(out, m)
	}
	if m, ok := r.geoUplift(call); ok {
		out = append(out, m)
	}
	return out
}

// lineUplifts are the multipliers the breakdown's rates carry, in the order LiteLLM multiplies them:
// residency, FedRAMP, geo, speed.
func (r *Row) lineUplifts(call Call) []float64 {
	out := r.regional(call)
	if m, ok := r.geoUplift(call); ok {
		out = append(out, m)
	}
	if m, ok := r.speedUplift(call); ok {
		out = append(out, m)
	}
	return out
}

// regional are the residency and FedRAMP multipliers of the endpoint the call went to.
func (r *Row) regional(call Call) []float64 {
	var out []float64
	residency := strings.ToLower(call.Residency)
	if m, ok := r.residency[residency]; ok && (residency == "eu" || residency == "us") {
		out = append(out, m)
	}
	if residency == "fedramp" && r.fedramp != 0 {
		out = append(out, r.fedramp)
	}
	return out
}

func (r *Row) speedUplift(call Call) (float64, bool) {
	return r.speed, call.Speed == "fast" && r.speed != 0
}

func (r *Row) geoUplift(call Call) (float64, bool) {
	geo := strings.ToLower(call.InferenceGeo)
	if geo == "" {
		return 0, false
	}
	m, ok := r.geo[geo]
	return m, ok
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
	case audioInput, imageInput, videoInput:
		if rate, ok := q.listed(m); ok {
			return rate, true
		}
		return q.rate(textInput)
	case audioOutput, imageOutput, videoOutput:
		if rate, ok := q.listed(m); ok {
			return rate, true
		}
		return q.rate(textOutput)
	case audioCacheRead, imageCacheRead:
		if rate, ok := q.listed(m); ok {
			return rate, true
		}
		return q.rate(cacheRead)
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
