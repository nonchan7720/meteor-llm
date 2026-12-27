package cost

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/dlclark/regexp2/v2"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// Registration is a deployment as LiteLLM's Router registers it in its model cost map
// (register_deployment_in_model_cost, router_rust/surface/registry.py).
type Registration struct {
	// Provider and Model are its litellm_params.model, <Provider>/<Model>.
	Provider, Model string
	// ID is its model_info.id, "" when it sets none.
	ID string
	// Info is its model_info.
	Info map[string]any
}

// Capabilities is what LiteLLM reads of its model cost map about the reasoning of OpenAI's and
// Azure's models: the map's rows with the fields of the deployments' model_info laid over them, and
// the map's rules for the models it has no row of (fallback_generalizations).
type Capabilities struct {
	// catalog are the rows as the map has them; rows, with the deployments' fields.
	catalog, rows map[string]map[string]any
	// folded are the keys of rows by their lower case
	folded map[string]string
	rules  []generalization
}

// generalization is a rule of the map's fallback_generalizations (litellm_core_utils/
// fallback_generalizations.py): the fields of the models whose name its pattern matches.
type generalization struct {
	pattern *regexp2.Regexp
	info    map[string]any
	// fills are the providers whose rows get the fields they lack from it
	fills []string
}

const (
	generalizations = "fallback_generalizations"
	aliasField      = "alias_of"
	providerField   = "litellm_provider"
	reasoningField  = "supports_reasoning"
	levelsField     = "reasoning_effort_levels"
	defaultField    = "default_reasoning_effort"
	modeField       = "mode"
)

// chatLatest is OPENAI_CHAT_LATEST_ALIAS, the row a chat-latest name without one of its own reads.
const chatLatest = "chat-latest"

// sharedFields are the fields read here that a deployment's model_info shares with the other
// deployments of its model (SHARED_BACKEND_MODEL_INFO_FIELDS).
var sharedFields = []string{
	providerField, reasoningField, levelsField, defaultField,
	"supports_none_reasoning_effort", "supports_minimal_reasoning_effort",
	"supports_low_reasoning_effort", "supports_xhigh_reasoning_effort",
}

// azureAliases are the names LiteLLM looks up as another (azure_llms, azure_embedding_models).
var azureAliases = map[string]string{
	"gpt-35-turbo":          "azure/gpt-35-turbo",
	"gpt-35-turbo-instruct": "azure/gpt-35-turbo-instruct",
	"azure/gpt-41":          "gpt-4.1",
	"azure/gpt-41-mini":     "gpt-4.1-mini",
	"azure/gpt-41-nano":     "gpt-4.1-nano",
	"ada":                   "azure/ada",
}

// Capabilities are m's, once the deployments are registered in it, in their order. m is not changed.
func (m *Map) Capabilities(deployments []Registration) *Capabilities {
	c := &Capabilities{catalog: m.fields, rows: maps.Clone(m.fields), folded: make(map[string]string, len(m.fields)), rules: m.rules}
	for _, k := range slices.Sorted(maps.Keys(c.rows)) {
		c.fold(k)
	}
	for _, d := range deployments {
		if d.ID != "" {
			c.register(d.ID, d.Info)
		}
		if d.Provider != "openai" && d.Provider != "azure" {
			continue
		}
		key := d.Provider + "/" + d.Model
		shared := map[string]any{}
		for _, f := range sharedFields {
			if v, ok := d.Info[f]; ok {
				shared[f] = v
			}
		}
		keys := []string{key}
		if strings.Contains(key, "responses/") {
			keys = append(keys, strings.ReplaceAll(key, "responses/", ""))
		}
		for _, k := range keys {
			c.register(k, c.withMode(k, shared, d.Info[modeField]))
		}
	}
	return c
}

// parseRules reads the rules of a map's fallback_generalizations. One LiteLLM could not compile, or that
// is not one of its format, is left out, as LiteLLM leaves it.
func parseRules(block map[string]any) []generalization {
	var out []generalization
	for _, raw := range jsonvalue.Maps(block["rules"]) {
		pattern, _ := raw["pattern"].(string)
		info, ok := raw["model_info"].(map[string]any)
		re, err := regexp2.Compile(pattern, regexp2.IgnoreCase)
		if err != nil || !ok || pattern == "" {
			continue
		}
		r := generalization{pattern: re, info: info}
		for _, p := range jsonvalue.List(raw["fill_missing_for_providers"]) {
			if s, ok := p.(string); ok {
				r.fills = append(r.fills, s)
			}
		}
		out = append(out, r)
	}
	return out
}

func (c *Capabilities) fold(key string) {
	if lower := strings.ToLower(key); c.folded[lower] == "" {
		c.folded[lower] = key
	}
}

// routableMode is whether mode is one of those that pin the API a deployment is asked in, and that the rules fill rows
// of (ROUTABLE_MODES, _BACKFILL_MODES).
func routableMode(mode any) bool { return mode == "chat" || mode == "responses" }

// withMode is shared with the mode of a deployment, unless its model's row keeps its own
// (keep_registered_mode). A chat or responses mode says nothing the reasoning of a model is read by.
func (c *Capabilities) withMode(key string, shared map[string]any, mode any) map[string]any {
	s, ok := mode.(string)
	if !ok || routableMode(s) {
		return shared
	}
	if landing, base := c.landing(key, shared); c.rows[landing][modeField] == "responses" || base[modeField] == "responses" {
		return shared
	}
	out := maps.Clone(shared)
	out[modeField] = s
	return out
}

// register lays fields over the row key resolves to, as register_model does.
func (c *Capabilities) register(key string, fields map[string]any) {
	landing, base := c.landing(key, fields)
	row := maps.Clone(c.rows[landing])
	if row == nil {
		row = map[string]any{}
	}
	maps.Copy(row, base)
	for k, v := range fields {
		if v != nil {
			row[k] = v
		}
	}
	c.rows[landing] = row
	c.fold(landing)
}

// landing is the key of the row a registration of key is written to, and the fields it starts from
// (registration_base): the row key resolves to, else one of its own, made of the rules' fields and of
// the row its name ends in (_fallback_registration).
func (c *Capabilities) landing(key string, fields map[string]any) (string, map[string]any) {
	if found, info, ruled := c.info(key, ""); info != nil && !ruled {
		return found, info
	}
	out := map[string]any{}
	maps.Copy(out, c.generalized(key))
	// _resolve_builtin_model_cost_entry: only a row of OpenAI's or Azure's can be of key's provider
	base := key
	prefix, _ := fields[providerField].(string)
	names := []string{key}
	for {
		p, rest, ok := strings.Cut(base, "/")
		if !ok || p != "openai" && p != "azure" {
			break
		}
		if prefix == "" {
			prefix = p
		}
		base = rest
		names = append(names, base)
	}
	if prefix != "" {
		names = append(names, stripped(base))
	}
	for _, n := range names {
		row := c.rows[n]
		if row[providerField] == nil || prefix != "" && !providerMatches(row, prefix) {
			continue
		}
		for k, v := range row {
			if k != providerField {
				out[k] = v
			}
		}
		break
	}
	return key, out
}

// key is the key of the row named name, whatever its case (get_model_cost_key); an alias's is that of
// the model it stands for, whose row it shares.
func (c *Capabilities) key(name string) (string, bool) {
	if _, ok := c.rows[name]; !ok {
		if name, ok = c.folded[strings.ToLower(name)]; !ok {
			return "", false
		}
	}
	if target, ok := c.catalog[name][aliasField].(string); ok && c.rows[target] != nil {
		return target, true
	}
	return name, true
}

// Aliased is the model of the provider that one of the map's aliases stands for (gpt-sol-latest), which
// LiteLLM calls in its place (resolve_model_latest_alias); any other model is itself.
func (c *Capabilities) Aliased(provider, model string) string {
	for _, key := range []string{provider + "/" + model, model} {
		row := c.catalog[key]
		if target, ok := row[aliasField].(string); ok && (key != model || row[providerField] == provider) {
			return strings.TrimPrefix(target, provider+"/")
		}
	}
	return model
}

// info is the row of a provider's model and its key, with the fields the rules fill it with, or what
// the rules say of a model without a row (ruled); nil when LiteLLM does not know the model
// (get_model_info_helper). Without a provider, it is the one the model names.
func (c *Capabilities) info(model, provider string) (key string, info map[string]any, ruled bool) {
	if alias, ok := azureAliases[model]; ok {
		model = alias
	}
	var names []string
	if provider == "" {
		split := model
		if rest, p, ok := c.provider(model); ok {
			split, provider = rest, p
		}
		names = []string{model, split, stripped(model)}
	} else {
		split, combined := model, provider+"/"+model
		if rest, ok := strings.CutPrefix(model, provider+"/"); ok {
			split, combined = rest, model
		}
		names = []string{combined, model, split, provider + "/" + stripped(split), stripped(split)}
	}
	known := false
	for _, n := range names {
		k, ok := c.key(n)
		if !ok {
			continue
		}
		known = true
		if row := c.rows[k]; providerMatches(row, provider) {
			info := c.filled(k, row)
			if info[providerField] == nil && provider != "" {
				info = maps.Clone(info)
				info[providerField] = provider
			}
			return k, info, false
		}
	}
	if known {
		// a model LiteLLM knows, of another provider: no rule speaks for it
		return "", nil, false
	}
	for _, n := range names {
		if info := c.generalized(n); info != nil {
			return n, info, true
		}
	}
	return "", nil, false
}

// providerMatches is whether a row is of the provider's models (_check_provider_match).
func providerMatches(row map[string]any, provider string) bool {
	p, ok := row[providerField].(string)
	return !ok || provider == "" || p == provider || provider == "azure_ai" && (p == "azure" || p == "openai")
}

// filled is the row key with the fields it lacks that the rules give its provider's models
// (mapped_model_fill_missing).
func (c *Capabilities) filled(key string, row map[string]any) map[string]any {
	provider, _ := row[providerField].(string)
	if mode, ok := row[modeField]; ok && !routableMode(mode) || provider == "" {
		return row
	}
	out := map[string]any{}
	for _, r := range c.rules {
		if r.info[providerField] == nil && slices.Contains(r.fills, provider) && r.matches(key) {
			maps.Copy(out, r.info)
		}
	}
	maps.Copy(out, row)
	return out
}

// generalized are the fields the rules give a model by its name, nil when none matches
// (match_capability_generalizations). A rule that names a provider alone is read by provider.
func (c *Capabilities) generalized(name string) map[string]any {
	var out map[string]any
	for _, r := range c.rules {
		if r.info[providerField] == nil && r.matches(name) {
			if out == nil {
				out = map[string]any{}
			}
			maps.Copy(out, r.info)
		}
	}
	return out
}

func (r generalization) matches(name string) bool {
	ok, err := r.pattern.MatchString(name)
	return err == nil && ok
}

var dated = regexp.MustCompile(`-\d{4}-\d{2}-\d{2}$`)

// stripped is an OpenAI or Azure model without its snapshot's date, or a fine-tuned one without its
// organization, suffix and id (_strip_model_name).
func stripped(model string) string {
	if !strings.Contains(model, "ft:") {
		return dated.ReplaceAllString(model, "")
	}
	parts := strings.Split(model, ":")
	if len(parts) < 4 {
		return model
	}
	return strings.Join(parts[:len(parts)-3], ":")
}

// provider is the provider LiteLLM finds in a model's name (get_llm_provider): its prefix, else
// OpenAI for a model of its own; ok is false when it finds neither.
func (c *Capabilities) provider(model string) (rest, provider string, ok bool) {
	if p, rest, cut := strings.Cut(model, "/"); cut && (p == "openai" || p == "azure" || p == "azure_ai") {
		return rest, p, true
	}
	if c.OpenAICatalog(model) || strings.Contains(model, "ft:gpt-3.5-turbo") || strings.Contains(model, "ft:gpt-4") || strings.HasPrefix(model, "gpt-image") {
		return model, "openai", true
	}
	return "", "", false
}

// OpenAICatalog is whether the map lists model as one of OpenAI's own
// (open_ai_chat_completion_models): a fine-tuned model's price row is none.
func (c *Capabilities) OpenAICatalog(model string) bool {
	return c.catalog[model][providerField] == "openai" && (!strings.HasPrefix(model, "ft:") || strings.Count(model, ":") > 1)
}

// Has is whether the map has a row under the key name.
func (c *Capabilities) Has(name string) bool { return c.rows[name] != nil }

// AcceptsReasoning is whether OpenAI's model takes a reasoning effort, as far as the map knows
// (OpenAIResponsesAPIConfig.supports_reasoning_param): a model it does not know does.
func (c *Capabilities) AcceptsReasoning(model string) bool {
	key, info, _ := c.info(model[strings.LastIndex(model, "/")+1:], "openai")
	if info == nil {
		return true
	}
	if v := info[reasoningField]; v != nil {
		return jsonvalue.Truthy(v)
	}
	bundled := Default().fields[key]
	return bundled[providerField] == "openai" && bundled[reasoningField] == true
}

// declared is what the row of the model a name (with its provider, or one of OpenAI's own) says in the
// field, else the row of the name without its provider; nil for nothing (supports_factory,
// declared_value_factory, is_explicitly_disabled_factory).
func (c *Capabilities) declared(name, field string) any {
	model, provider, found := c.provider(name)
	if !found {
		return nil
	}
	_, info, _ := c.info(model, provider)
	if info == nil {
		return nil
	}
	if v := info[field]; v != nil {
		return v
	}
	if k, found := c.key(model); found {
		return c.rows[k][field]
	}
	return nil
}

func effortField(level string) string { return "supports_" + level + "_reasoning_effort" }

// SupportsEffort is whether the model's row says it takes the reasoning effort level
// (supports_reasoning_effort_level).
func (c *Capabilities) SupportsEffort(name, level string) bool {
	return c.declared(name, effortField(level)) == true
}

// DefaultsToNone is whether the model does not reason unless it is asked to: the
// default_reasoning_effort of its row is none (effort_resolves_to_none).
func (c *Capabilities) DefaultsToNone(name string) bool {
	return c.declared(name, defaultField) == "none"
}

// DisablesEffort is whether the model's row turns the reasoning effort level off: it lists the levels
// the model takes without it, or says no to it (row_disables_reasoning_effort_level). The list is the
// map's own, not one a deployment declares: that one is the deployment's alone. No flag speaks for
// max, which the same model takes in the Responses API and refuses in Chat Completions.
func (c *Capabilities) DisablesEffort(name, level string) bool {
	if levels, ok := c.ListedEfforts(name); ok {
		return !slices.Contains(levels, level)
	}
	return level != "max" && c.declared(name, effortField(level)) == false
}

// ListedEfforts are the reasoning effort levels the map lists for the model; ok is false when it lists none
// (row_declared_reasoning_efforts).
func (c *Capabilities) ListedEfforts(name string) (levels []string, ok bool) {
	levels, ok = EffortLevels(c.catalog[name][levelsField])
	if !ok && IsChatLatest(name) {
		levels, ok = EffortLevels(c.catalog[chatLatest][levelsField])
	}
	return levels, ok
}

// ReasonsByName is whether a model named without a provider is one LiteLLM knows to reason
// (supports_reasoning without a provider): one of OpenAI's own, or another provider's.
func (c *Capabilities) ReasonsByName(model string) bool {
	if _, _, ok := c.provider(model); ok {
		return c.declared(model, reasoningField) == true
	}
	if _, ok := c.catalog[model]; ok {
		// the map keeps the field of another provider's row when LiteLLM knows the model by its name
		return c.catalog[model][reasoningField] == true
	}
	for _, r := range c.rules {
		if r.info[providerField] != nil && r.matches(model) {
			return c.generalized(model)[reasoningField] == true
		}
	}
	return false
}

// IsChatLatest is whether model names OpenAI's chat-latest, or an Azure deployment of it
// (is_chat_latest_name).
func IsChatLatest(model string) bool {
	last := model[strings.LastIndex(model, "/")+1:]
	return last == chatLatest || strings.Contains(last, "gpt-chat-latest")
}

// efforts are OpenAI's reasoning effort levels (REASONING_EFFORT).
var efforts = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// EffortLevels are the reasoning effort levels a reasoning_effort_levels lists, without those that
// are none; ok is false when it is no list (_declared_levels).
func EffortLevels(v any) (levels []string, ok bool) {
	list, ok := v.([]any)
	if !ok {
		return nil, false
	}
	levels = []string{}
	for _, e := range efforts {
		if slices.Contains(list, any(e)) {
			levels = append(levels, e)
		}
	}
	return levels, true
}
