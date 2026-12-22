package tokens

import (
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// bridgedToolKeys are the keys of an Anthropic tool LiteLLM does not add to its input_schema when it
// reads the tool as a function (_ANTHROPIC_TOOL_KEYS_MAPPED_BY_BRIDGE).
var bridgedToolKeys = []string{
	"name", "input_schema", "description", "cache_control", "strict", "type", "eager_input_streaming", "custom", "defer_loading",
}

// functionNamespace is LiteLLM's _format_function_definitions of one tool: its functions as the
// TypeScript namespace OpenAI's models appear to be shown.
func (c *reading) functionNamespace(tool map[string]any) string {
	lines := []string{"namespace functions {", ""}
	for _, f := range toolFunctions(tool) {
		lines = append(lines, c.functionLines(f)...)
	}
	return strings.Join(append(lines, "} // namespace functions"), "\n")
}

// toolFunctions are the functions a tool definition of any of the APIs declares
// (_function_definitions_for_tool): OpenAI's function, Gemini's function declarations, or an
// Anthropic (or Responses) tool, whose further keys join the parameters when it has an input_schema.
func toolFunctions(tool map[string]any) []map[string]any {
	if f, ok := tool["function"].(map[string]any); ok {
		return []map[string]any{f}
	}
	declared := tool["function_declarations"]
	if !truthy(declared) {
		declared = tool["functionDeclarations"]
	}
	if list, ok := declared.([]any); ok {
		var out []map[string]any
		for _, d := range list {
			if f, ok := d.(map[string]any); ok {
				out = append(out, f)
			}
		}
		return out
	}
	schema := tool["input_schema"]
	if !truthy(schema) {
		schema = tool["parameters"]
	}
	from, _ := schema.(map[string]any)
	// of the parameters only these two are rendered
	parameters := map[string]any{}
	for _, k := range []string{"properties", "required"} {
		if v, ok := from[k]; ok {
			parameters[k] = v
		}
		if v, ok := tool[k]; ok && tool["input_schema"] != nil && !slices.Contains(bridgedToolKeys, k) {
			parameters[k] = v
		}
	}
	return []map[string]any{{"name": tool["name"], "description": tool["description"], "parameters": parameters}}
}

// functionLines is _format_single_function_definition: none for a function without a name.
func (c *reading) functionLines(f map[string]any) []string {
	if !truthy(f["name"]) {
		return nil
	}
	var lines []string
	if truthy(f["description"]) {
		lines = append(lines, "// "+c.str(f["description"]))
	}
	parameters := f["parameters"]
	if !truthy(parameters) {
		parameters = f["parametersJsonSchema"]
	}
	schema, _ := parameters.(map[string]any)
	if properties, _ := schema["properties"].(map[string]any); len(properties) > 0 {
		return append(lines, "type "+c.str(f["name"])+" = (_: {", c.objectParameters(schema, 0), "}) => any;", "")
	}
	return append(lines, "type "+c.str(f["name"])+" = () => any;", "")
}

// objectParameters is _format_object_parameters: a line for each property, and one before it for its
// description.
func (c *reading) objectParameters(schema map[string]any, indent int) string {
	properties, _ := schema["properties"].(map[string]any)
	required, _ := schema["required"].([]any)
	pad := strings.Repeat(" ", indent)
	var lines []string
	for _, k := range c.keys(properties) {
		p, _ := properties[k].(map[string]any)
		if truthy(p["description"]) {
			lines = append(lines, pad+"// "+c.str(p["description"]))
		}
		optional := "?"
		if slices.ContainsFunc(required, func(r any) bool { return r == any(k) }) {
			optional = ""
		}
		lines = append(lines, pad+k+optional+": "+c.typeOf(properties[k], indent)+",")
	}
	return strings.Join(lines, "\n")
}

// typeOf is _format_type: a schema's type as TypeScript, any for what it does not know.
func (c *reading) typeOf(schema any, indent int) string {
	p, _ := schema.(map[string]any)
	switch p["type"] {
	case "string":
		return c.enumOr(p, "string")
	case "integer", "number":
		return c.enumOr(p, "number")
	case "array":
		return c.typeOf(p["items"], indent) + "[]"
	case "object":
		return "{\n" + c.objectParameters(p, indent+2) + "\n}"
	case "boolean":
		return "boolean"
	case "null":
		return "null"
	}
	return "any"
}

func (c *reading) enumOr(schema map[string]any, name string) string {
	enum, ok := schema["enum"].([]any)
	if !ok {
		return name
	}
	items := make([]string, len(enum))
	for i, v := range enum {
		items[i] = `"` + c.str(v) + `"`
	}
	return strings.Join(items, " | ")
}

// str is Python's str() of a value of the request.
func (c *reading) str(v any) string { return pytext.StrWith(v, c.keys) }
