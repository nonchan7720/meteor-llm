package messagesbridge

import (
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// structuredOutputName names the json_schema text format.
const structuredOutputName = "structured_output"

// strictModeKeywords are the schema keywords OpenAI strict structured outputs accepts.
var strictModeKeywords = map[string]bool{
	"type": true, "enum": true, "const": true, "format": true, "pattern": true, "minLength": true, "maxLength": true,
	"minimum": true, "maximum": true, "exclusiveMinimum": true, "exclusiveMaximum": true, "multipleOf": true,
	"minItems": true, "maxItems": true, "items": true, "properties": true, "required": true,
	"additionalProperties": true, "anyOf": true, "$defs": true, "definitions": true, "title": true, "description": true,
	"default": true, "examples": true, "$schema": true, "$id": true, "$comment": true, "deprecated": true,
	"readOnly": true, "writeOnly": true, "nullable": true, "contentEncoding": true, "contentMediaType": true,
	"discriminator": true,
}

// strictModeFormats are the string formats OpenAI strict mode accepts.
var strictModeFormats = map[string]bool{
	"date-time": true, "time": true, "date": true, "duration": true, "email": true, "hostname": true, "ipv4": true,
	"ipv6": true, "uuid": true,
}

func isSubschemaMapKeyword(key string) bool { return key == "$defs" || key == "definitions" }

func isSubschemaListKeyword(key string) bool {
	return key == "anyOf" || key == "oneOf" || key == "allOf"
}

// includesType reports whether a schema's "type" is name or a list holding it.
func includesType(schemaType any, name string) bool {
	if types, ok := schemaType.([]any); ok {
		return slices.Contains(types, any(name))
	}
	return schemaType == name
}

// fitsStrictMode is LiteLLM's fits_openai_strict_mode: the schema only uses what OpenAI strict mode accepts.
func fitsStrictMode(schema any) bool {
	source, ok := schema.(map[string]any)
	if !ok {
		return false
	}
	if _, isRef := source["$ref"]; isRef {
		for key := range source {
			if key != "$ref" && !isSubschemaMapKeyword(key) {
				return false
			}
		}
		return subschemasFit(source)
	}
	typed := false
	for key := range source {
		if !strictModeKeywords[key] && !strings.HasPrefix(key, "x-") {
			return false
		}
		if key == "type" || key == "anyOf" || key == "enum" {
			typed = true
		}
	}
	if !typed {
		return false
	}
	if f, present := source["format"]; present {
		if s, ok := f.(string); !ok || !strictModeFormats[s] {
			return false
		}
	}
	if _, hasItems := source["items"]; includesType(source["type"], "array") && !hasItems {
		return false
	}
	if _, isMap := source["properties"].(map[string]any); includesType(source["type"], "object") && !isMap {
		return false
	}
	return subschemasFit(source)
}

func subschemasFit(source map[string]any) bool {
	for key, value := range source {
		for _, subschema := range subschemas(key, value) {
			if !fitsStrictMode(subschema) {
				return false
			}
		}
	}
	return true
}

// subschemas is the subschemas the keyword holds; a malformed holder counts as one non-schema.
func subschemas(key string, value any) []any {
	switch {
	case key == "items":
		return []any{value}
	case key == "properties" || isSubschemaMapKeyword(key):
		named, ok := value.(map[string]any)
		if !ok {
			return []any{nil}
		}
		return slices.Collect(maps.Values(named))
	case isSubschemaListKeyword(key):
		variants, ok := value.([]any)
		if !ok {
			return []any{nil}
		}
		return variants
	}
	return nil
}

// strictJSONSchema is LiteLLM's openai_strict_json_schema: a copy where every object with properties requires all of
// them and forbids extra keys. Go maps keep no order, so "required" lists the property names sorted.
func strictJSONSchema(schema any) any {
	source, ok := schema.(map[string]any)
	if !ok {
		return jsonvalue.Clone(schema)
	}
	out := make(map[string]any, len(source)+2)
	for key, value := range source {
		out[key] = strictSubschema(key, value)
	}
	if properties, ok := source["properties"].(map[string]any); ok && includesType(source["type"], "object") {
		required := make([]any, 0, len(properties))
		for _, name := range slices.Sorted(maps.Keys(properties)) {
			required = append(required, name)
		}
		out["required"] = required
		out["additionalProperties"] = false
	}
	return out
}

func strictSubschema(key string, value any) any {
	switch {
	case key == "items":
		return strictJSONSchema(value)
	case key == "properties" || isSubschemaMapKeyword(key):
		named, ok := value.(map[string]any)
		if !ok {
			return jsonvalue.Clone(value)
		}
		out := make(map[string]any, len(named))
		for name, subschema := range named {
			out[name] = strictJSONSchema(subschema)
		}
		return out
	case isSubschemaListKeyword(key):
		variants, ok := value.([]any)
		if !ok {
			return jsonvalue.Clone(value)
		}
		out := make([]any, len(variants))
		for i, variant := range variants {
			out[i] = strictJSONSchema(variant)
		}
		return out
	}
	return jsonvalue.Clone(value)
}

// requestedOutputFormat is output_format when it is an object, else output_config.format when that is one.
func requestedOutputFormat(body map[string]any) map[string]any {
	if format, ok := body["output_format"].(map[string]any); ok {
		return format
	}
	if config, ok := body["output_config"].(map[string]any); ok {
		if format, ok := config["format"].(map[string]any); ok {
			return format
		}
	}
	return nil
}

// textFormat is LiteLLM's _text_format: a json_schema output format goes up strict unless the client turned
// strict off or the schema uses what strict mode rejects.
func textFormat(format map[string]any) map[string]any {
	if format == nil || format["type"] != "json_schema" {
		return nil
	}
	schema := format["schema"]
	if !jsonvalue.Truthy(schema) {
		return nil
	}
	var strictSchema map[string]any
	if format["strict"] != false {
		strictSchema, _ = schema.(map[string]any)
	}
	if strictSchema == nil || !fitsStrictMode(strictSchema) {
		return map[string]any{"format": map[string]any{
			"type": "json_schema", "name": structuredOutputName, "schema": jsonvalue.Clone(schema), "strict": false,
		}}
	}
	return map[string]any{"format": map[string]any{
		"type": "json_schema", "name": structuredOutputName, "schema": strictJSONSchema(strictSchema), "strict": true,
	}}
}
