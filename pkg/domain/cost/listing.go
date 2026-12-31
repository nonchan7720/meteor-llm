package cost

import (
	"context"
	"maps"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// Deployment is a deployment of model_list as LiteLLM's router registers it into its model cost
// map and lists it on /v1/models.
type Deployment struct {
	// ModelName is its model group; Model its litellm_params.model.
	ModelName, Model string
	// BaseModel is its litellm_params.base_model ("" for none).
	BaseModel string
	// ModelInfo is its model_info, as configured.
	ModelInfo map[string]any
}

// Listing is a model group's entry on /v1/models, as far as it describes the model: its mode and
// context window, nil for each it has none of.
type Listing struct {
	// Mode is the mode the entry lists, nil for none.
	Mode *string
	// MaxInputTokens and MaxOutputTokens are the context window it lists: Python ints, which a
	// provider's server may make wider than 64 bits.
	MaxInputTokens, MaxOutputTokens *big.Int
}

// The fields a deployment's model_info writes on the shared row of its model: those of
// SHARED_BACKEND_MODEL_INFO_FIELDS the listing reads.
var sharedFields = []string{fieldProvider, fieldMode, fieldMaxInput, fieldMaxOutput}

// routableModes are ROUTABLE_MODES; responsesOnlyProviders RESPONSES_ONLY_PROVIDERS.
var (
	routableModes          = map[string]bool{"chat": true, "responses": true}
	responsesOnlyProviders = map[string]bool{"chatgpt": true, "github_copilot": true}
)

// Register is c with the rows a LiteLLM router writes into litellm.model_cost for its deployments
// (register_deployment_in_model_cost), in their order: each deployment's model_info under its
// configured id, and the fields of it a model shares (mode, the context window) under its model
// (and, for a responses/ route, its model without it). A row lands on the row of the map its key
// resolves to, so a deployment's model_info changes what every other model group of that model,
// or named after it, lists: a later deployment's fields win, a context window the map already sets
// for the model is kept, and a chat or responses mode pins only its deployment. c is not changed.
//
// The listing reads only those fields: a deployment's prices and capabilities are not registered
// here.
func (c *Catalog) Register(deployments []Deployment) *Catalog {
	out := &Catalog{t: c.t, rows: maps.Clone(c.rows), builtin: c.builtin, lower: maps.Clone(c.lower),
		client: c.client, settings: c.settings, cache: newLookupCache(c.settings.CacheSize)}
	for _, d := range deployments {
		declared := map[string]any{}
		for k, v := range d.ModelInfo {
			if v != nil {
				declared[k] = v
			}
		}
		// a configured id; a deployment without one has an id made of a hash, which names no model
		if id, ok := declared["id"].(string); ok && id != "" {
			out.registerRow(id, declared)
		}
		keys := []string{d.Model}
		if strings.Contains(d.Model, "responses/") {
			keys = append(keys, strings.ReplaceAll(d.Model, "responses/", ""))
		}
		shared := map[string]any{}
		for _, f := range sharedFields {
			if v, ok := declared[f]; ok {
				shared[f] = v
			}
		}
		// a context window the map sets for the model is the model's, not the deployment's
		for _, f := range []string{fieldMaxInput, fieldMaxOutput} {
			for _, k := range out.catalogBackendKeys(d.Model, keys) {
				if row := c.builtin[k]; row != nil && row[f] != nil {
					delete(shared, f)
					break
				}
			}
		}
		for _, k := range keys {
			out.registerRow(k, out.keepRegisteredMode(k, shared))
		}
	}
	return out
}

// catalogBackendKeys is _catalog_backend_keys: every name the map may list a deployment's model
// under.
func (c *Catalog) catalogBackendKeys(model string, keys []string) []string {
	head, _, _ := strings.Cut(model, "/")
	if !c.t.providerEnum[head] {
		return append(slices.Clone(keys), model)
	}
	n := c.potentialNames(model, head)
	return append(slices.Clone(keys), model, n.split, n.stripped, n.combined, n.combinedStripped, n.providerPrefixed, n.regionFreeCombined)
}

// keepRegisteredMode is keep_registered_mode: a deployment's chat or responses mode routes only
// that deployment, so it never replaces the mode its model's row has, and nothing replaces a
// responses mode.
func (c *Catalog) keepRegisteredMode(key string, shared map[string]any) map[string]any {
	without := maps.Clone(shared)
	delete(without, fieldMode)
	mode, ok := shared[fieldMode].(string)
	if !ok {
		return without
	}
	provider, _ := shared[fieldProvider].(string)
	registered, isSet := c.registrationRow(key, provider)[fieldMode]
	isSet = isSet && registered != nil
	head, _, _ := strings.Cut(key, "/")
	if registered != "responses" && (!routableModes[mode] || responsesOnlyProviders[head]) {
		return shared
	}
	if !isSet && mode == "chat" {
		return without
	}
	if !isSet {
		return shared
	}
	out := maps.Clone(shared)
	out[fieldMode] = registered
	return out
}

// registrationRow is model_cost_registration_row: the row a write of key lands on, else the row it
// would be seeded with.
func (c *Catalog) registrationRow(key, provider string) map[string]any {
	landing, base := c.registrationBase(key, map[string]any{fieldProvider: provider})
	if row := c.rows[landing]; len(row) > 0 {
		return row
	}
	return base
}

// registerRow is register_model of one row: value laid over the row key lands on (the row of the
// map key resolves to, else a row of its own seeded from what the map and the generalization rules
// say of it), its numbers given as strings read as numbers (update_dictionary).
func (c *Catalog) registerRow(key string, value map[string]any) {
	landing, base := c.registrationBase(key, value)
	entry := map[string]any{}
	for k, v := range base {
		if k != fieldProvider || v != nil {
			entry[k] = v
		}
	}
	for k, v := range value {
		if v == nil {
			continue
		}
		if s, ok := v.(string); ok {
			v = stringifiedNumber(s)
		}
		entry[k] = v
	}
	row := maps.Clone(c.rows[landing])
	if row == nil {
		row = map[string]any{}
		c.lower[strings.ToLower(landing)] = landing
	}
	maps.Copy(row, entry)
	c.rows[landing] = row
}

// registrationBase is registration_base: the key a write of key lands on, and the fields it lays
// value over.
func (c *Catalog) registrationBase(key string, value map[string]any) (string, map[string]any) {
	provider, _ := value[fieldProvider].(string)
	head, _, _ := strings.Cut(key, "/")
	if authenticatingProviders[provider] || strings.Contains(key, "/") && authenticatingProviders[head] {
		return key, maps.Clone(c.rows[key])
	}
	if info, outcome := c.lookup(key, true, 0); outcome == lookupFound && !c.Generalized(info) {
		var p any
		if info.Provider != "" {
			p = info.Provider
		}
		return info.Key, map[string]any{fieldMode: info.Mode, fieldMaxInput: info.MaxInputTokens, fieldMaxOutput: info.MaxOutputTokens, fieldProvider: p}
	}
	// _fallback_registration: what the rules say of key, with the row of the map it names under
	// its provider prefixes, route or region
	out := maps.Clone(c.capabilities(key))
	if out == nil {
		out = map[string]any{}
	}
	if row := c.builtinMatch(key, provider); row != nil {
		for k, v := range row {
			if k != fieldProvider {
				out[k] = v
			}
		}
	}
	return key, out
}

// bedrockRegionPrefixes are _BEDROCK_REGION_PREFIXES.
var bedrockRegionPrefixes = []string{"us.", "eu.", "apac.", "jp.", "au.", "us-gov.", "global.", "ap-northeast-1."}

// builtinMatch is _resolve_builtin_model_cost_entry's row: the row of a provider named by key
// itself, or by key without its provider prefixes, Bedrock route, region or suffix; nil for none.
func (c *Catalog) builtinMatch(key, provider string) map[string]any {
	segments := strings.Split(key, "/")
	matchProvider := provider
	if matchProvider == "" && len(segments) > 1 && c.t.providerEnum[segments[0]] {
		matchProvider = segments[0]
	}
	count := len(segments) - 1
	for i, s := range segments[:len(segments)-1] {
		if !c.t.providerEnum[s] {
			count = i
			break
		}
	}
	candidates := []string{key}
	prefixFree := key
	for i := 1; i <= count; i++ {
		prefixFree = strings.Join(segments[i:], "/")
		candidates = append(candidates, prefixFree)
	}
	base := prefixFree
	if matchProvider == "bedrock" || matchProvider == "bedrock_converse" {
		base = llm.BedrockStripRoutingPrefix(base)
	}
	candidates = append(candidates, base)
	for _, p := range bedrockRegionPrefixes {
		if rest, ok := strings.CutPrefix(base, p); ok {
			candidates = append(candidates, rest)
		}
	}
	stripped := base
	if matchProvider != "" {
		stripped = stripModelName(base, matchProvider)
	}
	candidates = append(candidates, stripped)
	for _, k := range candidates {
		if row := c.rows[k]; row != nil && row[fieldProvider] != nil && providerMatch(row, matchProvider) {
			return row
		}
	}
	return nil
}

// Listing is create_model_info_response's mode and context window of the model group name, whose
// deployments are group: what get_model_info says of each model they serve (base_model, else
// litellm_params.model) and of the name itself, the model's leading unless only it came from the
// generalization rules; the widest window of the deployments, the first mode. A window set in a
// deployment's model_info replaces the model's (the widest of the group's), and the mode set in
// the first deployment's replaces any.
func (c *Catalog) Listing(name string, group []Deployment) Listing {
	// a wait that nothing ends has no error
	out, _ := c.ListingFor(context.Background(), name, group)
	return out
}

// ListingFor is Listing for a caller that waits no longer than ctx for another's lookup of a model:
// then its error is ctx's.
func (c *Catalog) ListingFor(ctx context.Context, name string, group []Deployment) (Listing, error) {
	var models []string
	var configuredIn, configuredOut *big.Int
	for _, d := range group {
		model := d.Model
		if b := d.BaseModel; b != "" {
			model = b
		}
		if b, _ := d.ModelInfo["base_model"].(string); b != "" {
			model = b
		}
		if !slices.Contains(models, model) {
			models = append(models, model)
		}
		configuredIn = widest(configuredIn, bigLimit(CoerceTokenLimit(d.ModelInfo[fieldMaxInput])))
		configuredOut = widest(configuredOut, bigLimit(CoerceTokenLimit(d.ModelInfo[fieldMaxOutput])))
	}
	listed, listedOK, err := c.cachedLookupFor(ctx, name, listedJSONDepth)
	if err != nil {
		return Listing{}, err
	}
	sets := make([][]ModelInfo, 0, len(models))
	for _, model := range models {
		infos, err := c.listingInfos(ctx, model, name, listed, listedOK)
		if err != nil {
			return Listing{}, err
		}
		sets = append(sets, infos)
	}
	var out Listing
	for _, set := range sets {
		out.MaxInputTokens = widest(out.MaxInputTokens, firstLimit(set, func(i ModelInfo) any { return i.MaxInputTokens }))
		out.MaxOutputTokens = widest(out.MaxOutputTokens, firstLimit(set, func(i ModelInfo) any { return i.MaxOutputTokens }))
	}
find:
	for _, set := range sets {
		for _, info := range set {
			if s, ok := info.Mode.(string); ok {
				out.Mode = &s
				break find
			}
		}
	}
	if configuredIn != nil {
		out.MaxInputTokens = configuredIn
	}
	if configuredOut != nil {
		out.MaxOutputTokens = configuredOut
	}
	// the mode configured on the group's first deployment: a string that is not blank
	if len(group) > 0 {
		if m, ok := group[0].ModelInfo[fieldMode].(string); ok && strings.TrimSpace(m) != "" {
			out.Mode = &m
		}
	}
	return out, nil
}

// listingInfos is _resolve_listing_model_info: what describes a deployment's model behind the
// listed name, best first.
func (c *Catalog) listingInfos(ctx context.Context, model, name string, listed ModelInfo, listedOK bool) ([]ModelInfo, error) {
	only := func() []ModelInfo {
		if listedOK {
			return []ModelInfo{listed}
		}
		return nil
	}
	if model == name {
		return only(), nil
	}
	info, ok, err := c.cachedLookupFor(ctx, model, deploymentJSONDepth)
	switch {
	case err != nil:
		return nil, err
	case !ok:
		return only(), nil
	case !listedOK:
		return []ModelInfo{info}, nil
	case c.Generalized(info) && !c.Generalized(listed):
		return []ModelInfo{listed, info}, nil
	}
	return []ModelInfo{info, listed}, nil
}

// firstLimit is _first_token_limit: the first of the infos' limits coerce_token_limit reads.
func firstLimit(infos []ModelInfo, field func(ModelInfo) any) *big.Int {
	for _, i := range infos {
		if l := pyTokenLimit(field(i)); l != nil {
			return l
		}
	}
	return nil
}

func widest(a, b *big.Int) *big.Int {
	if a == nil || b != nil && b.Cmp(a) > 0 {
		return b
	}
	return a
}

// bigLimit is a limit the router's core holds as a big.Int.
func bigLimit(n *int) *big.Int {
	if n == nil {
		return nil
	}
	return big.NewInt(int64(*n))
}

// CoerceTokenLimit is coerce_token_limit: a max_input_tokens or max_output_tokens value as an int
// (a float truncated, a string as Python's int reads it), nil when it is missing or not a number.
// A number past an int64 is the nearest one, as the router's core holds it; a string of one is
// none.
func CoerceTokenLimit(v any) *int {
	var n int
	switch x := v.(type) {
	case bool:
		return nil
	case int:
		n = x
	case int64:
		n = int(x)
	case uint64:
		n = math.MaxInt
		if x < math.MaxInt {
			n = int(x)
		}
	case float64:
		switch {
		case math.IsNaN(x) || math.IsInf(x, 0):
			return nil
		case x >= math.MaxInt64:
			n = math.MaxInt
		case x <= math.MinInt64:
			n = math.MinInt
		default:
			n = int(x)
		}
	case interface{ String() string }:
		// a JSON number: an int, else a float
		s := x.String()
		if i, err := strconv.Atoi(s); err == nil {
			n = i
		} else if f, err := strconv.ParseFloat(s, 64); err == nil {
			return CoerceTokenLimit(f)
		} else {
			return nil
		}
	case string:
		i, ok := ParseInt(x)
		if !ok {
			return nil
		}
		n = i
	default:
		return nil
	}
	return &n
}

// ParseInt is Python's int(s) of a string, which LiteLLM reads numbers of its settings with:
// surrounding whitespace, a sign and decimal digits, which single underscores may separate.
func ParseInt(s string) (int, bool) {
	s = strings.TrimSpace(s)
	digits := strings.TrimLeft(s, "+-")
	if len(s)-len(digits) > 1 || digits == "" || digits[0] == '_' || digits[len(digits)-1] == '_' || strings.Contains(digits, "__") {
		return 0, false
	}
	n, err := strconv.Atoi(s[:len(s)-len(digits)] + strings.ReplaceAll(digits, "_", ""))
	return n, err == nil && !strings.ContainsAny(digits, "+-")
}

// stringifiedNumber is _convert_stringified_numbers: a string holding a number as the number (a
// float when it has an e or a dot), else the string.
func stringifiedNumber(s string) any {
	if strings.Contains(strings.ToLower(s), "e") || strings.Contains(s, ".") {
		if f, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(s), "_", ""), 64); err == nil {
			return f
		}
		return s
	}
	if n, ok := ParseInt(s); ok {
		return n
	}
	return s
}
