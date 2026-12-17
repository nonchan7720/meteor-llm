package converse

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/outputschema"
)

// Native structured output (outputConfig.textFormat) schemas.

const nativeOutputMaxProperties = 64 // BEDROCK_NATIVE_OUTPUT_MAX_PROPERTIES

// nativeOutputStringFormats is _NATIVE_OUTPUT_STRING_FORMATS.
var nativeOutputStringFormats = []string{
	"date-time", "time", "date", "duration", "email", "hostname", "uri", "ipv4", "ipv6", "uuid",
}

// The limits AnthropicConfig.native_output_schema puts on a schema Claude takes natively.
const (
	nativeOutputMaxUnion           = 16   // NATIVE_OUTPUT_MAX_UNION_PARAMETERS
	nativeOutputMaxOptional        = 24   // NATIVE_OUTPUT_MAX_OPTIONAL_PARAMETERS
	nativeOutputMaxGrammarBranches = 2048 // NATIVE_OUTPUT_MAX_GRAMMAR_BRANCHES
)

// cleanedOutputSchema is bedrock_cleaned_output_schema for a Claude model: nil when the schema
// cannot go native, else filter_anthropic_output_schema of it.
func cleanedOutputSchema(model string, schema map[string]any) map[string]any {
	if !cmHas(model, capAlwaysNativeOutput) && schemaPropertyCount(schema) > nativeOutputMaxProperties {
		return nil
	}
	if schemaHasUnresolvableRef(schema) || outputschema.HasOpenObject(schema) || schemaHasLookaround(schema) {
		return nil
	}
	for _, f := range schemaStringFormats(schema) {
		if !slices.Contains(nativeOutputStringFormats, f) {
			return nil
		}
	}
	if schemaUnionCount(schema) > nativeOutputMaxUnion ||
		schemaOptionalCount(schema) > nativeOutputMaxOptional ||
		schemaGrammarBranches(schema) > nativeOutputMaxGrammarBranches {
		return nil
	}
	return outputschema.Filter(schema)
}

// schemaHasUnresolvableRef is schema_has_unresolvable_ref: a $ref that does not name a root
// "#/$defs/..." or "#/definitions/..." entry, or definitions that refer to each other in a cycle.
func schemaHasUnresolvableRef(schema map[string]any) bool {
	defs := map[string]map[string]any{}
	for _, key := range []string{"$defs", "definitions"} {
		if block, ok := jsonvalue.Object(schema[key]); ok {
			for name, body := range block {
				if b, ok := jsonvalue.Object(body); ok {
					defs["#/"+key+"/"+name] = b
				}
			}
		}
	}
	for ref := range schemaRefs(schema) {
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
			for ref := range schemaRefs(body) {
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

// schemaRefs is _refs_in: every string $ref in a schema, "/$defs/x" read as "#/$defs/x".
func schemaRefs(schema map[string]any) map[string]bool {
	refs := map[string]bool{}
	schemaNodes(schema, func(node map[string]any) {
		if ref, ok := node["$ref"].(string); ok {
			if strings.HasPrefix(ref, "/$defs/") || strings.HasPrefix(ref, "/definitions/") {
				ref = "#" + ref
			}
			refs[ref] = true
		}
	})
	return refs
}

// schemaUnionCount is schema_union_property_count.
func schemaUnionCount(schema map[string]any) int {
	n := 0
	schemaNodes(schema, func(node map[string]any) {
		props, _ := jsonvalue.Object(node["properties"])
		for _, p := range props {
			prop, ok := jsonvalue.Object(p)
			if !ok {
				continue
			}
			_, anyOf := jsonvalue.Array(prop["anyOf"])
			_, oneOf := jsonvalue.Array(prop["oneOf"])
			types, _ := jsonvalue.Array(prop["type"])
			if anyOf || oneOf || len(types) > 1 {
				n++
			}
		}
	})
	return n
}

// optionalProperties is _optional_property_names: the number of properties not listed in
// required, and the number of properties (-1 without a properties object).
func optionalProperties(node map[string]any) (optional, total int) {
	props, ok := jsonvalue.Object(node["properties"])
	if !ok {
		return 0, -1
	}
	required, _ := jsonvalue.Array(node["required"])
	for name := range props {
		if !slices.Contains(required, any(name)) {
			optional++
		}
	}
	return optional, len(props)
}

// schemaOptionalCount is schema_optional_property_count.
func schemaOptionalCount(schema map[string]any) int {
	n := 0
	schemaNodes(schema, func(node map[string]any) {
		optional, _ := optionalProperties(node)
		n += optional
	})
	return n
}

// schemaGrammarBranches is schema_grammar_branch_count. It is only asked once the optional count
// is at most nativeOutputMaxOptional, so the shift cannot overflow.
func schemaGrammarBranches(schema map[string]any) int {
	n := 0
	schemaNodes(schema, func(node map[string]any) {
		optional, total := optionalProperties(node)
		if total >= 0 {
			n += (1 << optional) * (total - optional + 1)
		}
	})
	return n
}

// schemaNodes visits every subschema of a schema (the root included).
func schemaNodes(v any, visit func(map[string]any)) {
	node, ok := jsonvalue.Object(v)
	if !ok {
		return
	}
	visit(node)
	for key, value := range node {
		switch key {
		case "properties", "$defs", "definitions", "patternProperties", "dependentSchemas":
			if sub, ok := jsonvalue.Object(value); ok {
				for _, s := range sub {
					schemaNodes(s, visit)
				}
			}
		case "allOf", "anyOf", "oneOf", "prefixItems", "items":
			if list, ok := jsonvalue.Array(value); ok {
				for _, s := range list {
					schemaNodes(s, visit)
				}
			} else {
				schemaNodes(value, visit)
			}
		case "additionalProperties", "additionalItems", "not", "if", "then", "else", "contains", "propertyNames",
			"unevaluatedProperties", "unevaluatedItems":
			schemaNodes(value, visit)
		}
	}
}

func schemaPropertyCount(schema map[string]any) int {
	n := 0
	schemaNodes(schema, func(node map[string]any) {
		if props, ok := jsonvalue.Object(node["properties"]); ok {
			n += len(props)
		}
	})
	return n
}

// schemaHasRef reports whether a schema holds any $ref.
func schemaHasRef(schema map[string]any) bool {
	found := false
	schemaNodes(schema, func(node map[string]any) {
		if _, ok := node["$ref"]; ok {
			found = true
		}
	})
	return found
}

var lookaround = regexp.MustCompile(`\(\?<?[=!]`)

func schemaHasLookaround(schema map[string]any) bool {
	found := false
	schemaNodes(schema, func(node map[string]any) {
		if p, ok := node["pattern"].(string); ok && lookaround.MatchString(p) {
			found = true
		}
	})
	return found
}

func schemaStringFormats(schema map[string]any) []string {
	var formats []string
	schemaNodes(schema, func(node map[string]any) {
		t := node["type"]
		mayBeString := t == nil || t == "string"
		if list, ok := jsonvalue.Array(t); ok && slices.Contains(list, any("string")) {
			mayBeString = true
		}
		if f, ok := node["format"].(string); ok && mayBeString {
			formats = append(formats, f)
		}
	})
	return formats
}

// addAdditionalProperties is _add_additional_properties_to_schema.
func addAdditionalProperties(schema map[string]any) map[string]any {
	result := make(map[string]any, len(schema)+1)
	maps.Copy(result, schema)
	if outputschema.IsObject(result) {
		if _, ok := result["additionalProperties"]; !ok {
			result["additionalProperties"] = false
		}
	}
	sub := func(v any) any {
		if m, ok := jsonvalue.Object(v); ok {
			return addAdditionalProperties(m)
		}
		return v
	}
	for _, key := range []string{"properties", "$defs", "definitions"} {
		if props, ok := jsonvalue.Object(result[key]); ok {
			out := make(map[string]any, len(props))
			for k, v := range props {
				out[k] = sub(v)
			}
			result[key] = out
		}
	}
	if items, ok := jsonvalue.Object(result["items"]); ok {
		result["items"] = addAdditionalProperties(items)
	}
	for _, key := range []string{"anyOf", "allOf", "oneOf"} {
		if list, ok := jsonvalue.Array(result[key]); ok {
			out := make([]any, len(list))
			for i, v := range list {
				out[i] = sub(v)
			}
			result[key] = out
		}
	}
	return result
}
