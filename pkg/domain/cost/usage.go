package cost

import (
	"encoding/json"
	"strings"
)

// API is the API a response is in.
type API int

const (
	// ResponsesAPI is OpenAI's Responses API.
	ResponsesAPI API = iota
	// MessagesAPI is Anthropic's Messages API.
	MessagesAPI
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
	b := Billed{Model: str(resp["model"])}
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

// responsesUsage is a Responses API usage as LiteLLM bills it: the cached input read from the cache
// and the written (cache_write_tokens, by lifetime), the rest of the input as text; the reasoning
// tokens apart from the rest of the output.
func responsesUsage(usage map[string]any) Usage {
	input, output := count(usage["input_tokens"]), count(usage["output_tokens"])
	u := Usage{PromptTokens: input, Text: input, Output: output}
	if d, ok := usage["input_tokens_details"].(map[string]any); ok {
		cached := count(d["cached_tokens"])
		write := count(d["cache_write_tokens"])
		var w30m, w12h int64
		lifetimes := false
		if wd, ok := d["cache_write_tokens_details"].(map[string]any); ok {
			_, has30 := wd["ttl_30m_tokens"]
			_, has12 := wd["ttl_12h_tokens"]
			lifetimes = has30 && wd["ttl_30m_tokens"] != nil || has12 && wd["ttl_12h_tokens"] != nil
			w30m, w12h = count(wd["ttl_30m_tokens"]), count(wd["ttl_12h_tokens"])
		}
		text := count(d["text_tokens"])
		audio, image, video := count(d["audio_tokens"]), count(d["image_tokens"]), count(d["video_tokens"])
		u.CacheRead = cached
		total := text + cached + audio + write + image + video
		switch {
		case (cached > 0 || write > 0) && total > input:
			u.Text = max(input-cached-write, 0)
		case text == 0:
			u.Text = max(input-cached-audio-write-image-video, 0)
		default:
			u.Text = text
		}
		if lifetimes {
			u.CacheWrite = max(write-w30m-w12h, 0) + w30m
			u.CacheWrite12h = w12h
		} else {
			u.CacheWrite = write
		}
	}
	if d, ok := usage["output_tokens_details"].(map[string]any); ok {
		r := count(d["reasoning_tokens"])
		other := count(d["audio_tokens"]) + count(d["image_tokens"]) + count(d["video_tokens"])
		var text int64
		if v, ok := d["text_tokens"]; ok && v != nil {
			reported := count(v)
			nested := min(r, reported, max(reported+r+other-output, 0))
			text = reported - nested
		}
		if text == 0 {
			text = output
			if r+other > 0 {
				text = max(0, output-r-other)
			}
		}
		u.Output, u.Reasoning = text, r
	}
	return u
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
