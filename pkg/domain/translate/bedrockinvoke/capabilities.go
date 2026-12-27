package bedrockinvoke

import (
	"regexp"
	"slices"
	"strings"
)

//go:generate ./testdata/gen/gen.sh

// capabilities are what LiteLLM's model cost map says of a Bedrock Claude model, read under the bedrock
// provider: the flags its Messages transformation asks about.
type capabilities struct {
	reasoning          bool   // supports_reasoning
	adaptive           bool   // supports_adaptive_thinking
	alwaysOn           bool   // thinking_always_on
	onByDefault        bool   // thinks_by_default: always on, or thinking_on_by_default
	legacyThinking     bool   // supports_legacy_thinking
	sampling           bool   // _supports_sampling_params
	midSystem          bool   // supports_mid_conversation_system
	effortParam        bool   // model_supports_effort_param
	outputConfig       bool   // supports_output_config, read the way the Bedrock helpers read it
	toolSearch         bool   // supports_tool_search
	perTurnControl     bool   // supports_per_turn_control
	nativeOutput       bool   // native structured output enabled
	nativeOutputOptIn  bool   // supports_bedrock_native_structured_output
	nativeOutputMapped bool   // supports_native_structured_output
	cacheTTL           bool   // supports_bedrock_prompt_cache_ttl: a price for a cache write above an hour
	efforts            uint8  // the supports_<level>_reasoning_effort flags, by effortLevels index
	ceiling            string // bedrock_output_config_effort_ceiling
}

// effortLevels are the effort levels with a supports_<level>_reasoning_effort flag.
var effortLevels = []string{"minimal", "low", "medium", "high", "xhigh", "max"}

func efforts(levels ...string) uint8 {
	var mask uint8
	for _, l := range levels {
		mask |= 1 << slices.Index(effortLevels, l)
	}
	return mask
}

func (c capabilities) supportsEffort(level string) bool {
	i := slices.Index(effortLevels, level)
	return i >= 0 && c.efforts&(1<<i) != 0
}

// throughputSuffix and contextSuffix are what strip_bedrock_throughput_suffix takes off a model id: a
// provisioned throughput tier (":0:18k") and a context window (“[1m]”).
var (
	throughputSuffix = regexp.MustCompile(`(:\d+):\d+k$`)
	contextSuffix    = regexp.MustCompile(`\[\w+\]$`)
)

// modelCapabilities are the capabilities of a Bedrock model id: those of its cost map entry when LiteLLM's
// map names it (with each cross-region inference prefix), else those its fallback rules give an id of that
// shape. An ARN is read by the model id after its last slash, as LiteLLM does.
func modelCapabilities(model string) capabilities {
	if strings.Contains(strings.ToLower(model), "arn") {
		model = model[strings.LastIndex(model, "/")+1:]
	}
	model = contextSuffix.ReplaceAllString(throughputSuffix.ReplaceAllString(model, "$1"), "")
	if i, ok := knownModels[model]; ok {
		return capabilityProfiles[i]
	}
	return fallbackCapabilities(model)
}

// fallbackCapabilities are the capabilities the fallback_generalizations rules of LiteLLM's cost map give a
// Claude id the map does not name. The rules match anywhere in the id, case-insensitively, at each
// "claude-<family>-" in it; their (?!\d) lookaheads are spelled out here, as Go's regexp has none.
func fallbackCapabilities(model string) capabilities {
	id := strings.ToLower(model)
	var c capabilities
	for i := strings.Index(id, "claude-"); i >= 0; {
		family, version, ok := claudeVersion(id[i+len("claude-"):])
		if ok {
			c.reasoning = c.reasoning || isDigit(version, 0)                   // claude-family-baseline
			c.adaptive = c.adaptive || atLeast(version, '6')                   // claude-adaptive-thinking
			c.legacyThinking = c.legacyThinking || isMinor(version, '6')       // claude-legacy-thinking
			c.onByDefault = c.onByDefault || majorFiveOrMore(version)          // claude-thinking-on-by-default
			c.midSystem = c.midSystem || atLeast(version, '8')                 // claude-mid-conversation-system
			c.toolSearch = c.toolSearch || atLeast(version, '5')               // claude-tool-search
			c.alwaysOn = c.alwaysOn || family == "fable" || family == "mythos" // claude-always-on-thinking
			c.perTurnControl = c.toolSearch                                    // the same pattern as tool search
			c.onByDefault = c.onByDefault || c.alwaysOn                        // thinks_by_default
		}
		next := strings.Index(id[i+1:], "claude-")
		if next < 0 {
			break
		}
		i += next + 1
	}
	// _supports_sampling_params: with no flag in the map, the models known to have removed them by name
	c.sampling = !slices.ContainsFunc([]string{
		"fable", "opus-4-7", "opus_4_7", "opus-4.7", "opus_4.7", "opus-4-8", "opus_4_8", "opus-4.8", "opus_4.8",
	}, func(name string) bool { return strings.Contains(id, name) })
	return c
}

// claudeVersion splits what follows "claude-" into the family ([a-z]+) and the rest after its "-".
func claudeVersion(s string) (family, version string, ok bool) {
	n := 0
	for n < len(s) && s[n] >= 'a' && s[n] <= 'z' {
		n++
	}
	if n == 0 || n == len(s) || s[n] != '-' {
		return "", "", false
	}
	return s[:n], s[n+1:], true
}

func isDigit(s string, i int) bool { return i < len(s) && s[i] >= '0' && s[i] <= '9' }

// majorFiveOrMore is [5-9](?!\d).
func majorFiveOrMore(v string) bool {
	return len(v) > 0 && v[0] >= '5' && v[0] <= '9' && !isDigit(v, 1)
}

// atLeast is 4[-._](?:[<min>-9]|[1-9]\d)(?!\d) or a major of five or more: Claude 4.<min> and later.
func atLeast(v string, minMinor byte) bool {
	if majorFiveOrMore(v) {
		return true
	}
	if len(v) < 3 || v[0] != '4' || !strings.ContainsRune("-._", rune(v[1])) {
		return false
	}
	minor := v[2:]
	if isDigit(minor, 0) && minor[0] >= minMinor && !isDigit(minor, 1) {
		return true
	}
	return isDigit(minor, 0) && minor[0] != '0' && isDigit(minor, 1) && !isDigit(minor, 2)
}

// isMinor is 4[-._]<minor>(?!\d).
func isMinor(v string, minor byte) bool {
	return len(v) >= 3 && v[0] == '4' && strings.ContainsRune("-._", rune(v[1])) && v[2] == minor && !isDigit(v, 3)
}
