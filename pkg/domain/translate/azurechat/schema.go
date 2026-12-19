package azurechat

import (
	"maps"
	"slices"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyregex"
)

// The sanitizing of a tool's JSON schema LiteLLM does before it sends the tool to Azure
// (litellm/litellm_core_utils/prompt_templates/json_schema_utils.py): a regex Python cannot compile
// is dropped, and the combinators at the top of an object schema are merged into it, as OpenAI's
// validator refuses either.

// SanitizedTools is sanitized_tools_update(tools, flatten_combinators_and_drop_non_python_regex_patterns):
// the tools with each tool's JSON schema sanitized as OpenAI's validator requires. LiteLLM applies the
// same to the tools it sends api.openai.com (package openaichat).
func SanitizedTools(tools []any) []any { return sanitizedTools(tools) }

// sanitizedTools is sanitized_tools_update: tools with each tool's schema sanitized.
func sanitizedTools(tools []any) []any {
	out := make([]any, len(tools))
	for i, t := range tools {
		out[i] = t
		if tool, ok := jsonvalue.Object(t); ok {
			out[i] = toolWithSanitizedParameters(tool)
		}
	}
	return out
}

// toolWithSanitizedParameters is tool_with_sanitized_parameters(tool,
// flatten_combinators_and_drop_non_python_regex_patterns): function.parameters of an OpenAI tool,
// input_schema of an Anthropic one.
func toolWithSanitizedParameters(tool map[string]any) map[string]any {
	if fn, ok := jsonvalue.Object(tool["function"]); ok {
		params, ok := jsonvalue.Object(fn["parameters"])
		if !ok {
			return tool
		}
		fn = cloneTop(fn)
		fn["parameters"] = sanitizeSchema(params)
		tool = cloneTop(tool)
		tool["function"] = fn
		return tool
	}
	if schema, ok := jsonvalue.Object(tool["input_schema"]); ok {
		tool = cloneTop(tool)
		tool["input_schema"] = sanitizeSchema(schema)
	}
	return tool
}

func cloneTop(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	maps.Copy(out, m)
	return out
}

// sanitizeSchema is flatten_combinators_and_drop_non_python_regex_patterns.
func sanitizeSchema(schema map[string]any) map[string]any {
	return flattenTopLevelCombinators(dropNonPythonRegex(schema))
}

// The schema keywords whose values are schemas (_SUBSCHEMA_KEYWORDS, _SUBSCHEMA_LIST_KEYWORDS and
// _SUBSCHEMA_MAP_KEYWORDS).
var (
	subschemaKeywords = []string{"additionalItems", "additionalProperties", "contains", "else", "if", "items", "not",
		"propertyNames", "then", "unevaluatedItems", "unevaluatedProperties"}
	subschemaListKeywords = []string{"allOf", "anyOf", "items", "oneOf", "prefixItems"}
	subschemaMapKeywords  = []string{"$defs", "definitions", "dependentSchemas", "patternProperties", "properties"}
)

// dropNonPythonRegex is drop_non_python_regex_patterns: every "pattern" in a schema position, and
// every patternProperties name, that Python's re cannot compile is dropped. A patternProperties
// entry dropped from an object closed by additionalProperties false becomes its
// additionalProperties, so the names it allowed stay allowed.
func dropNonPythonRegex(node map[string]any) map[string]any {
	out := make(map[string]any, len(node))
	var dropped []any
	for key, value := range node {
		if p, ok := value.(string); ok && key == "pattern" && !pyregex.Compiles(p) {
			continue
		}
		out[key] = value
		if m, ok := jsonvalue.Object(value); ok && slices.Contains(subschemaMapKeywords, key) {
			kept := make(map[string]any, len(m))
			// LiteLLM goes through the names in the order the schema gives them, which a decoded
			// object no longer has: in the order of the names, so that the patterns dropped make the
			// same anyOf on every call
			for _, name := range jsonvalue.SortedKeys(m) {
				sub := m[name]
				if s, ok := jsonvalue.Object(sub); ok {
					sub = dropNonPythonRegex(s)
				}
				if key == "patternProperties" && !pyregex.Compiles(name) {
					dropped = append(dropped, sub)
					continue
				}
				kept[name] = sub
			}
			out[key] = kept
		} else if list, ok := jsonvalue.Array(value); ok && slices.Contains(subschemaListKeywords, key) {
			items := make([]any, len(list))
			for i, sub := range list {
				items[i] = sub
				if s, ok := jsonvalue.Object(sub); ok {
					items[i] = dropNonPythonRegex(s)
				}
			}
			out[key] = items
		} else if s, ok := jsonvalue.Object(value); ok && slices.Contains(subschemaKeywords, key) {
			out[key] = dropNonPythonRegex(s)
		}
	}
	if len(dropped) > 0 && out["additionalProperties"] == false {
		if len(dropped) == 1 {
			out["additionalProperties"] = dropped[0]
		} else {
			out["additionalProperties"] = map[string]any{"anyOf": dropped}
		}
	}
	return out
}

// topLevelCombinators are _TOP_LEVEL_SCHEMA_COMBINATORS; rejectedTopLevelKeys are
// _OPENAI_REJECTED_TOP_LEVEL_SCHEMA_KEYS.
var (
	topLevelCombinators  = []string{"allOf", "anyOf", "oneOf"}
	rejectedTopLevelKeys = []string{"enum", "const", "not"}
)

// maxFlattenDepth is _MAX_SCHEMA_FLATTEN_DEPTH.
const maxFlattenDepth = 32

// flattenTopLevelCombinators is flatten_top_level_schema_combinators: the allOf, anyOf and oneOf
// branches at the top of an object schema are merged into it (the top-level properties win, then
// the earlier branches'; required is the top-level list plus the union of the allOf branches' and
// the intersection of the others'), and its enum, const and not are dropped. A branch that cannot
// be merged (a boolean schema, an external or cyclic $ref, a non-object union, nesting too deep)
// leaves the schema as it is.
func flattenTopLevelCombinators(schema map[string]any) map[string]any {
	f := &flattener{root: schema, expanded: map[string]map[string]any{}}
	return f.flatten(schema, nil, 0)
}

type flattener struct {
	root map[string]any
	// expanded memoizes the branch each $ref expands to (nil for none)
	expanded map[string]map[string]any
}

type branchGroup struct {
	combinator string
	branches   []map[string]any
}

func (f *flattener) flatten(schema map[string]any, seen []string, depth int) map[string]any {
	var groups []branchGroup
	var dropped []string
	unmergeable := false
	for _, c := range topLevelCombinators {
		list, ok := jsonvalue.Array(schema[c])
		if !ok {
			continue
		}
		g := branchGroup{combinator: c}
		for _, b := range list {
			m := f.mergeable(b, seen, depth+1)
			if m == nil {
				unmergeable = true
			}
			g.branches = append(g.branches, m)
		}
		groups = append(groups, g)
		dropped = append(dropped, c)
	}
	for _, k := range rejectedTopLevelKeys {
		if _, ok := schema[k]; ok {
			dropped = append(dropped, k)
		}
	}
	if len(dropped) == 0 || unmergeable {
		return schema
	}
	var branches []map[string]any
	for _, g := range groups {
		branches = append(branches, g.branches...)
	}
	_, typed := schema["type"]
	isObject := isObjectSchema(schema) || !typed && len(branches) > 0 && !slices.ContainsFunc(branches, func(b map[string]any) bool {
		return !isObjectSchema(b)
	})
	if !isObject {
		return schema
	}
	properties := map[string]any{}
	sources := slices.Clone(branches)
	slices.Reverse(sources)
	sources = append(sources, schema)
	for _, s := range sources {
		if props, ok := jsonvalue.Object(s["properties"]); ok {
			maps.Copy(properties, props)
		}
	}
	required := requiredNames(schema)
	for _, g := range groups {
		for name := range combinatorRequired(g) {
			required[name] = true
		}
	}
	out := make(map[string]any, len(schema)+2)
	for k, v := range schema {
		if !slices.Contains(dropped, k) {
			out[k] = v
		}
	}
	out["type"] = "object"
	out["properties"] = properties
	if len(required) > 0 {
		names := make([]any, 0, len(required))
		for _, n := range slices.Sorted(maps.Keys(required)) {
			names = append(names, n)
		}
		out["required"] = names
	}
	return out
}

// mergeable is _mergeable_branch: the branch flattened, its $ref resolved, or nil when it cannot be
// merged.
func (f *flattener) mergeable(branch any, seen []string, depth int) map[string]any {
	b, ok := jsonvalue.Object(branch)
	if !ok || depth > maxFlattenDepth {
		return nil
	}
	ref, ok := b["$ref"].(string)
	if !ok {
		flattened := f.flatten(b, seen, depth)
		for _, c := range topLevelCombinators {
			if _, ok := flattened[c]; ok {
				return nil
			}
		}
		return flattened
	}
	if e, ok := f.expanded[ref]; ok {
		return e
	}
	if slices.Contains(seen, ref) {
		return nil
	}
	var expanded map[string]any
	if target := resolveLocalRef(f.root, ref); target != nil {
		expanded = f.mergeable(target, append(slices.Clone(seen), ref), depth+1)
	}
	f.expanded[ref] = expanded
	return expanded
}

// resolveLocalRef is _resolve_local_schema_ref: the schema a #/$defs/ or #/definitions/ ref names.
func resolveLocalRef(root map[string]any, ref string) map[string]any {
	for _, prefix := range []struct{ prefix, container string }{{"#/$defs/", "$defs"}, {"#/definitions/", "definitions"}} {
		if len(ref) >= len(prefix.prefix) && ref[:len(prefix.prefix)] == prefix.prefix {
			defs, ok := jsonvalue.Object(root[prefix.container])
			if !ok {
				return nil
			}
			target, _ := jsonvalue.Object(defs[ref[len(prefix.prefix):]])
			return target
		}
	}
	return nil
}

func isObjectSchema(s map[string]any) bool {
	if t, ok := s["type"]; ok {
		return t == "object"
	}
	_, ok := s["properties"]
	return ok
}

func requiredNames(s map[string]any) map[string]bool {
	out := map[string]bool{}
	if list, ok := jsonvalue.Array(s["required"]); ok {
		for _, n := range list {
			if name, ok := n.(string); ok {
				out[name] = true
			}
		}
	}
	return out
}

// combinatorRequired is _combinator_required_names.
func combinatorRequired(g branchGroup) map[string]bool {
	if len(g.branches) == 0 {
		return nil
	}
	out := requiredNames(g.branches[0])
	for _, b := range g.branches[1:] {
		names := requiredNames(b)
		for n := range names {
			if g.combinator == "allOf" {
				out[n] = true
			}
		}
		if g.combinator != "allOf" {
			for n := range out {
				if !names[n] {
					delete(out, n)
				}
			}
		}
	}
	return out
}
