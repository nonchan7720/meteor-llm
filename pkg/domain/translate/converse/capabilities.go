package converse

import (
	"regexp"
	"slices"
	"strings"
)

// Model capabilities. LiteLLM answers each capability question from its cost map (with fallback
// rules); the answers for every Bedrock chat model id in the pinned image are snapshotted in
// capabilities_gen.go by testdata/gen/gen.py. An id with no row of its own is looked up by its base
// model (get_bedrock_base_model) and then by the probe row of its provider family.

// cmFlag is a set of capability bits (the cap* constants in capabilities_gen.go).
type cmFlag uint64

// cmRow is LiteLLM's answer for one model id: an index into cmParamLists, the capability bits and
// bedrock_output_config_effort_ceiling ("" for none).
type cmRow struct {
	params  int
	flags   cmFlag
	ceiling string
}

// cmCrossRegionPrefixes is get_bedrock_cross_region_inference_regions().
var cmCrossRegionPrefixes = []string{"global", "us", "eu", "apac", "jp", "au", "ca", "us-gov"}

var (
	cmThroughputSuffix = regexp.MustCompile(`(:\d+):\d+k$`)
	cmContextSuffix    = regexp.MustCompile(`\[\w+\]$`)
)

// cmBaseModel is get_bedrock_base_model for a model id without LiteLLM's routing prefixes.
func cmBaseModel(model string) string {
	stripped := model
	for _, rp := range []string{"bedrock/converse/", "bedrock/", "converse/"} {
		if s, ok := strings.CutPrefix(stripped, rp); ok {
			stripped = s
			break
		}
	}
	if strings.HasPrefix(stripped, "nova-2/") {
		return "amazon.nova-2-custom"
	}
	if strings.HasPrefix(stripped, "nova/") {
		return "amazon.nova-custom"
	}
	for _, prefix := range []string{"bedrock/", "chat_completions/", "converse/", "invoke/", "openai/", "mantle/", "nova-2/", "nova/"} {
		if strings.HasPrefix(model, prefix) {
			_, model, _ = strings.Cut(model, "/")
		}
	}
	if strings.Contains(strings.ToLower(model), "arn") {
		model = model[strings.LastIndex(model, "/")+1:]
	}
	model = cmThroughputSuffix.ReplaceAllString(model, "$1")
	model = cmContextSuffix.ReplaceAllString(model, "")
	region, rest, _ := strings.Cut(model, ".")
	if slices.Contains(cmCrossRegionPrefixes, region) {
		return rest
	}
	if region, rest, ok := strings.Cut(model, "/"); ok && slices.Contains(cmAllRegions, region) {
		return rest
	}
	return model
}

// cmLookup returns the capability row for a model id.
func cmLookup(model string) cmRow {
	if row, ok := cmRows[model]; ok {
		return row
	}
	base := cmBaseModel(model)
	if row, ok := cmRows[base]; ok {
		return row
	}
	for _, family := range cmUnlistedFamilies {
		if strings.HasPrefix(base, family) {
			return cmRows[family+"zz-unlisted-v1:0"]
		}
	}
	return cmRows["zz-unlisted-v1:0"]
}

func cmHas(model string, flag cmFlag) bool {
	return cmLookup(model).flags&flag != 0
}

// SupportedParams is AmazonConverseConfig.get_supported_openai_params(model): the OpenAI
// parameters LiteLLM forwards to MapParams. get_optional_params rejects any other non-default
// parameter with an UnsupportedParamsError before map_openai_params runs; the caller does that check.
func SupportedParams(model string) []string {
	return slices.Clone(cmParamLists[cmLookup(model).params])
}

// cmIsAnthropic reports whether the base model is a Claude model (base_model.startswith("anthropic")).
func cmIsAnthropic(model string) bool {
	return strings.HasPrefix(cmBaseModel(model), "anthropic")
}

var (
	cmOpenAIGPT    = regexp.MustCompile(`openai\.gpt-\d`)
	cmMinMaxTokens = regexp.MustCompile(`openai\.gpt-\d|xai\.grok-|moonshotai\.kimi-k3`)
	cmGrok         = regexp.MustCompile(`(^|[./])xai\.grok-`)
	cmGPTVersion   = regexp.MustCompile(`(^|[./])openai\.gpt-(\d{1,3})(\d?)(?:\.(\d{1,3})(\d?))?`)
)

// cmIsOpenAIGPT is _is_openai_gpt_reasoning_model.
func cmIsOpenAIGPT(model string) bool { return cmOpenAIGPT.MatchString(model) }

// cmRejectsStopSequences is bedrock_rejects_stop_sequences: Grok and OpenAI GPT 5.6 or later. The
// trailing (\d?) groups stand in for LiteLLM's (?!\d) lookaheads, which RE2 lacks.
func cmRejectsStopSequences(model string) bool {
	if cmGrok.MatchString(model) {
		return true
	}
	m := cmGPTVersion.FindStringSubmatch(model)
	if m == nil || m[3] != "" {
		return false
	}
	major := cmAtoi(m[2])
	minor := 0
	if m[4] != "" && m[5] == "" {
		minor = cmAtoi(m[4])
	}
	return major > 5 || (major == 5 && minor >= 6)
}

func cmAtoi(s string) int {
	n := 0
	for _, r := range s {
		n = n*10 + int(r-'0')
	}
	return n
}

// cmIsNova2 is _is_nova_2_model.
func cmIsNova2(model string) bool {
	m := model
	for _, rp := range []string{"bedrock/converse/", "bedrock/", "converse/"} {
		if s, ok := strings.CutPrefix(m, rp); ok {
			m = s
			break
		}
	}
	for _, p := range []string{"us.", "eu.", "apac."} {
		if s, ok := strings.CutPrefix(m, p); ok {
			m = s
			break
		}
	}
	return strings.HasPrefix(m, "amazon.nova-2-") || strings.HasPrefix(m, "nova-2/")
}

func cmIsDeepseek(model string) bool {
	return strings.Contains(model, "deepseek") || strings.Contains(cmBaseModel(model), "deepseek")
}

func cmIsDeepseekR1(model string) bool {
	return strings.Contains(model, "deepseek.r1") || strings.Contains(cmBaseModel(model), "deepseek.r1")
}

func cmIsAppProfileARN(model string) bool {
	return strings.Contains(model, ":application-inference-profile/")
}

// cmEffortOrder is _BEDROCK_OUTPUT_CONFIG_EFFORT_ORDER.
var cmEffortOrder = map[string]int{"low": 0, "medium": 1, "high": 2, "max": 3, "xhigh": 4}

// cmNormalizeEffort is normalize_bedrock_opus_output_config_effort.
func cmNormalizeEffort(model string, outputConfig map[string]any) {
	effort, _ := outputConfig["effort"].(string)
	order, ok := cmEffortOrder[effort]
	if !ok {
		return
	}
	ceiling := cmLookup(model).ceiling
	if ceiling == "" {
		return
	}
	if order > cmEffortOrder[ceiling] {
		outputConfig["effort"] = ceiling
	}
}

// cmEffortDisabled is bedrock_reasoning_effort_disabled(model, effort).
func cmEffortDisabled(model, effort string) bool {
	flag := map[string]cmFlag{
		"none": capEffortDisabledNone, "minimal": capEffortDisabledMinimal, "low": capEffortDisabledLow,
		"medium": capEffortDisabledMedium, "high": capEffortDisabledHigh, "xhigh": capEffortDisabledXhigh,
		"max": capEffortDisabledMax,
	}[effort]
	return flag != 0 && cmHas(model, flag)
}
