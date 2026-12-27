package config_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/nonchan7720/meteor-llm/pkg/domain/router"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/redisstore"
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
      <<: [*common, *other]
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
		"general_settings: {master_key: 918273645}\n":                                                                   "line 1, column 32: YAML reads the general_settings.master_key as a number: quote it",
		"general_settings: {cost_queue: {type: kafka, sasl_password: 0123}}\n":                                          "line 1, column 61: YAML reads the general_settings.cost_queue.sasl_password as a number: quote it",
		"general_settings:\n  master_key: [sk-1, 918273645]\n":                                                          "line 2, column 22: YAML reads the general_settings.master_key as a number: quote it",
		"model_list:\n- model_name: a\n  litellm_params: {model: openai/x, api_key: 918273645}\n":                       "line 3, column 46: YAML reads the model_list[0].litellm_params.api_key as a number: quote it",
		"model_list:\n- model_name: a\n  litellm_params: {model: openai/x, extra_headers: {x-a: 918273645}}\n":          "line 3, column 58: YAML reads the model_list[0].litellm_params.extra_headers.x-a as a number: quote it",
		"model_list:\n- model_name: a\n  litellm_params: {model: azure/x, api_base: http://x, api_version: 2024-10-21}": "line 3, column 69: YAML reads the model_list[0].litellm_params.api_version as a date: quote it",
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

// An error names the setting, the file it is written in and its line there.
func TestErrorsSayWhere(t *testing.T) {
	t.Parallel()
	const comments = "# one\n\n# three\n"
	for _, tt := range []struct {
		name, want string
		files      map[string]string
	}{
		{name: "after comments", want: "line 6, column 23: router_settings.disable_cooldowns is not true or false",
			files: map[string]string{"main.yaml": comments + "router_settings:\n  # five\n  disable_cooldowns:  three # not a flag\n"}},
		{name: "a list", want: "line 8, column 16: model_list[1].litellm_params.localjev is not a mapping",
			files: map[string]string{"main.yaml": comments + "model_list:\n- {model_name: a, litellm_params: {model: openai/x}}\n- litellm_params:\n    model: localjev/x\n    localjev:  [1]\n"}},
		{name: "two", want: "line 2, column 17: general_settings.database_url is not a string\nline 3, column 21: general_settings.cost_keys_header is not a string",
			files: map[string]string{"main.yaml": "general_settings:\n  database_url: [a]\n  cost_keys_header: {b: c}\n"}},
		{name: "a name", want: "line 5, column 16: the name strem is not a setting of general_settings.cost_queue",
			files: map[string]string{"main.yaml": comments + "general_settings:\n  cost_queue: {strem: x}\n"}},
		{name: "a name that may be a key", want: "line 5, column 16: the name is not a setting of general_settings.cost_queue",
			files: map[string]string{"main.yaml": comments + "general_settings:\n  cost_queue: {sk-918273: x}\n"}},
		{name: "a header", want: "line 5, column 42: YAML reads the model_list[0].litellm_params.extra_headers.x-a as a number: quote it",
			files: map[string]string{"main.yaml": comments + "model_list:\n- {litellm_params: {extra_headers: {x-a: 5}}}\n"}},
		{name: "included", want: "the included config DIR/a/b.yaml: line 3, column 22: router_settings.disable_cooldowns is not true or false",
			files: map[string]string{"main.yaml": "include: [a/b.yaml]\n", "a/b.yaml": "# one\nrouter_settings:\n  disable_cooldowns: three\n"}},
		{name: "an included deployment", want: "the included config DIR/b.yaml: line 3, column 45: YAML reads the model_list[1].litellm_params.api_key as a number: quote it",
			files: map[string]string{"main.yaml": "include: [b.yaml]\nmodel_list:\n- {model_name: a, litellm_params: {model: openai/x}}\n", "b.yaml": "# one\nmodel_list:\n- {model_name: a, litellm_params: {api_key: 918273, model: openai/x}}\n"}},
		{name: "an included date", want: "router_settings: the included config DIR/b.yaml: line 2, column 21: YAML reads the value as a date: quote it",
			files: map[string]string{"main.yaml": "include: [b.yaml]\n", "b.yaml": "router_settings:\n  routing_strategy: 2024-10-21\n"}},
		{name: "an included variable", want: "the included config DIR/b.yaml: line 1, column 34: environment variable METEOR_TEST_UNSET is not set",
			files: map[string]string{"main.yaml": "include: [b.yaml]\n", "b.yaml": "general_settings: {database_url: os.environ/METEOR_TEST_UNSET}\n"}},
	} {
		main := writeFiles(t, tt.files)
		_, err := config.Load(main)
		want := "config " + main + ": " + strings.ReplaceAll(tt.want, "DIR", filepath.Dir(main))
		if err == nil || err.Error() != want {
			t.Errorf("%s: err =\n%v, want\n%s", tt.name, err, want)
		}
	}
}

// freeForm are the settings of the mappings Config holds as they are written.
var freeForm = map[string][]string{
	"router_settings.cache_kwargs": {"namespace", "username", "password", "db", "ssl", "socket_timeout", "startup_nodes", "sentinel_password", "other"},
	"litellm_settings.cache_params": {"mode", "ttl", "namespace", "supported_call_types", "excluded_call_types", "max_messages", "default_in_memory_ttl",
		"default_in_redis_ttl", "default_redis_ttl", "redis_startup_nodes", "host", "port", "url", "username", "password", "db", "ssl", "socket_timeout", "other"},
	"litellm_settings.s3_callback_params":                                               {"s3_aws_secret_access_key"},
	"litellm_settings.generic_logger_headers":                                           {"authorization"},
	"router_settings.retry_policy":                                                      {"TimeoutErrorRetries", "sk-918273"},
	"router_settings.model_group_retry_policy":                                          {"a"},
	"router_settings.allowed_fails_policy":                                              {"TimeoutErrorAllowedFails", "sk-918273"},
	"model_list[].model_info":                                                           {"id", "base_model", "rpm", "tpm", "order", "cooldown_time", "allowed_fails", "allowed_fails_policy", "input_cost_per_token"},
	"model_list[].litellm_params.extra_headers":                                         {"authorization"},
	"model_list[].litellm_params.complexity_router_config":                              {"tiers", "classifier_type", "opensource_classifier_config", "token_thresholds"},
	"model_list[].litellm_params.localjev.chat_template_kwargs":                         {"a"},
	"guardrails[].guardrail_info":                                                       {"a"},
	"callback_settings":                                                                 {"otel"},
	"model_list[].litellm_params.complexity_router_config.opensource_classifier_config": {"api_key"},
}

// named are the settings that name something, which an error shows to say what it is about.
var named = []string{"model_list[].model_name", "guardrails[].guardrail_name"}

// settings are the paths of every setting of t under at, a list's entries as "[]".
func settings(at string, t reflect.Type) []string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	var out []string
	switch {
	case t == reflect.TypeFor[yaml.Node]():
	case t.Kind() == reflect.Struct:
		for f := range t.Fields() {
			name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			if name == "" {
				continue
			}
			if at != "" {
				name = at + "." + name
			}
			out = append(append(out, name), settings(name, f.Type)...)
		}
		out = append(out, strings.TrimPrefix(at+".sk-918273", "."))
	case t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Struct:
		out = settings(at+"[]", t.Elem())
	}
	for _, k := range freeForm[at] {
		out = append(append(out, at+"."+k), settings(at+"."+k, reflect.TypeFor[any]())...)
	}
	return out
}

// written is the config of a setting, with the others an entry of its list needs.
func written(path, value string) string {
	root := map[string]any{}
	m := root
	parts := strings.Split(path, ".")
	for i, p := range parts {
		name, list := strings.CutSuffix(p, "[]")
		if i == len(parts)-1 {
			m[name] = "VALUE"
			break
		}
		next := map[string]any{}
		if m[name] = next; list {
			m[name] = []any{next}
		}
		switch m = next; {
		case p == "model_list[]":
			m["model_name"], m["litellm_params"] = "a", map[string]any{"model": "openai/x"}
		case p == "guardrails[]":
			m["guardrail_name"], m["litellm_params"] = "g", map[string]any{"guardrail": "bedrock", "mode": "pre_call"}
		case p == "litellm_params":
			m["model"], m["guardrail"], m["mode"] = "openai/x", "bedrock", "pre_call"
			switch {
			case strings.Contains(path, "localjev"):
				m["model"] = "localjev/x"
			case strings.Contains(path, "complexity"):
				m["model"] = "auto_router/complexity_router"
			}
		case p == "cache_params":
			m["type"], m["host"] = "redis", "127.0.0.1"
			root["litellm_settings"].(map[string]any)["cache"] = true
		case p == "router_settings":
			m["redis_host"], m["redis_port"] = "127.0.0.1", 6379
		case p == "opensource_classifier_config":
			m["model"] = "x"
		}
	}
	b, err := yaml.Marshal(root)
	if err != nil {
		panic(err)
	}
	return strings.Replace(string(b), "VALUE", value, 1)
}

// refusal is every error and warning of the config.
func refusal(body string) error {
	cfg, err := config.Parse([]byte(body))
	if err != nil {
		return err
	}
	none := func(string) (string, bool) { return "", false }
	var errs []error
	ds, err := cfg.Deployments()
	errs = append(errs, err)
	rs, err := cfg.Router()
	if errs = append(errs, err); err == nil {
		_, err = router.New(ds, rs)
		errs = append(errs, err)
	}
	warnings := []string{}
	if r, err := cfg.Redis(none); err != nil {
		errs = append(errs, err)
	} else if r != nil {
		_, err = redisstore.New(r.Options)
		errs, warnings = append(errs, r.Unusable, err), append(warnings, r.Warnings...)
	}
	if c, err := cfg.ResponseCache(none); err != nil {
		errs = append(errs, err)
	} else if c != nil {
		if warnings = append(warnings, c.Warnings...); c.Redis != nil {
			_, err = redisstore.New(*c.Redis)
			errs = append(errs, err)
		}
	}
	_, err = cfg.CacheHitCostRatio()
	errs = append(errs, err)
	for _, w := range warnings {
		errs = append(errs, errors.New(w))
	}
	return errors.Join(errs...)
}

// A value may be a key someone wrote at the wrong place, or without quotes: no error shows one, nor the name of
// a setting there is not.
func TestNoErrorShowsAValue(t *testing.T) {
	var log bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	paths := settings("", reflect.TypeFor[config.Config]())
	if len(paths) < 190 {
		t.Fatalf("%d settings", len(paths))
	}
	refused := map[string]bool{}
	for _, path := range paths {
		if slices.Contains(named, path) {
			continue
		}
		for _, value := range []string{"918273", "-918273", "918273.5", "sk-918273", "'sk-918273\t'", "redis://:918273%zz@h:1/0", "redis://:p@h:1/918273", "[918273]", "[sk-918273]", "{918273: x}",
			"{sk-918273: 918273}", "{sk-918273: sk-918273}", "[{sk-918273: 918273}]", "[[sk-918273]]", "{sk-918273: [{sk-918273: 918273}]}", "{api_key: 918273, model: 918273}", "9182-01-01", "!!binary OTE4Mjcz"} {
			body := written(path, value)
			err := refusal(body)
			if err == nil {
				continue
			}
			refused[path] = true
			if s := err.Error(); strings.Contains(s, "9182") || strings.Contains(s, "sk-") {
				t.Errorf("%s: %s\n\t%s", path, value, strings.ReplaceAll(s, "\n", "\n\t"))
			}
		}
	}
	if s := log.String(); strings.Contains(s, "9182") {
		t.Errorf("logged:\n%s", s)
	}
	t.Logf("%d settings, %d refuse a value", len(paths), len(refused))
}
