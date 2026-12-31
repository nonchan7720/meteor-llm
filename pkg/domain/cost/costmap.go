package cost

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
)

// modelPrices is LiteLLM's model cost map (model_prices_and_context_window.json of the commit
// testdata/gen/litellm.env pins), cut down to the rows of the providers the proxy calls, the fields
// priced here and those Capabilities reads. scripts/cost-map.sh (mise run gen:cost) writes it.
//
//go:embed model_prices_gen.json
var modelPrices []byte

// Map is a model cost map: the rows by key.
type Map struct {
	rows map[string]*Row
	// fields are the rows' fields as read, by key
	fields map[string]map[string]any
	// rules are its fallback_generalizations
	rules []generalization
}

// ParseMap reads a model cost map in LiteLLM's format: an object of rows by key.
func ParseMap(data []byte) (*Map, error) {
	raw, err := ParseRows(data)
	if err != nil {
		return nil, err
	}
	m := &Map{rows: make(map[string]*Row, len(raw)), rules: parseRules(raw[generalizations])}
	delete(raw, generalizations)
	m.fields = raw
	for k, fields := range raw {
		m.rows[k] = NewRow(k, fields)
	}
	return m, nil
}

// ParseRows reads rows in the format of LiteLLM's model cost map (an object of rows by key, each an
// object of fields), its numbers kept as written.
func ParseRows(data []byte) (map[string]map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var raw map[string]map[string]any
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("reading the model cost map: %w", err)
	}
	return raw, nil
}

// With is m with the rows laid over it, as LiteLLM's register_model lays them over its map: the
// fields of a row replace those of m's row of the same key, whose other fields are kept, and a row of
// a key m has none of is added. m is not changed.
func (m *Map) With(rows map[string]map[string]any) *Map {
	out := &Map{rows: maps.Clone(m.rows), fields: maps.Clone(m.fields), rules: m.rules}
	for key, fields := range rows {
		merged := maps.Clone(m.fields[key])
		if merged == nil {
			merged = map[string]any{}
		}
		maps.Copy(merged, fields)
		out.fields[key] = merged
		out.rows[key] = NewRow(key, merged)
	}
	return out
}

var (
	defaultOnce sync.Once
	defaultMap  *Map
)

// Default is LiteLLM's model cost map, as embedded.
func Default() *Map {
	defaultOnce.Do(func() {
		m, err := ParseMap(modelPrices)
		if err != nil {
			// the embedded map is generated and tested
			panic(err)
		}
		defaultMap = m
	})
	return defaultMap
}

// Row is the row of the key, nil if none.
func (m *Map) Row(key string) *Row { return m.rows[key] }

// AzureThroughOpenAI is whether LiteLLM calls the model azure/<model> through its OpenAI provider rather than Azure's:
// the map has it as one of Cohere's or Mistral's (is_non_openai_azure_model).
func (m *Map) AzureThroughOpenAI(model string) bool {
	if r := m.rows[model]; r != nil && r.Provider == "cohere_chat" {
		return true
	}
	r := m.rows["mistral/"+model]
	return r != nil && r.Provider == "mistral"
}

// Unmapped is whether LiteLLM can price no call to an azure/ model it calls through its OpenAI provider, not even at 0:
// its Router registers each model it has no row of, but the row of this one is another provider's.
func (m *Map) Unmapped(azureModel, base string) bool {
	return m.rows[azureModel] != nil && m.baseRow("openai", "", base) == nil
}

// providerRows are the litellm_provider values of the rows that price a provider's models.
var providerRows = map[string][]string{
	"openai":    {"openai"},
	"anthropic": {"anthropic"},
	"bedrock":   {"bedrock", "bedrock_converse"},
	"azure":     {"azure"},
	"typesafe":  {"typesafe"},
	// not called, but a base_model may name them
	"azure_ai": {"azure_ai"},
	"cohere":   {"cohere_chat"},
	"mistral":  {"mistral"},
}

// baseRow is the row that prices the base model of a deployment of the provider: the provider's, else
// that of the provider the base model itself names (_base_model_pricing_provider).
func (m *Map) baseRow(provider, region, base string) *Row {
	if r, _ := m.lookup(provider, region, []string{base}); r != nil || base == "" {
		return r
	}
	own, model, ok := strings.Cut(base, "/")
	switch {
	case !ok:
		// a bare name is of the provider whose row it names
		if r := m.rows[base]; r != nil && r.Prices() {
			return r
		}
		return nil
	case own == "cohere_chat":
		own = "cohere"
	case own == "azure" && m.AzureThroughOpenAI(model):
		own = "openai"
	}
	r, _ := m.lookup(own, "", []string{model})
	return r
}

// Lookup is the row that prices a model of the provider: the first of the names (with or without
// the provider's prefix) that names a row of the provider with token prices, as LiteLLM tries the
// model the response names, then the one the request did. A Bedrock model is also looked up without
// its route (converse/, invoke/), region and cross-region prefix. Nil when no row prices it.
func (m *Map) Lookup(provider string, names ...string) *Row {
	r, _ := m.lookup(provider, "", names)
	return r
}

// lookup is Lookup's row, and the name it was found under. A deployment's AWS region prices a
// Bedrock model by its regional row (bedrock/<region>/<model>) when the map has one, as LiteLLM
// prices a call by its region_name.
func (m *Map) lookup(provider, region string, names []string) (*Row, string) {
	for _, name := range names {
		if name == "" {
			continue
		}
		keys := candidates(provider, name)
		if provider == "bedrock" && region != "" {
			keys = append([]string{"bedrock/" + region + "/" + strings.TrimPrefix(name, "bedrock/")}, keys...)
		}
		for _, key := range keys {
			r := m.rows[key]
			if r == nil || !r.Prices() || !ofProvider(provider, r.Provider) {
				continue
			}
			return r, name
		}
	}
	return nil, ""
}

func ofProvider(provider, rowProvider string) bool {
	return slices.Contains(providerRows[provider], rowProvider)
}

// candidates are the keys a model name may be priced under.
func candidates(provider, name string) []string {
	name = strings.TrimPrefix(name, provider+"/")
	out := []string{name, provider + "/" + name}
	if provider != "bedrock" {
		return out
	}
	// a route, then a region path: bedrock/converse/us-west-2/<model>
	for _, route := range []string{"converse/", "invoke/", "converse_like/", "openai/"} {
		name = strings.TrimPrefix(name, route)
	}
	if region, id, ok := strings.Cut(name, "/"); ok && !strings.Contains(id, "/") && strings.Count(region, "-") >= 2 {
		out = append(out, id, "bedrock/"+region+"/"+id)
		name = id
	}
	out = append(out, name)
	for _, prefix := range []string{"us.", "eu.", "apac.", "global.", "jp.", "au.", "ca.", "us-gov."} {
		if base, ok := strings.CutPrefix(name, prefix); ok {
			out = append(out, base)
		}
	}
	return out
}
