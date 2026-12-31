package config_test

import (
	"os"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/domain/cost"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/upstream"
)

// What get_model_info asks the ollama and lemonade servers with: the environment as get_secret_str
// reads it (OLLAMA_API_KEY as os.environ has it first), the cache size as get_env_int reads it, the
// module_level_client's timeout of litellm.request_timeout.
func TestModelInfoServers(t *testing.T) {
	unset := func() {
		for _, name := range []string{config.EnvOllamaAPIBase, config.EnvOllamaAPIKey, config.EnvLemonadeAPIBase,
			config.EnvLemonadeAPIKey, config.EnvMaxLRUCacheSize, config.EnvRequestTimeout} {
			t.Setenv(name, "")
			_ = os.Unsetenv(name)
		}
	}
	parse := func(yaml string) *config.Config {
		cfg, err := config.Parse([]byte(yaml))
		if err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	secs := func(s float64) upstream.ModelInfoTimeout { return upstream.ModelInfoTimeoutOf(s) }
	for _, tc := range []struct {
		name     string
		env      map[string]string
		yaml     string
		settings cost.ServerSettings
		timeout  upstream.ModelInfoTimeout
	}{
		{name: "none", yaml: "model_list: []\n", settings: cost.ServerSettings{CacheSize: 64}, timeout: secs(6000)},
		{
			name: "set", yaml: "model_list: []\n",
			env: map[string]string{config.EnvOllamaAPIBase: " http://o/ ", config.EnvOllamaAPIKey: "true", config.EnvLemonadeAPIBase: "http://l",
				config.EnvLemonadeAPIKey: "lk", config.EnvMaxLRUCacheSize: " 1_0 ", config.EnvRequestTimeout: " 2.5 "},
			settings: cost.ServerSettings{OllamaAPIBase: " http://o/ ", OllamaAPIKey: "true", LemonadeAPIBase: "http://l", LemonadeAPIKey: "lk", CacheSize: 10},
			timeout:  secs(2.5),
		},
		{
			name:     "booleans",
			yaml:     "model_list: []\n",
			env:      map[string]string{config.EnvOllamaAPIBase: " TRUE ", config.EnvLemonadeAPIBase: "False", config.EnvLemonadeAPIKey: "true", config.EnvMaxLRUCacheSize: "lots", config.EnvRequestTimeout: "soon"},
			settings: cost.ServerSettings{OllamaAPIBaseTrue: true, CacheSize: 64},
			timeout:  secs(6000),
		},
		{name: "number", yaml: "litellm_settings:\n  request_timeout: 3\n", env: map[string]string{config.EnvRequestTimeout: "9"}, settings: cost.ServerSettings{CacheSize: 64}, timeout: secs(3)},
		{name: "merged", yaml: "litellm_settings:\n  <<: {request_timeout: 3}\n", settings: cost.ServerSettings{CacheSize: 64}, timeout: secs(3)},
		{name: "an alias", yaml: "general_settings: {cost_keys_header: &three 3}\nlitellm_settings: {request_timeout: *three}\n", settings: cost.ServerSettings{CacheSize: 64}, timeout: secs(3)},
		{name: "a number only in YAML 1.2", yaml: "litellm_settings:\n  request_timeout: 3e0\n", settings: cost.ServerSettings{CacheSize: 64}, timeout: upstream.DefaultModelInfoTimeout},
		{name: "string", yaml: "litellm_settings:\n  request_timeout: \"3\"\n", env: map[string]string{config.EnvRequestTimeout: "9"}, settings: cost.ServerSettings{CacheSize: 64}, timeout: upstream.DefaultModelInfoTimeout},
		{name: "null", yaml: "litellm_settings:\n  request_timeout: null\n", settings: cost.ServerSettings{CacheSize: 64}, timeout: upstream.DefaultModelInfoTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unset()
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			settings, timeout := parse(tc.yaml).ModelInfoServers()
			if settings != tc.settings {
				t.Errorf("settings %+v, want %+v", settings, tc.settings)
			}
			if timeout.Connect != tc.timeout.Connect || timeout.Read != tc.timeout.Read || (timeout.Err == nil) != (tc.timeout.Err == nil) {
				t.Errorf("timeout %+v, want %+v", timeout, tc.timeout)
			}
		})
	}
	if d := upstream.DefaultModelInfoTimeout; d.Connect != 5*time.Second || d.Read != 600*time.Second {
		t.Errorf("httpx's default %+v", d)
	}
}
