package responsesbridge

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicmsg"
)

// Model capabilities: a snapshot of the Anthropic rows of LiteLLM's model cost map
// (model_prices_and_context_window.json) and of its Claude fallback_generalizations rules, which
// cover ids the map does not list. An exact row's own value always wins; a rule with
// fill_missing_for_providers fills the keys a row leaves out, every other rule applies only to ids
// with no row.

// defaultAnthropicMaxTokens is DEFAULT_ANTHROPIC_CHAT_MAX_TOKENS, the max_tokens of a model with
// no cost-map row.
const defaultAnthropicMaxTokens = 128000

type modelRow struct {
	maxOutputTokens int
	flags           map[string]bool
}

func flags(base map[string]bool, extra map[string]bool) map[string]bool {
	out := make(map[string]bool, len(base)+len(extra))
	maps.Copy(out, base)
	maps.Copy(out, extra)
	return out
}

var (
	flags45 = map[string]bool{"supports_reasoning": true, "supports_native_structured_output": true}
	flags46 = flags(flags45, map[string]bool{
		"supports_adaptive_thinking": true, "supports_legacy_thinking": true,
		"supports_max_reasoning_effort": true, "supports_output_config": true,
	})
	flags47 = flags(flags45, map[string]bool{
		"supports_adaptive_thinking": true, "supports_sampling_params": false,
		"supports_xhigh_reasoning_effort": true, "supports_max_reasoning_effort": true, "supports_output_config": true,
	})
	flags5        = flags(flags47, map[string]bool{"supports_mid_conversation_system": true})
	flagsAlwaysOn = flags(flags5, map[string]bool{"thinking_always_on": true})
	flagsNoForce  = flags(flagsAlwaysOn, map[string]bool{"supports_forced_tool_use": false})
)

var (
	rowSonnet55 = modelRow{128000, flags(flagsNoForce, map[string]bool{"supports_between_tools_thinking": true})}
	rowHaiku55  = modelRow{128000, flags(flags5, map[string]bool{
		"supports_forced_tool_use": true, "thinking_always_on": false, "thinking_on_by_default": true,
	})}
)

var modelRows = map[string]modelRow{
	"claude-opus-latest":         {128000, flagsNoForce},
	"claude-sonnet-latest":       rowSonnet55,
	"claude-haiku-latest":        rowHaiku55,
	"claude-fable-latest":        {128000, flagsNoForce},
	"claude-haiku-4-5-20251001":  {64000, flags45},
	"claude-haiku-4-5":           {64000, flags45},
	"claude-sonnet-4-5":          {64000, flags45},
	"claude-sonnet-4-5-20250929": {64000, flags45},
	"claude-opus-4-5-20251101":   {64000, flags(flags45, map[string]bool{"supports_output_config": true})},
	"claude-opus-4-5":            {64000, flags(flags45, map[string]bool{"supports_output_config": true})},
	"claude-sonnet-4-6":          {128000, flags46},
	"claude-opus-4-6":            {128000, flags46},
	"claude-opus-4-6-20260205":   {128000, flags46},
	"claude-opus-4-7":            {128000, flags47},
	"claude-opus-4-7-20260416":   {128000, flags47},
	"claude-opus-4-8":            {128000, flags5},
	"claude-sonnet-5":            {128000, flags(flags5, map[string]bool{"thinking_on_by_default": true})},
	"claude-opus-5":              {128000, flags(flags5, map[string]bool{"thinking_on_by_default": true})},
	"claude-sonnet-5-5":          rowSonnet55,
	"claude-opus-5-5":            {128000, flagsNoForce},
	"claude-fable-5":             {128000, flagsAlwaysOn},
	"claude-fable-5-1":           {128000, flagsNoForce},
	"claude-fable-5-2":           {128000, flagsNoForce},
	"claude-mythos-5":            {128000, flagsAlwaysOn},
	"claude-mythos-5-1":          {128000, flagsNoForce},
	"claude-mythos-5-2":          {128000, flagsNoForce},
	"claude-mythos-preview":      {128000, flags(flags47, map[string]bool{"thinking_always_on": true})},
	"claude-haiku-5-5":           rowHaiku55,
}

type fallbackRule struct {
	pattern         *regexp.Regexp
	fillMissing     bool
	maxOutputTokens int
	flags           map[string]bool
}

// rulePattern compiles a cost-map rule pattern. Go's RE2 has no lookahead: `(?!\d)` becomes
// `(?:\D|$)`, which matches exactly when the lookahead would (the rules only test for a match).
// Rules match case-insensitively, like LiteLLM's.
func rulePattern(pattern string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)` + strings.ReplaceAll(pattern, `(?!\d)`, `(?:\D|$)`))
}

const (
	familyMinorPattern = `claude-[a-z]+-(?:4[-._](?:[6-9]|[1-9]\d)(?!\d)|[5-9](?!\d)(?:[-._]\d{1,2}(?!\d))?)`
	midConvPattern     = `claude-[a-z]+-(?:4[-._](?:[89]|[1-9]\d)(?!\d)|[5-9](?!\d)(?:[-._]\d{1,2}(?!\d))?)`
)

var fallbackRules = []fallbackRule{
	{
		pattern: rulePattern(`claude-[a-z]+-\d+(?:[-.]\d+)?(?:-\d{8})?`), fillMissing: true, maxOutputTokens: 64000,
		flags: map[string]bool{"supports_reasoning": true, "supports_assistant_prefill": true, "supports_tool_choice": true},
	},
	{pattern: rulePattern(familyMinorPattern), fillMissing: true, flags: map[string]bool{"supports_adaptive_thinking": true}},
	{pattern: rulePattern(`claude-[a-z]+-4[-._]6(?!\d)`), fillMissing: true, flags: map[string]bool{"supports_legacy_thinking": true}},
	{
		pattern: rulePattern(`claude-(?:fable|mythos)-`),
		flags:   map[string]bool{"thinking_always_on": true},
	},
	{pattern: rulePattern(`claude-[a-z]+-[5-9](?!\d)`), flags: map[string]bool{"thinking_on_by_default": true}},
	{pattern: rulePattern(midConvPattern), fillMissing: true, flags: map[string]bool{"supports_mid_conversation_system": true}},
}

var (
	dateSuffix     = regexp.MustCompile(`-\d{8}$`)
	dottedVersion  = regexp.MustCompile(`(\d)\.(\d)`)
	bedrockVersion = regexp.MustCompile(`-v\d+(?::\d+)?$`)
)

// modelCandidates lists the cost-map keys to try for model (LiteLLM's
// _model_map_lookup_candidates): the id itself without a provider prefix or a version suffix, with
// a dated-release suffix stripped, and with a dotted family version rewritten to hyphens.
func modelCandidates(model string) []string {
	base := model
	for _, prefix := range []string{"anthropic/", "bedrock/converse/", "bedrock/invoke/", "bedrock/", "vertex_ai/"} {
		base = strings.TrimPrefix(base, prefix)
	}
	if at := strings.LastIndex(base, "@"); at > 0 {
		base = base[:at]
	}
	base = bedrockVersion.ReplaceAllString(base, "")
	var out []string
	add := func(s string) {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, c := range []string{model, base} {
		add(c)
		add(dateSuffix.ReplaceAllString(c, ""))
		dotless := dottedVersion.ReplaceAllString(c, "$1-$2")
		add(dotless)
		add(dateSuffix.ReplaceAllString(dotless, ""))
	}
	return out
}

func modelRowFor(model string) (modelRow, bool) {
	for _, c := range modelCandidates(model) {
		if row, ok := modelRows[c]; ok {
			return row, true
		}
	}
	return modelRow{}, false
}

// capability reads the boolean capability key for model; known is false when neither a row nor
// a rule declares it.
func capability(model, key string) (value, known bool) {
	row, mapped := modelRowFor(model)
	if mapped {
		if v, ok := row.flags[key]; ok {
			return v, true
		}
	}
	for _, rule := range fallbackRules {
		if mapped && !rule.fillMissing {
			continue
		}
		if v, ok := rule.flags[key]; ok && rule.pattern.MatchString(model) {
			return v, true
		}
	}
	return false, false
}

// supports is _supports_model_capability: true only when the capability is declared true.
func supports(model, key string) bool {
	v, known := capability(model, key)
	return known && v
}

// maxOutputTokens is AnthropicConfig.get_max_tokens_for_model.
func maxOutputTokens(model string) int {
	if row, ok := modelRowFor(model); ok {
		return row.maxOutputTokens
	}
	for _, rule := range fallbackRules {
		if rule.maxOutputTokens > 0 && rule.pattern.MatchString(model) {
			return rule.maxOutputTokens
		}
	}
	return defaultAnthropicMaxTokens
}

func isAdaptiveThinkingModel(model string) bool {
	return supports(model, "supports_adaptive_thinking")
}

func isAlwaysOnThinkingModel(model string) bool {
	return supports(model, "thinking_always_on")
}

func thinksByDefault(model string) bool {
	return isAlwaysOnThinkingModel(model) || supports(model, "thinking_on_by_default")
}

// supportsSamplingParams is AnthropicModelInfo._supports_sampling_params: the map flag, else a
// name check for the families that removed sampling parameters.
func supportsSamplingParams(model string) bool {
	if v, known := capability(model, "supports_sampling_params"); known {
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

func forcedToolUseUnsupported(model string) bool {
	v, known := capability(model, "supports_forced_tool_use")
	return known && !v
}

// supportsReasoningParams reports whether thinking and reasoning_effort are among the model's
// supported OpenAI parameters.
func supportsReasoningParams(model string) bool {
	return strings.Contains(model, "claude-3-7-sonnet") || isAdaptiveThinkingModel(model) ||
		supports(model, "supports_reasoning")
}

// TakesPrefill is whether a Claude model takes a trailing assistant turn as the start of its answer
// (LiteLLM's deployment_takes_responses_prefill): a model named claude (with its provider, or the
// deployment's base model) whose deployment declares it supports an assistant prefill, else whose
// model map says so. declared is nil when the deployment does not say.
func TakesPrefill(model string, declared *bool) bool {
	if !strings.Contains(strings.ToLower(model), "claude") {
		return false
	}
	if declared != nil {
		return *declared
	}
	return supports(model, "supports_assistant_prefill")
}

// ThinkingModel is what LiteLLM's model map says of the thinking of an Anthropic model.
func ThinkingModel(model string) anthropicmsg.ThinkingModel {
	supportsEffort := func(level string) bool { return supports(model, "supports_"+level+"_reasoning_effort") }
	return anthropicmsg.ThinkingModel{
		Reasoning: supports(model, "supports_reasoning"), Adaptive: isAdaptiveThinkingModel(model),
		AlwaysOn: isAlwaysOnThinkingModel(model), OnByDefault: thinksByDefault(model),
		LegacyThinking: supports(model, "supports_legacy_thinking"),
		EffortParam: supports(model, "supports_output_config") ||
			slices.ContainsFunc([]string{"low", "minimal", "medium", "high", "xhigh", "max"}, supportsEffort),
		DisplayUpdates: true, SupportsEffort: supportsEffort,
	}
}

// MaxOutputTokens is the most tokens an Anthropic model answers with, in LiteLLM's model map.
func MaxOutputTokens(model string) int { return maxOutputTokens(model) }
