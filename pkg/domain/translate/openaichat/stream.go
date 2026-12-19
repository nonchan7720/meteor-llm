package openaichat

import "github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"

// StreamChunk is the chunk LiteLLM's stream wrapper (CustomStreamWrapper,
// litellm/litellm_core_utils/streaming_handler.py) passes on of an OpenAI Chat Completions stream
// chunk, a ModelResponseStream dumped without its null fields: the chunk without the null fields
// of it, of its choices and of their deltas. What the wrapper adds of its own (its created time,
// the model the caller named, the usage's cost and token details) and the chunks it holds back
// are not here; see the package doc.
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
