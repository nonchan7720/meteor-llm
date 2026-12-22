package config_test

import (
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/config"
)

func TestHideSecrets(t *testing.T) {
	t.Setenv("A_VALUE", "from the environment")
	t.Setenv("A_FLAG", "true")
	t.Setenv("DATABASE_URL", "postgres://user:p%40ss@db.internal:5432/llm?sslkey=/keys/mine")
	t.Setenv("GENERIC_LOGGER_HEADERS", "x-a=first-token,x-b=second-token")
	cfg, err := config.Parse([]byte(`
model_list:
  - model_name: mine
    litellm_params: {model: openai/gpt-4o, api_key: sk-upstream, api_base: "https://api.example.com/hooks/T0KEN", stream: os.environ/A_VALUE, drop_params: os.environ/A_FLAG}
general_settings: {master_key: "sk-first,sk-second"}
`))
	if err != nil {
		t.Fatal(err)
	}
	for text, want := range map[string]string{
		"mine: openai/gpt-4o: not true or false":                                         "mine: openai/gpt-4o: not true or false",
		"key sk-upstream, sk-second":                                                     "key (hidden), (hidden)",
		"got \"from the environment\"":                                                   "got \"(hidden)\"",
		"dial https://api.example.com/hooks/T0KEN: refused":                              "dial https://api.example.com/(hidden): refused",
		"open postgres://user:p%40ss@db.internal:5432/llm?sslkey=/keys/mine":             "open postgres://db.internal:5432/(hidden)",
		"password p@ss or p%40ss, open /keys/mine":                                       "password (hidden) or (hidden), open (hidden)",
		"header first-token":                                                             "header (hidden)",
		"parse \"redis://u:pa/ss@h\": invalid port \":pa\" after host\nand another line": "not a URL\nand another line",
	} {
		if got := cfg.HideSecrets(errors.New(text)); got.Error() != want {
			t.Errorf("%q\nis   %q\nwant %q", text, got, want)
		}
	}
	if got := cfg.HideSecrets(fmt.Errorf("sk-upstream: %w", io.EOF)); !errors.Is(got, io.EOF) {
		t.Error("what the error is, is lost")
	}
	if cfg.HideSecrets(nil) != nil {
		t.Error("an error out of none")
	}
}
