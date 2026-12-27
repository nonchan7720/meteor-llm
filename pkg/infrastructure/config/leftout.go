package config

import (
	"cmp"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// EnvEnvironment is the environment the proxy runs in, which model_info.supported_environments name
// (LiteLLM's LITELLM_ENVIRONMENT).
const EnvEnvironment = "LITELLM_ENVIRONMENT"

// environments are the values of EnvEnvironment and supported_environments.
var environments = []string{"development", "staging", "production"}

// kinds are the settings of a deployment LiteLLM checks, by the kind of value they take
// (testdata/gen/left_out.py).
//
//go:embed kinds.json
var kinds []byte

// paramKinds and infoKinds are the kinds of the settings of litellm_params and model_info.
var paramKinds, infoKinds = settingKinds()

func settingKinds() (params, info map[string]string) {
	var byKind map[string]struct{ Params, Info []string }
	if err := json.Unmarshal(kinds, &byKind); err != nil {
		panic(err)
	}
	// this proxy's own setting
	params, info = map[string]string{"messages_api": "text"}, map[string]string{}
	for kind, names := range byKind {
		for _, name := range names.Params {
			params[name] = kind
		}
		for _, name := range names.Info {
			info[name] = kind
		}
	}
	return params, info
}

// entry is what is known of an entry of the model_list before its settings are decoded.
type entry struct {
	// at is its place in the model_list
	at int
	// headers and baseModel are what its extra_headers and base_model have of another type than they must: it
	// is served, and calls to it fail
	headers   *llm.BadExtraHeaders
	baseModel string
}

// leaveOut removes the deployments of root's model_list that LiteLLM does not serve: its proxy starts without
// a deployment that has a setting of another type than it must be (ignore_invalid_deployments), such as an
// api_version of 2024-10-21, which YAML reads as a date. A call to a model group it leaves empty fails.
// A setting is named in the log and its value is not: it may be a key.
func leaveOut(root *yaml.Node) (kept []entry, out []llm.Unserved) {
	models := field(root, "model_list")
	if models == nil {
		return nil, nil
	}
	var nodes []*yaml.Node
	for i, m := range models.Content {
		group, listed := "", ""
		if n := field(m, "model_name"); n != nil {
			group, listed = modelNames(n)
			asString(n, group)
		}
		if settings := invalidSettings(m); len(settings) > 0 {
			warnLeftOut(i, group, settings...)
			out = append(out, llm.Unserved{Group: group, Before: len(kept)})
			continue
		}
		if group != listed {
			slog.Warn("no call reaches a deployment: its model_name is not a string", "model_list", i, "model_name", listed)
			provider, model := "", ""
			if n := field(field(m, "litellm_params"), "model"); n != nil {
				provider, model, _ = strings.Cut(n.Value, "/")
			}
			out = append(out, llm.Unserved{Group: group, Listed: listed, Provider: llm.Provider(provider), UpstreamModel: model, Before: len(kept)})
			continue
		}
		if info := field(m, "model_info"); info != nil && info.Tag != "!!map" {
			// LiteLLM serves it as one without
			*info = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
		}
		params := field(m, "litellm_params")
		e := entry{at: i, headers: stringHeaders(field(params, "extra_headers"))}
		if n := field(params, "base_model"); n != nil && n.Tag != "!!null" && !isText(n) {
			e.baseModel = pythonType(n)
			*n = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}
		}
		if e.headers != nil || e.baseModel != "" {
			slog.Warn("calls to a deployment fail: its extra_headers are not names with string values, or its base_model is not a string",
				"model_list", i, "model_name", group)
		}
		nodes, kept = append(nodes, m), append(kept, e)
	}
	models.Content = nodes
	return kept, out
}

// stringHeaders leaves of the extra_headers n those that are strings, and returns the first that is not.
func stringHeaders(n *yaml.Node) *llm.BadExtraHeaders {
	if n == nil || n.Tag == "!!null" {
		return nil
	}
	if n.Tag != "!!map" {
		bad := &llm.BadExtraHeaders{Type: pythonType(n), Empty: !truthy(n)}
		*n = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		return bad
	}
	var bad *llm.BadExtraHeaders
	var good []*yaml.Node
	for i := 0; i < len(n.Content); i += 2 {
		name, value := n.Content[i], n.Content[i+1]
		switch {
		case !isText(name):
			bad = cmp.Or(bad, &llm.BadExtraHeaders{BadName: true, Type: pythonType(name)})
		case !isText(value):
			bad = cmp.Or(bad, &llm.BadExtraHeaders{Header: name.Value, Type: pythonType(value)})
		default:
			good = append(good, name, value)
		}
	}
	n.Content = good
	return bad
}

func warnLeftOut(i int, name string, settings ...string) {
	slog.Warn("a deployment is left out: a setting is not of the type it must be, or not one the deployment can be served with",
		"model_list", i, "model_name", name, "settings", settings)
}

// leaveOutRouters removes the auto_router/complexity_router deployments whose settings LiteLLM does not make a
// router of, as it does.
func (c *Config) leaveOutRouters() {
	for i := 0; i < len(c.ModelList); i++ {
		m := c.ModelList[i]
		if !strings.HasPrefix(m.LiteLLMParams.Model, string(llm.ProviderAutoRouter)+"/complexity_router") {
			continue
		}
		if _, err := m.complexityRouter(); err == nil {
			continue
		}
		warnLeftOut(m.at, m.ModelName, "litellm_params.complexity_router_config")
		c.ModelList = slices.Delete(c.ModelList, i, i+1)
		at := slices.IndexFunc(c.unserved, func(u llm.Unserved) bool { return u.Before > i })
		if at < 0 {
			at = len(c.unserved)
		}
		for j := at; j < len(c.unserved); j++ {
			c.unserved[j].Before--
		}
		c.unserved = slices.Insert(c.unserved, at, llm.Unserved{Group: m.ModelName, Before: i})
		i--
	}
}

// Unserved are the entries of the model_list that are no deployments (see leaveOut).
func (c *Config) Unserved() []llm.Unserved { return slices.Clone(c.unserved) }

// invalidSettings are the settings of an entry of the model_list that leave it out.
func invalidSettings(m *yaml.Node) []string {
	var out []string
	check := func(prefix string, n *yaml.Node, kinds map[string]string) {
		if n == nil || n.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i < len(n.Content); i += 2 {
			if name := n.Content[i].Value; kinds[name] != "" && !accepts[kinds[name]](n.Content[i+1]) {
				out = append(out, prefix+name)
			}
		}
	}
	check("litellm_params.", field(m, "litellm_params"), paramKinds)
	check("model_info.", field(m, "model_info"), infoKinds)
	if n := field(m, "blocked"); n != nil && !accepts["flag"](n) {
		out = append(out, "blocked")
	}
	if n := field(field(m, "model_info"), "supported_environments"); n != nil && !runsHere(n) {
		out = append(out, "model_info.supported_environments")
	}
	return out
}

// runsHere is whether a deployment of the supported_environments is served (LiteLLM's
// model_info_is_active_for_environment): in one of them, when they are a list of environments.
func runsHere(n *yaml.Node) bool {
	if n.Tag == "!!null" {
		return true
	}
	here := os.Getenv(EnvEnvironment)
	if n.Kind != yaml.SequenceNode || !slices.Contains(environments, here) {
		return false
	}
	found := false
	for _, e := range n.Content {
		if e.Tag != "!!str" || !slices.Contains(environments, e.Value) {
			return false
		}
		found = found || e.Value == here
	}
	return found
}

// accepts are what pydantic takes as each kind of kinds, null included.
var accepts = map[string]func(*yaml.Node) bool{
	"text":           orNull(isText),
	"text or number": orNull(func(n *yaml.Node) bool { return isText(n) || isInteger(n) }),
	// a list is a deployment for each of its texts
	"text or texts": orNull(func(n *yaml.Node) bool {
		return isText(n) || n.Tag == "!!seq" && slices.ContainsFunc(n.Content, func(e *yaml.Node) bool { return isText(e) || e.Tag == "!!timestamp" })
	}),
	"id": orNull(func(n *yaml.Node) bool { return isText(n) || n.Tag == "!!int" || n.Tag == "!!bool" }),
	"finite number": orNull(func(n *yaml.Node) bool {
		f, ok := pythonFloat(n)
		return ok && !math.IsInf(f, 0) && !math.IsNaN(f)
	}),
	"number":  orNull(isNumber),
	"integer": orNull(isInteger),
	"plain integer": orNull(func(n *yaml.Node) bool {
		text, _ := textOf(n)
		return isInteger(n) && !strings.Contains(text, ".")
	}),
	"flag":            orNull(isFlag),
	"set flag":        isFlag,
	"texts":           orNull(isListOf(isText)),
	"mapping":         orNull(isMapping),
	"seconds":         orNull(func(n *yaml.Node) bool { return isText(n) || isNumber(n) }),
	"seconds by name": orNull(isMappingOf(isNumber)),
	"mapping by name": orNull(isMappingOf(func(*yaml.Node) bool { return true })),
	"mappings":        orNull(isListOf(isMappingOf(func(*yaml.Node) bool { return true }))),
}

func orNull(takes func(*yaml.Node) bool) func(*yaml.Node) bool {
	return func(n *yaml.Node) bool { return n.Tag == "!!null" || takes(n) }
}

func isText(n *yaml.Node) bool {
	_, ok := textOf(n)
	return ok
}

// textOf is the text of n, which may be written as base64 (!!binary) of UTF-8.
func textOf(n *yaml.Node) (string, bool) {
	switch n.Tag {
	case "!!str":
		return n.Value, true
	case "!!binary":
		b, err := base64.StdEncoding.DecodeString(n.Value)
		return string(b), err == nil && utf8.Valid(b)
	}
	return "", false
}

func isMapping(n *yaml.Node) bool { return n.Tag == "!!map" }

func isListOf(takes func(*yaml.Node) bool) func(*yaml.Node) bool {
	return func(n *yaml.Node) bool {
		if n.Tag == "!!set" {
			for i := 0; i < len(n.Content); i += 2 {
				if !takes(n.Content[i]) {
					return false
				}
			}
			return true
		}
		return n.Tag == "!!seq" && !slices.ContainsFunc(n.Content, func(e *yaml.Node) bool { return !takes(e) })
	}
}

func isMappingOf(takes func(*yaml.Node) bool) func(*yaml.Node) bool {
	return func(n *yaml.Node) bool {
		if n.Tag != "!!map" {
			return false
		}
		for i := 0; i < len(n.Content); i += 2 {
			if !isText(n.Content[i]) || !takes(n.Content[i+1]) {
				return false
			}
		}
		return true
	}
}

func isNumber(n *yaml.Node) bool {
	_, ok := pythonFloat(n)
	return ok
}

// digits separated by single underscores
var underscores = regexp.MustCompile(`([0-9])_([0-9])`)

// pythonFloat is the float pydantic makes of a number, a boolean, or a text of one.
func pythonFloat(n *yaml.Node) (float64, bool) {
	switch n.Tag {
	case "!!bool":
		return 0, true
	case "!!int", "!!float":
		return pythonNumber(n.Value), true
	}
	text, ok := textOf(n)
	if !ok {
		return 0, false
	}
	return floatText(text)
}

func floatText(text string) (float64, bool) {
	s := strings.TrimSpace(text)
	// each underscore of 1_2_3 needs its own match
	s = underscores.ReplaceAllString(underscores.ReplaceAllString(s, "$1$2"), "$1$2")
	if strings.ContainsAny(s, "_xXpP") {
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil || math.IsInf(f, 0)
}

// pythonNumber is the float of a number as pyyaml writes it.
func pythonNumber(value string) float64 {
	// .inf, -.inf and .nan
	f, _ := strconv.ParseFloat(strings.NewReplacer(".inf", "inf", ".nan", "nan").Replace(value), 64)
	return f
}

var integerText = regexp.MustCompile(`^[+-]?[0-9]+(_[0-9]+)*(\.0+)?$`)

// isInteger is whether pydantic makes an int of n: a whole number of 64 bits, a boolean, or a text of a whole
// number.
func isInteger(n *yaml.Node) bool {
	switch n.Tag {
	case "!!bool", "!!int":
		return true
	case "!!float":
		f := pythonNumber(n.Value)
		return f == math.Trunc(f) && math.Abs(f) < 1<<63
	}
	text, ok := textOf(n)
	whole := integerText.MatchString(strings.TrimSpace(text))
	text, _, _ = strings.Cut(strings.ReplaceAll(strings.TrimSpace(text), "_", ""), ".")
	return ok && whole && !isBig(text)
}

var flagTexts = []string{"0", "off", "f", "false", "n", "no", "1", "on", "t", "true", "y", "yes"}

// isFlag is whether pydantic makes a bool of n: a boolean, 0 or 1, or a text of one.
func isFlag(n *yaml.Node) bool {
	switch n.Tag {
	case "!!bool":
		return true
	case "!!int", "!!float":
		f := pythonNumber(n.Value)
		return f == 0 || f == 1
	}
	text, ok := textOf(n)
	return ok && slices.Contains(flagTexts, strings.ToLower(text))
}
