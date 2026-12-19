package upstream_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/infrastructure/upstream"
)

// azureChatCase is a url/ or auth/ case of the Chat Completions golden LiteLLM wrote
// (pkg/domain/translate/azurechat/testdata/gen): where LiteLLM's client sent the call, and with
// which credentials.
type azureChatCase struct {
	Name       string             `json:"name"`
	Deployment string             `json:"deployment"`
	APIBase    *string            `json:"api_base"`
	APIVersion *string            `json:"api_version"`
	Auth       map[string]*string `json:"auth"`
	Want       struct {
		Path    string            `json:"path"`
		Headers map[string]string `json:"headers"`
		Body    map[string]any    `json:"body"`
	} `json:"want"`
}

// the golden's credentials (gen.py's _kwargs)
const azureGoldenKey = "sk-azure"

func readAzureChatCases(t *testing.T) []azureChatCase {
	t.Helper()
	b, err := os.ReadFile("../../domain/translate/azurechat/testdata/requests.json")
	if err != nil {
		t.Fatal(err)
	}
	var all []azureChatCase
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	var out []azureChatCase
	for _, c := range all {
		if strings.HasPrefix(c.Name, "url/") || strings.HasPrefix(c.Name, "auth/") {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		t.Fatal("requests.json has no url/ or auth/ cases")
	}
	return out
}

// TestAzureChatMatchesLiteLLM sends each case's body and checks the path, query and credentials
// against those LiteLLM's AzureChatCompletion sent.
func TestAzureChatMatchesLiteLLM(t *testing.T) {
	for _, c := range readAzureChatCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			srv, s := server(t, http.StatusOK, `{}`)
			base := srv.URL
			if c.APIBase != nil {
				base = strings.ReplaceAll(*c.APIBase, "{base}", srv.URL)
			}
			d := llm.Deployment{Provider: llm.ProviderAzure, UpstreamModel: c.Deployment, APIBase: base, APIKey: azureGoldenKey}
			if c.APIVersion != nil {
				d.Azure.APIVersion = *c.APIVersion
			}
			if k, ok := c.Auth["api_key"]; ok && k == nil {
				d.APIKey = ""
			}
			if tok := c.Auth["azure_ad_token"]; tok != nil {
				d.Azure.ADToken = *tok
			}
			body, _ := json.Marshal(c.Want.Body)
			resp, err := upstream.New(srv.Client()).Send(context.Background(), llm.UpstreamRequest{
				Deployment: d, Method: http.MethodPost, Path: llm.AzureChatPath, Body: body})
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			got := s.path
			if s.query != "" {
				got += "?" + s.query
			}
			if got != c.Want.Path {
				t.Errorf("sent to %s, LiteLLM to %s", got, c.Want.Path)
			}
			headers := map[string]string{}
			for _, k := range []string{"api-key", "authorization"} {
				if v := s.header.Get(k); v != "" {
					headers[k] = v
				}
			}
			if !equalMaps(headers, c.Want.Headers) {
				t.Errorf("sent %v, LiteLLM %v", headers, c.Want.Headers)
			}
			if want := srv.URL + c.Want.Path; resp.URL != want {
				t.Errorf("URL %s, want %s", resp.URL, want)
			}
		})
	}
}

func TestAzureChatURLReadsAZUREAPIVERSION(t *testing.T) {
	d := llm.Deployment{Provider: llm.ProviderAzure, APIBase: "https://res.openai.azure.com",
		Azure: llm.Azure{EnvAPIVersion: "2024-10-21"}}
	got, err := upstream.AzureChatURL(d, "my-gpt", "")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://res.openai.azure.com/openai/deployments/my-gpt/chat/completions?api-version=2024-10-21"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	// a v1 API base takes no AZURE_API_VERSION, and api_version is above both
	for base, want := range map[string]string{
		"https://res.openai.azure.com/openai/v1":                     "https://res.openai.azure.com/openai/v1/chat/completions",
		"https://res.services.ai.azure.com/api/projects/p/openai/v1": "https://res.services.ai.azure.com/api/projects/p/openai/v1/chat/completions",
	} {
		d.APIBase = base
		if got, _ := upstream.AzureChatURL(d, "my-gpt", ""); got != want {
			t.Errorf("%s: got %s, want %s", base, got, want)
		}
	}
	d.APIBase, d.Azure.APIVersion = "https://res.openai.azure.com", "none"
	if got, _ := upstream.AzureChatURL(d, "my-gpt", ""); got != "https://res.openai.azure.com/openai/v1/chat/completions" {
		t.Errorf("api_version none: got %s", got)
	}
	if _, err := upstream.AzureChatURL(llm.Deployment{Provider: llm.ProviderAzure}, "m", ""); err == nil {
		t.Error("no error without api_base")
	}
}
