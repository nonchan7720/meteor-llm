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

// azureGolden is testdata/azure_golden.json, written by LiteLLM (testdata/gen/azure.py).
type azureGolden struct {
	URLs []struct {
		APIBase             string `json:"api_base"`
		APIVersion          string `json:"api_version"`
		ResponsesAPIVersion string `json:"responses_api_version"`
		URL                 string `json:"url"`
		Get                 string `json:"get"`
		Delete              string `json:"delete"`
		Cancel              string `json:"cancel"`
		InputItems          string `json:"input_items"`
	} `json:"urls"`
	Auth []struct {
		APIKey       string            `json:"api_key"`
		ADToken      string            `json:"azure_ad_token"`
		ExtraHeaders map[string]string `json:"extra_headers"`
		Headers      map[string]string `json:"headers"`
	} `json:"auth"`
}

func readAzureGolden(t *testing.T) azureGolden {
	t.Helper()
	b, err := os.ReadFile("testdata/azure_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var g azureGolden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.URLs) == 0 || len(g.Auth) == 0 {
		t.Fatal("testdata/azure_golden.json has no cases")
	}
	return g
}

// TestAzureURLMatchesLiteLLM checks the Responses API's URL, and those of the calls on a stored
// response, against LiteLLM's AzureOpenAIResponsesAPIConfig for each api_base and api-version.
func TestAzureURLMatchesLiteLLM(t *testing.T) {
	for _, c := range readAzureGolden(t).URLs {
		d := llm.Deployment{Provider: llm.ProviderAzure, APIBase: c.APIBase,
			Azure: llm.Azure{APIVersion: c.APIVersion, ResponsesAPIVersion: c.ResponsesAPIVersion}}
		for path, want := range map[string]string{
			"/responses":                    c.URL,
			"/responses/resp_1":             c.Get, // GET and DELETE share it
			"/responses/resp_1/cancel":      c.Cancel,
			"/responses/resp_1/input_items": c.InputItems,
		} {
			got, err := upstream.AzureURL(d, path, "")
			if err != nil {
				t.Errorf("api_base=%s api_version=%q responses_api_version=%q %s: %v", c.APIBase, c.APIVersion, c.ResponsesAPIVersion, path, err)
				continue
			}
			if got != want {
				t.Errorf("api_base=%s api_version=%q responses_api_version=%q %s:\n got %s\nwant %s", c.APIBase, c.APIVersion, c.ResponsesAPIVersion, path, got, want)
			}
		}
		if c.Delete != c.Get {
			t.Errorf("api_base=%s: LiteLLM's DELETE URL %s is not its GET URL %s", c.APIBase, c.Delete, c.Get)
		}
	}
}

func TestAzureURLAddsTheClientsQuery(t *testing.T) {
	d := llm.Deployment{Provider: llm.ProviderAzure, APIBase: "https://res.openai.azure.com"}
	got, err := upstream.AzureURL(d, "/responses/resp_1/input_items", "limit=5&order=asc")
	if err != nil {
		t.Fatal(err)
	}
	if want := "https://res.openai.azure.com/openai/v1/responses/resp_1/input_items?api-version=preview&limit=5&order=asc"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestAzureURLNeedsAnAPIBase(t *testing.T) {
	if _, err := upstream.AzureURL(llm.Deployment{Provider: llm.ProviderAzure}, "/responses", ""); err == nil {
		t.Error("no error for an Azure deployment without api_base")
	}
}

// TestAzureAuthMatchesLiteLLM checks the credential headers a call is sent with against LiteLLM's
// base_validate_azure_environment.
func TestAzureAuthMatchesLiteLLM(t *testing.T) {
	for _, c := range readAzureGolden(t).Auth {
		srv, s := server(t, http.StatusOK, `{"id":"resp_1"}`)
		d := llm.Deployment{Provider: llm.ProviderAzure, UpstreamModel: "dep", APIBase: srv.URL, APIKey: c.APIKey,
			ExtraHeaders: c.ExtraHeaders, Azure: llm.Azure{ADToken: c.ADToken}}
		resp, err := upstream.New(srv.Client()).Send(context.Background(), llm.UpstreamRequest{
			Deployment: d, Method: http.MethodPost, Path: "/responses", Body: []byte(`{"model":"dep"}`)})
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		got := map[string]string{}
		for _, k := range []string{"api-key", "authorization"} {
			if v := s.header.Get(k); v != "" {
				got[k] = v
			}
		}
		if !equalMaps(got, c.Headers) {
			t.Errorf("api_key=%q azure_ad_token=%q extra_headers=%v: sent %v, LiteLLM sends %v", c.APIKey, c.ADToken, c.ExtraHeaders, got, c.Headers)
		}
	}
}

func TestAzureSendsTheResponsesAPI(t *testing.T) {
	srv, s := server(t, http.StatusOK, `{"id":"resp_1"}`)
	d := llm.Deployment{Provider: llm.ProviderAzure, UpstreamModel: "my-gpt", APIBase: srv.URL, APIKey: "sk-az",
		Azure: llm.Azure{APIVersion: "2025-04-01-preview"}}
	resp, err := upstream.New(srv.Client()).Send(context.Background(), llm.UpstreamRequest{
		Deployment: d, Method: http.MethodPost, Path: "/responses", Header: http.Header{"Openai-Beta": {"responses=v1"}},
		Body: []byte(`{"model":"my-gpt","input":"hi"}`)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if s.method != http.MethodPost || s.path != "/openai/responses" || s.query != "api-version=2025-04-01-preview" {
		t.Errorf("sent %s %s?%s", s.method, s.path, s.query)
	}
	if s.body != `{"model":"my-gpt","input":"hi"}` {
		t.Errorf("body %s: not passed as it is", s.body)
	}
	if s.header.Get("Api-Key") != "sk-az" || s.header.Get("Authorization") != "" || s.header.Get("Openai-Beta") != "responses=v1" {
		t.Errorf("headers %v", s.header)
	}
	if want := srv.URL + "/openai/responses?api-version=2025-04-01-preview"; resp.URL != want {
		t.Errorf("URL %s, want %s", resp.URL, want)
	}
}

func equalMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[strings.ToLower(k)]; !ok || bv != v {
			return false
		}
	}
	return true
}
