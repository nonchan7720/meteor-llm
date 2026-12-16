package responsesbridge

import (
	"maps"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// JSON schema handling for Anthropic: tool input schemas (sanitize_input_schema_for_anthropic) and
// structured-output schemas (filter_anthropic_output_schema over defs_unpacked).

var rbInputSchemaKeys = []string{"type", "properties", "additionalProperties", "required", "$defs", "strict"}

// rbSanitizeInputSchema makes a tool schema an object schema with properties, inlines legacy
// definitions / components.schemas refs, and keeps only the keys Anthropic accepts.
func rbSanitizeInputSchema(schema any) map[string]any {
	normalized, _ := pyvalue.Object(pyvalue.Clone(schema))
	if normalized == nil {
		normalized = map[string]any{}
	}
	if normalized["type"] != "object" {
		normalized["type"] = "object"
	}
	if _, ok := normalized["properties"]; !ok {
		normalized["properties"] = map[string]any{}
	}
	normalized = rbUnpackLegacyDefs(normalized)
	out := map[string]any{}
	for _, k := range rbInputSchemaKeys {
		if v, ok := normalized[k]; ok {
			out[k] = v
		}
	}
	return out
}

func rbUnpackLegacyDefs(schema map[string]any) map[string]any {
	defs := map[string]any{}
	components, _ := pyvalue.Object(schema["components"])
	if s, ok := pyvalue.Object(components["schemas"]); ok {
		maps.Copy(defs, s)
	}
	if d, ok := pyvalue.Object(schema["definitions"]); ok {
		maps.Copy(defs, d)
	}
	if len(defs) == 0 {
		return schema
	}
	delete(schema, "components")
	delete(schema, "definitions")
	inlined, _ := pyvalue.Object(rbInlineRefs(schema, defs, map[string]bool{}, []string{"#/definitions/", "#/components/schemas/"}))
	return inlined
}

// rbDefsUnpacked inlines every $ref into $defs / definitions and drops both blocks.
func rbDefsUnpacked(schema map[string]any) map[string]any {
	unpacked := pyvalue.CloneObject(schema)
	defs := map[string]any{}
	if d, ok := pyvalue.Object(unpacked["definitions"]); ok {
		maps.Copy(defs, d)
	}
	if d, ok := pyvalue.Object(unpacked["$defs"]); ok {
		maps.Copy(defs, d)
	}
	delete(unpacked, "$defs")
	delete(unpacked, "definitions")
	if len(defs) == 0 {
		return unpacked
	}
	out, _ := pyvalue.Object(rbInlineRefs(unpacked, defs, map[string]bool{}, []string{"#/$defs/", "#/definitions/"}))
	return out
}

// rbInlineRefs replaces {"$ref": prefix+name} with the definition (merged with sibling keys);
// a recursive reference is left as is.
func rbInlineRefs(v any, defs map[string]any, active map[string]bool, prefixes []string) any {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := pyvalue.Text(x["$ref"]); ok {
			for _, prefix := range prefixes {
				name, found := strings.CutPrefix(ref, prefix)
				if !found {
					continue
				}
				def, ok := pyvalue.Object(defs[name])
				if !ok || active[name] {
					break
				}
				active[name] = true
				resolved, _ := pyvalue.Object(rbInlineRefs(pyvalue.Clone(def), defs, active, prefixes))
				delete(active, name)
				for k, val := range x {
					if k != "$ref" {
						resolved[k] = rbInlineRefs(val, defs, active, prefixes)
					}
				}
				return resolved
			}
		}
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = rbInlineRefs(val, defs, active, prefixes)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = rbInlineRefs(val, defs, active, prefixes)
		}
		return out
	}
	return v
}
