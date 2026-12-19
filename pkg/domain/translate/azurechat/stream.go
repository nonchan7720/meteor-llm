package azurechat

import "github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"

// StreamChunk is the chunk LiteLLM's stream wrapper passes on of an Azure Chat Completions stream
// chunk (a ModelResponseStream, dumped without its null fields): the chunk without the null fields
// of it, of its choices and of their deltas.
func StreamChunk(chunk map[string]any) map[string]any {
	out := withoutNulls(chunk)
	if choices, ok := jsonvalue.Array(out["choices"]); ok {
		cleaned := make([]any, len(choices))
		for i, c := range choices {
			choice, ok := c.(map[string]any)
			if !ok {
				cleaned[i] = c
				continue
			}
			choice = withoutNulls(choice)
			if delta, ok := choice["delta"].(map[string]any); ok {
				choice["delta"] = withoutNulls(delta)
			}
			cleaned[i] = choice
		}
		out["choices"] = cleaned
	}
	return out
}

func withoutNulls(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if v != nil {
			out[k] = v
		}
	}
	return out
}
