package complexityrouter_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/complexityrouter"
	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/tokenizer"
)

// routeCase is a case of testdata/routes.json, which testdata/gen/gen.py writes from LiteLLM's own
// ComplexityRouter.
type routeCase struct {
	Name                 string         `json:"name"`
	Config               map[string]any `json:"config"`
	DefaultModel         *string        `json:"default_model"`
	ResolvedDefaultModel *string        `json:"resolved_default_model"`
	Requests             []struct {
		Kwargs map[string]any  `json:"kwargs"`
		Reply  json.RawMessage `json:"reply"`
		Sent   []struct {
			Body     json.RawMessage `json:"body"`
			TimeoutS float64         `json:"timeout_s"`
		} `json:"sent"`
		Got *struct {
			Model           string         `json:"model"`
			LitellmParams   map[string]any `json:"litellm_params"`
			RoutingDecision map[string]any `json:"routing_decision"`
		} `json:"got"`
	} `json:"requests"`
}

// outputCeilings are the model groups' output limits, as gen.py's model list sets them (mini's
// comes from the cost map).
var outputCeilings = map[string]int{"med": 8192, "big": 4096, "big2": 2048, "mini": 16384}

// inputLimits are the classifier deployments' input limits, as LiteLLM reads them for gen.py's
// model list: TypeSafe's limit (its long-context one for jev-long), and jev-small's model_info.
var inputLimits = map[string]int{"jev": 32768, "jev-long": 262144, "jev-small": 400}

// jevPriced are the TypeSafe models the cost map prices (4.2e-08 an input token).
var jevPriced = map[string]bool{"jev-latest": true, "jev-preview": true, "jev-1.13.0": true, "jev-1.14.0": true}

func TestRoutes(t *testing.T) {
	t.Parallel()
	var cases []routeCase
	load(t, "testdata/routes.json", &cases)
	counter := tokens.NewCounter(tokenizer.Cl100k)
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			def := ""
			if tc.DefaultModel != nil {
				def = *tc.DefaultModel
			}
			cfg, err := complexityrouter.ParseConfig(tc.Config, def)
			if err != nil {
				t.Fatalf("ParseConfig: %v", err)
			}
			if tc.ResolvedDefaultModel != nil && cfg.DefaultModel != *tc.ResolvedDefaultModel {
				t.Errorf("default model %q, want %q", cfg.DefaultModel, *tc.ResolvedDefaultModel)
			}
			var reply json.RawMessage
			var sent []complexityrouter.Question
			env := complexityrouter.Env{
				Classify: func(ctx context.Context, q complexityrouter.Question) (*complexityrouter.Answer, error) {
					sent = append(sent, q)
					return fakeJev(reply, cfg.Jev.DeploymentName != "")
				},
				Targets:       targets(cfg),
				OutputCeiling: func(group string) (int, bool) { n, ok := outputCeilings[group]; return n, ok },
				CountTokens:   counter.Count,
				Price: func(model string, input, _ int64) (float64, bool) {
					return float64(input) * 4.2e-08, jevPriced[model]
				},
				Intn: func(int) int { return 0 },
			}
			r := complexityrouter.New("smart", cfg, env)
			for i, req := range tc.Requests {
				reply, sent = req.Reply, nil
				d := r.Route(context.Background(), request(req.Kwargs))
				if len(sent) != len(req.Sent) {
					t.Fatalf("request %d: %d classifier calls, want %d", i, len(sent), len(req.Sent))
				}
				for j, s := range req.Sent {
					var want bytes.Buffer
					if err := json.Compact(&want, s.Body); err != nil {
						t.Fatal(err)
					}
					if got := string(sent[j].Body()); got != want.String() {
						t.Errorf("request %d: classifier body\n got %s\nwant %s", i, got, want.String())
					}
					if got := cfg.Jev.Timeout.Seconds(); got != s.TimeoutS {
						t.Errorf("request %d: timeout %v, want %v", i, got, s.TimeoutS)
					}
				}
				if req.Got == nil {
					if d != nil {
						t.Errorf("request %d: routed to %q, want no route", i, d.Group)
					}
					continue
				}
				if d == nil {
					t.Fatalf("request %d: no route, want %q", i, req.Got.Model)
				}
				if d.Group != req.Got.Model {
					t.Errorf("request %d: group %q, want %q", i, d.Group, req.Got.Model)
				}
				if got := plain(t, d.Params); !reflect.DeepEqual(got, plain(t, req.Got.LitellmParams)) {
					t.Errorf("request %d: params %v, want %v", i, got, req.Got.LitellmParams)
				}
				if got, want := plain(t, d.Record), plain(t, req.Got.RoutingDecision); !reflect.DeepEqual(got, want) {
					g, _ := json.Marshal(got)
					w, _ := json.Marshal(want)
					t.Errorf("request %d: routing decision\n got %s\nwant %s", i, g, w)
				}
			}
		})
	}
}

// fakeJev is gen.py's fake client's reply: a System One response, or the error it raises.
func fakeJev(reply json.RawMessage, deployment bool) (*complexityrouter.Answer, error) {
	var s string
	if json.Unmarshal(reply, &s) == nil {
		switch s {
		case "timeout":
			return nil, context.DeadlineExceeded
		case "value_error":
			return nil, &complexityrouter.ClassifierError{Class: "ValueError"}
		case "http_500":
			return nil, &complexityrouter.ClassifierError{Class: "HTTPStatusError"}
		case "validation":
			return &complexityrouter.Answer{Body: []byte(`{"answers":{"tier":{"type":"choice","choice":"SIMPLE"}}}`)}, nil
		}
	}
	a := &complexityrouter.Answer{Body: reply}
	if deployment {
		var extra struct {
			Cost     *float64 `json:"classifier_cost"`
			Provider string   `json:"classifier_provider"`
		}
		_ = json.Unmarshal(reply, &extra)
		a.Cost, a.Provider = extra.Cost, extra.Provider
	}
	return a, nil
}

// targets are the classifier's System One models with their input limits: TypeSafe's model, or
// the classifier deployment's (none for a deployment the model list does not have).
func targets(cfg *complexityrouter.Config) []complexityrouter.Target {
	j := cfg.Jev
	if j == nil {
		return nil
	}
	if j.DeploymentName == "" {
		n := 32768
		return []complexityrouter.Target{{Model: j.Model, MaxTokens: &n}}
	}
	n, ok := inputLimits[j.DeploymentName]
	if !ok {
		return nil
	}
	return []complexityrouter.Target{{Model: "jev-latest", MaxTokens: &n}}
}

// request is the hook's request of gen.py's kwargs: its API by its shape, the user agent from its
// metadata, and Claude Code's request class from its proxy headers.
func request(kwargs map[string]any) complexityrouter.Request {
	req := complexityrouter.Request{Surface: complexityrouter.SurfaceChat, Body: kwargs}
	if _, ok := kwargs["messages"]; !ok {
		if _, ok := kwargs["input"]; ok {
			req.Surface = complexityrouter.SurfaceResponses
		}
	}
	for _, k := range []string{"litellm_metadata", "metadata"} {
		if m, ok := kwargs[k].(map[string]any); ok {
			if ua, ok := m["user_agent"].(string); ok && req.UserAgent == "" {
				req.UserAgent = ua
			}
		}
	}
	if p, ok := kwargs["proxy_server_request"].(map[string]any); ok {
		if h, ok := p["headers"].(map[string]any); ok {
			for k, v := range h {
				if s, ok := v.(string); ok && strings.EqualFold(k, "x-claude-code-request-class") {
					req.RequestClass = s
				}
			}
		}
	}
	return req
}

// configCase is a case of testdata/configs.json: LiteLLM's error for the config, or what it
// normalised it to.
type configCase struct {
	Name                 string                    `json:"name"`
	Config               map[string]any            `json:"config"`
	DefaultModel         *string                   `json:"default_model"`
	Error                *string                   `json:"error"`
	Tiers                map[string]any            `json:"tiers"`
	TierModelConfigs     map[string][]tierModelCfg `json:"tier_model_configs"`
	ResolvedDefaultModel string                    `json:"resolved_default_model"`
}

type tierModelCfg struct {
	ModelName     string         `json:"model_name"`
	LitellmParams map[string]any `json:"litellm_params"`
}

func TestConfigs(t *testing.T) {
	t.Parallel()
	var cases []configCase
	load(t, "testdata/configs.json", &cases)
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			def := ""
			if tc.DefaultModel != nil {
				def = *tc.DefaultModel
			}
			cfg, err := complexityrouter.ParseConfig(tc.Config, def)
			if tc.Error != nil {
				if err == nil {
					t.Errorf("accepted, want LiteLLM's error %q", *tc.Error)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseConfig: %v", err)
			}
			if cfg.DefaultModel != tc.ResolvedDefaultModel {
				t.Errorf("default model %q, want %q", cfg.DefaultModel, tc.ResolvedDefaultModel)
			}
			want := map[string][]complexityrouter.TierModel{}
			for tier, v := range tc.Tiers {
				switch v := v.(type) {
				case string:
					want[tier] = []complexityrouter.TierModel{{Group: v}}
				case []any:
					pool := []complexityrouter.TierModel{}
					for _, g := range v {
						pool = append(pool, complexityrouter.TierModel{Group: g.(string)})
					}
					want[tier] = pool
				}
			}
			for tier, models := range tc.TierModelConfigs {
				for i, m := range models {
					if len(m.LitellmParams) > 0 {
						want[tier][i].Params = m.LitellmParams
					}
				}
			}
			got := map[string][]complexityrouter.TierModel{}
			for tier, pool := range cfg.Pools {
				models := []complexityrouter.TierModel{}
				for _, m := range pool {
					if len(m.Params) == 0 {
						m.Params = nil
					}
					models = append(models, m)
				}
				got[tier] = models
			}
			if g, w := plain(t, got), plain(t, want); !reflect.DeepEqual(g, w) {
				t.Errorf("pools %v, want %v", g, w)
			}
		})
	}
}

func load(t *testing.T, path string, v any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatal(err)
	}
}

// plain is v as JSON reads it, for comparing Go values with the goldens.
func plain(t *testing.T, v any) any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
