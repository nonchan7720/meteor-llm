package responsesbridge

import (
	"maps"
	"slices"
	"strings"
)

// JSON schema handling for Anthropic: tool input schemas (sanitize_input_schema_for_anthropic) and
// structured-output schemas (filter_anthropic_output_schema over defs_unpacked).

var rbInputSchemaKeys = []string{"type", "properties", "additionalProperties", "required", "$defs", "strict"}

// rbSanitizeInputSchema makes a tool schema an object schema with properties, inlines legacy
// definitions / components.schemas refs, and keeps only the keys Anthropic accepts.
func rbSanitizeInputSchema(schema any) map[string]any {
	normalized, _ := rbObject(rbClone(schema))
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
	components, _ := rbObject(schema["components"])
	if s, ok := rbObject(components["schemas"]); ok {
		maps.Copy(defs, s)
	}
	if d, ok := rbObject(schema["definitions"]); ok {
		maps.Copy(defs, d)
	}
	if len(defs) == 0 {
		return schema
	}
	delete(schema, "components")
	delete(schema, "definitions")
	inlined, _ := rbObject(rbInlineRefs(schema, defs, map[string]bool{}, []string{"#/definitions/", "#/components/schemas/"}))
	return inlined
}

// rbDefsUnpacked inlines every $ref into $defs / definitions and drops both blocks.
func rbDefsUnpacked(schema map[string]any) map[string]any {
	unpacked := rbCloneObject(schema)
	defs := map[string]any{}
	if d, ok := rbObject(unpacked["definitions"]); ok {
		maps.Copy(defs, d)
	}
	if d, ok := rbObject(unpacked["$defs"]); ok {
		maps.Copy(defs, d)
	}
	delete(unpacked, "$defs")
	delete(unpacked, "definitions")
	if len(defs) == 0 {
		return unpacked
	}
	out, _ := rbObject(rbInlineRefs(unpacked, defs, map[string]bool{}, []string{"#/$defs/", "#/definitions/"}))
	return out
}

// rbInlineRefs replaces {"$ref": prefix+name} with the definition (merged with sibling keys);
// a recursive reference is left as is.
func rbInlineRefs(v any, defs map[string]any, active map[string]bool, prefixes []string) any {
	switch x := v.(type) {
	case map[string]any:
		if ref, ok := rbText(x["$ref"]); ok {
			for _, prefix := range prefixes {
				name, found := strings.CutPrefix(ref, prefix)
				if !found {
					continue
				}
				def, ok := rbObject(defs[name])
				if !ok || active[name] {
					break
				}
				active[name] = true
				resolved, _ := rbObject(rbInlineRefs(rbClone(def), defs, active, prefixes))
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

type rbConstraintLabel struct {
	key, label string
}

// rbConstraintLabels are the keywords Anthropic's output_format rejects, in the order LiteLLM notes
// them in the description.
var rbConstraintLabels = []rbConstraintLabel{
	{"minItems", "minimum number of items: %v"},
	{"maxItems", "maximum number of items: %v"},
	{"uniqueItems", "all array items must be unique"},
	{"contains", "array must contain an item matching: %v"},
	{"minContains", "minimum number of matching items: %v"},
	{"maxContains", "maximum number of matching items: %v"},
	{"prefixItems", "leading items must match, in order: %v"},
	{"minimum", "minimum value: %v"},
	{"maximum", "maximum value: %v"},
	{"exclusiveMinimum", "exclusive minimum value: %v"},
	{"exclusiveMaximum", "exclusive maximum value: %v"},
	{"multipleOf", "must be a multiple of %v"},
	{"minLength", "minimum length: %v"},
	{"maxLength", "maximum length: %v"},
	{"minProperties", "minimum number of properties: %v"},
	{"maxProperties", "maximum number of properties: %v"},
	{"patternProperties", "properties whose names match each pattern must satisfy: %v"},
	{"propertyNames", "property names must satisfy: %v"},
	{"dependentRequired", "dependent required properties: %v"},
	{"dependentSchemas", "dependent schemas: %v"},
	{"unevaluatedProperties", "unevaluated properties must satisfy: %v"},
	{"if", "conditional (if): %v"},
	{"then", "conditional (then): %v"},
	{"else", "conditional (else): %v"},
	{"not", "must not match: %v"},
}

func rbIsObjectSchema(node map[string]any) bool {
	switch t := node["type"].(type) {
	case string:
		return t == "object"
	case []any:
		for _, e := range t {
			if e == "object" {
				return true
			}
		}
	}
	return false
}

// rbFilterOutputSchema is filter_anthropic_output_schema: unsupported constraints move into the
// description as a note, oneOf becomes anyOf, and object schemas get additionalProperties false.
func rbFilterOutputSchema(schema map[string]any) map[string]any {
	minItems, isInt := rbInteger(schema["minItems"])
	_, isBool := schema["minItems"].(bool)
	enforcedMinItems := isInt && !isBool && (minItems == 0 || minItems == 1)
	unsupported := map[string]bool{}
	for _, c := range rbConstraintLabels {
		if c.key == "minItems" && enforcedMinItems {
			continue
		}
		unsupported[c.key] = true
	}
	var notes []string
	for _, c := range rbConstraintLabels {
		value, ok := schema[c.key]
		if !ok || !unsupported[c.key] {
			continue
		}
		if b, isB := value.(bool); isB && !b {
			continue
		}
		var noteValue string
		switch v := value.(type) {
		case map[string]any, []any:
			noteValue = rbPyDumps(v)
		default:
			noteValue = rbPyStr(v)
		}
		notes = append(notes, strings.Replace(c.label, "%v", noteValue, 1))
	}
	result := map[string]any{}
	if len(notes) > 0 {
		note := "Note: " + strings.Join(notes, ", ") + "."
		if d := schema["description"]; rbTruthy(d) {
			result["description"] = rbPyStr(d) + " " + note
		} else {
			result["description"] = note
		}
	}
	dropsType := rbEnumConflictsWithType(schema)
	for _, key := range rbSortedKeys(schema) {
		value := schema[key]
		if unsupported[key] || (key == "type" && dropsType) {
			continue
		}
		if key == "description" {
			if _, done := result["description"]; done {
				continue
			}
		}
		branches, isList := rbArray(value)
		switch {
		case key == "properties" || key == "$defs" || key == "definitions":
			if sub, ok := rbObject(value); ok {
				filtered := make(map[string]any, len(sub))
				for name, s := range sub {
					filtered[name] = rbFilteredSubschema(s)
				}
				result[key] = filtered
			} else {
				result[key] = value
			}
		case key == "items":
			result[key] = rbFilteredSubschema(value)
		case (key == "anyOf" || key == "oneOf") && isList:
			existing, _ := rbArray(result["anyOf"])
			result["anyOf"] = append(existing, rbFilteredBranches(branches)...)
		case key == "allOf" && isList:
			result[key] = rbFilteredBranches(branches)
		case key == "$ref":
			if ref, ok := rbText(value); ok && (strings.HasPrefix(ref, "/$defs/") || strings.HasPrefix(ref, "/definitions/")) {
				result[key] = "#" + ref
			} else {
				result[key] = value
			}
		default:
			result[key] = value
		}
	}
	if rbIsObjectSchema(result) {
		result["additionalProperties"] = false
	}
	return result
}

func rbFilteredSubschema(v any) any {
	if m, ok := rbObject(v); ok {
		return rbFilterOutputSchema(m)
	}
	return v
}

func rbFilteredBranches(branches []any) []any {
	out := make([]any, len(branches))
	for i, b := range branches {
		out[i] = rbFilteredSubschema(b)
	}
	return out
}

func rbEnumConflictsWithType(schema map[string]any) bool {
	enum, isList := rbArray(schema["enum"])
	declared := schema["type"]
	if !isList || declared == nil {
		return false
	}
	if _, isTypeList := declared.([]any); isTypeList {
		return true
	}
	check := map[string]func(any) bool{
		"null":    func(v any) bool { return v == nil },
		"boolean": func(v any) bool { _, ok := v.(bool); return ok },
		"integer": func(v any) bool { _, ok := rbInteger(v); return ok && rbPyTypeName(v) == "int" },
		"number":  func(v any) bool { _, isB := v.(bool); return rbIsNumber(v) && !isB },
		"string":  func(v any) bool { _, ok := v.(string); return ok },
		"array":   func(v any) bool { _, ok := v.([]any); return ok },
		"object":  func(v any) bool { _, ok := v.(map[string]any); return ok },
	}[rbTextOr(declared, "")]
	if check == nil {
		return false
	}
	for _, v := range enum {
		if !check(v) {
			return true
		}
	}
	return false
}

// rbSchemaHasOpenObject: some node admits arbitrary properties.
func rbSchemaHasOpenObject(v any) bool {
	node, ok := rbObject(v)
	if !ok {
		return false
	}
	ap := node["additionalProperties"]
	if ap == true {
		return true
	}
	if _, isObj := ap.(map[string]any); isObj {
		return true
	}
	if _, ok := node["patternProperties"]; ok {
		return true
	}
	if _, hasProps := node["properties"]; rbIsObjectSchema(node) && !hasProps && ap != false {
		return true
	}
	for key, value := range node {
		switch key {
		case "properties", "$defs", "definitions", "patternProperties", "dependentSchemas":
			if sub, ok := rbObject(value); ok {
				for _, s := range sub {
					if rbSchemaHasOpenObject(s) {
						return true
					}
				}
			}
		case "allOf", "anyOf", "items", "oneOf", "prefixItems":
			if list, ok := rbArray(value); ok {
				if slices.ContainsFunc(list, rbSchemaHasOpenObject) {
					return true
				}
			} else if rbSchemaHasOpenObject(value) {
				return true
			}
		case "additionalProperties", "not", "if", "then", "else", "contains", "propertyNames", "unevaluatedProperties":
			if rbSchemaHasOpenObject(value) {
				return true
			}
		}
	}
	return false
}
