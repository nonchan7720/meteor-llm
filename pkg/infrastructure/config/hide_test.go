package config_test

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
)

func TestHideSecrets(t *testing.T) {
	t.Setenv("A_VALUE", "from the environment")
	t.Setenv("A_FLAG", "true")
	t.Setenv("DATABASE_URL", "postgres://user:p%40ss@db.internal:5432/llm?sslkey=/keys/of-us")
	t.Setenv("KAFKA_BROKERS", "k3.internal:9092, sasl:br0ker-pass@k4.internal:9092")
	t.Setenv("BAD_URL", "redis://someone:un/read:able@cache.internal:6379/x/t0ken?p=query-value")
	t.Setenv("GENERIC_LOGGER_HEADERS", "x-a=first-token,x-b=second-token")
	cfg, err := config.Parse([]byte(`
model_list:
  - model_name: mine
    litellm_params: {model: openai/gpt-4o, api_key: sk-upstream, api_base: "https://api.example.com/hooks/T0KEN", stream: os.environ/A_VALUE, drop_params: os.environ/A_FLAG}
general_settings: {master_key: "sk-first,sk-second", brokers: ["k1.internal:9092", "[::1]:9092"], redis_url: "redis://no body@h.internal/"}
router_settings: {redis_url: "redis://h.internal/litellm", redis_host: cache-01internal, routing_strategy: "simple s3cr3tMARK"}
`))
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]string{
		"mine: openai/gpt-4o: not true or false":                                      "mine: openai/gpt-4o: not true or false",
		"key sk-upstream, sk-second":                                                  "key (hidden), (hidden)",
		"got \"from the environment\"":                                                "got \"(hidden)\"",
		"dial https://api.example.com/hooks/T0KEN: refused":                           "dial https://api.example.com/(hidden): refused",
		"open postgres://user:p%40ss@db.internal:5432/llm?sslkey=/keys/of-us":         "open postgres://db.internal:5432/(hidden)",
		"password p@ss or p%40ss, open /keys/of-us":                                   "password (hidden) or (hidden), open (hidden)",
		"dial k1.internal:9092, [::1]:9092, k3.internal:9092: refused":                "dial k1.internal:9092, [::1]:9092, k3.internal:9092: refused",
		"broker sasl:br0ker-pass@k4.internal:9092, br0ker-pass":                       "broker (hidden)@k4.internal:9092, (hidden)",
		"someone at cache.internal:6379: un/read:able, able, t0ken, query-value":      "someone at cache.internal:6379: (hidden), (hidden), (hidden), (hidden)",
		"open redis://someone:un/read:able@cache.internal:6379/x/t0ken?p=query-value": "open (hidden)",
		"line 1: cannot unmarshal !!str `a`b`c` into int\n  line 2: cannot unmarshal !!seq into string\n  line 3: cannot unmarshal !!str `` into ...` into bool": "line 1: cannot unmarshal !!str (hidden) into int\n  line 2: cannot unmarshal !!seq into string\n  line 3: cannot unmarshal !!str (hidden) into bool",
		"line 1: cannot unmarshal !mine `abc` into int":       "line 1: cannot unmarshal (hidden) into int",
		"yaml: cannot decode !!str `a ` as a b`c` as a !!int": "yaml: cannot decode (hidden) as a !!int",
		"header first-token": "header (hidden)",
		"strategy \"simple s3cr3tMARK\", s3cr3tMARKS at cache-01internal":                                                  "strategy \"simple (hidden)\", s3cr3tMARKS at cache-01internal",
		"line 1: field redis_url=redis://u:p@h not found in type config.X\n  line 2: field a b not found in type config.Y": "line 1: field (hidden) not found in type config.X\n  line 2: field (hidden) not found in type config.Y",
		"parse \"redis://u:pa/ss@h\": invalid port \":pa\" after host\nand another line":                                   "not a URL\nand another line",
	} {
		if got := cfg.HideSecrets(errors.New(text)); got.Error() != want {
			t.Errorf("%q\nis   %q\nwant %q", text, got, want)
		}
	}
	if got := cfg.HideSecrets(fmt.Errorf("sk-upstream: %w", io.EOF)); !errors.Is(got, io.EOF) {
		t.Error("what the error is, is lost")
	}
	if err := errors.New("litellm_settings: the database litellm-2 is no litellm"); cfg.HideSecrets(err).Error() != "litellm_settings: the database (hidden)-2 is no (hidden)" {
		t.Errorf("a part of a path is no whole word: %v", cfg.HideSecrets(err))
	}
	if cfg.HideSecrets(nil) != nil {
		t.Error("an error out of none")
	}
}

// What an alias stands for is a secret by the setting it is used in; one that holds itself has an end.
func TestHideSecretsOfAliases(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"x: &r {a: [*r], b: plain-token-of-mine}\ngeneral_settings: {master_key: *r}\nmodel_list: 5",
		"x: &r plain-token-of-mine\ngeneral_settings: {master_key: *r, cost_map: plain-token-of-mine}",
	} {
		if _, err := config.Parse([]byte(text)); err == nil || strings.Contains(err.Error(), "plain-token") {
			t.Errorf("%v", err)
		}
	}
}

// A key written in the place of a variable's name is not told as one.
func TestUnsetVariable(t *testing.T) {
	t.Parallel()
	for name, told := range map[string]bool{
		"NOT_SET_BY_ANYONE_2": true, "notSet": true,
		"sk-plain": false, "": false, "ghp_16C7e42F292c6912E7710c838347Ae178B4a": false, "AKIAIOSFODNN7EXAMPLE": false, "dGhpc0lzQVNlY3JldA": false, "2nd": false,
	} {
		_, err := config.Parse([]byte("general_settings: {master_key: os.environ/" + name + "}"))
		if err == nil || !strings.Contains(err.Error(), "line 1") || name != "" && strings.Contains(err.Error(), name) != told {
			t.Errorf("%q: %v", name, err)
		}
	}
}
