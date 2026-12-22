package apiformat

import (
	"iter"
	"maps"
	"slices"
)

// The `prompt` of a request names a prompt the provider stores, and gives the values of its variables, which
// the provider puts in it: a string or a content part each. A guardrail reads them as it does the request's
// input, which is wider than LiteLLM.

// promptSlots are the texts of body's prompt, and its images. The variables are read by name.
func promptSlots(body map[string]any) ([]Slot, []string) {
	slots := nonEmpty(body, "prompt")
	variables := promptVariables(body)
	for _, name := range slices.Sorted(maps.Keys(variables)) {
		slots = append(slots, nonEmpty(variables, name)...)
		for part := range variableParts(variables[name]) {
			slots = append(slots, nonEmpty(part, partTextField(part))...)
		}
	}
	return slots, partImages(slices.Collect(promptParts(body)))
}

// promptParts are the content parts among the variables of body's prompt.
func promptParts(body map[string]any) iter.Seq[any] {
	return func(yield func(any) bool) {
		variables := promptVariables(body)
		for _, name := range slices.Sorted(maps.Keys(variables)) {
			for part := range variableParts(variables[name]) {
				if !yield(part) {
					return
				}
			}
		}
	}
}

func promptVariables(body map[string]any) map[string]any {
	prompt, _ := asMap(body["prompt"])
	variables, _ := asMap(prompt["variables"])
	return variables
}

// variableParts are the content parts v is: one, or a list of them.
func variableParts(v any) iter.Seq[map[string]any] {
	if part, ok := asMap(v); ok {
		v = []any{part}
	}
	return objects(v)
}
