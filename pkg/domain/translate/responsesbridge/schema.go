package responsesbridge

import (
	"maps"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// JSON schema handling for Anthropic: tool input schemas (sanitize_input_schema_for_anthropic) and
// structured-output schemas (filter_anthropic_output_schema over defs_unpacked).

var inputSchemaKeys = []string{"type", "properties", "additionalProperties", "required", "$defs", "strict"}

// sanitizeInputSchema makes a tool schema an object schema with properties, inlines legacy
// definitions / components.schemas refs, and keeps only the keys Anthropic accepts.
func sanitizeInputSchema(schema any) map[string]any {
	normalized, _ := jsonvalue.Object(jsonvalue.Clone(schema))
	if normalized == nil {
		normalized = map[string]any{}
	}
	if normalized["type"] != "object" {
		normalized["type"] = "object"
	}
	if _, ok := normalized["properties"]; !ok {
		normalized["properties"] = map[string]any{}
	}
	normalized = unpackLegacyDefs(normalized)
	out := map[string]any{}
	for _, k := range inputSchemaKeys {
		if v, ok := normalized[k]; ok {
			out[k] = v
		}
	}
	return out
}

func unpackLegacyDefs(schema map[string]any) map[string]any {
	defs := map[string]any{}
	components, _ := jsonvalue.Object(schema["components"])
	if s, ok := jsonvalue.Object(components["schemas"]); ok {
		maps.Copy(defs, s)
	}
	if d, ok := jsonvalue.Object(schema["definitions"]); ok {
		maps.Copy(defs, d)
	}
	if len(defs) == 0 {
		return schema
	}
	delete(schema, "components")
	delete(schema, "definitions")
	inlined, _ := jsonvalue.Object(inlineRefs(schema, defs, map[string]bool{}, []string{"#/definitions/", "#/components/schemas/"}))
	return inlined
}

// defsUnpacked inlines every $ref into $defs / definitions and drops both blocks.
func defsUnpacked(schema map[string]any) map[string]any {
	unpacked := jsonvalue.CloneObject(schema)
	defs := map[string]any{}
	if d, ok := jsonvalue.Object(unpacked["definitions"]); ok {
		maps.Copy(defs, d)
	}
	if d, ok := jsonvalue.Object(unpacked["$defs"]); ok {
		maps.Copy(defs, d)
	}
	delete(unpacked, "$defs")
	delete(unpacked, "definitions")
	if len(defs) == 0 {
		return unpacked
	}
	out, _ := jsonvalue.Object(inlineRefs(unpacked, defs, map[string]bool{}, []string{"#/$defs/", "#/definitions/"}))
	return out
}

// inlineRefs replaces {"$ref": prefix+name} with the definition (merged with sibling keys);
// a recursive reference is left as is.
func inlineRefs(v any, defs map[string]any, active map[string]bool, prefixes []string) any {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := jsonvalue.Text(x["$ref"]); ok {
			for _, prefix := range prefixes {
				name, found := strings.CutPrefix(ref, prefix)
				if !found {
					continue
				}
				def, ok := jsonvalue.Object(defs[name])
				if !ok || active[name] {
					break
				}
				active[name] = true
				resolved, _ := jsonvalue.Object(inlineRefs(jsonvalue.Clone(def), defs, active, prefixes))
				delete(active, name)
				for k, val := range x {
					if k != "$ref" {
						resolved[k] = inlineRefs(val, defs, active, prefixes)
					}
				}
				return resolved
			}
		}
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = inlineRefs(val, defs, active, prefixes)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = inlineRefs(val, defs, active, prefixes)
		}
		return out
	}
	return v
}
