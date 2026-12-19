package azurechat

import (
	"reflect"
	"testing"
)

type streamCase struct {
	Name   string           `json:"name"`
	Events []map[string]any `json:"events"`
	Want   struct {
		Chunks []map[string]any `json:"chunks"`
	} `json:"want"`
}

// TestGoldenStreams checks the choices of each chunk StreamChunk passes on against those of the
// chunks LiteLLM's stream wrapper yields (testdata/streams.json). The rest of a chunk (its created
// time, its usage's cost) is LiteLLM's own, which the Messages API's translation does not read.
func TestGoldenStreams(t *testing.T) {
	for _, c := range loadGolden[streamCase](t, "streams.json") {
		t.Run(c.Name, func(t *testing.T) {
			if len(c.Events) != len(c.Want.Chunks) {
				t.Fatalf("%d events, LiteLLM yields %d chunks", len(c.Events), len(c.Want.Chunks))
			}
			for i, e := range c.Events {
				got := StreamChunk(e)
				want := c.Want.Chunks[i]
				gotChoices, wantChoices := choiceTexts(got), choiceTexts(want)
				if !reflect.DeepEqual(gotChoices, wantChoices) {
					t.Errorf("chunk %d: %v\nLiteLLM's %v", i, gotChoices, wantChoices)
				}
			}
		})
	}
}

// choiceTexts are what the translation reads of a chunk's choices: their content, role, finish
// reason and tool calls' ids, names and arguments.
func choiceTexts(chunk map[string]any) []map[string]any {
	var out []map[string]any
	choices, _ := chunk["choices"].([]any)
	for _, c := range choices {
		choice, _ := c.(map[string]any)
		delta, _ := choice["delta"].(map[string]any)
		m := map[string]any{"finish_reason": choice["finish_reason"], "content": delta["content"], "role": delta["role"]}
		calls, _ := delta["tool_calls"].([]any)
		for _, tc := range calls {
			call, _ := tc.(map[string]any)
			fn, _ := call["function"].(map[string]any)
			m["call:"+toString(call["id"])] = []any{fn["name"], fn["arguments"]}
		}
		out = append(out, m)
	}
	return out
}

func toString(v any) string {
	s, _ := v.(string)
	return s
}
