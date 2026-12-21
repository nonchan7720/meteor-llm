package cost

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

// modelInfoGolden is testdata/modelinfo_golden.json, which testdata/gen/modelinfo_golden.py writes
// from LiteLLM's own get_model_info and create_model_info_response.
type modelInfoGolden struct {
	// Lookup are [model, ok, key, mode, max_input_tokens, max_output_tokens, litellm_provider,
	// generalized], or [model, false] for a model get_model_info raises for.
	Lookup  [][]any `json:"lookup"`
	Listing []struct {
		Name string `json:"name"`
		// ModelList are [model group, litellm_params.model, other litellm_params, model_info]
		ModelList [][]any          `json:"model_list"`
		Data      []map[string]any `json:"data"`
	} `json:"listing"`
}

func readModelInfoGolden(t *testing.T) modelInfoGolden {
	t.Helper()
	data, err := os.ReadFile("testdata/modelinfo_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var g modelInfoGolden
	if err := dec.Decode(&g); err != nil {
		t.Fatal(err)
	}
	return g
}

// same compares a value of the catalog with LiteLLM's, as JSON.
func same(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

// Lookup resolves each model as LiteLLM's get_model_info does.
func TestLookupGolden(t *testing.T) {
	t.Parallel()
	c := DefaultCatalog()
	g := readModelInfoGolden(t)
	failed := 0
	for _, want := range g.Lookup {
		model := want[0].(string)
		// lemonade asks its server for a model's info, which the generator cannot reach (Lookup does
		// not port it)
		if strings.HasPrefix(model, "lemonade/") {
			continue
		}
		info, ok := c.Lookup(model)
		var got []any
		if ok {
			var provider any = info.Provider
			if info.Provider == "" {
				provider = nil
			}
			got = []any{model, true, info.Key, info.Mode, info.MaxInputTokens, info.MaxOutputTokens, provider, c.Generalized(info)}
		} else {
			got = []any{model, false}
		}
		if !same(got, want) {
			failed++
			if failed <= 40 {
				t.Errorf("%s:\n got  %s\n want %s", model, js(got), js(want))
			}
		}
	}
	if failed > 0 {
		t.Errorf("%d of %d models differ", failed, len(g.Lookup))
	}
}

// Listing describes each model group as LiteLLM's /v1/models does for a model_list.
func TestListingGolden(t *testing.T) {
	t.Parallel()
	g := readModelInfoGolden(t)
	for _, l := range g.Listing {
		t.Run(l.Name, func(t *testing.T) {
			t.Parallel()
			var deployments []Deployment
			groups := map[string][]Deployment{}
			for _, m := range l.ModelList {
				d := Deployment{ModelName: m[0].(string), Model: m[1].(string)}
				if params, ok := m[2].(map[string]any); ok {
					d.BaseModel, _ = params["base_model"].(string)
				}
				if info, ok := m[3].(map[string]any); ok {
					d.ModelInfo = info
				}
				deployments = append(deployments, d)
				groups[d.ModelName] = append(groups[d.ModelName], d)
			}
			c := DefaultCatalog().Register(deployments)
			for _, want := range l.Data {
				name := want["id"].(string)
				listing := c.Listing(name, groups[name])
				got := map[string]any{"id": name, "object": "model", "created": json.Number("1677610602"), "owned_by": "openai"}
				if listing.Mode != nil {
					got["mode"] = *listing.Mode
				}
				if listing.MaxInputTokens != nil {
					got["max_input_tokens"] = *listing.MaxInputTokens
				}
				if listing.MaxOutputTokens != nil {
					got["max_output_tokens"] = *listing.MaxOutputTokens
				}
				if !same(got, want) {
					t.Errorf("%s:\n got  %s\n want %s", name, js(got), js(want))
				}
			}
		})
	}
}

func js(v any) string {
	b, _ := json.Marshal(v)
	return fmt.Sprintf("%s", b)
}
