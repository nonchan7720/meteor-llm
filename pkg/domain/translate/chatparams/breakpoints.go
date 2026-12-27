package chatparams

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// The marks of the prompt cache a Chat Completions message carries: OpenAI's prompt_cache_breakpoint
// and Anthropic's cache_control (LiteLLM's prompt_cache_breakpoint_utils).

// breakpointBlockTypes are OPENAI_PROMPT_CACHE_BREAKPOINT_BLOCK_TYPES: the content parts a
// prompt_cache_breakpoint goes on.
var breakpointBlockTypes = []string{"text", "image", "image_url", "file", "input_audio", "input_text", "input_image", "input_file"}

// acceptsBreakpoint is _accepts_prompt_cache_breakpoint.
func acceptsBreakpoint(p any) bool {
	part, ok := p.(map[string]any)
	if !ok {
		return false
	}
	t, _ := part["type"].(string)
	return slices.Contains(breakpointBlockTypes, t)
}

// explicitBreakpoint is PromptCacheBreakpoint(mode="explicit"), the breakpoint of any cache_control
// mark (default_ttl_prompt_cache_breakpoint_for).
func explicitBreakpoint() map[string]any { return map[string]any{"mode": "explicit"} }

// withBreakpoint is with_prompt_cache_breakpoint: a breakpoint the block already has wins.
func withBreakpoint(block map[string]any, marker any) map[string]any {
	if marker == nil || block["prompt_cache_breakpoint"] != nil {
		return block
	}
	out := maps.Clone(block)
	out["prompt_cache_breakpoint"] = marker
	return out
}

// CacheControlAsBreakpoints is AnthropicCacheControlHook.cache_control_as_prompt_cache_breakpoints:
// every cache_control on a message other than an assistant one, or on its content parts, becomes a
// prompt_cache_breakpoint; the message's own mark goes on its last part that takes one (its text,
// when the content is a string).
func CacheControlAsBreakpoints(m map[string]any) map[string]any {
	if m["role"] == "assistant" {
		return m
	}
	if parts, ok := jsonvalue.Array(m["content"]); ok {
		renamed := make([]any, len(parts))
		for i, p := range parts {
			renamed[i] = p
			if part, ok := p.(map[string]any); ok && acceptsBreakpoint(p) && part["cache_control"] != nil {
				renamed[i] = withBreakpoint(without(part, "cache_control"), explicitBreakpoint())
			}
		}
		m = maps.Clone(m)
		m["content"] = renamed
	}
	if m["cache_control"] == nil {
		return m
	}
	switch content := m["content"].(type) {
	case string:
		m = maps.Clone(m)
		m["content"] = []any{map[string]any{"type": "text", "text": content, "prompt_cache_breakpoint": explicitBreakpoint()}}
	case []any:
		for i := len(content) - 1; i >= 0; i-- {
			if acceptsBreakpoint(content[i]) {
				content[i] = withBreakpoint(content[i].(map[string]any), explicitBreakpoint())
				break
			}
		}
	}
	return m
}

// BreakpointsForWire is chat_completion_prompt_cache_breakpoints_for_wire: under drop_params,
// each content part's prompt_cache_breakpoint cut down to ChatCompletionPromptCacheBreakpoint's
// shape ({"mode": "explicit"}), and left out when its mode is no explicit one.
func BreakpointsForWire(m map[string]any, drop bool) map[string]any {
	parts, ok := jsonvalue.Array(m["content"])
	if !drop || !ok {
		return m
	}
	out := make([]any, len(parts))
	for i, p := range parts {
		out[i] = p
		part, ok := p.(map[string]any)
		if !ok {
			continue
		}
		marker, present := part["prompt_cache_breakpoint"]
		if !present || marker == nil {
			continue
		}
		part = without(part, "prompt_cache_breakpoint")
		if fields, ok := marker.(map[string]any); ok && fields["mode"] == "explicit" {
			part["prompt_cache_breakpoint"] = explicitBreakpoint()
		}
		out[i] = part
	}
	m = maps.Clone(m)
	m["content"] = out
	return m
}

// WithoutBreakpoints is without_prompt_cache_breakpoints: a message or tool without its own
// prompt_cache_breakpoint, its content parts', its tool calls' and its function's.
func WithoutBreakpoints(block map[string]any) map[string]any {
	out := make(map[string]any, len(block))
	for k, v := range block {
		switch k {
		case "prompt_cache_breakpoint":
			continue
		case "content", "tool_calls":
			if list, ok := v.([]any); ok {
				stripped := make([]any, len(list))
				for i, item := range list {
					stripped[i] = item
					if fields, ok := item.(map[string]any); ok {
						stripped[i] = without(fields, "prompt_cache_breakpoint")
					}
				}
				v = stripped
			}
		case "function":
			if fields, ok := v.(map[string]any); ok {
				v = without(fields, "prompt_cache_breakpoint")
			}
		}
		out[k] = v
	}
	return out
}

func without(m map[string]any, key string) map[string]any {
	out := maps.Clone(m)
	delete(out, key)
	return out
}

var (
	oSeriesName   = regexp.MustCompile(`^o\d+(?:-|$)`)
	fineTunedName = regexp.MustCompile(`^ft:([^:]+)`)
	gptVersion    = regexp.MustCompile(`^gpt-(\d+)(?:\.(\d+)|-(\d+[a-z]?))?`)
)

// NamedBreakpointSupport is whether the name of a model the cost map does not know says that it reads
// prompt_cache_breakpoint: a GPT of 5.6 and later does, an older one and the o-series do not, a
// fine-tuned model is known only not to, and another name says nothing (nil).
func NamedBreakpointSupport(model string) *bool {
	bare := model[strings.LastIndexByte(model, '/')+1:]
	if m := fineTunedName.FindStringSubmatch(bare); m != nil {
		if named := namedSupport(m[1]); named != nil && !*named {
			return named
		}
		return nil
	}
	return namedSupport(bare)
}

func namedSupport(bare string) *bool {
	bare = strings.ToLower(bare)
	if oSeriesName.MatchString(bare) {
		return new(false)
	}
	m := gptVersion.FindStringSubmatch(bare)
	if m == nil {
		return nil
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		major = 1 << 30
	}
	minor := m[2]
	// gpt-5-6 is 5.6, where gpt-4-0613 (a date) and gpt-4-32k name no minor version
	if d := m[3]; len(d) == 1 || len(d) == 2 && d[0] != '0' && d[1] <= '9' {
		minor = d
	}
	n, _ := strconv.Atoi(minor)
	return new(major > 5 || major == 5 && n >= 6)
}
