package cost

import (
	"encoding/json"
	"maps"
	"math"
	"strings"
)

// API is the API a response is in.
type API int

const (
	// ResponsesAPI is OpenAI's Responses API.
	ResponsesAPI API = iota
	// MessagesAPI is Anthropic's Messages API.
	MessagesAPI
	// ChatAPI is OpenAI's Chat Completions API.
	ChatAPI
)

// Billed is what a response bills: its usage, how it was served, and the model it names.
type Billed struct {
	Usage Usage
	// ServedTier is the service tier the response says it was served at, if it says.
	ServedTier string
	Speed      string
	Geo        string
	// Model is the model the response names.
	Model string
	// reported is the usage's cost field, as the provider stated it.
	reported any
}

// ReportedCost is the cost the provider states on the usage (usage.cost): a number, or an object
// with its total under total_cost (LiteLLM's provider_reported_usage_cost); false when it states
// none that is finite and not negative.
func (b Billed) ReportedCost() (float64, bool) {
	v := b.reported
	if m, ok := v.(map[string]any); ok {
		v = m["total_cost"]
	}
	var f float64
	switch n := v.(type) {
	case json.Number:
		var err error
		if f, err = n.Float64(); err != nil {
			return 0, false
		}
	case float64:
		f = n
	case int:
		f = float64(n)
	case int64:
		f = float64(n)
	default:
		return 0, false
	}
	return f, !math.IsInf(f, 0) && !math.IsNaN(f) && f >= 0
}

// Bill reads what the response (in the API's format, assembled for a stream) bills, as LiteLLM's
// completion_cost reads a response's usage (Anthropic's calculate_usage, the Responses API's
// transform_response_api_usage_to_chat_usage, then billed_usage). ok is false when it reports no
// usage.
func Bill(api API, resp map[string]any) (Billed, bool) {
	usage, isMap := resp["usage"].(map[string]any)
	if !isMap {
		return Billed{}, false
	}
	b := Billed{Model: str(resp["model"]), reported: usage["cost"]}
	b.ServedTier = str(resp["service_tier"])
	if b.ServedTier == "" {
		b.ServedTier = str(usage["service_tier"])
	}
	if api == MessagesAPI {
		b.Usage = messagesUsage(usage)
		b.Speed, b.Geo = str(usage["speed"]), str(usage["inference_geo"])
		if b.Usage.WebSearches == 0 {
			b.Usage.WebSearches = webSearchRequests(usage)
		}
		return b, true
	}
	if api == ChatAPI {
		b.Usage = chatUsage(usage)
		b.Usage.WebSearches = webSearchRequests(usage)
		return b, true
	}
	b.Usage = responsesUsage(usage)
	b.Usage.WebSearches = webSearchCalls(resp)
	return b, true
}

// BillableTier is the tier a call is billed at (LiteLLM's billable_tier): the tier the provider says
// it served when that is a priced tier, none when it says the base tier, else the tier asked for
// (auto asks for none).
func BillableTier(requested, served string) Tier {
	switch s := strings.ToLower(served); s {
	case "flex", "balanced", "priority", "fast", "ultrafast":
		return TierNamed(s)
	case "default", "standard":
		return Standard
	}
	if strings.EqualFold(requested, "auto") {
		return Standard
	}
	return TierNamed(requested)
}

// billableTierName is the name of the tier BillableTier picks, as LiteLLM logs it: the tier the
// provider says it served when that is a priced tier, none when it says the base tier or the call
// asked for auto, else the tier asked for.
func billableTierName(requested, served string) string {
	switch s := strings.ToLower(served); s {
	case "flex", "balanced", "priority", "fast", "ultrafast":
		return s
	case "default", "standard":
		return ""
	}
	if strings.EqualFold(requested, "auto") {
		return ""
	}
	return requested
}

// messagesUsage is an Anthropic usage as LiteLLM bills it: the prompt is the input with the cache
// read and written (summed over a compaction's iterations), the writes split by lifetime, and the
// thinking tokens the usage reports billed as reasoning.
func messagesUsage(usage map[string]any) Usage {
	input, output := count(usage["input_tokens"]), count(usage["output_tokens"])
	var read, write int64
	var w5m, w1h int64
	detailed := false
	iterations, _ := usage["iterations"].([]any)
	if len(iterations) > 0 {
		input, output = 0, 0
		var breakdowns bool
		for _, it := range iterations {
			m, _ := it.(map[string]any)
			input += count(m["input_tokens"])
			output += count(m["output_tokens"])
			write += count(m["cache_creation_input_tokens"])
			read += count(m["cache_read_input_tokens"])
			if c, ok := m["cache_creation"].(map[string]any); ok {
				breakdowns = true
				w5m += count(c["ephemeral_5m_input_tokens"])
				w1h += count(c["ephemeral_1h_input_tokens"])
			}
		}
		if breakdowns {
			detailed = true
			w5m += max(write-w5m-w1h, 0)
		}
	} else {
		write, read = count(usage["cache_creation_input_tokens"]), count(usage["cache_read_input_tokens"])
	}
	if c, ok := usage["cache_creation"].(map[string]any); ok && !detailed {
		detailed = true
		w5m, w1h = count(c["ephemeral_5m_input_tokens"]), count(c["ephemeral_1h_input_tokens"])
	}
	prompt := input + write + read
	u := Usage{PromptTokens: prompt, CacheRead: read, Output: output}
	// the text tokens are the input; a prompt of nothing but the cache bills no text
	u.Text = input
	if input == 0 {
		u.Text = max(prompt-read-write, 0)
	}
	if detailed {
		unattributed := max(write-w5m-w1h, 0)
		u.CacheWrite, u.CacheWrite1h = unattributed+w5m, w1h
		u.Lifetimes = &Lifetimes{M5: w5m, H1: w1h}
	} else {
		u.CacheWrite = write
	}
	thinking, reported := thinkingTokens(usage, iterations)
	if reported {
		r := min(max(thinking, 0), output)
		u.Reasoning, u.Output = r, output-r
	}
	return u
}

// thinkingTokens is the thinking tokens the usage reports (output_tokens_details.thinking_tokens,
// summed over the iterations when each reports them).
func thinkingTokens(usage map[string]any, iterations []any) (int64, bool) {
	of := func(m map[string]any) (int64, bool) {
		d, ok := m["output_tokens_details"].(map[string]any)
		if !ok {
			return 0, false
		}
		v, ok := d["thinking_tokens"]
		if !ok || v == nil {
			return 0, false
		}
		n, ok := integer(v)
		return n, ok
	}
	if len(iterations) > 0 {
		var sum int64
		all := true
		for _, it := range iterations {
			m, _ := it.(map[string]any)
			n, ok := of(m)
			if !ok {
				all = false
				break
			}
			sum += n
		}
		if all {
			return sum, true
		}
	}
	return of(usage)
}

// webSearchRequests is server_tool_use.web_search_requests.
func webSearchRequests(usage map[string]any) int64 {
	stu, _ := usage["server_tool_use"].(map[string]any)
	return count(stu["web_search_requests"])
}

// responsesUsage is a Responses API usage as LiteLLM bills it (transform_response_api_usage_to_chat_usage,
// then billed_usage): the input split into what was read from the cache (by modality: text, audio,
// image), written to it (by lifetime) and read fresh (by modality), with the overlap between the
// cached and the per-modality counts taken out; the output split by modality, the reasoning tokens
// apart from the text. A response's usage is read as a Responses API usage: the realtime API's
// input_token_details and output_token_details are not read, as LiteLLM reads none for a response.
func responsesUsage(usage map[string]any) Usage {
	input, output := count(usage["input_tokens"]), count(usage["output_tokens"])
	u := Usage{PromptTokens: input, Text: input, Output: output}
	if d, ok := usage["input_tokens_details"].(map[string]any); ok {
		promptDetails(&u, d, input)
	}
	if d, ok := usage["output_tokens_details"].(map[string]any); ok {
		completionDetails(&u, d, output)
	}
	return u
}

// chatUsage is a Chat Completions usage as LiteLLM bills it (its Usage): the prompt split by its
// prompt_tokens_details, and the cache an answer translated from another API reports beside them
// (cache_read_input_tokens, cache_creation_input_tokens: LiteLLM's _cache_read_input_tokens and
// _cache_creation_input_tokens), the output by its completion_tokens_details.
func chatUsage(usage map[string]any) Usage {
	input, output := count(usage["prompt_tokens"]), count(usage["completion_tokens"])
	u := Usage{PromptTokens: input, Text: input, Output: output}
	d := map[string]any{}
	if pd, ok := usage["prompt_tokens_details"].(map[string]any); ok {
		maps.Copy(d, pd)
	}
	if count(d["cached_tokens"]) == 0 && count(usage["cache_read_input_tokens"]) > 0 {
		d["cached_tokens"] = usage["cache_read_input_tokens"]
	}
	if count(d["cache_write_tokens"]) == 0 && count(d["cache_creation_tokens"]) == 0 {
		d["cache_creation_tokens"] = usage["cache_creation_input_tokens"]
	}
	promptDetails(&u, d, input)
	if cd, ok := usage["completion_tokens_details"].(map[string]any); ok {
		completionDetails(&u, cd, output)
	}
	return u
}

// promptDetails splits the prompt by its input_tokens_details (LiteLLM's _billed_prompt_tokens and
// billed_usage).
func promptDetails(u *Usage, d map[string]any, prompt int64) {
	hit := count(d["cached_tokens"])
	creation := count(d["cache_write_tokens"])
	if creation == 0 {
		creation = count(d["cache_creation_tokens"])
	}
	cached, _ := d["cached_tokens_details"].(map[string]any)
	cachedAudio := min(count(cached["audio_tokens"]), hit)
	cachedText := min(count(cached["text_tokens"]), hit-cachedAudio)
	cachedImage := min(count(cached["image_tokens"]), hit-cachedAudio-cachedText)
	text := max(count(d["text_tokens"])-cachedText, 0)
	audio := max(count(d["audio_tokens"])-cachedAudio, 0)
	image := max(count(d["image_tokens"])-cachedImage, 0)
	video := count(d["video_tokens"])
	if total := text + hit + audio + creation + image + video; (hit > 0 || creation > 0) && total > prompt {
		// the modalities overlap the cache: each bills only what the cache did not cover
		budget := max(prompt-hit-creation, 0)
		audio = min(audio, budget)
		image = min(image, budget-audio)
		video = min(video, budget-audio-image)
		text = budget - audio - image - video
	} else if text == 0 {
		text = max(prompt-hit-audio-creation-image-video, 0)
	}
	u.Text, u.Audio, u.Image, u.Video = text, audio, image, video
	u.CacheRead = cachedText + max(hit-(cachedText+cachedAudio+cachedImage), 0)
	u.CacheReadAudio, u.CacheReadImage = cachedAudio, cachedImage
	u.ExplicitCacheRead = d["cache_type"] == "ephemeral" && hit > 0

	// OpenAI splits the writes into 30 minute and 12 hour ones
	var m30, h12 int64
	if wd, ok := d["cache_write_tokens_details"].(map[string]any); ok {
		n30, has30 := integer(wd["ttl_30m_tokens"])
		n12, has12 := integer(wd["ttl_12h_tokens"])
		if has30 || has12 {
			m30, h12 = max(n30, 0), max(n12, 0)
			u.Lifetimes = &Lifetimes{M30: m30, H12: h12}
		}
	}
	u.CacheWrite = max(creation-m30-h12, 0) + m30
	u.CacheWrite12h = h12
}

// completionDetails splits the output by its output_tokens_details (LiteLLM's
// _billed_completion_tokens): the text tokens it reports (less the reasoning tokens nested in them),
// else what the other modalities and the reasoning leave.
func completionDetails(u *Usage, d map[string]any, output int64) {
	detail := func(key string) int64 {
		n, _ := integer(d[key])
		return n
	}
	reasoningTokens := detail("reasoning_tokens")
	audio, image, video := detail("audio_tokens"), detail("image_tokens"), detail("video_tokens")
	other := audio + image + video
	var text int64
	if reported, ok := integer(d["text_tokens"]); ok {
		// the Responses transform takes the nested reasoning out, and the cost calculator again
		text = withoutNestedReasoning(output, reported, reasoningTokens, other)
	}
	text = withoutNestedReasoning(output, text, reasoningTokens, other)
	if text == 0 {
		text = output
		if all := reasoningTokens + other; all > 0 {
			text = max(0, output-all)
		}
	}
	u.Output = max(text, 0)
	u.Reasoning = max(reasoningTokens, 0)
	u.OutputAudio, u.OutputImage, u.OutputVideo = max(audio, 0), max(image, 0), max(video, 0)
}

// withoutNestedReasoning is the text tokens less the reasoning tokens a provider counted in them too
// (LiteLLM's text_tokens_without_nested_reasoning).
func withoutNestedReasoning(output, text, reasoningTokens, other int64) int64 {
	nested := min(reasoningTokens, text, max(text+reasoningTokens+other-output, 0))
	return text - nested
}

// webSearchCalls is the web searches a Responses response ran: its web_search_call items.
func webSearchCalls(resp map[string]any) int64 {
	output, _ := resp["output"].([]any)
	var n int64
	for _, it := range output {
		if item, _ := it.(map[string]any); item["type"] == "web_search_call" {
			n++
		}
	}
	return n
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// count is a token count; anything else (null, a negative count) is none.
func count(v any) int64 {
	n, ok := integer(v)
	if !ok || n < 0 {
		return 0
	}
	return n
}

func integer(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, true
		}
		f, err := n.Float64()
		return int64(f), err == nil
	case float64:
		return int64(n), true
	case int:
		return int64(n), true
	case int64:
		return n, true
	}
	return 0, false
}
