package converse

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/outputschema"
)

// Native structured output (outputConfig.textFormat) schemas.

const cvNativeOutputMaxProperties = 64 // BEDROCK_NATIVE_OUTPUT_MAX_PROPERTIES

// cvNativeOutputStringFormats is _NATIVE_OUTPUT_STRING_FORMATS.
var cvNativeOutputStringFormats = []string{
	"date-time", "time", "date", "duration", "email", "hostname", "uri", "ipv4", "ipv6", "uuid",
}

// The limits AnthropicConfig.native_output_schema puts on a schema Claude takes natively.
const (
	cvNativeOutputMaxUnion           = 16   // NATIVE_OUTPUT_MAX_UNION_PARAMETERS
	cvNativeOutputMaxOptional        = 24   // NATIVE_OUTPUT_MAX_OPTIONAL_PARAMETERS
	cvNativeOutputMaxGrammarBranches = 2048 // NATIVE_OUTPUT_MAX_GRAMMAR_BRANCHES
)

// cvCleanedOutputSchema is bedrock_cleaned_output_schema for a Claude model: nil when the schema
// cannot go native, else filter_anthropic_output_schema of it.
func cvCleanedOutputSchema(model string, schema map[string]any) map[string]any {
	if !cmHas(model, capAlwaysNativeOutput) && cvSchemaPropertyCount(schema) > cvNativeOutputMaxProperties {
		return nil
	}
	if cvSchemaHasUnresolvableRef(schema) || outputschema.HasOpenObject(schema) || cvSchemaHasLookaround(schema) {
		return nil
	}
	for _, f := range cvSchemaStringFormats(schema) {
		if !slices.Contains(cvNativeOutputStringFormats, f) {
			return nil
		}
	}
	if cvSchemaUnionCount(schema) > cvNativeOutputMaxUnion ||
		cvSchemaOptionalCount(schema) > cvNativeOutputMaxOptional ||
		cvSchemaGrammarBranches(schema) > cvNativeOutputMaxGrammarBranches {
		return nil
	}
	return outputschema.Filter(schema)
}

// cvSchemaHasUnresolvableRef is schema_has_unresolvable_ref: a $ref that does not name a root
// "#/$defs/..." or "#/definitions/..." entry, or definitions that refer to each other in a cycle.
func cvSchemaHasUnresolvableRef(schema map[string]any) bool {
	defs := map[string]map[string]any{}
	for _, key := range []string{"$defs", "definitions"} {
		if block, ok := pyvalue.Object(schema[key]); ok {
			for name, body := range block {
				if b, ok := pyvalue.Object(body); ok {
					defs["#/"+key+"/"+name] = b
				}
			}
		}
	}
	for ref := range cvSchemaRefs(schema) {
		if _, ok := defs[ref]; !ok {
			return true
		}
	}
	const (
		unvisited = iota
		active
		done
	)
	state := map[string]int{}
	var cyclic func(string) bool
	cyclic = func(ptr string) bool {
		switch state[ptr] {
		case active:
			return true
		case done:
			return false
		}
		state[ptr] = active
		if body, ok := defs[ptr]; ok {
			for ref := range cvSchemaRefs(body) {
				if cyclic(ref) {
					return true
				}
			}
		}
		state[ptr] = done
		return false
	}
	for ptr := range defs {
		if cyclic(ptr) {
			return true
		}
	}
	return false
}

// cvSchemaRefs is _refs_in: every string $ref in a schema, "/$defs/x" read as "#/$defs/x".
func cvSchemaRefs(schema map[string]any) map[string]bool {
	refs := map[string]bool{}
	cvSchemaNodes(schema, func(node map[string]any) {
		if ref, ok := node["$ref"].(string); ok {
			if strings.HasPrefix(ref, "/$defs/") || strings.HasPrefix(ref, "/definitions/") {
				ref = "#" + ref
			}
			refs[ref] = true
		}
	})
	return refs
}

// cvSchemaUnionCount is schema_union_property_count.
func cvSchemaUnionCount(schema map[string]any) int {
	n := 0
	cvSchemaNodes(schema, func(node map[string]any) {
		props, _ := pyvalue.Object(node["properties"])
		for _, p := range props {
			prop, ok := pyvalue.Object(p)
			if !ok {
				continue
			}
			_, anyOf := pyvalue.Array(prop["anyOf"])
			_, oneOf := pyvalue.Array(prop["oneOf"])
			types, _ := pyvalue.Array(prop["type"])
			if anyOf || oneOf || len(types) > 1 {
				n++
			}
		}
	})
	return n
}

// cvOptionalProperties is _optional_property_names: the number of properties not listed in
// required, and the number of properties (-1 without a properties object).
func cvOptionalProperties(node map[string]any) (optional, total int) {
	props, ok := pyvalue.Object(node["properties"])
	if !ok {
		return 0, -1
	}
	required, _ := pyvalue.Array(node["required"])
	for name := range props {
		if !slices.Contains(required, any(name)) {
			optional++
		}
	}
	return optional, len(props)
}

// cvSchemaOptionalCount is schema_optional_property_count.
func cvSchemaOptionalCount(schema map[string]any) int {
	n := 0
	cvSchemaNodes(schema, func(node map[string]any) {
		optional, _ := cvOptionalProperties(node)
		n += optional
	})
	return n
}

// cvSchemaGrammarBranches is schema_grammar_branch_count. It is only asked once the optional count
// is at most cvNativeOutputMaxOptional, so the shift cannot overflow.
func cvSchemaGrammarBranches(schema map[string]any) int {
	n := 0
	cvSchemaNodes(schema, func(node map[string]any) {
		optional, total := cvOptionalProperties(node)
		if total >= 0 {
			n += (1 << optional) * (total - optional + 1)
		}
	})
	return n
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
		case "additionalProperties", "additionalItems", "not", "if", "then", "else", "contains", "propertyNames",
			"unevaluatedProperties", "unevaluatedItems":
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

// cvSchemaHasRef reports whether a schema holds any $ref.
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
