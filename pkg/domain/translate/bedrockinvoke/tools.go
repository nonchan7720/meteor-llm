package bedrockinvoke

import (
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// normalizeTools rewrites, in place, the tools Bedrock would refuse: a custom field is dropped, its boolean
// defer_loading hoisted onto the tool; type "custom" in an input schema becomes "object"; and a custom tool
// without a name is named litellm_unnamed_tool_{index}.
func normalizeTools(req map[string]any) {
	tools, ok := req["tools"].([]any)
	if !ok {
		return
	}
	for i, t := range tools {
		tool, ok := t.(map[string]any)
		if !ok {
			continue
		}
		custom, hasCustom := tool["custom"]
		delete(tool, "custom")
		if deferred, ok := jsonvalue.Map(custom)["defer_loading"].(bool); hasCustom && ok {
			if _, set := tool["defer_loading"]; !set {
				tool["defer_loading"] = deferred
			}
		}
		if schema, ok := tool["input_schema"].(map[string]any); ok {
			customTypesToObject(schema)
		}
		if typ := tool["type"]; typ != nil && typ != "custom" {
			continue
		}
		if name, ok := tool["name"]; !ok || name == nil {
			tool["name"] = "litellm_unnamed_tool_" + strconv.Itoa(i)
		} else if s, isStr := name.(string); isStr && strings.TrimSpace(s) == "" {
			tool["name"] = "litellm_unnamed_tool_" + strconv.Itoa(i)
		}
	}
}

// customTypesToObject replaces type "custom", which Bedrock does not take, with "object" throughout a JSON
// schema.
func customTypesToObject(schema map[string]any) {
	stack := []any{schema}
	for len(stack) > 0 {
		node, ok := stack[len(stack)-1].(map[string]any)
		stack = stack[:len(stack)-1]
		if !ok {
			continue
		}
		if node["type"] == "custom" {
			node["type"] = "object"
		}
		stack = append(stack, node["items"], node["additionalProperties"])
		for _, container := range []string{"properties", "$defs"} {
			for _, sub := range jsonvalue.Map(node[container]) {
				stack = append(stack, sub)
			}
		}
		for _, combiner := range []string{"allOf", "anyOf", "oneOf"} {
			if branches, ok := node[combiner].([]any); ok {
				stack = append(stack, branches...)
			}
		}
	}
}
