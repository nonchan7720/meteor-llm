package complexityrouter

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ClassifierType is how a router picks a request's tier.
type ClassifierType string

// The classifiers meteor-llm runs: LiteLLM's weighted heuristic scorer, and Jev (classifier_type
// jev, which LiteLLM calls oss_classifier).
const (
	ClassifierHeuristic ClassifierType = "heuristic"
	ClassifierJev       ClassifierType = "oss_classifier"
)

// MaxTokensMode is how a routed request's output limit is set (max_tokens_from_tier_model).
type MaxTokensMode int

// The modes: the tier model's ceiling replaces the caller's limit (true, the default), the smaller
// of the two (clamp), or the caller's limit is kept (false).
const (
	MaxTokensFromModel MaxTokensMode = iota
	MaxTokensClamp
	MaxTokensOff
)

// TierModel is a model group of a tier's pool, with the request parameters the tier sets for it.
type TierModel struct {
	Group  string
	Params map[string]any
}

// JevConfig is how the router asks Jev (opensource_classifier_config).
type JevConfig struct {
	// DeploymentName names the model group of System One deployments (typesafe or localjev) the
	// question is sent to, through the proxy's router; empty to send it to TypeSafe directly.
	DeploymentName string
	// Model is the System One model of the direct call.
	Model string
	// APIKey and APIBase are the direct call's TypeSafe connection, empty for the environment's.
	APIKey, APIBase string
	Timeout         time.Duration
	// Instructions replace the default instructions of the tier question when set.
	Instructions string
	// Breaker skips the classifier for Cooldown after it timed out.
	Breaker  bool
	Cooldown time.Duration
}

// Config is a complexity router's configuration (complexity_router_config), validated as LiteLLM
// validates it.
type Config struct {
	Classifier ClassifierType
	Jev        *JevConfig
	// NonReasoning enables the NON_REASONING tier below SIMPLE.
	NonReasoning bool
	// Definitions are a custom tier set (tier_definitions), nil for the built-in tiers.
	Definitions []TierDefinition
	// FallbackTier is where a custom tier set routes when the classifier fails.
	FallbackTier string
	Labels       map[Tier]string
	// Pools are each tier's models, keyed as tiers is (a key need not name a tier).
	Pools        map[string][]TierModel
	DefaultModel string
	// FallbackToDefault routes to DefaultModel when the classifier fails, instead of scoring the
	// request with the heuristic (classifier_fallback default_model).
	FallbackToDefault bool
	// The conversation quoted to the classifier.
	ContextWindow, ContextBudgetChars, ContextPerTurnChars int
	ContextAssistantTurns                                  bool
	EscalationKeywords                                     []string
	Housekeeping                                           bool
	HousekeepingPatterns                                   []string
	MaxTokens                                              MaxTokensMode
	// ReturnRawModelName answers with the routed model's own name, not the router's.
	ReturnRawModelName bool
	// ReminderMarkers replace the reminder blocks stripped from a turn, nil for the client's.
	ReminderMarkers [][2]string
	Heuristic       HeuristicConfig
}

// Defaults of LiteLLM's ComplexityRouterConfig and OpenSourceClassifierConfig.
const (
	defaultContextWindow      = 3
	defaultContextBudgetChars = 8000
	defaultJevModel           = "jev-latest"
	defaultJevTimeoutMS       = 3000
	defaultBreakerCooldown    = 30 * time.Second
	maxTierDefinitions        = 8
	maxTierNameChars          = 64
	maxTierDescriptionChars   = 500
)

// defaultTiers are the tiers of a config that names none (DEFAULT_TIER_MODELS).
var defaultTiers = map[string]any{
	"SIMPLE": "gpt-4o-mini", "MEDIUM": "gpt-4o", "COMPLEX": "claude-sonnet-4-20250514", "REASONING": "claude-sonnet-4-20250514",
}

// defaultEscalationKeywords escalate a request one tier (DEFAULT_ESCALATION_KEYWORDS).
var defaultEscalationKeywords = []string{"LITELLM ESCALATE"}

// unsupported are LiteLLM's settings meteor-llm does not implement, with the value that leaves each
// off: a config that turns one on is refused rather than routed differently from LiteLLM.
var unsupported = map[string]func(v any) bool{
	"session_affinity":                 isFalse,
	"adaptive":                         isFalse,
	"stall_escalation_enabled":         isFalse,
	"enable_context_window_escalation": isFalse,
	"modality_routing":                 isFalse,
	"cache_aware_routing":              isFalse,
	"semantic_keyword_matching":        isFalse,
	"plugins":                          isEmpty,
	"keyword_tier_rules":               isEmpty,
	"custom_dimensions":                isEmpty,
	"plan_mode_min_tier":               isNull,
	"classifier_plugin":                isNull,
	"local_heuristic":                  isNull,
	"llm_v2_config":                    isNull,
	"capability_classifier_config":     isNull,
	"heuristic_first_max_tier":         isNull,
	"classification_mode":              func(v any) bool { return v == nil || v == "every_request" },
	"context_compaction":               func(v any) bool { return v == false },
}

// llmOnly are the settings LiteLLM accepts only with an LLM classifier.
var llmOnly = []string{"classification_prompt", "classification_examples"}

// ParseConfig validates raw, a deployment's complexity_router_config (nil for none), as LiteLLM
// does when it builds the router. defaultModel is the deployment's complexity_router_default_model.
func ParseConfig(raw map[string]any, defaultModel string) (*Config, error) {
	raw = maps.Clone(raw)
	if raw == nil {
		raw = map[string]any{}
	}
	if err := normalizeAliases(raw); err != nil {
		return nil, err
	}
	c := &Config{Labels: map[Tier]string{}, ContextWindow: defaultContextWindow, ContextBudgetChars: defaultContextBudgetChars,
		Housekeeping: true, EscalationKeywords: defaultEscalationKeywords}
	for _, key := range slices.Sorted(maps.Keys(unsupported)) {
		if v, ok := raw[key]; ok && !unsupported[key](v) {
			return nil, fmt.Errorf("complexity_router_config.%s is not supported by meteor-llm", key)
		}
	}
	if err := c.parseClassifier(raw); err != nil {
		return nil, err
	}
	if err := c.parseTiers(raw); err != nil {
		return nil, err
	}
	if err := c.parseOptions(raw); err != nil {
		return nil, err
	}
	h, err := ParseHeuristicConfig(raw)
	if err != nil {
		return nil, err
	}
	c.Heuristic = h
	if err := c.validate(raw); err != nil {
		return nil, err
	}
	c.DefaultModel = c.resolveDefaultModel(defaultModel, raw)
	if c.DefaultModel == "" {
		return nil, errors.New("complexity_router_default_model is required for complexity-router deployments, " +
			"or configure tiers in complexity_router_config")
	}
	if c.FallbackToDefault && c.DefaultModel == "" {
		return nil, errors.New("classifier_fallback 'default_model' requires a default model")
	}
	return c, nil
}

// normalizeAliases renames LiteLLM's aliases of the Jev classifier (normalize_classifier_config_aliases).
func normalizeAliases(raw map[string]any) error {
	if _, ok := raw["jev_classifier_config"]; ok {
		if _, both := raw["opensource_classifier_config"]; both {
			return errors.New("use only opensource_classifier_config; do not also supply jev_classifier_config")
		}
		raw["opensource_classifier_config"] = raw["jev_classifier_config"]
		delete(raw, "jev_classifier_config")
	}
	if raw["classifier_type"] == "jev" {
		raw["classifier_type"] = string(ClassifierJev)
	}
	return nil
}

func (c *Config) parseClassifier(raw map[string]any) error {
	switch t := raw["classifier_type"]; t {
	case nil, string(ClassifierHeuristic):
		c.Classifier = ClassifierHeuristic
	case string(ClassifierJev):
		c.Classifier = ClassifierJev
	case "heuristic_v2", "llm", "capability", "llm_v2", "custom", "heuristic_first", "hybrid":
		return fmt.Errorf("complexity_router_config.classifier_type %q is not supported by meteor-llm: use jev or heuristic", t)
	default:
		return errors.New("complexity_router_config.classifier_type must be one of heuristic, jev, oss_classifier")
	}
	oss, present := raw["opensource_classifier_config"]
	if present && oss != nil {
		if c.Classifier != ClassifierJev {
			return errors.New("opensource_classifier_config requires classifier_type 'jev'; otherwise it has no effect")
		}
		m, ok := oss.(map[string]any)
		if !ok {
			return errors.New("opensource_classifier_config must be a mapping")
		}
		jev, err := parseJevConfig(m)
		if err != nil {
			return err
		}
		c.Jev = jev
	} else if c.Classifier == ClassifierJev {
		return errors.New("opensource_classifier_config is required when classifier_type is 'jev'")
	}
	if c.Classifier != ClassifierJev {
		for _, key := range llmOnly {
			if v, ok := raw[key]; ok && v != nil {
				return fmt.Errorf("%s requires an LLM classifier, got classifier_type %q", key, c.Classifier)
			}
		}
	}
	return nil
}

var jevConfigKeys = []string{"deployment_name", "provider", "model", "api_key", "api_base", "timeout_ms", "instructions",
	"circuit_breaker_enabled", "circuit_breaker_cooldown_seconds"}

// parseJevConfig validates opensource_classifier_config (OpenSourceClassifierConfig).
func parseJevConfig(m map[string]any) (*JevConfig, error) {
	for k := range m {
		if !slices.Contains(jevConfigKeys, k) {
			return nil, fmt.Errorf("opensource_classifier_config has a name that is not a setting of the classifier (%s)", strings.Join(jevConfigKeys, ", "))
		}
	}
	j := &JevConfig{Model: defaultJevModel, Timeout: defaultJevTimeoutMS * time.Millisecond, Breaker: true, Cooldown: defaultBreakerCooldown}
	switch p := m["provider"]; p {
	case nil, "jev", "typesafe":
	case "laya", "bespoke", "databricks":
		return nil, fmt.Errorf("opensource_classifier_config.provider %q is not supported by meteor-llm: use jev (TypeSafe), "+
			"or deployment_name for a typesafe or localjev deployment", p)
	default:
		return nil, errors.New("opensource_classifier_config.provider must be jev")
	}
	var err error
	str := func(key string) (string, bool) {
		v, ok := m[key]
		if !ok || v == nil || err != nil {
			return "", false
		}
		s, isStr := v.(string)
		if !isStr {
			err = fmt.Errorf("opensource_classifier_config.%s must be a string", key)
			return "", false
		}
		return s, true
	}
	name, hasName := str("deployment_name")
	if model, ok := str("model"); ok {
		j.Model = model
	}
	key, hasKey := str("api_key")
	base, hasBase := str("api_base")
	instructions, hasInstructions := str("instructions")
	if err != nil {
		return nil, err
	}
	if hasName && trimPySpace(name) == "" {
		return nil, errors.New("opensource_classifier_config.deployment_name must not be empty")
	}
	if hasKey && trimPySpace(key) == "" {
		return nil, errors.New("opensource_classifier_config.api_key must be non-empty; omit it to use the provider environment key")
	}
	if hasInstructions && trimPySpace(instructions) == "" {
		return nil, errors.New("opensource_classifier_config.instructions must be non-empty; omit it to use the default")
	}
	if v, ok := m["timeout_ms"]; ok && v != nil {
		ms, isInt := laxInt(v)
		if !isInt || ms < 1 {
			return nil, errors.New("opensource_classifier_config.timeout_ms must be an integer of at least 1")
		}
		j.Timeout = time.Duration(ms) * time.Millisecond
	}
	if v, ok := m["circuit_breaker_enabled"]; ok && v != nil {
		b, isBool := laxBool(v)
		if !isBool {
			return nil, errors.New("opensource_classifier_config.circuit_breaker_enabled must be a boolean")
		}
		j.Breaker = b
	}
	if v, ok := m["circuit_breaker_cooldown_seconds"]; ok && v != nil {
		s, isNum := laxFloat(v)
		if !isNum || s <= 0 {
			return nil, errors.New("opensource_classifier_config.circuit_breaker_cooldown_seconds must be a number greater than 0")
		}
		j.Cooldown = time.Duration(s * float64(time.Second))
	}
	if hasName {
		if hasKey || hasBase {
			return nil, errors.New("opensource_classifier_config.deployment_name uses the deployment connection; omit api_key and api_base")
		}
		j.DeploymentName = name
	} else if hasBase && !hasKey {
		// the environment's key is only ever sent to the environment's base
		return nil, errors.New("opensource_classifier_config.api_base requires opensource_classifier_config.api_key: " +
			"TYPESAFE_API_KEY is only sent to TYPESAFE_API_BASE or https://api.typesafe.ai")
	}
	j.APIKey, j.APIBase, j.Instructions = key, base, instructions
	return j, nil
}

// parseTiers reads tiers (a model, a pool of models, or models with parameters per tier) and the
// tier set: tier_definitions, fallback_tier, enable_non_reasoning_tier, tier_labels.
func (c *Config) parseTiers(raw map[string]any) error {
	tiers := defaultTiers
	if v, ok := raw["tiers"]; ok {
		m, isMap := v.(map[string]any)
		if !isMap {
			return errors.New("complexity_router_config.tiers must be a mapping of tiers to models")
		}
		tiers = m
	}
	c.Pools = map[string][]TierModel{}
	for name, v := range tiers {
		pool, err := parsePool(name, v)
		if err != nil {
			return err
		}
		c.Pools[name] = pool
	}
	if v, ok := raw["enable_non_reasoning_tier"]; ok && v != nil {
		b, isBool := laxBool(v)
		if !isBool {
			return errors.New("complexity_router_config.enable_non_reasoning_tier must be a boolean")
		}
		c.NonReasoning = b
	}
	if v, ok := raw["tier_definitions"]; ok && v != nil {
		defs, err := parseDefinitions(v)
		if err != nil {
			return err
		}
		c.Definitions = defs
	}
	if v, ok := raw["fallback_tier"]; ok && v != nil {
		s, isStr := v.(string)
		if !isStr {
			return errors.New("complexity_router_config.fallback_tier must be a string")
		}
		c.FallbackTier = s
	}
	if v, ok := raw["tier_labels"]; ok && v != nil {
		if err := c.parseLabels(v); err != nil {
			return err
		}
	}
	return nil
}

// parsePool is a tier's models: a model group, a list of them, or entries of a model group and its
// request parameters, mixed in a list (_normalize_tier_entries).
func parsePool(tier string, v any) ([]TierModel, error) {
	entries, isList := v.([]any)
	if !isList {
		entries = []any{v}
	}
	pool := make([]TierModel, 0, len(entries))
	seen := map[string]bool{}
	for _, e := range entries {
		var m TierModel
		switch e := e.(type) {
		case string:
			m.Group = e
		case map[string]any:
			name, ok := e["model_name"].(string)
			if !ok {
				return nil, errors.New("complexity_router_config.tiers: a tier's entry needs a model_name")
			}
			m.Group = name
			for k := range e {
				if k != "model_name" && k != "litellm_params" {
					return nil, errors.New("complexity_router_config.tiers: a tier's entry has only model_name and litellm_params")
				}
			}
			if p, ok := e["litellm_params"]; ok && p != nil {
				params, isMap := p.(map[string]any)
				if !isMap {
					return nil, errors.New("complexity_router_config.tiers: the litellm_params of a tier's entry must be a mapping")
				}
				m.Params = params
			}
		default:
			return nil, errors.New("complexity_router_config.tiers: a tier's entry must be a model group or a mapping with model_name")
		}
		if seen[m.Group] {
			return nil, errors.New("complexity_router_config.tiers: a tier contains duplicate model_name values; each pool entry needs distinct parameters")
		}
		seen[m.Group] = true
		pool = append(pool, m)
	}
	return pool, nil
}

func parseDefinitions(v any) ([]TierDefinition, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, errors.New("complexity_router_config.tier_definitions must be a list")
	}
	defs := []TierDefinition{}
	for _, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			return nil, errors.New("tier_definitions entries must be mappings with a name")
		}
		name, _ := m["name"].(string)
		name = trimPySpace(name)
		desc, _ := m["description"].(string)
		desc = trimPySpace(desc)
		switch {
		case name == "":
			return nil, errors.New("tier_definitions entries must have a non-empty name")
		case len([]rune(name)) > maxTierNameChars:
			return nil, fmt.Errorf("a tier_definitions name exceeds %d characters", maxTierNameChars)
		case len([]rune(desc)) > maxTierDescriptionChars:
			return nil, fmt.Errorf("a tier_definitions description exceeds %d characters", maxTierDescriptionChars)
		case strings.ContainsAny(name+desc, "\r\n"):
			return nil, errors.New("a tier_definitions entry must not contain newlines; the rubric renders one line per tier")
		}
		if _, builtIn := builtInTier(strings.ToUpper(name)); desc == "" && !builtIn {
			return nil, errors.New("a tier_definitions entry must have a description: only the built-in tiers " +
				"(NON_REASONING, SIMPLE, MEDIUM, COMPLEX, REASONING) carry one the rubric can inherit")
		}
		defs = append(defs, TierDefinition{Name: name, Description: desc})
	}
	return defs, nil
}

// parseLabels reads tier_labels: display names of built-in tiers, distinct and naming no other tier.
func (c *Config) parseLabels(v any) error {
	m, ok := v.(map[string]any)
	if !ok {
		return errors.New("complexity_router_config.tier_labels must be a mapping of tiers to labels")
	}
	for k, l := range m {
		t, ok := builtInTier(k)
		if !ok {
			return errors.New("tier_labels: a name is not a built-in tier")
		}
		s, ok := l.(string)
		if !ok {
			return fmt.Errorf("tier_labels: the label of %s must be a string", k)
		}
		c.Labels[t] = s
	}
	var blank []string
	for _, t := range builtInTiers {
		if l, ok := c.Labels[t]; ok && trimPySpace(l) == "" {
			blank = append(blank, string(t))
		}
	}
	if blank != nil {
		return fmt.Errorf("tier_labels values must be non-empty; blank labels for tiers: %s", strings.Join(blank, ", "))
	}
	byFold := map[string]Tier{}
	for _, t := range builtInTiers {
		l, ok := c.Labels[t]
		if !ok {
			continue
		}
		f := casefold(trimPySpace(l))
		for _, other := range builtInTiers {
			if other != t && casefold(string(other)) == f {
				return fmt.Errorf("tier_labels values must not reuse another tier's canonical name: the label of %s does", t)
			}
		}
		if prev, dup := byFold[f]; dup {
			return fmt.Errorf("tier_labels values must be unique across tiers; shared labels for: %s and %s", prev, t)
		}
		byFold[f] = t
	}
	return nil
}

// parseOptions reads the remaining settings of the router.
func (c *Config) parseOptions(raw map[string]any) error {
	var err error
	intOpt := func(key string, dst *int, minimum int) {
		v, ok := raw[key]
		if !ok || v == nil || err != nil {
			return
		}
		n, isInt := laxInt(v)
		if !isInt || n < minimum {
			err = fmt.Errorf("complexity_router_config.%s must be an integer of at least %d", key, minimum)
			return
		}
		*dst = n
	}
	boolOpt := func(key string, dst *bool) {
		v, ok := raw[key]
		if !ok || v == nil || err != nil {
			return
		}
		b, isBool := laxBool(v)
		if !isBool {
			err = fmt.Errorf("complexity_router_config.%s must be a boolean", key)
			return
		}
		*dst = b
	}
	// stringsOpt reads strings looked for in a prompt, without the space around them; blank ones are
	// dropped, as an empty string is in every prompt (_normalize_escalation_keywords,
	// _normalize_housekeeping_patterns).
	stringsOpt := func(key string) ([]string, bool) {
		v, ok := raw[key]
		if !ok || v == nil || err != nil {
			return nil, false
		}
		list, isList := v.([]any)
		if !isList {
			err = fmt.Errorf("complexity_router_config.%s must be a list of strings", key)
			return nil, false
		}
		out := make([]string, 0, len(list))
		for _, e := range list {
			s, isStr := e.(string)
			if !isStr {
				err = fmt.Errorf("complexity_router_config.%s must be a list of strings", key)
				return nil, false
			}
			if s = trimPySpace(s); s != "" {
				out = append(out, s)
			}
		}
		return out, true
	}
	intOpt("classifier_context_window_size", &c.ContextWindow, 0)
	intOpt("classifier_context_budget_chars", &c.ContextBudgetChars, 0)
	intOpt("classifier_context_per_turn_chars", &c.ContextPerTurnChars, 1)
	boolOpt("classifier_context_include_assistant_turns", &c.ContextAssistantTurns)
	boolOpt("route_housekeeping_to_cheapest_tier", &c.Housekeeping)
	boolOpt("return_raw_model_name", &c.ReturnRawModelName)
	if kw, ok := stringsOpt("escalation_keywords"); ok {
		c.EscalationKeywords = kw
	}
	if p, ok := stringsOpt("housekeeping_patterns"); ok {
		c.HousekeepingPatterns = p
	}
	if err != nil {
		return err
	}
	switch v := raw["classifier_fallback"]; v {
	case nil, "heuristic":
	case "default_model":
		c.FallbackToDefault = true
	default:
		return fmt.Errorf("complexity_router_config.classifier_fallback must be heuristic or default_model; got %v", v)
	}
	if v, ok := raw["max_tokens_from_tier_model"]; ok && v != nil {
		if v == "clamp" {
			c.MaxTokens = MaxTokensClamp
		} else if b, isBool := laxBool(v); !isBool {
			return errors.New(`complexity_router_config.max_tokens_from_tier_model must be true, false or "clamp"`)
		} else if !b {
			c.MaxTokens = MaxTokensOff
		}
	}
	if v, ok := raw["reminder_markers"]; ok && v != nil {
		markers, err := parseMarkers(v)
		if err != nil {
			return err
		}
		c.ReminderMarkers = markers
	}
	if v, ok := raw["default_model"]; ok && v != nil {
		s, isStr := v.(string)
		if !isStr {
			return errors.New("complexity_router_config.default_model must be a string")
		}
		c.DefaultModel = s
	}
	return nil
}

// parseMarkers reads reminder_markers: the open and close delimiters of the blocks a turn's text is
// read without, matched in lowercase.
func parseMarkers(v any) ([][2]string, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, errors.New("complexity_router_config.reminder_markers must be a list of {open, close}")
	}
	out := [][2]string{}
	for _, e := range list {
		var open, closing string
		switch e := e.(type) {
		case map[string]any:
			open, _ = e["open"].(string)
			closing, _ = e["close"].(string)
		case []any:
			if len(e) == 2 {
				open, _ = e[0].(string)
				closing, _ = e[1].(string)
			}
		}
		open, closing = strings.ToLower(trimPySpace(open)), strings.ToLower(trimPySpace(closing))
		if open == "" || closing == "" {
			return nil, errors.New("complexity_router_config.reminder_markers entries need a non-empty open and close")
		}
		out = append(out, [2]string{open, closing})
	}
	return out, nil
}

// validate checks the settings against each other, as LiteLLM's model validators do.
func (c *Config) validate(raw map[string]any) error {
	if err := c.validateMisplaced(); err != nil {
		return err
	}
	if c.Definitions == nil {
		if c.FallbackTier != "" {
			return errors.New("fallback_tier requires tier_definitions")
		}
		if !c.NonReasoning {
			if _, ok := c.Pools[string(TierNonReasoning)]; ok {
				return errors.New("tiers names NON_REASONING but enable_non_reasoning_tier is false, so no request can route there")
			}
		} else {
			if c.Classifier != ClassifierJev {
				return errors.New("enable_non_reasoning_tier requires classifier_type 'jev': the heuristic scorer only produces the tiers from SIMPLE up")
			}
			if len(c.Pools[string(TierNonReasoning)]) == 0 {
				return errors.New("enable_non_reasoning_tier requires tiers to map NON_REASONING to at least one model")
			}
		}
		if c.Classifier == ClassifierJev {
			for _, key := range llmOnly {
				if v, ok := raw[key]; ok && v != nil {
					return fmt.Errorf("%s requires an LLM classifier, got classifier_type 'jev'", key)
				}
			}
		}
		return nil
	}
	return c.validateDefinitions(raw)
}

// validateMisplaced refuses router settings written in a tier entry's parameters, which would be sent
// to the provider as unknown fields.
func (c *Config) validateMisplaced() error {
	var misplaced []string
	for _, tier := range slices.Sorted(maps.Keys(c.Pools)) {
		for _, m := range c.Pools[tier] {
			for _, k := range slices.Sorted(maps.Keys(m.Params)) {
				if routerSettings[k] {
					misplaced = append(misplaced, tier+"."+k)
				}
			}
		}
	}
	if misplaced != nil {
		return fmt.Errorf("tier entries carry complexity_router_config settings in their litellm_params: %s; "+
			"set these on complexity_router_config itself", strings.Join(misplaced, ", "))
	}
	return nil
}

func (c *Config) validateDefinitions(raw map[string]any) error {
	names := c.tierNames()
	if len(names) < 2 || len(names) > maxTierDefinitions {
		return fmt.Errorf("tier_definitions must define between 2 and %d tiers, got %d", maxTierDefinitions, len(names))
	}
	seen := map[string]bool{}
	for _, n := range names {
		if seen[casefold(n)] {
			return fmt.Errorf("tier_definitions names must be unique (case-insensitive): %s", n)
		}
		seen[casefold(n)] = true
	}
	if c.Classifier != ClassifierJev {
		return errors.New("tier_definitions requires classifier_type 'jev': the heuristic scorer only produces the built-in tiers")
	}
	if c.NonReasoning {
		return errors.New("enable_non_reasoning_tier cannot be combined with tier_definitions")
	}
	var conflicts []string
	if v, ok := raw["escalation_keywords"]; ok && v != nil && len(c.EscalationKeywords) > 0 {
		conflicts = append(conflicts, "escalation_keywords cannot be combined with tier_definitions: it relies on the built-in tier severity order")
	}
	if c.FallbackToDefault {
		conflicts = append(conflicts, "classifier_fallback 'default_model' cannot be combined with tier_definitions: fallback_tier "+
			"is where a custom-tier router routes when the classifier fails")
	}
	if len(c.Labels) > 0 {
		conflicts = append(conflicts, "tier_labels cannot be combined with tier_definitions: name the tiers directly in tier_definitions")
	}
	if conflicts != nil {
		return errors.New(strings.Join(conflicts, "; "))
	}
	defined := map[string]bool{}
	for _, n := range names {
		defined[n] = true
	}
	var missing, unknown, empty []string
	for _, n := range names {
		if _, ok := c.Pools[n]; !ok {
			missing = append(missing, n)
		} else if len(c.Pools[n]) == 0 {
			empty = append(empty, n)
		}
	}
	for k := range c.Pools {
		if !defined[k] {
			unknown = append(unknown, k)
		}
	}
	switch {
	case missing != nil:
		slices.Sort(missing)
		return fmt.Errorf("tiers must map every defined tier to a model; missing: %s", strings.Join(missing, ", "))
	case unknown != nil:
		slices.Sort(unknown)
		return fmt.Errorf("tiers keys must be defined in tier_definitions; unknown: %s", strings.Join(unknown, ", "))
	case empty != nil:
		slices.Sort(empty)
		return fmt.Errorf("tiers must map every defined tier to at least one model; empty: %s", strings.Join(empty, ", "))
	case c.FallbackTier == "":
		return errors.New("fallback_tier is required with tier_definitions: it is where requests route when the classifier fails")
	case !defined[c.FallbackTier]:
		return fmt.Errorf("fallback_tier %q is not one of the defined tiers: %s", c.FallbackTier, strings.Join(names, ", "))
	}
	// a custom tier set never escalates (escalation needs the built-in severity order)
	c.EscalationKeywords = nil
	return nil
}

// resolveDefaultModel is where a request with no ask, or a failed classifier under
// classifier_fallback default_model, routes: the deployment's complexity_router_default_model, the
// config's default_model, else the first model of the fallback tier, MEDIUM or SIMPLE
// (resolve_default_model).
func (c *Config) resolveDefaultModel(deployment string, raw map[string]any) string {
	if deployment != "" {
		return deployment
	}
	if c.DefaultModel != "" {
		return c.DefaultModel
	}
	for _, name := range []string{c.FallbackTier, string(TierMedium), string(TierSimple)} {
		if name == "" {
			continue
		}
		if pool := c.Pools[name]; len(pool) > 0 {
			return pool[0].Group
		}
	}
	return ""
}

// routerSettings are the fields of complexity_router_config, which a tier entry's parameters must not hold.
var routerSettings = map[string]bool{
	"tiers": true, "tier_model_configs": true, "enable_non_reasoning_tier": true, "tier_definitions": true, "fallback_tier": true,
	"classification_prompt": true, "classification_examples": true, "tier_labels": true, "tier_boundaries": true,
	"reasoning_override_min_score": true, "token_thresholds": true, "dimension_weights": true, "custom_dimensions": true,
	"code_keywords": true, "reasoning_keywords": true, "technical_keywords": true, "custom_technical_keywords": true,
	"simple_keywords": true, "default_model": true, "return_raw_model_name": true, "classifier_type": true,
	"local_heuristic": true, "classifier_llm_config": true, "capability_classifier_config": true,
	"opensource_classifier_config": true, "jev_classifier_config": true, "heuristic_first_max_tier": true,
	"heuristic_first_max_context_tokens": true, "hybrid_boundary_margin": true, "classifier_plugin": true,
	"classifier_plugin_timeout_ms": true, "classifier_fallback": true, "classifier_context_window_size": true,
	"classifier_context_budget_chars": true, "classifier_context_per_turn_chars": true,
	"classifier_context_include_assistant_turns": true, "adaptive": true, "adaptive_weights": true,
	"tier_distance_penalty": true, "adaptive_eligible": true, "escalation_keywords": true, "keyword_tier_rules": true,
	"stall_escalation_enabled": true, "stall_escalation_window": true, "stall_escalation_repeat_threshold": true,
	"plan_mode_min_tier": true, "plan_mode_patterns": true, "max_tokens_from_tier_model": true,
	"route_housekeeping_to_cheapest_tier": true, "housekeeping_patterns": true, "context_compaction": true,
	"enable_context_window_escalation": true, "context_window_escalation_buffer": true, "modality_routing": true,
	"modality_pin_override": true, "semantic_keyword_matching": true, "embedding_model": true, "match_threshold": true,
	"classification_mode": true, "cache_aware_routing": true, "cache_aware_routing_output_tokens": true,
	"cache_aware_routing_timeout_ms": true, "session_affinity": true, "deployment_affinity": true,
	"session_affinity_ttl_seconds": true, "conversation_header": true, "plugins": true, "reminder_markers": true,
	"llm_v2_config": true, "heuristic_v2_artifact": true, "heuristic_v2_success_threshold": true,
}

func isFalse(v any) bool {
	b, ok := laxBool(v)
	return v == nil || (ok && !b)
}

func isEmpty(v any) bool {
	switch v := v.(type) {
	case nil:
		return true
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

func isNull(v any) bool { return v == nil }

// laxBool is v as pydantic's lax bool reads it.
func laxBool(v any) (bool, bool) {
	switch v := v.(type) {
	case bool:
		return v, true
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "on", "t", "true", "y", "yes":
			return true, true
		case "0", "off", "f", "false", "n", "no":
			return false, true
		}
	default:
		if n, ok := laxInt(v); ok && (n == 0 || n == 1) {
			return n == 1, true
		}
	}
	return false, false
}

// laxInt is v as pydantic's lax int reads it: an integer, a float without a fraction or a numeric string.
func laxInt(v any) (int, bool) {
	switch v := v.(type) {
	case bool:
		return 0, false
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		return n, err == nil
	}
	f, ok := laxFloat(v)
	if !ok || f != math.Trunc(f) || math.Abs(f) > 1<<53 {
		return 0, false
	}
	return int(f), true
}

func laxFloat(v any) (float64, bool) {
	switch v := v.(type) {
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case uint64:
		return float64(v), true
	case float64:
		return v, !math.IsNaN(v) && !math.IsInf(v, 0)
	case interface{ Float64() (float64, error) }:
		f, err := v.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}
