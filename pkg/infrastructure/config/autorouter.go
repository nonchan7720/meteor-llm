package config

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/complexityrouter"
	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// complexityRouter is the router of an auto_router/complexity_router deployment, checked as
// LiteLLM checks it when it builds it: its complexity_router_config, with the classifier's TypeSafe
// connection (unless it asks a deployment) from the config, else TYPESAFE_API_KEY and
// TYPESAFE_API_BASE.
func (m ModelEntry) complexityRouter() (*llm.ComplexityRouter, error) {
	raw, err := jsonValues(m.LiteLLMParams.ComplexityRouterConfig)
	if err != nil {
		return nil, err
	}
	out := &llm.ComplexityRouter{Config: raw, DefaultModel: strings.TrimSpace(m.LiteLLMParams.ComplexityRouterDefaultModel)}
	if len(raw) == 0 && out.DefaultModel == "" {
		return nil, errors.New("complexity_router_default_model or complexity_router_config is required")
	}
	c, err := complexityrouter.ParseConfig(raw, out.DefaultModel)
	if err != nil {
		return nil, err
	}
	if j := c.Jev; j != nil && j.DeploymentName == "" {
		key := cmp.Or(strings.TrimSpace(j.APIKey), env("TYPESAFE_API_KEY"))
		if key == "" {
			return nil, errors.New("opensource_classifier_config.api_key or TYPESAFE_API_KEY is required for classifier_type 'oss_classifier'")
		}
		jev := map[string]any{}
		for _, alias := range []string{"opensource_classifier_config", "jev_classifier_config"} {
			if m, ok := raw[alias].(map[string]any); ok {
				jev = m
			}
		}
		jev["api_key"] = key
		if base := cmp.Or(strings.TrimSpace(j.APIBase), env("TYPESAFE_API_BASE")); base != "" {
			jev["api_base"] = base
		}
	}
	return out, nil
}

// jsonValues is m as JSON reads it, numbers as json.Number: the router's config is checked as
// pydantic checks it, which tells an integer from a float.
func jsonValues(m map[string]any) (map[string]any, error) {
	if m == nil {
		return nil, nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// tokenLimits are model_info's max_input_tokens and max_output_tokens, nil for one that is unset or
// not an integer (LiteLLM reads an int alone).
func (m ModelEntry) tokenLimits() (input, output *int) {
	limit := func(key string) *int {
		if n, ok := m.ModelInfo[key].(int); ok {
			return &n
		}
		return nil
	}
	return limit("max_input_tokens"), limit("max_output_tokens")
}
