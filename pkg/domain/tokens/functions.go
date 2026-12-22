package tokens

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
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

// keyOrder tells the order of the keys of body's objects: that of the JSON it was decoded from
// (sent), as a Python dict keeps it (a repeated key at its first place), then those sent does not
// have, sorted. body may have been changed since: an object is found by where it is.
func keyOrder(body map[string]any, sent []byte) func(map[string]any) []string {
	orders := map[uintptr][]string{}
	dec := json.NewDecoder(bytes.NewReader(sent))
	dec.UseNumber()
	_ = readOrder(dec, body, orders)
	return func(m map[string]any) []string {
		var out []string
		for _, k := range orders[reflect.ValueOf(m).Pointer()] {
			if _, ok := m[k]; ok {
				out = append(out, k)
			}
		}
		if len(out) == len(m) {
			return out
		}
		seen := make(map[string]bool, len(out))
		for _, k := range out {
			seen[k] = true
		}
		return append(out, slices.DeleteFunc(jsonvalue.SortedKeys(m), func(k string) bool { return seen[k] })...)
	}
}

// readOrder reads the next value of dec, which v was decoded from, and notes the keys of its objects
// by the map that holds each.
func readOrder(dec *json.Decoder, v any, orders map[uintptr][]string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch tok {
	case json.Delim('{'):
		m, _ := v.(map[string]any)
		var keys []string
		seen := map[string]bool{}
		for dec.More() {
			tok, err := dec.Token()
			if err != nil {
				return err
			}
			k, _ := tok.(string)
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
			if err := readOrder(dec, m[k], orders); err != nil {
				return err
			}
		}
		if m != nil {
			orders[reflect.ValueOf(m).Pointer()] = keys
		}
	case json.Delim('['):
		list, _ := v.([]any)
		for i := 0; dec.More(); i++ {
			var e any
			if i < len(list) {
				e = list[i]
			}
			if err := readOrder(dec, e, orders); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = dec.Token() // the end of the object or list
	return err
}
