package anthropicmsg

import "github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"

// CompactEdit is the type of a context_management edit that compacts the conversation.
const CompactEdit = "compact_20260112"

// ContextManagement is context_management, OpenAI's list or Anthropic's object with its edits, as Anthropic
// takes it (map_openai_context_management_to_anthropic): the compaction entries of a list are its edits. It is
// nil for one of neither form.
func ContextManagement(v any) map[string]any {
	if cm, ok := jsonvalue.Object(v); ok {
		if _, ok := cm["edits"]; ok {
			return cm
		}
		return nil
	}
	entries, _ := jsonvalue.Array(v)
	var edits []any
	for _, entry := range jsonvalue.Maps(entries) {
		if entry["type"] != "compaction" {
			continue
		}
		edit := map[string]any{}
		for k, v := range entry {
			if k != "compact_threshold" {
				edit[k] = v
			}
		}
		edit["type"] = CompactEdit
		threshold, ok := jsonvalue.Trunc(entry["compact_threshold"])
		if on, isBool := entry["compact_threshold"].(bool); isBool {
			ok = true // Python's True is 1
			if on {
				threshold = 1
			}
		}
		if ok {
			edit["trigger"] = map[string]any{"type": "input_tokens", "value": threshold}
			if trigger, ok := entry["trigger"]; ok {
				edit["trigger"] = trigger
			}
		}
		edits = append(edits, edit)
	}
	if len(edits) == 0 {
		return nil
	}
	return map[string]any{"edits": edits}
}
