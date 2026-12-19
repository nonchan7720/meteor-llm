package openaichat

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// TestSupportedParamsMatchLiteLLM requires the parameters of every model name in the snapshot to
// be LiteLLM's get_supported_openai_params(name, "openai") (testdata/supported.json, written by
// testdata/gen/gen.py).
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
	if len(want) != len(cmRows) {
		t.Errorf("%d names in supported.json, %d in cmRows", len(want), len(cmRows))
	}
	for name, params := range want {
		if got := SupportedParams(name); !slices.Equal(got, params) {
			t.Errorf("%s:\n got %v\nwant %v", name, got, params)
		}
	}
}

// TestFamilyMatchesLiteLLM requires the config a model name is mapped with to be the one
// LiteLLM's is_model_o_series_model and is_openai_gpt_5_model pick (the o_series and gpt5 bits).
func TestFamilyMatchesLiteLLM(t *testing.T) {
	t.Parallel()
	for name, row := range cmRows {
		var want family
		switch {
		case row.flags&capOSeries != 0:
			want = oSeries
		case row.flags&capGpt5 != 0:
			want = gpt5
		case row.flags&capCatalog == 0:
			want = unknown
		default:
			want = gpt
		}
		if name == cmProbe {
			continue
		}
		if got := familyOf(name); got != want {
			t.Errorf("%s: family %v, LiteLLM's %v", name, got, want)
		}
	}
}
