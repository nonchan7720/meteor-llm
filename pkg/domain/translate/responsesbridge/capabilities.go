package responsesbridge

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Model capabilities: a snapshot of the Anthropic rows of LiteLLM's model cost map
// (model_prices_and_context_window.json) and of its Claude fallback_generalizations rules, which
// cover ids the map does not list. An exact row's own value always wins; a rule with
// fill_missing_for_providers fills the keys a row leaves out, every other rule applies only to ids
// with no row.

// rbDefaultAnthropicMaxTokens is DEFAULT_ANTHROPIC_CHAT_MAX_TOKENS, the max_tokens of a model with
// no cost-map row.
const rbDefaultAnthropicMaxTokens = 128000

type rbModelRow struct {
	maxOutputTokens int
	flags           map[string]bool
}

func rbFlags(base map[string]bool, extra map[string]bool) map[string]bool {
	out := make(map[string]bool, len(base)+len(extra))
	maps.Copy(out, base)
	maps.Copy(out, extra)
	return out
}

var (
	rbFlags45 = map[string]bool{"supports_reasoning": true, "supports_native_structured_output": true}
	rbFlags46 = rbFlags(rbFlags45, map[string]bool{
		"supports_adaptive_thinking": true, "supports_legacy_thinking": true,
		"supports_max_reasoning_effort": true, "supports_output_config": true,
	})
	rbFlags47 = rbFlags(rbFlags45, map[string]bool{
		"supports_adaptive_thinking": true, "supports_sampling_params": false,
		"supports_xhigh_reasoning_effort": true, "supports_max_reasoning_effort": true, "supports_output_config": true,
	})
	rbFlags5        = rbFlags(rbFlags47, map[string]bool{"supports_mid_conversation_system": true})
	rbFlagsAlwaysOn = rbFlags(rbFlags5, map[string]bool{"thinking_always_on": true})
	rbFlagsNoForce  = rbFlags(rbFlagsAlwaysOn, map[string]bool{"supports_forced_tool_use": false})
)

var rbModelRows = map[string]rbModelRow{
	"claude-haiku-4-5-20251001":  {64000, rbFlags45},
	"claude-haiku-4-5":           {64000, rbFlags45},
	"claude-sonnet-4-5":          {64000, rbFlags45},
	"claude-sonnet-4-5-20250929": {64000, rbFlags45},
	"claude-opus-4-5-20251101":   {64000, rbFlags(rbFlags45, map[string]bool{"supports_output_config": true})},
	"claude-opus-4-5":            {64000, rbFlags(rbFlags45, map[string]bool{"supports_output_config": true})},
	"claude-sonnet-4-6":          {128000, rbFlags46},
	"claude-opus-4-6":            {128000, rbFlags46},
	"claude-opus-4-6-20260205":   {128000, rbFlags46},
	"claude-opus-4-7":            {128000, rbFlags47},
	"claude-opus-4-7-20260416":   {128000, rbFlags47},
	"claude-opus-4-8":            {128000, rbFlags5},
	"claude-sonnet-5":            {128000, rbFlags(rbFlags5, map[string]bool{"thinking_on_by_default": true})},
	"claude-opus-5":              {128000, rbFlags(rbFlags5, map[string]bool{"thinking_on_by_default": true})},
	"claude-sonnet-5-5":          {128000, rbFlags(rbFlagsNoForce, map[string]bool{"supports_between_tools_thinking": true})},
	"claude-opus-5-5":            {128000, rbFlagsNoForce},
	"claude-fable-5":             {128000, rbFlagsAlwaysOn},
	"claude-fable-5-1":           {128000, rbFlagsNoForce},
	"claude-fable-5-2":           {128000, rbFlagsNoForce},
	"claude-mythos-5":            {128000, rbFlagsAlwaysOn},
	"claude-mythos-5-1":          {128000, rbFlagsNoForce},
	"claude-mythos-5-2":          {128000, rbFlagsNoForce},
	"claude-mythos-preview":      {128000, rbFlags(rbFlags47, map[string]bool{"thinking_always_on": true})},
	"claude-haiku-5-5": {128000, rbFlags(rbFlags5, map[string]bool{
		"supports_forced_tool_use": true, "thinking_always_on": false, "thinking_on_by_default": true,
	})},
}

type rbFallbackRule struct {
	pattern         *regexp.Regexp
	fillMissing     bool
	maxOutputTokens int
	flags           map[string]bool
}

// rbRulePattern compiles a cost-map rule pattern. Go's RE2 has no lookahead: `(?!\d)` becomes
// `(?:\D|$)`, which matches exactly when the lookahead would (the rules only test for a match).
// Rules match case-insensitively, like LiteLLM's.
func rbRulePattern(pattern string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)` + strings.ReplaceAll(pattern, `(?!\d)`, `(?:\D|$)`))
}

const (
	rbFamilyMinorPattern = `claude-[a-z]+-(?:4[-._](?:[6-9]|[1-9]\d)(?!\d)|[5-9](?!\d)(?:[-._]\d{1,2}(?!\d))?)`
	rbMidConvPattern     = `claude-[a-z]+-(?:4[-._](?:[89]|[1-9]\d)(?!\d)|[5-9](?!\d)(?:[-._]\d{1,2}(?!\d))?)`
)

var rbFallbackRules = []rbFallbackRule{
	{
		pattern: rbRulePattern(`claude-[a-z]+-\d+(?:[-.]\d+)?(?:-\d{8})?`), fillMissing: true, maxOutputTokens: 64000,
		flags: map[string]bool{"supports_reasoning": true, "supports_assistant_prefill": true, "supports_tool_choice": true},
	},
	{pattern: rbRulePattern(rbFamilyMinorPattern), fillMissing: true, flags: map[string]bool{"supports_adaptive_thinking": true}},
	{pattern: rbRulePattern(`claude-[a-z]+-4[-._]6(?!\d)`), fillMissing: true, flags: map[string]bool{"supports_legacy_thinking": true}},
	{
		pattern: rbRulePattern(`claude-(?:fable|mythos)-|claude-(?:opus|sonnet)-(?:5[-._](?:[5-9]|[1-9]\d)|[6-9])(?!\d)`),
		flags:   map[string]bool{"thinking_always_on": true},
	},
	{
		pattern: rbRulePattern(`claude-sonnet-(?:5[-._](?:[5-9]|[1-9]\d)|[6-9])(?!\d)`),
		flags:   map[string]bool{"supports_between_tools_thinking": true},
	},
	{pattern: rbRulePattern(`claude-[a-z]+-[5-9](?!\d)`), flags: map[string]bool{"thinking_on_by_default": true}},
	{
		pattern: rbRulePattern(`claude-[a-z]+-[5-9](?!\d)`),
		flags:   map[string]bool{"supports_xhigh_reasoning_effort": true, "supports_none_reasoning_effort": false},
	},
	{pattern: rbRulePattern(rbMidConvPattern), fillMissing: true, flags: map[string]bool{"supports_mid_conversation_system": true}},
}

var (
	rbDateSuffix     = regexp.MustCompile(`-\d{8}$`)
	rbDottedVersion  = regexp.MustCompile(`(\d)\.(\d)`)
	rbBedrockVersion = regexp.MustCompile(`-v\d+(?::\d+)?$`)
)

// rbModelCandidates lists the cost-map keys to try for model (LiteLLM's
// _model_map_lookup_candidates): the id itself without a provider prefix or a version suffix, with
// a dated-release suffix stripped, and with a dotted family version rewritten to hyphens.
func rbModelCandidates(model string) []string {
	base := model
	for _, prefix := range []string{"anthropic/", "bedrock/converse/", "bedrock/invoke/", "bedrock/", "vertex_ai/"} {
		base = strings.TrimPrefix(base, prefix)
	}
	if at := strings.LastIndex(base, "@"); at > 0 {
		base = base[:at]
	}
	base = rbBedrockVersion.ReplaceAllString(base, "")
	var out []string
	add := func(s string) {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, c := range []string{model, base} {
		add(c)
		add(rbDateSuffix.ReplaceAllString(c, ""))
		dotless := rbDottedVersion.ReplaceAllString(c, "$1-$2")
		add(dotless)
		add(rbDateSuffix.ReplaceAllString(dotless, ""))
	}
	return out
}

func rbModelRowFor(model string) (rbModelRow, bool) {
	for _, c := range rbModelCandidates(model) {
		if row, ok := rbModelRows[c]; ok {
			return row, true
		}
	}
	return rbModelRow{}, false
}

// rbCapability reads the boolean capability key for model; known is false when neither a row nor
// a rule declares it.
func rbCapability(model, key string) (value, known bool) {
	row, mapped := rbModelRowFor(model)
	if mapped {
		if v, ok := row.flags[key]; ok {
			return v, true
		}
	}
	for _, rule := range rbFallbackRules {
		if mapped && !rule.fillMissing {
			continue
		}
		if v, ok := rule.flags[key]; ok && rule.pattern.MatchString(model) {
			return v, true
		}
	}
	return false, false
}

// rbSupports is _supports_model_capability: true only when the capability is declared true.
func rbSupports(model, key string) bool {
	v, known := rbCapability(model, key)
	return known && v
}

// rbMaxOutputTokens is AnthropicConfig.get_max_tokens_for_model.
func rbMaxOutputTokens(model string) int {
	if row, ok := rbModelRowFor(model); ok {
		return row.maxOutputTokens
	}
	for _, rule := range rbFallbackRules {
		if rule.maxOutputTokens > 0 && rule.pattern.MatchString(model) {
			return rule.maxOutputTokens
		}
	}
	return rbDefaultAnthropicMaxTokens
}

func rbIsAdaptiveThinkingModel(model string) bool {
	return rbSupports(model, "supports_adaptive_thinking")
}

func rbIsAlwaysOnThinkingModel(model string) bool {
	return rbSupports(model, "thinking_always_on")
}

func rbThinksByDefault(model string) bool {
	return rbIsAlwaysOnThinkingModel(model) || rbSupports(model, "thinking_on_by_default")
}

// rbSupportsSamplingParams is AnthropicModelInfo._supports_sampling_params: the map flag, else a
// name check for the families that removed sampling parameters.
func rbSupportsSamplingParams(model string) bool {
	if v, known := rbCapability(model, "supports_sampling_params"); known {
		return v
	}
	lower := strings.ToLower(model)
	for _, family := range []string{
		"fable", "opus-4-7", "opus_4_7", "opus-4.7", "opus_4.7", "opus-4-8", "opus_4_8", "opus-4.8", "opus_4.8",
	} {
		if strings.Contains(lower, family) {
			return false
		}
	}
	return true
}

func rbForcedToolUseUnsupported(model string) bool {
	v, known := rbCapability(model, "supports_forced_tool_use")
	return known && !v
}

// rbSupportsReasoningParams reports whether thinking and reasoning_effort are among the model's
// supported OpenAI parameters.
func rbSupportsReasoningParams(model string) bool {
	return strings.Contains(model, "claude-3-7-sonnet") || rbIsAdaptiveThinkingModel(model) ||
		rbSupports(model, "supports_reasoning")
}
