package cost

import (
	"strconv"
	"strings"
)

// Tier is the service tier a call is billed at (LiteLLM's ServiceTier).
type Tier int

const (
	Standard Tier = iota
	Priority
	Flex
	Ultrafast
	Balanced
)

// TierNamed is the tier a service_tier name bills at: "fast" is billed as priority, an unknown name
// (default, auto, standard, ...) at the standard rates (LiteLLM's service_tier_named).
func TierNamed(name string) Tier {
	switch strings.ToLower(name) {
	case "flex":
		return Flex
	case "balanced":
		return Balanced
	case "priority", "fast":
		return Priority
	case "ultrafast":
		return Ultrafast
	}
	return Standard
}

// meter is what a price is per (LiteLLM's Meter), for the tokens this package prices.
type meter int

const (
	textInput meter = iota
	audioInput
	imageInput
	videoInput
	textOutput
	audioOutput
	imageOutput
	videoOutput
	reasoning
	cacheRead
	explicitCacheRead
	audioCacheRead
	imageCacheRead
	cacheWrite
	cacheWrite1h
	cacheWrite12h
)

// when is the condition a price applies under: the service tier, and the prompt size above which it
// applies (0 for the base band).
type when struct {
	tier Tier
	band int64
}

type priceKey struct {
	m meter
	w when
}

// parseKey reads a flat price key of the cost map (input_cost_per_token_above_200k_tokens_priority,
// cache_creation_input_token_cost_above_1hr, ...), as LiteLLM's FlatKey::parse does for the token
// meters priced here. Batch and decisions prices, and the meters not priced here, are not read.
func parseKey(key string) (priceKey, bool) {
	rest, tier, ok := splitTier(key)
	if !ok {
		return priceKey{}, false
	}
	base, band, ok := splitAbove(rest)
	if !ok {
		return priceKey{}, false
	}
	m, ok := meters[base]
	if !ok {
		return priceKey{}, false
	}
	return priceKey{m: m, w: when{tier: tier, band: band}}, true
}

var meters = map[string]meter{
	"input_cost_per_token":                       textInput,
	"input_cost_per_audio_token":                 audioInput,
	"input_cost_per_image_token":                 imageInput,
	"input_cost_per_video_token":                 videoInput,
	"output_cost_per_token":                      textOutput,
	"output_cost_per_audio_token":                audioOutput,
	"output_cost_per_image_token":                imageOutput,
	"output_cost_per_video_token":                videoOutput,
	"output_cost_per_reasoning_token":            reasoning,
	"cache_read_input_token_cost":                cacheRead,
	"explicit_cache_read_input_token_cost":       explicitCacheRead,
	"cache_read_input_audio_token_cost":          audioCacheRead,
	"cache_read_input_image_token_cost":          imageCacheRead,
	"cache_creation_input_token_cost":            cacheWrite,
	"cache_creation_input_token_cost_above_1hr":  cacheWrite1h,
	"cache_creation_input_token_cost_above_12hr": cacheWrite12h,
}

// splitTier splits off a service tier suffix; ok is false for the batch and decisions routes.
func splitTier(key string) (string, Tier, bool) {
	head, suffix, found := strings.CutLast(key, "_")
	if !found {
		return key, Standard, true
	}
	switch suffix {
	case "priority":
		return head, Priority, true
	case "flex":
		return head, Flex, true
	case "ultrafast":
		return head, Ultrafast, true
	case "balanced":
		return head, Balanced, true
	case "batches", "decisions":
		return "", Standard, false
	}
	return key, Standard, true
}

// splitAbove splits off an _above_<n>_tokens (or _above_<n>k_tokens) band; the cache lifetimes
// (_above_1hr, _above_12hr) are part of the meter.
func splitAbove(key string) (string, int64, bool) {
	head, tail, found := strings.CutLast(key, "_above_")
	if !found {
		return key, 0, true
	}
	if tail == "1hr" || tail == "12hr" {
		return key, 0, true
	}
	if thousands, ok := strings.CutSuffix(tail, "k_tokens"); ok {
		n, ok := digits(thousands)
		return head, n * 1000, ok && n > 0
	}
	if tokens, ok := strings.CutSuffix(tail, "_tokens"); ok {
		n, ok := digits(tokens)
		return head, n, ok
	}
	return "", 0, false
}

func digits(s string) (int64, bool) {
	if s == "" {
		return 0, false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil
}
