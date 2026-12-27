package cost

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/dlclark/regexp2/v2"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// modelInfo is what LiteLLM's get_model_info reads to resolve a model's context window and mode:
// every row of its model cost map (of every provider, as a model group may be named after any
// model) cut down to litellm_provider, mode, max_input_tokens and max_output_tokens, with the
// fallback generalization rules and the provider lists get_llm_provider infers a provider from.
// testdata/gen/modelinfo.py (run by scripts/cost-map.sh, mise run gen:cost) writes it.
//
//go:embed model_info_gen.json
var modelInfo []byte

// The fields of a row get_model_info resolves and the /v1/models listing reads.
const (
	fieldProvider  = "litellm_provider"
	fieldMode      = "mode"
	fieldMaxInput  = "max_input_tokens"
	fieldMaxOutput = "max_output_tokens"
)

var rowFields = [...]string{fieldProvider, fieldMode, fieldMaxInput, fieldMaxOutput}

type modelInfoData struct {
	Rows                 map[string][4]any `json:"rows"`
	Aliases              map[string]string `json:"aliases"`
	Providers            []string          `json:"providers"`
	ProvidersInModelList []string          `json:"providers_in_model_list"`
	ProviderEnum         []string          `json:"provider_enum"`
	JSONProviders        []string          `json:"json_providers"`
	Known                map[string]string `json:"known"`
	RoutingRules         []struct {
		Pattern  string `json:"pattern"`
		Provider string `json:"provider"`
	} `json:"routing_rules"`
	CapabilityRules []struct {
		Pattern                 string         `json:"pattern"`
		ModelInfo               map[string]any `json:"model_info"`
		FillMissingForProviders []string       `json:"fill_missing_for_providers"`
	} `json:"capability_rules"`
	AzureLLMs        map[string]string `json:"azure_llms"`
	AzureNonOpenAI   []string          `json:"azure_non_openai"`
	CohereChatModels []string          `json:"cohere_chat_models"`
	AI21ChatModels   []string          `json:"ai21_chat_models"`
	MantleRegions    []string          `json:"mantle_regions"`
	Fireworks        struct {
		RouterShortNames   []string `json:"router_short_names"`
		Firerouter         string   `json:"firerouter"`
		AzureFoundryPrefix string   `json:"azure_foundry_prefix"`
	} `json:"fireworks"`
}

// infoTables are the parts of modelInfo no registration changes.
type infoTables struct {
	aliases                                                map[string]string
	providers, providersInModelList, providerEnum, jsonSet map[string]bool
	known                                                  map[string]string
	routing                                                []routingRule
	capability                                             []capabilityRule
	azureLLMs                                              map[string]string
	azureNonOpenAI, cohereChat, ai21Chat, mantleRegions    map[string]bool
	fireworksRouters                                       map[string]bool
	firerouter, fireworksFoundry                           string
}

// a routing rule decides the provider of a model name no list names
type routingRule struct {
	pattern  *regexp2.Regexp
	provider string
}

// a capability rule describes the models it matches that the map does not (fallback_generalizations.py)
type capabilityRule struct {
	pattern *regexp2.Regexp
	info    map[string]any
	// fillFor are the providers whose rows the rule also fills the fields they leave out of
	fillFor map[string]bool
}

func (r capabilityRule) matches(model string) bool {
	ok, err := r.pattern.MatchString(model)
	return ok && err == nil
}

// Catalog is LiteLLM's litellm.model_cost as get_model_info reads it for a model's context window
// and mode, with the rows a router registers for its deployments laid over it (Register).
type Catalog struct {
	t *infoTables
	// rows are the rows by key, each holding the fields it has (a field set to null is held as nil)
	rows map[string]map[string]any
	// builtin are the rows of the map itself, before any registration
	builtin map[string]map[string]any
	// lower is the key of each lower-cased key, as the map finds a key in any case
	lower map[string]string
	// client asks the providers' servers get_model_info asks (nil for none to reach), as settings
	// say; cache keeps the lookups' answers
	client   ServerClient
	settings ServerSettings
	cache    *lookupCache
}

var (
	defaultCatalogOnce sync.Once
	defaultCatalog     *Catalog
)

// DefaultCatalog is LiteLLM's model cost map as get_model_info reads it, as embedded.
func DefaultCatalog() *Catalog {
	defaultCatalogOnce.Do(func() {
		c, err := parseCatalog(modelInfo)
		if err != nil {
			// the embedded data is generated and tested
			panic(err)
		}
		defaultCatalog = c
	})
	return defaultCatalog
}

func set(names ...[]string) map[string]bool {
	out := map[string]bool{}
	for _, ns := range names {
		for _, n := range ns {
			out[n] = true
		}
	}
	return out
}

func parseCatalog(data []byte) (*Catalog, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var d modelInfoData
	if err := dec.Decode(&d); err != nil {
		return nil, err
	}
	t := &infoTables{
		aliases: d.Aliases, known: d.Known, azureLLMs: d.AzureLLMs,
		providers: set(d.Providers), providersInModelList: set(d.ProvidersInModelList),
		providerEnum: set(d.ProviderEnum), jsonSet: set(d.JSONProviders),
		azureNonOpenAI: set(d.AzureNonOpenAI), cohereChat: set(d.CohereChatModels), ai21Chat: set(d.AI21ChatModels),
		mantleRegions: set(d.MantleRegions), fireworksRouters: set(d.Fireworks.RouterShortNames),
		firerouter: d.Fireworks.Firerouter, fireworksFoundry: d.Fireworks.AzureFoundryPrefix,
	}
	// the rules match case-insensitively, by re.search (fallback_generalizations.py)
	for _, r := range d.RoutingRules {
		re, err := regexp2.Compile(r.Pattern, regexp2.IgnoreCase)
		if err != nil {
			return nil, err
		}
		t.routing = append(t.routing, routingRule{pattern: re, provider: r.Provider})
	}
	for _, r := range d.CapabilityRules {
		re, err := regexp2.Compile(r.Pattern, regexp2.IgnoreCase)
		if err != nil {
			return nil, err
		}
		t.capability = append(t.capability, capabilityRule{pattern: re, info: r.ModelInfo, fillFor: set(r.FillMissingForProviders)})
	}
	c := &Catalog{t: t, rows: make(map[string]map[string]any, len(d.Rows)), lower: map[string]string{},
		settings: ServerSettings{CacheSize: DefaultCacheSize}, cache: newLookupCache(DefaultCacheSize)}
	for key, row := range d.Rows {
		fields := map[string]any{}
		for i, f := range rowFields {
			if row[i] != nil {
				fields[f] = row[i]
			}
		}
		c.rows[key] = fields
	}
	c.builtin = c.rows
	// of keys that differ only in case, the last of the map's (sorted) keys is found
	keys := slices.Sorted(maps.Keys(c.rows))
	for _, k := range keys {
		c.lower[strings.ToLower(k)] = k
	}
	return c, nil
}

// findKey is get_model_cost_key: the key itself when the map has it, else the key that differs
// from it only in case; "" for none.
func (c *Catalog) findKey(name string) string {
	if _, ok := c.rows[name]; ok {
		return name
	}
	return c.lower[strings.ToLower(name)]
}

// ModelInfo is what get_model_info answers for a model, as far as the /v1/models listing reads it.
type ModelInfo struct {
	// Key is the key of the row the model resolved to (the name a generalization rule matched,
	// for a model the map does not have).
	Key string
	// Mode, MaxInputTokens and MaxOutputTokens are the row's, as it holds them: nil for unset.
	Mode, MaxInputTokens, MaxOutputTokens any
	// Provider is its litellm_provider ("" for none).
	Provider string
}

// Generalized is is_generalized_model_info: whether the info came from the fallback generalization
// rules, not a row of the map (which carries only a conservative family baseline).
func (c *Catalog) Generalized(info ModelInfo) bool {
	_, ok := c.rows[info.Key]
	return !ok && c.capabilities(info.Key) != nil
}

// capabilities is match_capability_generalizations: the fields of every capability rule matching
// model, later rules winning; nil when none matches.
func (c *Catalog) capabilities(model string) map[string]any {
	if model == "" {
		return nil
	}
	var out map[string]any
	for _, r := range c.t.capability {
		if r.matches(model) {
			if out == nil {
				out = map[string]any{}
			}
			maps.Copy(out, r.info)
		}
	}
	return out
}

// fillMissing is match_fill_missing_generalizations: the fields of the capability rules flagged
// to fill the rows of provider that match model; nil when none does.
func (c *Catalog) fillMissing(model, provider string) map[string]any {
	if model == "" || provider == "" {
		return nil
	}
	var out map[string]any
	for _, r := range c.t.capability {
		if len(r.fillFor) > 0 && r.fillFor[provider] && r.matches(model) {
			if out == nil {
				out = map[string]any{}
			}
			maps.Copy(out, r.info)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// routingProvider is match_routing_generalization: the provider of the first routing rule matching
// model, "" for none.
func (c *Catalog) routingProvider(model string) string {
	if model == "" {
		return ""
	}
	for _, r := range c.t.routing {
		if ok, err := r.pattern.MatchString(model); ok && err == nil {
			return r.provider
		}
	}
	return ""
}

// replicateIDLength is REPLICATE_MODEL_NAME_WITH_ID_LENGTH.
const replicateIDLength = 64

// nonListPrefixes are the prefixes get_llm_provider reads a provider from after its model lists, in
// its order (amazon_nova has no slash).
var nonListPrefixes = []struct{ prefix, provider string }{
	{"bytez/", "bytez"}, {"gdc/", "gdc"}, {"lemonade/", "lemonade"}, {"heroku/", "heroku"}, {"cometapi/", "cometapi"},
	{"oci/", "oci"}, {"compactifai/", "compactifai"}, {"ovhcloud/", "ovhcloud"}, {"clarifai/", "clarifai"},
	{"amazon_nova", "amazon_nova"}, {"sap/", "sap"},
}

// llmProvider is get_llm_provider(model) with no provider, api_base or key given: the model it
// reads (a "latest" alias resolved to the model it names) and its provider; ok false where it
// raises (a name no provider is inferred for).
func (c *Catalog) llmProvider(model string) (string, string, bool) {
	m, p, ok := c.llmProviderOf(model)
	if !ok {
		return "", "", false
	}
	return c.latestAlias(m, p), p, true
}

func (c *Catalog) llmProviderOf(model string) (string, string, bool) {
	head, rest, slash := strings.Cut(model, "/")
	// Azure AI Studio's non-OpenAI models (azure/command-r-plus) go to the OpenAI-compatible route
	if slash && head == "azure" && c.t.azureNonOpenAI[rest] {
		return model, "openai", true
	}
	provider := ""
	// handle_cohere_chat_model_custom_llm_provider, handle_anthropic_text_model_custom_llm_provider
	if slash && head == "cohere" && c.t.cohereChat[rest] {
		model, provider = rest, "cohere_chat"
	} else if slash && head == "anthropic" && (rest == "claude-2" || rest == "claude-instant-1") {
		model, provider = rest, "anthropic_text"
	}
	if provider != "" && strings.Split(model, "/")[0] != provider {
		model = provider + "/" + model
	}
	head, rest, slash = strings.Cut(model, "/")
	if slash && c.t.jsonSet[head] {
		return rest, head, true
	}
	if slash && c.t.providers[head] && !c.t.providersInModelList[head] {
		return c.openAICompatible(head, rest)
	}
	if c.t.providers[head] {
		if !slash {
			// "openai" alone: the model after the provider is missing, which raises
			return "", "", false
		}
		return rest, head, true
	}
	if p, ok := c.t.known[model]; ok {
		return model, p, true
	}
	switch {
	case strings.Contains(model, "ft:gpt-3.5-turbo") || strings.Contains(model, "ft:gpt-4") || strings.HasPrefix(model, "gpt-image"):
		provider = "openai"
	case strings.Contains(model, ":") && len(model) > replicateIDLength:
		// a Replicate model with its version id; any other such name stops the lists here
		if parts := strings.Split(model, ":"); len(parts) > 1 && len(parts[1]) == replicateIDLength {
			provider = "replicate"
		}
	case model == "*":
		provider = "openai"
	default:
		for _, np := range nonListPrefixes {
			if strings.HasPrefix(model, np.prefix) {
				provider = np.provider
				break
			}
		}
	}
	if provider == "" {
		provider = c.routingProvider(model)
	}
	if provider == "" {
		return "", "", false
	}
	return model, provider, true
}

// openAICompatible is _get_openai_compatible_provider_info for a model of provider (a provider
// prefix the model list does not also name a model by): the model and provider it reads.
func (c *Catalog) openAICompatible(provider, model string) (string, string, bool) {
	switch provider {
	case "bedrock_mantle":
		model = c.mantleModel(model)
	case "ai21":
		if c.t.ai21Chat[model] {
			provider = "ai21_chat"
		}
	case "ragflow":
		model = "ragflow/" + model
	}
	return model, provider, true
}

// mantleModel is split_mantle_region_prefix's model: without its leading region.
func (c *Catalog) mantleModel(model string) string {
	if head, tail, ok := strings.Cut(model, "/"); ok && c.t.mantleRegions[head] {
		return tail
	}
	return model
}

// latestAlias is resolve_model_latest_alias: the model a "latest" alias of provider names.
func (c *Catalog) latestAlias(model, provider string) string {
	if t := c.aliasTarget(provider+"/"+model, provider); t != "" {
		return t
	}
	if t := c.aliasTarget(model, provider); t != "" {
		return t
	}
	return model
}

func (c *Catalog) aliasTarget(key, provider string) string {
	target, ok := c.t.aliases[key]
	if !ok {
		return ""
	}
	if _, ok := c.rows[key]; !ok {
		return ""
	}
	// the provider an alias is asked through: its key's prefix, else its row's provider
	via := ""
	if head, _, ok := strings.Cut(key, "/"); ok && c.t.providers[head] {
		via = head
	} else if p, ok := c.rows[key][fieldProvider].(string); ok {
		via = p
	}
	if via == "" || via != provider {
		return ""
	}
	return strings.TrimPrefix(target, provider+"/")
}

var (
	stableVertexVersion = regexp.MustCompile(`-\d+$`)
	datedSnapshot       = regexp.MustCompile(`-\d{4}-\d{2}-\d{2}$`)
	openAIFinetune      = regexp.MustCompile(`(:[^:]*){3}$`)
)

// stripModelName is _strip_model_name.
func stripModelName(model, provider string) string {
	switch {
	case provider == "bedrock" || provider == "bedrock_converse":
		return llm.BedrockBaseModel(model)
	case provider == "vertex_ai" || provider == "gemini" || provider == "databricks":
		return stableVertexVersion.ReplaceAllString(model, "")
	case strings.Contains(model, "ft:"):
		return openAIFinetune.ReplaceAllString(model, "")
	}
	return datedSnapshot.ReplaceAllString(model, "")
}

// potentialNames are get_potential_model_names: the names a model may be in the map under, and its
// provider ("" for none).
type potentialNames struct {
	split, combined, regionFreeCombined, stripped, combinedStripped, providerPrefixed string
	provider                                                                          string
}

// lookupOrder is _model_cost_lookup_order.
func (n potentialNames) lookupOrder(model string) []string {
	return []string{n.combined, model, n.regionFreeCombined, n.split, n.combinedStripped, n.stripped, n.providerPrefixed}
}

// potentialNames is get_potential_model_names(model, provider).
func (c *Catalog) potentialNames(model, provider string) potentialNames {
	var n potentialNames
	split := model
	switch {
	case provider == "":
		// get_llm_provider raises for an ollama model when OLLAMA_API_BASE reads as True (an api_base
		// that is not a string): no provider is inferred
		if m, p, ok := c.llmProvider(model); ok && (p != "ollama" || !c.settings.OllamaAPIBaseTrue) {
			split, provider = m, p
		}
		n.combined = model
		n.stripped = stripModelName(model, provider)
		n.combinedStripped = n.stripped
		n.providerPrefixed = model
	case strings.HasPrefix(model, provider+"/"):
		split = strings.SplitN(model, "/", 2)[1]
		n.combined = model
		n.stripped = stripModelName(split, provider)
		n.combinedStripped = provider + "/" + n.stripped
		n.providerPrefixed = provider + "/" + model
	default:
		n.combined = provider + "/" + model
		n.stripped = stripModelName(model, provider)
		n.combinedStripped = provider + "/" + n.stripped
		n.providerPrefixed = n.combined
	}
	if provider == "bedrock" || provider == "bedrock_converse" {
		_, regionFree := llm.BedrockSplitRegionPath(split)
		if strings.HasPrefix(regionFree, "arn:") {
			split = llm.BedrockModelOfARN(regionFree)
		} else {
			split = llm.BedrockStripRoutingPrefix(split)
		}
	}
	n.split = split
	n.regionFreeCombined = n.combined
	if provider == "bedrock_mantle" {
		n.split = c.mantleModel(split)
		n.combinedStripped = "bedrock_mantle/" + stripModelName(n.split, provider)
		n.regionFreeCombined = "bedrock_mantle/" + n.split
	}
	// the one provider whose user-facing names are not its keys (get_model_cost_key)
	if provider == "fireworks_ai" && c.t.providerEnum[provider] {
		n.providerPrefixed = "fireworks_ai/" + c.fireworksResource(n.split)
	}
	n.provider = provider
	return n
}

// fireworksResource is resolve_fireworks_resource_name.
func (c *Catalog) fireworksResource(model string) string {
	s := strings.TrimPrefix(model, "fireworks_ai/")
	switch {
	case strings.HasPrefix(s, "accounts/") || strings.HasPrefix(s, c.t.fireworksFoundry) || strings.Contains(s, "#"):
		return s
	case strings.HasPrefix(s, "routers/") || strings.HasPrefix(s, "models/"):
		return "accounts/fireworks/" + s
	case strings.HasSuffix(s, "-fast") || c.t.fireworksRouters[s] || strings.HasPrefix(s, c.t.firerouter+"/"):
		return "accounts/fireworks/routers/" + s
	}
	return "accounts/fireworks/models/" + s
}

// providerMatch is _check_provider_match: whether a row of rowProvider describes a model of
// provider.
func providerMatch(row map[string]any, provider string) bool {
	rp, ok := row[fieldProvider].(string)
	if provider == "" || !ok || rp == provider {
		return true
	}
	switch {
	case provider == "vertex_ai" && strings.HasPrefix(rp, "vertex_ai"),
		provider == "fireworks_ai" && strings.HasPrefix(rp, "fireworks_ai"),
		strings.HasPrefix(provider, "bedrock") && strings.HasPrefix(rp, "bedrock"),
		provider == "litellm_proxy",
		provider == "azure_ai" && (rp == "azure" || rp == "openai"),
		provider == "github", provider == "nadir":
		return true
	}
	return false
}

// backfillModes are _BACKFILL_MODES: the modes of the rows the generalization rules fill.
var backfillModes = map[string]bool{"chat": true, "responses": true}

// authenticatingProviders are PROVIDERS_THAT_AUTHENTICATE_ON_PROVIDER_INFO, whose names
// get_model_info reads by their prefix instead of inferring the provider.
var authenticatingProviders = map[string]bool{"github_copilot": true, "chatgpt": true}

// Lookup is get_model_info(model): the row the model resolves to, false where LiteLLM raises (a
// model it has not mapped). It looks the model up as get_model_info does with no provider given:
// under each name get_potential_model_names makes of it (with and without its provider, its
// region, route, date or fine-tune suffix), in the map's case or any, for a row of the provider it
// infers; else by the fallback generalization rules. A model of lemonade, and one of ollama or
// ollama_chat the map does not have, is what the provider's server says of it (serverLookup).
// What a lookup answered is kept, as _cached_get_model_info keeps it (lookupCache).
func (c *Catalog) Lookup(model string) (ModelInfo, bool) {
	return c.cachedLookup(model, listedJSONDepth)
}

// lookup is _look_up_model_info; catalogOnly skips the providers' own lookups, as the cost map
// registration's does. maxDepth is how deeply a server's answer may nest (pyLoads).
func (c *Catalog) lookup(model string, catalogOnly bool, maxDepth int) (ModelInfo, lookupOutcome) {
	if m, ok := c.t.azureLLMs[model]; ok {
		model = m
	}
	declared := ""
	if head, _, ok := strings.Cut(model, "/"); ok && authenticatingProviders[head] {
		declared = head
	}
	names := c.potentialNames(model, declared)
	provider := names.provider
	if !catalogOnly && c.t.providerEnum[provider] {
		if info, outcome, ok := c.serverLookup(model, provider, maxDepth); ok {
			return info, outcome
		}
	}
	if !catalogOnly && provider == "huggingface" {
		return ModelInfo{Key: model, Mode: "chat", Provider: "huggingface"}, lookupFound
	}
	order := names.lookupOrder(model)
	key, row := "", map[string]any(nil)
	for _, name := range order {
		k := c.findKey(name)
		if k == "" || !providerMatch(c.rows[k], provider) {
			continue
		}
		key, row = k, c.rows[k]
		break
	}
	if row != nil {
		if fill := c.mappedFillMissing(key, row); fill != nil {
			merged := maps.Clone(row)
			for f, v := range fill {
				if _, ok := merged[f]; !ok {
					merged[f] = v
				}
			}
			row = merged
		}
	} else {
		key, row = c.generalization(order, provider)
		if row == nil {
			return ModelInfo{}, lookupMissing
		}
	}
	info := ModelInfo{Key: key, Mode: row[fieldMode], MaxInputTokens: row[fieldMaxInput], MaxOutputTokens: row[fieldMaxOutput]}
	if p, ok := row[fieldProvider]; ok {
		info.Provider, _ = p.(string)
	} else {
		info.Provider = provider
	}
	return info, lookupFound
}

// mappedFillMissing is mapped_model_fill_missing.
func (c *Catalog) mappedFillMissing(key string, row map[string]any) map[string]any {
	mode := any("chat")
	if m, ok := row[fieldMode]; ok {
		mode = m
	}
	provider := any("")
	if p, ok := row[fieldProvider]; ok {
		provider = p
	}
	ms, ok := mode.(string)
	ps, isString := provider.(string)
	if !ok || !backfillModes[ms] || !isString {
		return nil
	}
	return c.fillMissing(key, ps)
}

// generalization is _get_model_info_from_generalization: the first of the names a capability rule
// matches, with what the rules set, unless the map has any of the names (a model it knows, of
// another provider).
func (c *Catalog) generalization(names []string, provider string) (string, map[string]any) {
	for _, n := range names {
		if c.findKey(n) != "" {
			return "", nil
		}
	}
	for _, n := range names {
		info := c.capabilities(n)
		if info == nil {
			continue
		}
		info = maps.Clone(info)
		if provider != "" {
			info[fieldProvider] = provider
		}
		return n, info
	}
	return "", nil
}
