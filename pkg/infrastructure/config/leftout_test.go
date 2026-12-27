package config_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
)

// logs is what the default logger writes from now on.
func logs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&b, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &b
}

// unported are the settings some of whose values are treated otherwise than LiteLLM treats them: a list that says
// what is not matched. Another setting that differs fails the test, and so does one here that does not.
var unported = map[string][]string{
	"litellm_params": {
		// this proxy does not have these settings, and their values are of kinds no other setting is of: it warns
		// that they are ignored, and LiteLLM leaves out a deployment with a value of another type
		"aws_session_tags", "bedrock_tags", "custom_llm_provider", "daily_reset_time", "default_api_key_rpm_limit",
		"default_api_key_tpm_limit", "mock_response", "output_cost_per_video_clip", "provider_affinity_header",
		"search_queries_cost_per_query", "vertex_credentials",
		// what is not of their type stops the start: LiteLLM starts, and ignores it or fails the calls
		"cooldown_time", "drop_params", "num_retries", "order", "rpm", "stream_timeout", "timeout", "tpm", "weight",
		// LiteLLM does not start with one that is not a whole number from 0
		"max_parallel_requests",
	},
	"model_info": {
		// this proxy does not have these settings
		"access_windows", "cost_per_ptu_per_hour", "created_at", "encrypted_content_boundary", "max_embedding_batch_size",
		"ptu_count", "ptu_effective_from", "ptu_effective_to", "ptu_shares", "tier", "updated_at",
		// what is not of their type stops the start
		"allowed_fails", "allowed_fails_policy", "cooldown_time", "order", "rpm", "tpm",
	},
}

// The values LiteLLM serves a deployment with, setting by setting (testdata/gen/left_out.py).
func TestValuesThatLeaveOut(t *testing.T) {
	logs(t)
	unsetenv(t, config.EnvEnvironment)
	b, err := os.ReadFile("testdata/left_out.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Values       []string
		Params, Info map[string][]string
	}
	if err := json.Unmarshal(b, &golden); err != nil || len(golden.Params) == 0 || len(golden.Info) == 0 {
		t.Fatal(err)
	}
	served := func(section, name, value string) (string, error) {
		body := "model_list:\n- model_name: m\n  litellm_params:\n    model: openai/x\n"
		if section == "model_info" {
			body += "  model_info:\n"
		}
		cfg, err := config.Parse([]byte(body + fmt.Sprintf("    %s: %s\n", name, value)))
		switch {
		case err != nil:
			return "!", err
		case len(cfg.Unserved()) > 0:
			return "-", nil
		}
		if _, err := cfg.Deployments(); err != nil {
			return "!", err
		}
		return "+", nil
	}
	for section, patterns := range map[string]map[string][]string{"litellm_params": golden.Params, "model_info": golden.Info} {
		var differ []string
		for pattern, names := range patterns {
			for _, name := range names {
				var got strings.Builder
				for _, v := range golden.Values {
					s, _ := served(section, name, v)
					got.WriteString(s)
				}
				if got.String() == pattern {
					continue
				}
				differ = append(differ, name)
				if !slices.Contains(unported[section], name) {
					for i, v := range golden.Values {
						if got.String()[i] != pattern[i] {
							_, err := served(section, name, v)
							t.Errorf("%s.%s: %s: got %c, LiteLLM %c (%v)", section, name, v, got.String()[i], pattern[i], err)
						}
					}
				}
			}
		}
		for _, name := range unported[section] {
			if !slices.Contains(differ, name) {
				t.Errorf("%s.%s is as LiteLLM's: remove it from unported", section, name)
			}
		}
	}
}

func TestLeftOutLog(t *testing.T) {
	out := logs(t)
	t.Setenv("TEST_TRUE", "true")
	cfg, err := config.Parse([]byte(`model_list:
- {model_name: a, litellm_params: {model: openai/x, api_key: 918273645}}
- {model_name: b, litellm_params: {model: openai/x, api_key: k}}
- {model_name: c, litellm_params: {model: azure/x, api_base: [sk-918273], api_version: 2024-10-21, rpm: sk-918273}, model_info: {base_model: 918273}}
- {model_name: b, litellm_params: {model: openai/x, api_key: os.environ/TEST_TRUE}}
- {model_name: true, litellm_params: {model: openai/x, api_key: k}}
- {model_name: d, litellm_params: {model: openai/x, extra_headers: {x-a: 918273, x-b: b, 918273: c}}}
- {model_name: e, litellm_params: {model: openai/x}, model_info: 918273}
`))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	all := llm.NewDeployments(ds, cfg.Unserved()...)
	if got := fmt.Sprint(all.Names()); got != "[b True d e]" {
		t.Errorf("models %s", got)
	}
	for name, want := range map[string]bool{"a": true, "b": false, "c": true, "true": true, "True": false, "d": false, "nope": false} {
		if all.Unserved(name) != want {
			t.Errorf("%s: unserved = %v", name, !want)
		}
	}
	if u, ok := all.Listed("True"); !ok || u.Provider != llm.ProviderOpenAI || u.UpstreamModel != "x" {
		t.Errorf("%+v", u)
	}
	d, _ := all.Find("d")
	if h := d.BadExtraHeaders; h == nil || *h != (llm.BadExtraHeaders{Header: "x-a", Type: "int"}) || !maps.Equal(d.ExtraHeaders, map[string]string{"x-b": "b"}) {
		t.Errorf("%+v %v", h, d.ExtraHeaders)
	}
	if strings.Contains(out.String(), "918273") || strings.Contains(out.String(), "sk-") {
		t.Errorf("a value is logged: %s", out)
	}
	for _, want := range []string{
		"model_list=0 model_name=a settings=[litellm_params.api_key]\n",
		`model_list=2 model_name=c settings="[litellm_params.api_base litellm_params.api_version litellm_params.rpm model_info.base_model]"` + "\n",
		"model_list=3 model_name=b settings=[litellm_params.api_key]\n",
		"model_list=4 model_name=True\n",
	} {
		if strings.Count(out.String(), want) != 1 {
			t.Errorf("no %q in %s", want, out)
		}
	}
}

func TestModelNames(t *testing.T) {
	logs(t)
	for _, tt := range readConfigs(t).Names {
		cfg, err := config.Parse([]byte("model_list:\n- model_name: " + tt.Name + "\n  litellm_params: {model: openai/x, api_key: k}\n"))
		if err != nil {
			t.Errorf("%s: %v", tt.Name, err)
			continue
		}
		ds, err := cfg.Deployments()
		if err != nil {
			t.Fatal(err)
		}
		all := llm.NewDeployments(ds, cfg.Unserved()...)
		known := all.Unserved(tt.Known[0])
		if len(ds) > 0 {
			known = ds[0].ModelName == tt.Known[0]
		}
		if !slices.Equal(all.Names(), tt.Listed) || !known || (len(ds) == 1) != slices.Equal(tt.Listed, tt.Known) {
			t.Errorf("%s: listed %q, unserved %+v, want %q and %q", tt.Name, all.Names(), cfg.Unserved(), tt.Listed, tt.Known)
		}
	}
}

func TestEnvironmentVariables(t *testing.T) {
	out := logs(t)
	for name, value := range map[string]string{"TEST_TEXT": "x", "TEST_TRUE": " TRUE ", "TEST_FALSE": "false",
		"TEST_REFERENCE": "os.environ/TEST_TEXT", "TEST_UNSET_REFERENCE": "os.environ/TEST_UNSET"} {
		t.Setenv(name, value)
	}
	for _, tt := range readConfigs(t).Environments {
		for name := range tt.Sets {
			unsetenv(t, name)
		}
		unsetenv(t, "A_VARIABLE")
		unsetenv(t, "ANOTHER")
		cfg, err := config.Parse([]byte(tt.Config))
		if (err == nil) != (tt.Sets != nil) {
			t.Errorf("%s: err = %v", tt.Config, err)
		}
		if err == nil && len(cfg.UnsupportedKeys()) != 0 {
			t.Errorf("%s: unsupported %v", tt.Config, cfg.UnsupportedKeys())
		}
		for name, want := range tt.Sets {
			if got, ok := os.LookupEnv(name); ok != (want != nil) || ok && got != *want {
				t.Errorf("%s: %s = %q %v", tt.Config, name, got, ok)
			}
		}
	}
	// the settings that fall back to an environment variable read it, and os.environ/ does not
	for _, name := range []string{config.EnvMasterKey, config.EnvPermitUnsafeMasterKey, config.EnvRequestTimeout} {
		unsetenv(t, name)
	}
	t.Setenv("OPENAI_API_KEY", "sk-process")
	t.Setenv("TEST_KEY", "sk-old")
	cfg, err := config.Parse([]byte(`environment_variables: {OPENAI_API_KEY: sk-918273, TEST_KEY: sk-new, LITELLM_MASTER_KEY: sk-master, REQUEST_TIMEOUT: 7}
model_list:
- {model_name: a, litellm_params: {model: openai/x}}
- {model_name: b, litellm_params: {model: openai/x, api_key: os.environ/TEST_KEY}}
`))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	if ds[0].APIKey != "sk-918273" || ds[1].APIKey != "sk-old" || ds[0].Timeout.Seconds() != 7 || !slices.Equal(cfg.MasterKeys(), []string{"sk-master"}) {
		t.Errorf("%q %q %v %q", ds[0].APIKey, ds[1].APIKey, ds[0].Timeout, cfg.MasterKeys())
	}
	if !strings.Contains(out.String(), "variable=OPENAI_API_KEY") || strings.Contains(out.String(), "sk-") {
		t.Errorf("logs: %s", out)
	}
	unsetenv(t, config.EnvMasterKey)
	cfg, err = config.Parse([]byte("environment_variables: {" + config.EnvPermitUnsafeMasterKey + ": true}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.CheckMasterKey(); err != nil {
		t.Error(err)
	}
}

func TestSupportedEnvironments(t *testing.T) {
	logs(t)
	for _, tt := range []struct {
		here, setting string
		served        bool
	}{
		{"", "~", true}, {"foo", "~", true}, {"", "[production]", false}, {"production", "[production]", true}, {"production", "[staging, production]", true},
		{"staging", "[production]", false}, {"foo", "[foo]", false}, {"production", "[production, foo]", false}, {"production", "production", false},
		{"production", "[]", false}, {"production", "[5]", false}, {"Production", "[production]", false},
	} {
		t.Setenv(config.EnvEnvironment, tt.here)
		cfg, err := config.Parse([]byte("model_list:\n- {model_name: a, litellm_params: {model: openai/x}, model_info: {supported_environments: " + tt.setting + "}}\n"))
		if err != nil || (len(cfg.ModelList) == 1) != tt.served {
			t.Errorf("%+v: %d deployments, %v", tt, len(cfg.ModelList), err)
		}
	}
}

// A complexity router LiteLLM does not make is left out, whatever is wrong with its settings.
func TestRoutersLeftOut(t *testing.T) {
	out := logs(t)
	unsetenv(t, "TYPESAFE_API_KEY")
	const tiers = "tiers: {SIMPLE: m, MEDIUM: m, COMPLEX: m, REASONING: m}"
	for setting, served := range map[string]bool{
		"": false, "complexity_router_config: {}": false, "complexity_router_default_model: m": true, "complexity_router_default_model: 5": false,
		"complexity_router_config: {" + tiers + "}": true, "complexity_router_config: {" + tiers + ", unknown: 1}": true,
		"complexity_router_config: {tiers: {FOO: m}}": false, "complexity_router_config: {tiers: 5}": false, "complexity_router_config: sk-918273": false,
		"complexity_router_config: {" + tiers + ", tier_boundaries: x}": false, "complexity_router_config: {" + tiers + ", classifier_type: sk-918273}": false,
		"complexity_router_config: {" + tiers + ", classifier_type: oss_classifier}": false, "complexity_router_config: {" + tiers + ", default_model: 5}": false,
		"complexity_router_config: {" + tiers + ", dimension_weights: {a: b}}": false, "complexity_router_config: {tiers: {SIMPLE: [m, 5]}}": false,
	} {
		cfg, err := config.Parse([]byte(`model_list:
- {model_name: true, litellm_params: {model: openai/x}}
- {model_name: r, litellm_params: {model: auto_router/complexity_router, ` + setting + `}}
- {model_name: false, litellm_params: {model: openai/x}}
- {model_name: m, litellm_params: {model: openai/x}}
`))
		if err != nil {
			t.Fatal(err)
		}
		ds, err := cfg.Deployments()
		if err != nil {
			t.Fatal(err)
		}
		all, want := llm.NewDeployments(ds, cfg.Unserved()...), "[True r False m]"
		if !served {
			want = "[True False m]"
		}
		if fmt.Sprint(all.Names()) != want || all.Unserved("r") == served {
			t.Errorf("%s: %v", setting, all.Names())
		}
	}
	if strings.Contains(out.String(), "918273") {
		t.Errorf("a value is logged: %s", out)
	}
}
