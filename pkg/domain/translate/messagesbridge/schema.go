package messagesbridge

import (
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// mbStructuredOutputName names the json_schema text format.
const mbStructuredOutputName = "structured_output"

// mbStrictModeKeywords are the schema keywords OpenAI strict structured outputs accepts.
var mbStrictModeKeywords = map[string]bool{
	"type": true, "enum": true, "const": true, "format": true, "pattern": true, "minLength": true, "maxLength": true,
	"minimum": true, "maximum": true, "exclusiveMinimum": true, "exclusiveMaximum": true, "multipleOf": true,
	"minItems": true, "maxItems": true, "items": true, "properties": true, "required": true,
	"additionalProperties": true, "anyOf": true, "$defs": true, "definitions": true, "title": true, "description": true,
	"default": true, "examples": true, "$schema": true, "$id": true, "$comment": true, "deprecated": true,
	"readOnly": true, "writeOnly": true, "nullable": true, "contentEncoding": true, "contentMediaType": true,
	"discriminator": true,
}

// mbStrictModeFormats are the string formats OpenAI strict mode accepts.
var mbStrictModeFormats = map[string]bool{
	"date-time": true, "time": true, "date": true, "duration": true, "email": true, "hostname": true, "ipv4": true,
	"ipv6": true, "uuid": true,
}

func mbIsSubschemaMapKeyword(key string) bool { return key == "$defs" || key == "definitions" }

func mbIsSubschemaListKeyword(key string) bool {
	return key == "anyOf" || key == "oneOf" || key == "allOf"
}

// mbIncludesType reports whether a schema's "type" is name or a list holding it.
func mbIncludesType(schemaType any, name string) bool {
	if types, ok := schemaType.([]any); ok {
		return slices.Contains(types, any(name))
	}
	return schemaType == name
}

// mbFitsStrictMode is LiteLLM's fits_openai_strict_mode: the schema only uses what OpenAI strict mode accepts.
func mbFitsStrictMode(schema any) bool {
	source, ok := schema.(map[string]any)
	if !ok {
		return false
	}
	if _, isRef := source["$ref"]; isRef {
		for key := range source {
			if key != "$ref" && !mbIsSubschemaMapKeyword(key) {
				return false
			}
		}
		return mbSubschemasFit(source)
	}
	typed := false
	for key := range source {
		if !mbStrictModeKeywords[key] && !strings.HasPrefix(key, "x-") {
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
		if s, ok := f.(string); !ok || !mbStrictModeFormats[s] {
			return false
		}
	}
	if _, hasItems := source["items"]; mbIncludesType(source["type"], "array") && !hasItems {
		return false
	}
	if _, isMap := source["properties"].(map[string]any); mbIncludesType(source["type"], "object") && !isMap {
		return false
	}
	return mbSubschemasFit(source)
}

func mbSubschemasFit(source map[string]any) bool {
	for key, value := range source {
		for _, subschema := range mbSubschemas(key, value) {
			if !mbFitsStrictMode(subschema) {
				return false
			}
		}
	}
	return true
}

// mbSubschemas is the subschemas the keyword holds; a malformed holder counts as one non-schema.
func mbSubschemas(key string, value any) []any {
	switch {
	case key == "items":
		return []any{value}
	case key == "properties" || mbIsSubschemaMapKeyword(key):
		named, ok := value.(map[string]any)
		if !ok {
			return []any{nil}
		}
		return slices.Collect(maps.Values(named))
	case mbIsSubschemaListKeyword(key):
		variants, ok := value.([]any)
		if !ok {
			return []any{nil}
		}
		return variants
	}
	return nil
}

// mbStrictSchema is LiteLLM's openai_strict_json_schema: a copy where every object with properties requires all of
// them and forbids extra keys. Go maps keep no order, so "required" lists the property names sorted.
func mbStrictSchema(schema any) any {
	source, ok := schema.(map[string]any)
	if !ok {
		return pyvalue.DeepCopy(schema)
	}
	out := make(map[string]any, len(source)+2)
	for key, value := range source {
		out[key] = mbStrictSubschema(key, value)
	}
	if properties, ok := source["properties"].(map[string]any); ok && mbIncludesType(source["type"], "object") {
		required := make([]any, 0, len(properties))
		for _, name := range slices.Sorted(maps.Keys(properties)) {
			required = append(required, name)
		}
		out["required"] = required
		out["additionalProperties"] = false
	}
	return out
}

func mbStrictSubschema(key string, value any) any {
	switch {
	case key == "items":
		return mbStrictSchema(value)
	case key == "properties" || mbIsSubschemaMapKeyword(key):
		named, ok := value.(map[string]any)
		if !ok {
			return pyvalue.DeepCopy(value)
		}
		out := make(map[string]any, len(named))
		for name, subschema := range named {
			out[name] = mbStrictSchema(subschema)
		}
		return out
	case mbIsSubschemaListKeyword(key):
		variants, ok := value.([]any)
		if !ok {
			return pyvalue.DeepCopy(value)
		}
		out := make([]any, len(variants))
		for i, variant := range variants {
			out[i] = mbStrictSchema(variant)
		}
		return out
	}
	return pyvalue.DeepCopy(value)
}

// mbRequestedOutputFormat is output_format when it is an object, else output_config.format when that is one.
func mbRequestedOutputFormat(body map[string]any) map[string]any {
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

// mbTextFormat is LiteLLM's _text_format: a json_schema output format goes up strict unless the client turned
// strict off or the schema uses what strict mode rejects.
func mbTextFormat(format map[string]any) map[string]any {
	if format == nil || format["type"] != "json_schema" {
		return nil
	}
	schema := format["schema"]
	if !pyvalue.Truthy(schema) {
		return nil
	}
	var strictSchema map[string]any
	if format["strict"] != false {
		strictSchema, _ = schema.(map[string]any)
	}
	if strictSchema == nil || !mbFitsStrictMode(strictSchema) {
		return map[string]any{"format": map[string]any{
			"type": "json_schema", "name": mbStructuredOutputName, "schema": pyvalue.DeepCopy(schema), "strict": false,
		}}
	}
	return map[string]any{"format": map[string]any{
		"type": "json_schema", "name": mbStructuredOutputName, "schema": mbStrictSchema(strictSchema), "strict": true,
	}}
}
