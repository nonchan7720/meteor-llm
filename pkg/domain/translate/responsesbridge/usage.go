package responsesbridge

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// Token usage: Anthropic's usage object as LiteLLM's chat usage (AnthropicConfig.calculate_usage),
// then as a Responses API usage (transform_chat_completion_usage_to_responses_usage).

// chatUsage is the part of LiteLLM's Usage that the Responses usage reads.
type chatUsage struct {
	promptTokens     int64
	completionTokens int64
	cacheRead        int64
	cacheCreation    int64
	// undetailed is whether the usage does not detail the prompt's tokens, unsplit whether it does not
	// the completion's.
	undetailed, unsplit bool
	// reasoningTokens is nil when the split between thinking and text is unknown.
	reasoningTokens *int64
	textTokens      *int64
}

// usageCount is `int(value)` for an int or float count, else 0 (None, a string, ...).
func usageCount(v any) int64 {
	if f, ok := jsonvalue.Float(v); ok && !math.IsInf(f, 0) && !math.IsNaN(f) {
		return int64(f)
	}
	return 0
}

// iterationTokens is _iteration_tokens: a positive finite count, else 0.
func iterationTokens(iteration map[string]any, key string) int64 {
	if f, ok := jsonvalue.Float(iteration[key]); ok && f > 0 && !math.IsInf(f, 0) {
		return int64(f)
	}
	return 0
}

// thinkingTokens reads output_tokens_details.thinking_tokens as pydantic's lax int would.
func thinkingTokens(usage map[string]any) (int64, bool) {
	details, ok := jsonvalue.Object(usage["output_tokens_details"])
	if !ok {
		return 0, false
	}
	v := details["thinking_tokens"]
	if s, isStr := v.(string); isStr {
		i, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		return i, err == nil
	}
	if _, isBool := v.(bool); isBool {
		return 0, false
	}
	return jsonvalue.Integer(v)
}

// estimatedTokens approximates LiteLLM's tokenizer count of visible reasoning text.
func estimatedTokens(text string) int64 {
	return int64((utf8.RuneCountInString(text) + 3) / 4)
}

func isAdvisorIteration(v any) bool {
	it, ok := jsonvalue.Object(v)
	if !ok || it["type"] != "advisor_message" {
		return false
	}
	_, named := jsonvalue.Text(it["model"])
	return named
}

// calculateUsage is AnthropicConfig.calculate_usage.
func calculateUsage(usage map[string]any, reasoningContent *string, content []any) chatUsage {
	u := chatUsage{
		promptTokens:     usageCount(usage["input_tokens"]),
		completionTokens: usageCount(usage["output_tokens"]),
	}
	var iterations []map[string]any
	if reported, ok := jsonvalue.Array(usage["iterations"]); ok {
		for _, it := range reported {
			if !isAdvisorIteration(it) {
				m, _ := jsonvalue.Object(it)
				iterations = append(iterations, m)
			}
		}
	}
	if len(iterations) > 0 {
		u.promptTokens, u.completionTokens = 0, 0
		for _, it := range iterations {
			u.promptTokens += iterationTokens(it, "input_tokens")
			u.completionTokens += iterationTokens(it, "output_tokens")
			u.cacheCreation += iterationTokens(it, "cache_creation_input_tokens")
			u.cacheRead += iterationTokens(it, "cache_read_input_tokens")
		}
	} else {
		if v := usage["cache_creation_input_tokens"]; v != nil {
			u.cacheCreation = usageCount(v)
		}
		if v := usage["cache_read_input_tokens"]; v != nil {
			u.cacheRead = usageCount(v)
		}
	}
	u.promptTokens += u.cacheCreation + u.cacheRead

	reported, known := int64(0), false
	if len(iterations) > 0 {
		all := true
		for _, it := range iterations {
			n, ok := thinkingTokens(it)
			all = all && ok
			reported += n
		}
		known = all
	}
	if !known {
		reported, known = thinkingTokens(usage)
	}
	setSplit := func(reasoning int64) {
		text := u.completionTokens - reasoning
		u.reasoningTokens, u.textTokens = &reasoning, &text
	}
	switch {
	case known:
		setSplit(min(max(0, reported), u.completionTokens))
	case reasoningContent != nil && *reasoningContent != "":
		setSplit(max(0, min(estimatedTokens(*reasoningContent), u.completionTokens)))
	case hasThinkingBlock(content):
	default:
		setSplit(0)
	}
	return u
}

func hasThinkingBlock(content []any) bool {
	for _, b := range content {
		if block, ok := jsonvalue.Object(b); ok && (block["type"] == "thinking" || block["type"] == "redacted_thinking") {
			return true
		}
	}
	return false
}

// responsesUsage is transform_chat_completion_usage_to_responses_usage. Fields LiteLLM leaves as
// null are left out.
func responsesUsage(u *chatUsage) map[string]any {
	if u == nil {
		return map[string]any{"input_tokens": int64(0), "output_tokens": int64(0), "total_tokens": int64(0)}
	}
	output := map[string]any{"reasoning_tokens": int64(0)}
	if u.reasoningTokens != nil {
		output["reasoning_tokens"] = *u.reasoningTokens
	}
	if u.textTokens != nil {
		output["text_tokens"] = *u.textTokens
	}
	usage := map[string]any{
		"input_tokens":  u.promptTokens,
		"output_tokens": u.completionTokens,
		"total_tokens":  u.promptTokens + u.completionTokens,
	}
	if !u.unsplit {
		usage["output_tokens_details"] = output
	}
	if !u.undetailed {
		usage["input_tokens_details"] = map[string]any{
			"cached_tokens":      u.cacheRead,
			"text_tokens":        u.promptTokens - u.cacheRead - u.cacheCreation,
			"cache_write_tokens": u.cacheCreation,
		}
	}
	return usage
}
