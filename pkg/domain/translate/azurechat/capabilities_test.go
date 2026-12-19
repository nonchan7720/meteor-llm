package azurechat

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// TestSupportedParamsMatchLiteLLM requires the parameters of every deployment name in the snapshot to be
// LiteLLM's get_supported_openai_params(name, "azure") (testdata/supported.json, written by testdata/gen/gen.py).
func TestSupportedParamsMatchLiteLLM(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/supported.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string][]string
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatal(err)
	}
	for name, params := range want {
		got := supportedParams(name)
		if !slices.Equal(got, params) {
			t.Errorf("%s:\n got %v\nwant %v", name, got, params)
		}
	}
}
