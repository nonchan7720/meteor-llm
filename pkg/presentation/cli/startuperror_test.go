package cli

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/logseal"
)

// What is wrong with a config is printed as it is, and says so without the credentials in it: one in its place, in
// a URL, or in a setting it is not meant for.
func TestStartupErrorsQuoteNoSecret(t *testing.T) {
	const secret = "s3cr3tMARK"
	for _, name := range []string{"CONFIG_FILE_PATH", "DATABASE_URL", "LITELLM_MASTER_KEY", "LITELLM_SALT_KEY"} {
		t.Setenv(name, "")
		_ = os.Unsetenv(name)
	}
	general := "general_settings: {master_key: sk-m, "
	for name, c := range map[string]string{
		"router redis":           "router_settings: {redis_url: 'redis://user:" + secret + "/x@127.0.0.1:1/0'}",
		"router redis no scheme": "router_settings: {redis_url: ':" + secret + "@h:1'}",
		"router redis db":        "router_settings: {redis_url: 'redis://127.0.0.1:1/" + secret + "'}",
		"router redis query":     "router_settings: {redis_url: 'redis://127.0.0.1:1/0?" + secret + "=1&db=" + secret + "'}",
		"router redis port":      "router_settings: {redis_host: h, redis_port: " + secret + "}",
		"router redis env":       "router_settings: {redis_url: os.environ/MY_ADDRESS}",
		"cache redis":            "litellm_settings: {cache: true, cache_params: {type: redis, url: 'redis://user:" + secret + "/x@127.0.0.1:1/0'}}",
		"cache type":             "litellm_settings: {cache: true, cache_params: {type: os.environ/MY_VALUE}}",
		"cache ttl":              "litellm_settings: {cache: true, cache_params: {type: local, ttl: os.environ/MY_VALUE}}",
		"queue redis":            general + "database_url: 'sqlite://:memory:', cost_queue: {type: redis, redis_url: 'redis://user:" + secret + "/x@127.0.0.1:1/0'}}",
		"queue type":             general + "database_url: 'sqlite://:memory:', cost_queue: {type: os.environ/MY_VALUE}}",
		"mysql password":         general + "database_url: 'mysql://user:" + secret + "/x@127.0.0.1:1/db'}",
		"mysql refused":          general + "database_url: 'mysql://user:" + secret + "@127.0.0.1:1/db'}",
		"mysql query":            general + "database_url: 'mysql://user:p@127.0.0.1:1/db?tls=" + secret + "&parseTime=" + secret + "'}",
		"mysql query bool":       general + "database_url: 'mysql://user:p@127.0.0.1:1/db?parseTime=" + secret + "'}",
		"postgres password":      general + "database_url: 'postgres://user:" + secret + "/x@127.0.0.1:1/db'}",
		"postgres refused":       general + "database_url: 'postgres://user:" + secret + "@127.0.0.1:1/db'}",
		"postgres query":         general + "database_url: 'postgres://user:p@127.0.0.1:1/db?password=" + secret + "&sslmode=" + secret + "'}",
		"postgres sslpassword":   general + "database_url: 'postgres://user:p@127.0.0.1:1/db?sslpassword=" + secret + "&connect_timeout=x'}",
		"postgres sslkey":        general + "database_url: 'postgres://user:p@127.0.0.1:1/db?sslkey=" + secret + "&sslcert=" + secret + "'}",
		"postgres schema":        general + "database_url: 'postgres://user:p@127.0.0.1:1/db?connection_limit=" + secret + "'}",
		"no database url":        general + "database_url: 'user:" + secret + "@tcp(127.0.0.1:1)/db'}",
		"sqlite":                 general + "database_url: 'sqlite:///nonexistent/" + secret + "/x.db?_pragma=" + secret + "'}",
		"yaml type":              "general_settings: {master_key: sk-m, store_model_in_db: true}\nmodel_list: {api_key: " + secret + "}",
		"yaml scalar":            "model_list: " + secret,
		"yaml env":               "model_list: os.environ/MY_VALUE",
		"yaml unknown":           "model_list:\n- model_name: m\n  litellm_params: " + secret,
		"yaml anchor":            "general_settings: {master_key: *" + secret + "}",
		"yaml syntax":            "general_settings:\n  master_key: \"" + secret + "\\q\"\n",
		"yaml duplicate":         "litellm_settings:\n  " + secret + ": 1\n  " + secret + ": 2\n",
		"yaml backtick":          "general_settings: {master_key: sk-m, store_model_in_db: true}\nmodel_list: \"`" + secret[:4] + "`x\"",
		"yaml tag":               general + "max_parallel_requests: !!int \"a`" + secret + "\"}",
		"unknown setting":        general + secret + ": 1, database_url: 'user:p@tcp(127.0.0.1:1)/db'}",
		"timeout env":            "model_list:\n- {model_name: m, litellm_params: {model: openai/gpt-4o, timeout: os.environ/MY_VALUE}}",
		"drop params":            "litellm_settings: {drop_params: os.environ/MY_VALUE}",
		"model":                  "model_list:\n- {model_name: m, litellm_params: {model: os.environ/MY_VALUE}}",
		"guardrail mode":         "guardrails:\n- {guardrail_name: g, litellm_params: {guardrail: bedrock, mode: os.environ/MY_VALUE}}",
		"guardrail type":         "guardrails:\n- {guardrail_name: g, litellm_params: {guardrail: os.environ/MY_VALUE, mode: pre_call}}",
		"guardrail settings":     "guardrails:\n- {guardrail_name: g, litellm_params: {guardrail: bedrock, mode: pre_call, guardrailIdentifier: x, guardrailVersion: '1', mask_request_content: os.environ/MY_VALUE}}",
		"callback":               "litellm_settings: {callbacks: [" + secret + "]}",
		"callback env":           "litellm_settings: {callbacks: [os.environ/MY_VALUE]}",
		"callback settings":      "litellm_settings: {callbacks: [a]}\ncallback_settings: {a: {callback_type: generic_api, endpoint: 'http://h', headers: " + secret + "}}",
		"callback header":        "litellm_settings: {callbacks: [a]}\ncallback_settings: {a: {callback_type: generic_api, endpoint: 'http://h', headers: {x: [" + secret + "]}}}",
		"callback retries":       "litellm_settings: {callbacks: [a]}\ncallback_settings: {a: {callback_type: generic_api, endpoint: 'http://h', max_retries: os.environ/MY_VALUE, headers: {}}}",
		"retention":              general + "database_url: 'sqlite://:memory:', maximum_blocked_texts_retention_period: os.environ/MY_VALUE}",
		"cost map":               general + "cost_map: os.environ/MY_VALUE}",
		"localjev":               "model_list:\n- {model_name: m, litellm_params: {model: localjev/" + secret + "}}",
		"router strategy":        "router_settings: {routing_strategy: os.environ/MY_VALUE}",
		"router number":          "router_settings: {num_retries: os.environ/MY_VALUE, cooldown_time: os.environ/MY_VALUE, allowed_fails: os.environ/MY_VALUE}",
		// a password that a / ends early, without a user info for the parser
		"router redis slash":   "router_settings: {redis_url: 'redis://user:12/" + secret + "@127.0.0.1:1/0'}",
		"cache redis slash":    "litellm_settings: {cache: true, cache_params: {type: redis, url: 'redis://user:12/" + secret + "@127.0.0.1:1/0'}}",
		"postgres slash":       general + "database_url: 'postgres://user:12/" + secret + "@127.0.0.1:1/db'}",
		"postgres hash":        general + "database_url: 'postgres://127.0.0.1:1/" + secret + "#x@127.0.0.1:1/db'}",
		"postgres at":          general + "database_url: 'postgres://user:p@127.0.0.1:1/" + secret + "@127.0.0.1:1/db'}",
		"mysql slash":          general + "database_url: 'mysql://user:12/" + secret + "@127.0.0.1:1/db'}",
		"postgres name":        general + "database_url: 'postgres://user:p@127.0.0.1:1/" + secret + "'}",
		"alias":                "x: &r 'redis://127.0.0.1:1/" + secret + "'\nrouter_settings: {redis_url: *r}",
		"alias of a mapping":   "x: &r {type: redis, password: [" + secret + "]}\nlitellm_settings: {cache: true, cache_params: *r}",
		"merged":               "x: &r {url: 'redis://127.0.0.1:1/" + secret + "'}\nlitellm_settings: {cache: true, cache_params: {<<: *r, type: redis}}",
		"queue misspelt":       general + "database_url: 'sqlite://:memory:', cost_queue: {type: redis, 'redis_url=redis://u:" + secret + "@h': }}",
		"queue misspelt lines": general + "database_url: 'sqlite://:memory:', cost_queue: {type: redis, \"redis_url\\n=" + secret + "\": 1}}",
		"unset":                "model_list:\n- {model_name: m, litellm_params: {model: openai/gpt-4o, api_key: os.environ/sk-" + secret + "}}",
		"unset key":            "model_list:\n- {model_name: m, litellm_params: {model: openai/gpt-4o, api_key: os.environ/" + secret + "0123456789}}",
		"cache kwarg":          "router_settings: {redis_host: h, redis_port: 1, cache_kwargs: {" + secret + ": 1}, routing_strategy: x}",
		"cache param":          "litellm_settings: {cache: true, cache_params: {type: redis, url: 'redis://127.0.0.1:x', " + secret + ": 1}}",
		"cache param local":    "litellm_settings: {cache: true, callbacks: [x], cache_params: {type: local, " + secret + ": 1}}",
		"retry policy":         "router_settings: {retry_policy: {" + secret + ": 1}}",
		"model name":           "model_list:\n- {model_name: m, litellm_params: {model: openai2/" + secret + "}}",
	} {
		if strings.Contains(c, "MY_VALUE") {
			t.Setenv("MY_VALUE", secret)
		} else if strings.Contains(c, "MY_ADDRESS") {
			t.Setenv("MY_ADDRESS", "redis://user:"+secret+"/x@127.0.0.1:1/0")
		}
		path := filepath.Join(t.TempDir(), "config.yaml")
		if !strings.Contains(c, "master_key") {
			c += "\ngeneral_settings: {master_key: sk-m}"
		}
		if err := os.WriteFile(path, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		var out bytes.Buffer
		cmd := NewRootCommand()
		cmd.SetArgs([]string{"proxy", "--config", path, "--host", "127.0.0.1", "--port", "0"})
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		err := cmd.ExecuteContext(ctx)
		cancel()
		_ = os.Unsetenv("MY_VALUE")
		_ = os.Unsetenv("MY_ADDRESS")
		if err == nil {
			t.Errorf("%s: started", name)
		} else if printed := err.Error() + "\n" + out.String(); strings.Contains(printed, secret[:4]) {
			t.Errorf("%s: %s", name, printed)
		}
	}
}

// Nor is a number that is a password quoted, as it is or as it was read.
func TestStartupErrorQuotesNoNumber(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for name, c := range map[string]string{
		"cache password": "litellm_settings: {cache: true, cache_params: {type: redis, host: h, password: 0123456789}}",
		"cache kwarg":    "router_settings: {redis_host: h, redis_port: 1, cache_kwargs: {password: 0123456789}}",
		"drop params":    "litellm_settings: {drop_params: 123456789.5}",
		"order":          "model_list:\n- {model_name: m, litellm_params: {model: openai/gpt-4o, order: 123456789.5}}",
	} {
		if err := os.WriteFile(path, []byte(c+"\ngeneral_settings: {master_key: sk-m}"), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := NewRootCommand()
		cmd.SetArgs([]string{"proxy", "--config", path, "--host", "127.0.0.1", "--port", "0"})
		cmd.SetErr(io.Discard)
		if err := cmd.ExecuteContext(t.Context()); err == nil || strings.Contains(strings.ReplaceAll(err.Error(), ".", ""), "123456") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The name of a setting that is left out is in the log for who has its key only.
func TestSettingsLeftOutAreNotNamed(t *testing.T) {
	cfg, err := config.Parse([]byte("router_settings: {redis_host: h, redis_port: 1, cache_kwargs: {s3cr3tMARK: 1}}\n" +
		"litellm_settings: {cache: true, cache_params: {type: local, s3cr3tMARK: 1}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	logger := slog.New(logseal.NewHandler(slog.NewJSONHandler(&out, nil), logseal.New("k")))
	store, err := sharedState(t.Context(), cfg, logger)
	if err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	if _, _, err := responseCache(cfg, logger); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "s3cr3tMARK") || strings.Count(out.String(), `"count":1,"names":"enc:v1:`) != 2 {
		t.Errorf("logged %s", out.String())
	}
}
