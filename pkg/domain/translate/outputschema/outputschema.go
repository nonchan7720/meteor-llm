// Package outputschema is LiteLLM's filter_anthropic_output_schema: the JSON schema of a structured
// output, with the constraints Anthropic's output_format rejects moved into descriptions.
package outputschema

import (
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

type constraintLabel struct {
	key, label string
}

// constraintLabels are the keywords Anthropic's output_format rejects, in the order LiteLLM notes
// them in the description.
var constraintLabels = []constraintLabel{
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

func IsObject(node map[string]any) bool {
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

// Filter is filter_anthropic_output_schema: unsupported constraints move into the
// description as a note, oneOf becomes anyOf, and object schemas get additionalProperties false.
func Filter(schema map[string]any) map[string]any {
	minItems, isInt := jsonvalue.Integer(schema["minItems"])
	_, isBool := schema["minItems"].(bool)
	enforcedMinItems := isInt && !isBool && (minItems == 0 || minItems == 1)
	unsupported := map[string]bool{}
	for _, c := range constraintLabels {
		if c.key == "minItems" && enforcedMinItems {
			continue
		}
		unsupported[c.key] = true
	}
	var notes []string
	for _, c := range constraintLabels {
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
			noteValue = pytext.Dumps(v)
		default:
			noteValue = pytext.Str(v)
		}
		notes = append(notes, strings.Replace(c.label, "%v", noteValue, 1))
	}
	result := map[string]any{}
	if len(notes) > 0 {
		note := "Note: " + strings.Join(notes, ", ") + "."
		if d := schema["description"]; jsonvalue.Truthy(d) {
			result["description"] = pytext.Str(d) + " " + note
		} else {
			result["description"] = note
		}
	}
	dropsType := enumConflictsWithType(schema)
	for _, key := range jsonvalue.SortedKeys(schema) {
		value := schema[key]
		if unsupported[key] || (key == "type" && dropsType) {
			continue
		}
		if key == "description" {
			if _, done := result["description"]; done {
				continue
			}
		}
		branches, isList := jsonvalue.Array(value)
		switch {
		case key == "properties" || key == "$defs" || key == "definitions":
			if sub, ok := jsonvalue.Object(value); ok {
				filtered := make(map[string]any, len(sub))
				for name, s := range sub {
					filtered[name] = filteredSubschema(s)
				}
				result[key] = filtered
			} else {
				result[key] = value
			}
		case key == "items":
			result[key] = filteredSubschema(value)
		case (key == "anyOf" || key == "oneOf") && isList:
			existing, _ := jsonvalue.Array(result["anyOf"])
			result["anyOf"] = append(existing, filteredBranches(branches)...)
		case key == "allOf" && isList:
			result[key] = filteredBranches(branches)
		case key == "$ref":
			if ref, ok := jsonvalue.Text(value); ok && (strings.HasPrefix(ref, "/$defs/") || strings.HasPrefix(ref, "/definitions/")) {
				result[key] = "#" + ref
			} else {
				result[key] = value
			}
		default:
			result[key] = value
		}
	}
	if IsObject(result) {
		result["additionalProperties"] = false
	}
	return result
}

func filteredSubschema(v any) any {
	if m, ok := jsonvalue.Object(v); ok {
		return Filter(m)
	}
	return v
}

func filteredBranches(branches []any) []any {
	out := make([]any, len(branches))
	for i, b := range branches {
		out[i] = filteredSubschema(b)
	}
	return out
}

func enumConflictsWithType(schema map[string]any) bool {
	enum, isList := jsonvalue.Array(schema["enum"])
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
		"integer": func(v any) bool { _, ok := jsonvalue.Integer(v); return ok && jsonvalue.IsInt(v) },
		"number":  func(v any) bool { _, isB := v.(bool); return jsonvalue.IsNumber(v) && !isB },
		"string":  func(v any) bool { _, ok := v.(string); return ok },
		"array":   func(v any) bool { _, ok := v.([]any); return ok },
		"object":  func(v any) bool { _, ok := v.(map[string]any); return ok },
	}[jsonvalue.TextOr(declared, "")]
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

// HasOpenObject: some node admits arbitrary properties.
func HasOpenObject(v any) bool {
	node, ok := jsonvalue.Object(v)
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
	if _, hasProps := node["properties"]; IsObject(node) && !hasProps && ap != false {
		return true
	}
	for key, value := range node {
		switch key {
		case "properties", "$defs", "definitions", "patternProperties", "dependentSchemas":
			if sub, ok := jsonvalue.Object(value); ok {
				for _, s := range sub {
					if HasOpenObject(s) {
						return true
					}
				}
			}
		case "allOf", "anyOf", "items", "oneOf", "prefixItems":
			if list, ok := jsonvalue.Array(value); ok {
				if slices.ContainsFunc(list, HasOpenObject) {
					return true
				}
			} else if HasOpenObject(value) {
				return true
			}
		case "additionalProperties", "not", "if", "then", "else", "contains", "propertyNames", "unevaluatedProperties":
			if HasOpenObject(value) {
				return true
			}
		}
	}
	return false
}
