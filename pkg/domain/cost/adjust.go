package cost

import "strings"

// Adjustments are LiteLLM's cost_discount_config and cost_margin_config (litellm_settings), which
// adjust a priced call: the discount of its provider (or of a model of it) first, then the margin of
// its provider (or the global one) on the discounted cost. Rules keep the order the config wrote
// them in: a tie between two equally specific discount patterns goes to the one written first.
type Adjustments struct {
	Discounts []Discount
	Margins   []Margin
}

// Discount is a cost_discount_config entry: a fraction (0.05 is 5%) off the cost of a call to a
// provider ("openai"), or to its models a pattern names ("openai/gpt-5*", fnmatch's).
type Discount struct {
	Key      string
	Fraction float64
}

// Margin is a cost_margin_config entry: a margin added to the cost of a call to a provider, or to
// any provider without one ("global"): a fraction of the cost (a bare number, or percentage), a
// fixed amount in USD (fixed_amount), or both. An entry with neither (a value of another type) adds
// nothing but still counts as the provider's.
type Margin struct {
	Key        string
	Percentage *float64
	Fixed      *float64
}

// AdjustmentKey is who a call's adjustments are keyed on: its provider, the model it was priced as
// and its (Bedrock) region.
type AdjustmentKey struct {
	Provider, Model, Region string
}

// Adjusted is a cost after discount and margin, with both parts (LiteLLM's AdjustedCost).
type Adjusted struct {
	Cost            float64
	DiscountPercent float64
	DiscountAmount  float64
	MarginPercent   float64
	MarginFixed     float64
	MarginTotal     float64
}

// Adjust is cost after the discount and then the margin the key's call takes (LiteLLM's
// adjusted_cost).
func (a Adjustments) Adjust(cost float64, key AdjustmentKey) Adjusted {
	out := Adjusted{Cost: cost}
	if len(a.Discounts) > 0 {
		fraction, ok := a.discount(key)
		out.DiscountPercent = fraction
		out.DiscountAmount = cost * fraction
		if ok {
			out.Cost = cost - out.DiscountAmount
		}
	}
	if len(a.Margins) > 0 {
		m, ok := a.margin(key.Provider)
		if !ok {
			return out
		}
		fromPercent := 0.0
		if m.Percentage != nil {
			fromPercent = 0.0 + out.Cost*(*m.Percentage)
			out.MarginPercent = *m.Percentage
		}
		out.MarginTotal = fromPercent
		if m.Fixed != nil {
			out.MarginFixed = *m.Fixed
			out.MarginTotal = fromPercent + *m.Fixed
		}
		out.Cost += out.MarginTotal
	}
	return out
}

func (a Adjustments) margin(provider string) (Margin, bool) {
	if provider != "" {
		if m, ok := a.marginOf(provider); ok {
			return m, true
		}
	}
	return a.marginOf("global")
}

func (a Adjustments) marginOf(key string) (Margin, bool) {
	for _, m := range a.Margins {
		if m.Key == key {
			return m, true
		}
	}
	return Margin{}, false
}

func (a Adjustments) discountOf(key string) (float64, bool) {
	for _, d := range a.Discounts {
		if d.Key == key {
			return d.Fraction, true
		}
	}
	return 0, false
}

// discount is the fraction the key's call is discounted by (LiteLLM's resolve_cost_discount): an
// exact <provider>/<model> key, else the matching pattern with the most literal characters, else the
// bare <provider> key. The model is tried with each run of repeated <provider>/ prefixes stripped,
// and with its <provider>/<region>/ segment stripped.
func (a Adjustments) discount(key AdjustmentKey) (float64, bool) {
	if key.Provider == "" {
		return 0, false
	}
	prefix := key.Provider + "/"
	var names []string
	if key.Model != "" {
		names = namesWithoutPrefix(key.Model, prefix)
		if key.Region != "" {
			if bare, ok := strings.CutPrefix(key.Model, prefix+key.Region+"/"); ok {
				names = append(names, namesWithoutPrefix(prefix+bare, prefix)...)
			}
		}
	}
	var patterns []string
	for _, d := range a.Discounts {
		if p, ok := strings.CutPrefix(d.Key, prefix); ok {
			patterns = append(patterns, p)
		}
	}
	for _, name := range names {
		for _, p := range patterns {
			if !isGlob(p) && p == name {
				return a.discountOf(prefix + name)
			}
		}
	}
	markers := []string{prefix}
	if key.Region != "" {
		markers = append(markers, key.Region+"/")
	}
	best, found := "", false
	for _, p := range patterns {
		if !isGlob(p) || !globMatchesAny(p, names, markers) {
			continue
		}
		if !found || literalLength(best) < literalLength(p) {
			best, found = p, true
		}
	}
	if found {
		return a.discountOf(prefix + best)
	}
	return a.discountOf(key.Provider)
}

// globMatchesAny is whether the pattern matches one of the names; a pattern with no slash skips
// the names that still start with a provider or region segment.
func globMatchesAny(pattern string, names, markers []string) bool {
	for _, name := range names {
		if !strings.Contains(pattern, "/") && hasAnyPrefix(name, markers) {
			continue
		}
		if fnmatch(name, pattern) {
			return true
		}
	}
	return false
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func isGlob(pattern string) bool { return strings.ContainsAny(pattern, "*?[") }

// namesWithoutPrefix is the model with each run of its leading <provider>/ prefixes stripped, or the
// model itself when it has none.
func namesWithoutPrefix(model, prefix string) []string {
	depth := 0
	for rest := model; strings.HasPrefix(rest, prefix); rest = rest[len(prefix):] {
		depth++
	}
	if depth == 0 {
		return []string{model}
	}
	out := make([]string, 0, depth)
	for level := 1; level <= depth; level++ {
		out = append(out, model[len(prefix)*level:])
	}
	return out
}

// literalLength is the characters a pattern matches literally: a bracket class counts as none.
func literalLength(pattern string) int {
	chars := []rune(pattern)
	n := 0
	for at := 0; at < len(chars); {
		l := tokenLen(chars[at:])
		if l == 1 && chars[at] != '*' && chars[at] != '?' {
			n++
		}
		at += l
	}
	return n
}

// tokenLen is the length of the token rest starts with: a closed bracket class or one character.
func tokenLen(rest []rune) int {
	classEnd := func(from int) int {
		for i := from; i < len(rest); i++ {
			if rest[i] == ']' {
				return i + 1
			}
		}
		return 1
	}
	switch {
	case len(rest) >= 3 && rest[0] == '[' && rest[1] == '!' && rest[2] == ']':
		return classEnd(3)
	case len(rest) >= 2 && rest[0] == '[' && rest[1] == ']':
		return classEnd(2)
	case len(rest) >= 2 && rest[0] == '[' && rest[1] == '!':
		return classEnd(2)
	case len(rest) >= 1 && rest[0] == '[':
		return classEnd(1)
	}
	return 1
}

// fnmatch is Python's fnmatch.fnmatchcase: * matches any run of characters (slashes included), ?
// any one, [seq] one of seq and [!seq] one not in it; a [ with no closing ] is literal.
func fnmatch(name, pattern string) bool {
	tokens := globTokens([]rune(pattern))
	text := []rune(name)
	// the classic backtracking match over the last star
	ti, pi := 0, 0
	star, mark := -1, 0
	for ti < len(text) {
		switch {
		case pi < len(tokens) && !tokens[pi].star && tokens[pi].matches(text[ti]):
			ti++
			pi++
		case pi < len(tokens) && tokens[pi].star:
			star, mark = pi, ti
			pi++
		case star >= 0:
			pi = star + 1
			mark++
			ti = mark
		default:
			return false
		}
	}
	for pi < len(tokens) && tokens[pi].star {
		pi++
	}
	return pi == len(tokens)
}

type globToken struct {
	star    bool
	any     bool
	char    rune
	class   bool
	negated bool
	ranges  [][2]rune
}

func (t globToken) matches(c rune) bool {
	switch {
	case t.any:
		return true
	case t.class:
		in := false
		for _, r := range t.ranges {
			if r[0] <= c && c <= r[1] {
				in = true
				break
			}
		}
		return in != t.negated
	}
	return c == t.char
}

func globTokens(p []rune) []globToken {
	var out []globToken
	for len(p) > 0 {
		first, rest := p[0], p[1:]
		switch first {
		case '*':
			out = append(out, globToken{star: true})
			p = rest
		case '?':
			out = append(out, globToken{any: true})
			p = rest
		case '[':
			end, ok := globClassEnd(rest)
			if !ok {
				out = append(out, globToken{char: '['})
				p = rest
				continue
			}
			out = append(out, globClass(rest[:end]))
			p = rest[end+1:]
		default:
			out = append(out, globToken{char: first})
			p = rest
		}
	}
	return out
}

// globClassEnd is where the ] closing a class sits after its [: a ] first, or first after a
// negating !, is a member.
func globClassEnd(after []rune) (int, bool) {
	skip := 0
	switch {
	case len(after) >= 2 && after[0] == '!' && after[1] == ']':
		skip = 2
	case len(after) >= 1 && (after[0] == '!' || after[0] == ']'):
		skip = 1
	}
	for i := skip; i < len(after); i++ {
		if after[i] == ']' {
			return i, true
		}
	}
	return 0, false
}

func globClass(body []rune) globToken {
	t := globToken{class: true}
	if len(body) > 0 && body[0] == '!' {
		t.negated, body = true, body[1:]
	}
	for len(body) > 0 {
		if len(body) >= 3 && body[1] == '-' {
			t.ranges = append(t.ranges, [2]rune{body[0], body[2]})
			body = body[3:]
			continue
		}
		t.ranges = append(t.ranges, [2]rune{body[0], body[0]})
		body = body[1:]
	}
	return t
}
