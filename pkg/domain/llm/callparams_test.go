package llm_test

import (
	"maps"
	"reflect"
	"regexp"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

func TestWithoutCallParams(t *testing.T) {
	t.Parallel()
	all := map[string]any{"api_key": "k", "api_base": "b", "base_url": "b", "api_version": "v", "organization": "o", "extra_headers": 1,
		"headers": 1, "timeout": 1, "request_timeout": 1, "stream_timeout": 1, "aws_secret_access_key": "s", "aws_access_key_id": "i",
		"aws_session_token": "t", "client_secret": "s", "azure_ad_token": "t"}
	for api, left := range map[llm.Provider]map[string]any{
		llm.ProviderOpenAI: {"temperature": 1}, llm.ProviderAnthropic: {"temperature": 1}, llm.ProviderAzureChat: {"temperature": 1},
		// LiteLLM's own: it knows azure_ad_token as Azure's alone, and sends OpenAI any field it does not know
		llm.ProviderOpenAIChat: {"temperature": 1, "azure_ad_token": "t"},
	} {
		body := maps.Clone(all)
		body["temperature"] = 1
		if llm.WithoutCallParams(body, api); !reflect.DeepEqual(body, left) {
			t.Errorf("%s: %v left, want %v", api, body, left)
		}
	}
}

func TestAllowsClientParam(t *testing.T) {
	t.Parallel()
	d := llm.Deployment{ClientParams: []llm.ClientParam{{Name: "base_url"}, {Name: "api_base", Pattern: regexp.MustCompile(`https://ok\.`)}}}
	for _, tc := range []struct {
		param string
		value any
		want  bool
	}{
		{"base_url", 1, true}, {"api_base", "https://ok.example", true}, {"api_base", "x https://ok.example", false},
		{"api_base", `https://ok\.`, true}, {"api_base", nil, false}, {"langfuse_host", "x", false},
	} {
		if got := d.AllowsClientParam(tc.param, tc.value); got != tc.want {
			t.Errorf("%s %v: %t, want %t", tc.param, tc.value, got, tc.want)
		}
	}
}
