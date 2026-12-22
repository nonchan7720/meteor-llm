package proxy

import (
	"net/http"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
)

// TestSetHeader: get_custom_headers leaves out a header without a value and one Latin-1 cannot encode.
func TestSetHeader(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{
		"gpt":  "gpt",
		"":     "",
		"None": "",
		"café": "caf\xe9",
		"モデル":  "",
	} {
		h := http.Header{}
		setHeader(h, "x-litellm-model-group", value)
		if got := h.Get("x-litellm-model-group"); got != want {
			t.Errorf("%q is sent as %q, want %q", value, got, want)
		}
	}
}

// TestReportedAPIBase: the api base LiteLLM names (get_api_base, _reported_api_base).
func TestReportedAPIBase(t *testing.T) {
	t.Parallel()
	const runtime = "https://bedrock-runtime.us-east-1.amazonaws.com"
	for name, tt := range map[string]struct {
		d         llm.Deployment
		url, want string
	}{
		"configured":              {llm.Deployment{Provider: llm.ProviderAnthropic, ConfiguredAPIBase: "https://a.example/v1?k=1"}, "https://a.example/v1/messages", "https://a.example/v1"},
		"with a password":         {llm.Deployment{Provider: llm.ProviderAnthropic, ConfiguredAPIBase: "https://user:p@ss@a.example:8443/v1/@x?k=1"}, "https://a.example/v1/messages", "https://a.example:8443/v1/@x"},
		"a password, no scheme":   {llm.Deployment{Provider: llm.ProviderAnthropic, ConfiguredAPIBase: "user:pass@a.example"}, "", "a.example"},
		"openai's own":            {llm.Deployment{Provider: llm.ProviderOpenAI}, "https://api.openai.com/v1/responses", "https://api.openai.com"},
		"from the environment":    {llm.Deployment{Provider: llm.ProviderAnthropic, APIBase: "https://env.example"}, "https://env.example/v1/messages", ""},
		"bedrock, not configured": {llm.Deployment{Provider: llm.ProviderBedrock}, runtime + "/model/m/converse", ""},
		"bedrock, another host":   {llm.Deployment{Provider: llm.ProviderBedrock, ConfiguredAPIBase: "https://b.example"}, runtime + "/model/m/converse", runtime},
	} {
		if got := reportedAPIBase(answer{deployment: tt.d, url: tt.url}); got != tt.want {
			t.Errorf("%s: %q, want %q", name, got, tt.want)
		}
	}
}
