package azurechat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/llm"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/translatetest"
)

// The golden cases of testdata/gen/gen.py: what LiteLLM sends an Azure deployment, and what it
// makes of the answer.

type goldenError struct {
	Class   string `json:"class"`
	Status  int    `json:"status"`
	Message string `json:"message"`
}

type requestCase struct {
	Name       string         `json:"name"`
	Deployment string         `json:"deployment"`
	Messages   []any          `json:"messages"`
	Params     map[string]any `json:"params"`
	APIVersion string         `json:"api_version"`
	APIBase    string         `json:"api_base"`
	DropParams bool           `json:"drop_params"`
	BaseModel  string         `json:"base_model"`
	ModelInfo  map[string]any `json:"model_info"`
	Auth       map[string]any `json:"auth"`
	Want       struct {
		Path    string            `json:"path"`
		Headers map[string]string `json:"headers"`
		Body    map[string]any    `json:"body"`
		Error   *goldenError      `json:"error"`
	} `json:"want"`
}

func loadGolden[T any](t *testing.T, name string) []T {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var out []T
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func goldenMessages(t *testing.T) *translatetest.Messages {
	t.Helper()
	return translatetest.LoadMessages(t, filepath.Join("testdata", "messages.golden.json"))
}

// requestPending are the request cases meteor-llm answers otherwise than LiteLLM, and why.
var requestPending = map[string]string{}

func TestGoldenRequests(t *testing.T) {
	messages := goldenMessages(t)
	for _, c := range loadGolden[requestCase](t, "requests.json") {
		name := c.Name
		if c.APIBase == "" && c.Auth == nil && !strings.HasPrefix(name, "url/") {
			name = c.Deployment + "/" + c.Name
		}
		t.Run(name, func(t *testing.T) {
			if reason, ok := requestPending[c.Name]; ok {
				t.Skip(reason)
			}
			opts := Options{APIVersion: c.APIVersion, DropParams: c.DropParams, BaseModel: strings.TrimPrefix(c.BaseModel, "azure/")}
			for _, k := range []string{"supports_prompt_cache_breakpoint", "supports_openai_prompt_cache_breakpoint"} {
				if v, ok := c.ModelInfo[k].(bool); ok {
					opts.CacheBreakpoints = &v
				}
			}
			call, err := Request(c.Deployment, c.Messages, c.Params, opts)
			if c.Want.Error != nil {
				if err == nil {
					t.Fatalf("want error %s, got %s", c.Want.Error.Message, jsonText(t, call.Body))
				}
				msg := translatetest.CheckError(t, err, translatetest.LiteLLMError{Status: c.Want.Error.Status, Class: c.Want.Error.Class, Message: c.Want.Error.Message})
				messages.Check(t, "request/"+name, msg)
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			got, want := normalizeJSON(t, call.Body), normalizeJSON(t, wireBody(c.Want.Body))
			if !reflect.DeepEqual(got, want) {
				t.Errorf("mismatch\n got: %s\nwant: %s", jsonText(t, got), jsonText(t, want))
			}
		})
	}
}

// wireBody is a recorded body without what the stream adds to it (the bridge sets stream).
func wireBody(b map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range b {
		if k != "stream" {
			out[k] = v
		}
	}
	return out
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

type responseCase struct {
	Name   string         `json:"name"`
	Params map[string]any `json:"params"`
	Reply  map[string]any `json:"reply"`
	Status int            `json:"status"`
	Want   struct {
		Response map[string]any `json:"response"`
		Error    *goldenError   `json:"error"`
	} `json:"want"`
}

func TestGoldenResponses(t *testing.T) {
	for _, c := range loadGolden[responseCase](t, "responses.json") {
		t.Run(c.Name, func(t *testing.T) {
			if c.Want.Error != nil {
				body, _ := json.Marshal(c.Reply)
				if got := llm.ProviderErrorClass(llm.ProviderAzure, c.Status, string(body)); got != c.Want.Error.Class {
					t.Errorf("class %s, want %s", got, c.Want.Error.Class)
				}
				return
			}
			got, err := Response(c.Reply, false)
			if err != nil {
				t.Fatal(err)
			}
			if g, w := normalizeJSON(t, got), normalizeJSON(t, c.Want.Response); !reflect.DeepEqual(g, w) {
				t.Errorf("mismatch\n got: %s\nwant: %s", jsonText(t, g), jsonText(t, w))
			}
		})
	}
}
