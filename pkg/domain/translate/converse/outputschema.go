package converse

import (
	"maps"
	"regexp"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/outputschema"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// Native structured output (outputConfig.textFormat) schemas.

const cvNativeOutputMaxProperties = 64 // BEDROCK_NATIVE_OUTPUT_MAX_PROPERTIES

// cvNativeOutputStringFormats is _NATIVE_OUTPUT_STRING_FORMATS.
var cvNativeOutputStringFormats = []string{
	"date-time", "time", "date", "duration", "email", "hostname", "uri", "ipv4", "ipv6", "uuid",
}

// cvCleanedOutputSchema is bedrock_cleaned_output_schema for a Claude model: nil when the schema
// cannot go native, else filter_anthropic_output_schema of it.
func cvCleanedOutputSchema(model string, schema map[string]any) map[string]any {
	if !cmHas(model, capAlwaysNativeOutput) && cvSchemaPropertyCount(schema) > cvNativeOutputMaxProperties {
		return nil
	}
	if cvSchemaHasRef(schema) || outputschema.HasOpenObject(schema) || cvSchemaHasLookaround(schema) {
		return nil
	}
	for _, f := range cvSchemaStringFormats(schema) {
		if !slices.Contains(cvNativeOutputStringFormats, f) {
			return nil
		}
	}
	return outputschema.Filter(schema)
}

// cvSchemaNodes visits every subschema of a schema (the root included).
func cvSchemaNodes(v any, visit func(map[string]any)) {
	node, ok := pyvalue.Object(v)
	if !ok {
		return
	}
	visit(node)
	for key, value := range node {
		switch key {
		case "properties", "$defs", "definitions", "patternProperties", "dependentSchemas":
			if sub, ok := pyvalue.Object(value); ok {
				for _, s := range sub {
					cvSchemaNodes(s, visit)
				}
			}
		case "allOf", "anyOf", "oneOf", "prefixItems", "items":
			if list, ok := pyvalue.Array(value); ok {
				for _, s := range list {
					cvSchemaNodes(s, visit)
				}
			} else {
				cvSchemaNodes(value, visit)
			}
		case "additionalProperties", "not", "if", "then", "else", "contains", "propertyNames", "unevaluatedProperties":
			cvSchemaNodes(value, visit)
		}
	}
}

func cvSchemaPropertyCount(schema map[string]any) int {
	n := 0
	cvSchemaNodes(schema, func(node map[string]any) {
		if props, ok := pyvalue.Object(node["properties"]); ok {
			n += len(props)
		}
	})
	return n
}

// cvSchemaHasRef stands in for schema_has_unresolvable_ref: any $ref keeps the schema off the
// native path (see the package documentation).
func cvSchemaHasRef(schema map[string]any) bool {
	found := false
	cvSchemaNodes(schema, func(node map[string]any) {
		if _, ok := node["$ref"]; ok {
			found = true
		}
	})
	return found
}

var cvLookaround = regexp.MustCompile(`\(\?<?[=!]`)

func cvSchemaHasLookaround(schema map[string]any) bool {
	found := false
	cvSchemaNodes(schema, func(node map[string]any) {
		if p, ok := node["pattern"].(string); ok && cvLookaround.MatchString(p) {
			found = true
		}
	})
	return found
}

func cvSchemaStringFormats(schema map[string]any) []string {
	var formats []string
	cvSchemaNodes(schema, func(node map[string]any) {
		t := node["type"]
		mayBeString := t == nil || t == "string"
		if list, ok := pyvalue.Array(t); ok && slices.Contains(list, any("string")) {
			mayBeString = true
		}
		if f, ok := node["format"].(string); ok && mayBeString {
			formats = append(formats, f)
		}
	})
	return formats
}

// cvAddAdditionalProperties is _add_additional_properties_to_schema.
func cvAddAdditionalProperties(schema map[string]any) map[string]any {
	result := make(map[string]any, len(schema)+1)
	maps.Copy(result, schema)
	if outputschema.IsObject(result) {
		if _, ok := result["additionalProperties"]; !ok {
			result["additionalProperties"] = false
		}
	}
	sub := func(v any) any {
		if m, ok := pyvalue.Object(v); ok {
			return cvAddAdditionalProperties(m)
		}
		return v
	}
	for _, key := range []string{"properties", "$defs", "definitions"} {
		if props, ok := pyvalue.Object(result[key]); ok {
			out := make(map[string]any, len(props))
			for k, v := range props {
				out[k] = sub(v)
			}
			result[key] = out
		}
	}
	if items, ok := pyvalue.Object(result["items"]); ok {
		result["items"] = cvAddAdditionalProperties(items)
	}
	for _, key := range []string{"anyOf", "allOf", "oneOf"} {
		if list, ok := pyvalue.Array(result[key]); ok {
			out := make([]any, len(list))
			for i, v := range list {
				out[i] = sub(v)
			}
			result[key] = out
		}
	}
	return result
}
