package config_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
)

// readConfigs is what LiteLLM's proxy makes of config files (testdata/gen/configs.py).
func readConfigs(t *testing.T) (golden struct {
	Includes []struct {
		Name   string
		Files  map[string]string
		Config map[string]any
	}
	Settings []struct {
		Config string
		Read   bool
	}
	Deployments []struct {
		Config string
		Served *struct{ Name, ID string }
	}
}) {
	t.Helper()
	b, err := os.ReadFile("testdata/configs.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &golden); err != nil || len(golden.Includes) == 0 || len(golden.Settings) == 0 || len(golden.Deployments) == 0 {
		t.Fatal(err)
	}
	return golden
}

func writeFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "main.yaml")
}

func TestIncludes(t *testing.T) {
	for _, tt := range readConfigs(t).Includes {
		cfg, err := config.Load(writeFiles(t, tt.Files))
		if tt.Config == nil {
			if err == nil {
				t.Errorf("%s: read as %v", tt.Name, cfg.Unsupported)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tt.Name, err)
			continue
		}
		// the keys are of no section, so they are all here
		got, _ := json.Marshal(cfg.Unsupported)
		want, _ := json.Marshal(tt.Config)
		if string(got) != string(want) && len(tt.Config) > 0 {
			t.Errorf("%s: got %s, want %s", tt.Name, got, want)
		}
	}
}

// The settings of an included config are the config's, also those that keep callers out.
func TestIncludedSettings(t *testing.T) {
	unsetenv(t, config.EnvMasterKey)
	t.Setenv("TEST_INCLUDED_KEY", "sk-included")
	deployment := func(name string) string {
		return "model_list:\n  - model_name: " + name + "\n    litellm_params: {model: openai/x, api_key: k}\n"
	}
	outside := filepath.Join(t.TempDir(), "absolute.yaml")
	if err := os.WriteFile(outside, []byte(deployment("c")), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(writeFiles(t, map[string]string{
		"main.yaml": "include: [b.yaml, " + outside + "]\n" + deployment("a"),
		"b.yaml":    deployment("b") + "general_settings:\n  master_key: os.environ/TEST_INCLUDED_KEY\n",
	}))
	if err != nil {
		t.Fatal(err)
	}
	var names string
	for _, m := range cfg.ModelList {
		names += m.ModelName
	}
	if keys := cfg.MasterKeys(); names != "abc" || len(keys) != 1 || keys[0] != "sk-included" || len(cfg.UnsupportedKeys()) != 0 {
		t.Errorf("models %s, %d keys, unsupported %v", names, len(keys), cfg.UnsupportedKeys())
	}
	if _, err := config.Load(writeFiles(t, map[string]string{
		"main.yaml": "include: [b.yaml]\n" + deployment("a"), "b.yaml": "general_settings:\n  allowed_ips: [10.0.0.1]\n",
	})); err == nil || !strings.Contains(err.Error(), "allowed_ips") {
		t.Errorf("err = %v", err)
	}
}

func TestDeploymentsOfYAML11(t *testing.T) {
	t.Parallel()
	for _, tt := range readConfigs(t).Deployments {
		cfg, err := config.Parse([]byte(tt.Config))
		if tt.Served == nil {
			// the server does not start, rather than without the deployment
			if err == nil || !strings.Contains(err.Error(), "quote it") {
				t.Errorf("%s: err = %v", tt.Config, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tt.Config, err)
			continue
		}
		ds, err := cfg.Deployments()
		if err != nil || len(ds) != 1 || ds[0].ModelName != tt.Served.Name || tt.Served.ID != "" && ds[0].ID != tt.Served.ID {
			t.Errorf("%s: %+v %v, want %+v", tt.Config, ds, err, tt.Served)
		}
	}
}

func TestValuesOfYAML11(t *testing.T) {
	t.Parallel()
	cfg, err := config.Parse([]byte(`
common: &common {timeout: 1:30, rpm: 1_000}
other: &other {timeout: 5, tpm: 010}
router_settings: {cooldown_time: 1:00, disable_cooldowns: off, num_retries: 0x10}
litellm_settings: {request_timeout: 1e3, drop_params: on, cache: No}
model_list:
  - model_name: a
    litellm_params:
      <<: [*other, *common]
      model: openai/x
      model: openai/y
      stream_timeout: yes
    model_info: {input_cost_per_token: 1e-6, since: 2024-10-21}
`))
	if err != nil {
		t.Fatal(err)
	}
	ds, err := cfg.Deployments()
	if err != nil {
		t.Fatal(err)
	}
	d := ds[0]
	if d.UpstreamModel != "y" || d.Timeout != 90*time.Second || d.StreamTimeout != time.Second || *d.Routing.RPM != 1000 || *d.Routing.TPM != 8 || !d.DropParams.Always {
		t.Errorf("%+v", d)
	}
	r := cfg.RouterSettings
	if r.CooldownTime != 60 || r.DisableCooldowns || *r.NumRetries != 16 || cfg.LiteLLMSettings.Cache || cfg.LiteLLMSettings.RequestTimeout != 1000 {
		t.Errorf("%+v %+v", r, cfg.LiteLLMSettings)
	}
	if info, err := json.Marshal(cfg.ModelList[0].ModelInfo); err != nil || string(info) != `{"input_cost_per_token":"1e-6","since":"2024-10-21"}` {
		t.Errorf("%s %v", info, err)
	}
}

// A value that has to be a string and is not is refused without being shown: it may be a key.
func TestUnquotedStrings(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		"general_settings: {master_key: 918273645}\n":                                                                   "line 1: YAML reads the general_settings.master_key as a number: quote it",
		"general_settings: {cost_queue: {type: kafka, sasl_password: 0123}}\n":                                          "line 1: YAML reads the general_settings.cost_queue.sasl_password as a number: quote it",
		"general_settings:\n  master_key: [sk-1, 918273645]\n":                                                          "line 2: YAML reads the general_settings.master_key as a number: quote it",
		"model_list:\n- model_name: a\n  litellm_params: {model: openai/x, api_key: 918273645}\n":                       "line 3: YAML reads the model_list[0].litellm_params.api_key as a number: quote it",
		"model_list:\n- model_name: a\n  litellm_params: {model: openai/x, extra_headers: {x-a: 918273645}}\n":          "line 3: YAML reads the model_list[0].litellm_params.extra_headers.x-a as a number: quote it",
		"model_list:\n- model_name: a\n  litellm_params: {model: azure/x, api_base: http://x, api_version: 2024-10-21}": "line 3: YAML reads the model_list[0].litellm_params.api_version as a date: quote it",
	} {
		if _, err := config.Parse([]byte(body)); err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %s", body, err, want)
		}
	}
}

func TestCostMapOfYAML11(t *testing.T) {
	t.Parallel()
	const rows = "my/model: {litellm_provider: openai, input_cost_per_token: 1e-6, output_cost_per_token: 2.0e-6}\n"
	path := filepath.Join(t.TempDir(), "rows.yaml")
	if err := os.WriteFile(path, []byte(rows), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{path, "\n    " + rows} {
		cfg, err := config.Parse([]byte("general_settings:\n  cost_map: " + setting))
		if err != nil {
			t.Fatal(err)
		}
		if r := cfg.CostMap().Row("my/model"); r == nil || !r.Prices() {
			t.Errorf("%s: no prices", setting)
		}
	}
}

// The types only YAML has reach a setting this proxy ignores without an error, but where LiteLLM does not start.
func TestOtherTypes(t *testing.T) {
	t.Parallel()
	for _, tt := range readConfigs(t).Settings {
		if _, err := config.Parse([]byte(tt.Config)); (err == nil) != tt.Read {
			t.Errorf("%s: err = %v", tt.Config, err)
		}
	}
}

// An error does not show a value of another type than the setting has: it may be a key in the wrong place.
func TestErrorsDoNotShowValues(t *testing.T) {
	t.Parallel()
	deployment := func(params string) string {
		return "model_list:\n- model_name: a\n  litellm_params: {model: openai/x, " + params + "}\n"
	}
	for _, body := range []string{
		"918273: x\n", "model_list: sk-918273\n", "model_list: [sk-918273]\n", "general_settings: sk-918273\n", "general_settings: {918273: x}\n",
		"router_settings: {num_retries: sk-918273}\n", "router_settings: {cooldown_time: sk-918273}\n", "router_settings: {disable_cooldowns: sk-918273}\n",
		"litellm_settings: {drop_params: sk-918273}\n", "litellm_settings: {drop_params: 918273}\n", "litellm_settings: {something: {918273: x}}\n",
		"include: sk-918273\n", deployment("extra_headers: sk-918273"), deployment("timeout: sk-918273"), deployment("aws_region_name: 918273"), deployment("drop_params: sk-918273"), deployment("918273: x"),
		deployment("api_key: [sk-918273]"), deployment("api_key: {sk: 918273}"), deployment("weight: sk-918273"), deployment("num_retries: sk-918273"),
	} {
		cfg, err := config.Parse([]byte(body))
		if err == nil {
			_, err = cfg.Deployments()
		}
		if err == nil || strings.Contains(err.Error(), "9182") || strings.Contains(err.Error(), "sk-") {
			t.Errorf("%s: err = %v", body, err)
		}
	}
}
