package converse

import (
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// validToolName is make_valid_bedrock_tool_name: Bedrock tool names match [a-zA-Z][a-zA-Z0-9_-]*.
// LiteLLM also records the rewrite in a process-wide cache to restore the name in the response; the
// port derives the same mapping from the request's tools instead (toolNameMap).
func validToolName(name string) string {
	if name == "" {
		return name
	}
	if r := []rune(name)[0]; !unicode.IsLetter(r) {
		name = "a" + name
	}
	var b strings.Builder
	for _, r := range name {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// toolNameMap maps each rewritten tool name back to the name the request gave
// (bedrock_tool_name_mappings, built from the request's tools).
func toolNameMap(optional map[string]any) map[string]string {
	names := map[string]string{}
	tools, _ := jsonvalue.Array(optional["tools"])
	for _, t := range tools {
		tool, _ := jsonvalue.Object(t)
		fn, _ := jsonvalue.Object(tool["function"])
		name, ok := fn["name"].(string)
		if !ok {
			continue
		}
		if valid := validToolName(name); valid != name {
			names[valid] = name
		}
	}
	return names
}

// validRootTypes are the JSON schema root types _bedrock_tools_pt keeps.
var validRootTypes = []string{"array", "boolean", "integer", "null", "number", "object", "string"}

// bedrockTools is _bedrock_tools_pt.
func (r *request) bedrockTools(tools []any) ([]any, error) {
	strictTools := cmHas(r.model, capStrictTools)
	var out []any
	for idx, t := range tools {
		tool, _ := jsonvalue.Object(t)
		if tool == nil {
			continue
		}
		_, isSystem := tool["systemTool"]
		_, isSpec := tool["toolSpec"]
		_, isCache := tool["cachePoint"]
		if isSystem || isSpec || isCache {
			out = append(out, tool)
			continue
		}
		_, hasFunction := tool["function"]
		inputSchema, hasInputSchema := tool["input_schema"]
		if !hasFunction && !hasInputSchema {
			continue
		}
		var parameters, rawName, description any
		fn, _ := jsonvalue.Object(tool["function"])
		if hasInputSchema && !hasFunction {
			parameters = inputSchema
			if !jsonvalue.Truthy(parameters) {
				parameters = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			rawName = getOr(tool, "name", "")
			description = tool["description"]
		} else {
			parameters = getOr(fn, "parameters", map[string]any{"type": "object", "properties": map[string]any{}})
			rawName = getOr(fn, "name", "")
			description = fn["description"]
		}
		name, _ := rawName.(string)
		if strings.TrimSpace(name) == "" {
			name = "litellm_unnamed_tool_" + strconv.Itoa(idx)
		}
		name = validToolName(name)
		desc := name
		if d, ok := description.(string); ok && d != "" {
			desc = d
		}
		params, _ := jsonvalue.Object(jsonvalue.Clone(parameters))
		if params == nil {
			params = map[string]any{}
		}
		if schemaHasRef(params) {
			return nil, translate.BadRequest("tool " + strconv.Quote(name) + " has a JSON schema with $ref, which is not inlined for Bedrock.")
		}
		// Without a $ref (refused above) every definition is unreferenced, and LiteLLM drops
		// unreferenced $defs (schema_without_unreferenced_defs) whether or not the model resolves them.
		delete(params, "$defs")
		delete(params, "definitions")
		customTypesToObject(params)
		if rt, ok := params["type"].(string); !ok || !slices.Contains(validRootTypes, rt) {
			params["type"] = "object"
		}
		jsonSchema := map[string]any{
			"type":       params["type"],
			"properties": getOr(params, "properties", map[string]any{}),
			"required":   getOr(params, "required", []any{}),
		}
		if ap, ok := params["additionalProperties"]; ok && ap != nil && strictTools {
			jsonSchema["additionalProperties"] = ap
		}
		spec := map[string]any{"inputSchema": map[string]any{"json": jsonSchema}, "name": name, "description": desc}
		if strict := fn["strict"]; strictTools && jsonvalue.Truthy(strict) {
			spec["strict"] = strict
		}
		out = append(out, map[string]any{"toolSpec": spec})
		if cc, ok := tool["cache_control"]; ok && cc != nil && cmHas(r.model, capCachePoints) {
			ccObj, _ := jsonvalue.Object(cc)
			if getOr(ccObj, "type", "ephemeral") == "ephemeral" {
				block := map[string]any{"type": "default"}
				if ttl, ok := ccObj["ttl"]; ok && (ttl == "5m" || ttl == "1h") && cmHas(r.model, capCacheTtl) {
					block["ttl"] = ttl
				}
				out = append(out, map[string]any{"cachePoint": block})
			}
		}
	}
	return out, nil
}

// customTypesToObject is normalize_json_schema_custom_types_to_object.
func customTypesToObject(v any) {
	node, ok := jsonvalue.Object(v)
	if !ok {
		return
	}
	if node["type"] == "custom" {
		node["type"] = "object"
	}
	customTypesToObject(node["items"])
	customTypesToObject(node["additionalProperties"])
	for _, key := range []string{"properties", "$defs"} {
		if sub, ok := jsonvalue.Object(node[key]); ok {
			for _, s := range sub {
				customTypesToObject(s)
			}
		}
	}
	for _, key := range []string{"allOf", "anyOf", "oneOf"} {
		if list, ok := jsonvalue.Array(node[key]); ok {
			for _, s := range list {
				customTypesToObject(s)
			}
		}
	}
}

// toolWithoutLookaround is tool_with_sanitized_parameters(tool, drop_lookaround_regex_patterns):
// every "pattern" that uses a lookaround is dropped.
func toolWithoutLookaround(t any) any {
	tool, ok := jsonvalue.Object(t)
	if !ok {
		return t
	}
	tool = jsonvalue.CloneObject(tool)
	if fn, ok := jsonvalue.Object(tool["function"]); ok {
		if params, ok := jsonvalue.Object(fn["parameters"]); ok {
			dropLookaround(params)
		}
	} else if params, ok := jsonvalue.Object(tool["input_schema"]); ok {
		dropLookaround(params)
	}
	return tool
}

func dropLookaround(schema map[string]any) {
	schemaNodes(schema, func(node map[string]any) {
		if p, ok := node["pattern"].(string); ok && lookaround.MatchString(p) {
			delete(node, "pattern")
		}
	})
}
