package converse

import (
	"slices"
	"strings"
)

// Structured-output schemas for Anthropic models (filter_anthropic_output_schema).

type cvConstraintLabel struct {
	key, label string
}

// cvConstraintLabels are the keywords Anthropic's output_format rejects, in the order LiteLLM notes
// them in the description.
var cvConstraintLabels = []cvConstraintLabel{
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

func cvIsObjectSchema(node map[string]any) bool {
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

// cvFilterOutputSchema is filter_anthropic_output_schema: unsupported constraints move into the
// description as a note, oneOf becomes anyOf, and object schemas get additionalProperties false.
func cvFilterOutputSchema(schema map[string]any) map[string]any {
	minItems, isInt := cvInteger(schema["minItems"])
	_, isBool := schema["minItems"].(bool)
	enforcedMinItems := isInt && !isBool && (minItems == 0 || minItems == 1)
	unsupported := map[string]bool{}
	for _, c := range cvConstraintLabels {
		if c.key == "minItems" && enforcedMinItems {
			continue
		}
		unsupported[c.key] = true
	}
	var notes []string
	for _, c := range cvConstraintLabels {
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
			noteValue = cvPyDumps(v)
		default:
			noteValue = cvPyStr(v)
		}
		notes = append(notes, strings.Replace(c.label, "%v", noteValue, 1))
	}
	result := map[string]any{}
	if len(notes) > 0 {
		note := "Note: " + strings.Join(notes, ", ") + "."
		if d := schema["description"]; cvTruthy(d) {
			result["description"] = cvPyStr(d) + " " + note
		} else {
			result["description"] = note
		}
	}
	dropsType := cvEnumConflictsWithType(schema)
	for _, key := range cvSortedKeys(schema) {
		value := schema[key]
		if unsupported[key] || (key == "type" && dropsType) {
			continue
		}
		if key == "description" {
			if _, done := result["description"]; done {
				continue
			}
		}
		branches, isList := cvArray(value)
		switch {
		case key == "properties" || key == "$defs" || key == "definitions":
			if sub, ok := cvObject(value); ok {
				filtered := make(map[string]any, len(sub))
				for name, s := range sub {
					filtered[name] = cvFilteredSubschema(s)
				}
				result[key] = filtered
			} else {
				result[key] = value
			}
		case key == "items":
			result[key] = cvFilteredSubschema(value)
		case (key == "anyOf" || key == "oneOf") && isList:
			existing, _ := cvArray(result["anyOf"])
			result["anyOf"] = append(existing, cvFilteredBranches(branches)...)
		case key == "allOf" && isList:
			result[key] = cvFilteredBranches(branches)
		case key == "$ref":
			if ref, ok := cvText(value); ok && (strings.HasPrefix(ref, "/$defs/") || strings.HasPrefix(ref, "/definitions/")) {
				result[key] = "#" + ref
			} else {
				result[key] = value
			}
		default:
			result[key] = value
		}
	}
	if cvIsObjectSchema(result) {
		result["additionalProperties"] = false
	}
	return result
}

func cvFilteredSubschema(v any) any {
	if m, ok := cvObject(v); ok {
		return cvFilterOutputSchema(m)
	}
	return v
}

func cvFilteredBranches(branches []any) []any {
	out := make([]any, len(branches))
	for i, b := range branches {
		out[i] = cvFilteredSubschema(b)
	}
	return out
}

func cvEnumConflictsWithType(schema map[string]any) bool {
	enum, isList := cvArray(schema["enum"])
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
		"integer": func(v any) bool { _, ok := cvInteger(v); return ok && cvPyTypeName(v) == "int" },
		"number":  func(v any) bool { _, isB := v.(bool); return cvIsNumber(v) && !isB },
		"string":  func(v any) bool { _, ok := v.(string); return ok },
		"array":   func(v any) bool { _, ok := v.([]any); return ok },
		"object":  func(v any) bool { _, ok := v.(map[string]any); return ok },
	}[cvTextOr(declared, "")]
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

// cvSchemaHasOpenObject: some node admits arbitrary properties.
func cvSchemaHasOpenObject(v any) bool {
	node, ok := cvObject(v)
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
	if _, hasProps := node["properties"]; cvIsObjectSchema(node) && !hasProps && ap != false {
		return true
	}
	for key, value := range node {
		switch key {
		case "properties", "$defs", "definitions", "patternProperties", "dependentSchemas":
			if sub, ok := cvObject(value); ok {
				for _, s := range sub {
					if cvSchemaHasOpenObject(s) {
						return true
					}
				}
			}
		case "allOf", "anyOf", "items", "oneOf", "prefixItems":
			if list, ok := cvArray(value); ok {
				if slices.ContainsFunc(list, cvSchemaHasOpenObject) {
					return true
				}
			} else if cvSchemaHasOpenObject(value) {
				return true
			}
		case "additionalProperties", "not", "if", "then", "else", "contains", "propertyNames", "unevaluatedProperties":
			if cvSchemaHasOpenObject(value) {
				return true
			}
		}
	}
	return false
}
