package bedrockinvoke

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// Native structured output takes no schema past these (NATIVE_OUTPUT_MAX_*), nor, on a model the map does
// not flag for it, more properties than nativeOutputMaxProperties.
const (
	nativeOutputMaxUnions          = 16
	nativeOutputMaxOptional        = 24
	nativeOutputMaxGrammarBranches = 2048
	nativeOutputMaxProperties      = 64
)

// nativeOutputFormats are the string formats native structured output enforces.
var nativeOutputFormats = []string{"date-time", "time", "date", "duration", "email", "hostname", "uri", "ipv4", "ipv6", "uuid"}

// structuredOutput routes output_format (or output_config.format, which it wins over) to output_config.format
// on a model that enforces the schema natively, the schema cleaned of what Anthropic's grammar cannot
// enforce; on another model the schema is appended to the last user turn as text, its keys in the order of
// the client's body.
func structuredOutput(c capabilities, req map[string]any, client []byte) {
	legacy := jsonvalue.Map(req["output_format"])
	delete(req, "output_format")
	var configured map[string]any
	if oc, ok := req["output_config"].(map[string]any); ok {
		configured = jsonvalue.Map(oc["format"])
		delete(oc, "format")
		if len(oc) == 0 {
			delete(req, "output_config")
		}
	}
	format, path := configured, []string{"output_config", "format", "schema"}
	if legacy != nil {
		format, path = legacy, []string{"output_format", "schema"}
	}
	if format == nil {
		return
	}
	if native := nativeOutputFormat(c, format); native != nil {
		if oc, ok := req["output_config"].(map[string]any); ok {
			oc["format"] = native
		} else {
			req["output_config"] = map[string]any{"format": native}
		}
		return
	}
	if schema := format["schema"]; jsonvalue.Truthy(schema) {
		inlineSchema(req, pytext.DumpsInOrder(schema, client, path...))
	}
}

// nativeOutputFormat is the output_config.format of a native structured output, nil when the model does
// not take this schema natively.
func nativeOutputFormat(c capabilities, format map[string]any) map[string]any {
	schema, ok := format["schema"].(map[string]any)
	if !ok {
		if c.nativeOutput || c.nativeOutputOptIn {
			return format
		}
		return nil
	}
	var cleaned map[string]any
	if c.nativeOutputMapped || schemaPropertyCount(schema) <= nativeOutputMaxProperties {
		cleaned = nativeOutputSchema(schema)
	}
	var native map[string]any
	switch {
	case c.nativeOutput && cleaned == nil:
		native = schema
	case c.nativeOutput || c.nativeOutputOptIn:
		native = cleaned
	}
	if native == nil {
		return nil
	}
	out := maps.Clone(format)
	out["schema"] = native
	return out
}

// inlineSchema appends the schema, JSON text, to the last user turn.
func inlineSchema(req map[string]any, schema string) {
	messages, _ := req["messages"].([]any)
	for i := len(messages) - 1; i >= 0; i-- {
		msg := jsonvalue.Map(messages[i])
		if msg["role"] != "user" {
			continue
		}
		block := map[string]any{"type": "text", "text": schema}
		var content []any
		switch x := jsonvalue.Get(msg, "content", []any{}).(type) {
		case string:
			content = []any{map[string]any{"type": "text", "text": x}, block}
		case []any:
			content = append(slices.Clone(x), block)
		default:
			return
		}
		msg = maps.Clone(msg)
		msg["content"] = content
		messages = slices.Clone(messages)
		messages[i] = msg
		req["messages"] = messages
		return
	}
}

// stripUnsupportedOutputConfig keeps only output_config.format on a model that takes no effort.
func stripUnsupportedOutputConfig(c capabilities, req map[string]any) {
	oc, ok := req["output_config"].(map[string]any)
	if !ok || c.outputConfig || c.effortParam {
		return
	}
	for k := range oc {
		if k != "format" {
			if format := oc["format"]; format != nil {
				req["output_config"] = map[string]any{"format": format}
			} else {
				delete(req, "output_config")
			}
			return
		}
	}
}

// nativeOutputSchema is the schema native structured output can enforce, cleaned, or nil when its
// grammar cannot enforce it (AnthropicConfig.native_output_schema).
func nativeOutputSchema(schema map[string]any) map[string]any {
	nodes := schemaNodes(schema)
	unions, optional, branches := 0, 0, 0
	for _, n := range nodes {
		if openObject(n) || lookaround(n) || unsupportedFormat(n) {
			return nil
		}
		props, _ := n["properties"].(map[string]any)
		for _, p := range jsonvalue.Maps(slices.Collect(maps.Values(props))) {
			if isUnion(p) {
				unions++
			}
		}
		if props != nil {
			o := len(optionalProperties(n, props))
			optional += o
			if o >= 31 {
				branches = nativeOutputMaxGrammarBranches + 1
			} else {
				branches += (1 << o) * (len(props) - o + 1)
			}
		}
	}
	if unresolvableRef(schema) || unions > nativeOutputMaxUnions || optional > nativeOutputMaxOptional ||
		branches > nativeOutputMaxGrammarBranches {
		return nil
	}
	return filterOutputSchema(schema)
}

var (
	subschemaKeywords     = []string{"additionalItems", "additionalProperties", "contains", "else", "if", "items", "not", "propertyNames", "then", "unevaluatedItems", "unevaluatedProperties"}
	subschemaListKeywords = []string{"allOf", "anyOf", "items", "oneOf", "prefixItems"}
	subschemaMapKeywords  = []string{"$defs", "definitions", "dependentSchemas", "patternProperties", "properties"}
)

// schemaNodes are the schema and every subschema in it, level by level.
func schemaNodes(schema map[string]any) []map[string]any {
	var nodes []map[string]any
	for level := []map[string]any{schema}; len(level) > 0; {
		nodes = append(nodes, level...)
		var next []map[string]any
		for _, n := range level {
			for _, k := range slices.Sorted(maps.Keys(n)) {
				v := n[k]
				switch {
				case slices.Contains(subschemaMapKeywords, k):
					if m, ok := v.(map[string]any); ok {
						for _, name := range slices.Sorted(maps.Keys(m)) {
							if sub, ok := m[name].(map[string]any); ok {
								next = append(next, sub)
							}
						}
					}
				case slices.Contains(subschemaListKeywords, k) && jsonvalue.List(v) != nil:
					next = append(next, jsonvalue.Maps(v)...)
				case slices.Contains(subschemaKeywords, k):
					if sub, ok := v.(map[string]any); ok {
						next = append(next, sub)
					}
				}
			}
		}
		level = next
	}
	return nodes
}

func isObjectSchema(n map[string]any) bool {
	return n["type"] == "object" || slices.Contains(jsonvalue.List(n["type"]), "object")
}

func openObject(n map[string]any) bool {
	ap, hasAP := n["additionalProperties"]
	if ap == true || jsonvalue.Map(ap) != nil {
		return true
	}
	if _, ok := n["patternProperties"]; ok {
		return true
	}
	_, hasProps := n["properties"]
	return isObjectSchema(n) && !hasProps && (!hasAP || ap != false)
}

var lookaroundPattern = regexp.MustCompile(`\(\?<?[=!]`)

func lookaround(n map[string]any) bool {
	p, ok := n["pattern"].(string)
	return ok && lookaroundPattern.MatchString(p)
}

func unsupportedFormat(n map[string]any) bool {
	format, ok := n["format"].(string)
	t, hasType := n["type"]
	mayBeString := !hasType || t == nil || t == "string" || slices.Contains(jsonvalue.List(t), "string")
	return ok && mayBeString && !slices.Contains(nativeOutputFormats, format)
}

func isUnion(n map[string]any) bool {
	return jsonvalue.List(n["anyOf"]) != nil || jsonvalue.List(n["oneOf"]) != nil || len(jsonvalue.List(n["type"])) > 1
}

func optionalProperties(n, props map[string]any) []string {
	var optional []string
	for name := range props {
		if !slices.Contains(jsonvalue.List(n["required"]), any(name)) {
			optional = append(optional, name)
		}
	}
	return optional
}

func schemaPropertyCount(schema map[string]any) int {
	count := 0
	for _, n := range schemaNodes(schema) {
		count += len(jsonvalue.Map(n["properties"]))
	}
	return count
}

// fragmentRef is a $ref to a definition as a JSON pointer fragment.
func fragmentRef(ref string) string {
	if strings.HasPrefix(ref, "/$defs/") || strings.HasPrefix(ref, "/definitions/") {
		return "#" + ref
	}
	return ref
}

// unresolvableRef is whether a $ref of the schema names no root definition, or the definitions refer to
// each other in a cycle.
func unresolvableRef(schema map[string]any) bool {
	refs := func(s map[string]any) []string {
		var out []string
		for _, n := range schemaNodes(s) {
			if r, ok := n["$ref"].(string); ok {
				out = append(out, fragmentRef(r))
			}
		}
		return out
	}
	defs := map[string]map[string]any{}
	for _, key := range []string{"$defs", "definitions"} {
		for name, body := range jsonvalue.Map(schema[key]) {
			if b, ok := body.(map[string]any); ok {
				defs["#/"+key+"/"+name] = b
			}
		}
	}
	for _, r := range refs(schema) {
		if _, ok := defs[r]; !ok {
			return true
		}
	}
	// a cycle among the definitions
	state := map[string]int{}
	var cyclic func(string) bool
	cyclic = func(p string) bool {
		switch state[p] {
		case 1:
			return true
		case 2:
			return false
		}
		state[p] = 1
		for _, r := range refs(defs[p]) {
			if _, ok := defs[r]; ok && cyclic(r) {
				return true
			}
		}
		state[p] = 2
		return false
	}
	for p := range defs {
		if cyclic(p) {
			return true
		}
	}
	return false
}

// constraintLabels are the keywords Anthropic's grammar cannot enforce, in the order their notes go into the
// description, with the note of each.
var constraintLabels = []struct{ keyword, label string }{
	{"minItems", "minimum number of items: %s"},
	{"maxItems", "maximum number of items: %s"},
	{"uniqueItems", "all array items must be unique"},
	{"contains", "array must contain an item matching: %s"},
	{"minContains", "minimum number of matching items: %s"},
	{"maxContains", "maximum number of matching items: %s"},
	{"prefixItems", "leading items must match, in order: %s"},
	{"minimum", "minimum value: %s"},
	{"maximum", "maximum value: %s"},
	{"exclusiveMinimum", "exclusive minimum value: %s"},
	{"exclusiveMaximum", "exclusive maximum value: %s"},
	{"multipleOf", "must be a multiple of %s"},
	{"minLength", "minimum length: %s"},
	{"maxLength", "maximum length: %s"},
	{"minProperties", "minimum number of properties: %s"},
	{"maxProperties", "maximum number of properties: %s"},
	{"patternProperties", "properties whose names match each pattern must satisfy: %s"},
	{"propertyNames", "property names must satisfy: %s"},
	{"dependentRequired", "dependent required properties: %s"},
	{"dependentSchemas", "dependent schemas: %s"},
	{"unevaluatedProperties", "unevaluated properties must satisfy: %s"},
	{"if", "conditional (if): %s"},
	{"then", "conditional (then): %s"},
	{"else", "conditional (else): %s"},
	{"not", "must not match: %s"},
}

// enumTypes are the checks of an enum value against a declared type.
var enumTypes = map[string]func(any) bool{
	"null":    func(v any) bool { return v == nil },
	"boolean": func(v any) bool { _, ok := v.(bool); return ok },
	"integer": jsonvalue.IsInt,
	"number":  func(v any) bool { _, ok := jsonvalue.Float(v); return ok },
	"string":  func(v any) bool { _, ok := v.(string); return ok },
	"array":   func(v any) bool { _, ok := v.([]any); return ok },
	"object":  func(v any) bool { _, ok := v.(map[string]any); return ok },
}

// filterOutputSchema is the schema without the keywords Anthropic's grammar cannot enforce, each noted in
// the description instead, oneOf as anyOf, and objects closed (filter_anthropic_output_schema).
func filterOutputSchema(schema map[string]any) map[string]any {
	minItems, hasMin := schema["minItems"]
	keepMinItems := hasMin && jsonvalue.IsInt(minItems) && (pytext.Str(minItems) == "0" || pytext.Str(minItems) == "1")
	unsupported := func(k string) bool {
		return (k != "minItems" || !keepMinItems) && slices.ContainsFunc(constraintLabels, func(l struct{ keyword, label string }) bool {
			return l.keyword == k
		})
	}
	var notes []string
	for _, l := range constraintLabels {
		v, ok := schema[l.keyword]
		if !ok || !unsupported(l.keyword) || v == false {
			continue
		}
		value := pytext.Str(v)
		if _, isMap := v.(map[string]any); isMap || jsonvalue.List(v) != nil {
			value = pytext.Dumps(v)
		}
		notes = append(notes, strings.ReplaceAll(l.label, "%s", value))
	}
	result := map[string]any{}
	if len(notes) > 0 {
		note := "Note: " + strings.Join(notes, ", ") + "."
		if d := schema["description"]; jsonvalue.Truthy(d) {
			note = pytext.Str(d) + " " + note
		}
		result["description"] = note
	}
	dropType := false
	if enum, ok := schema["enum"].([]any); ok && schema["type"] != nil {
		if jsonvalue.List(schema["type"]) != nil {
			dropType = true
		} else if t, ok := schema["type"].(string); ok && enumTypes[t] != nil {
			dropType = slices.ContainsFunc(enum, func(v any) bool { return !enumTypes[t](v) })
		}
	}
	for _, k := range slices.Sorted(maps.Keys(schema)) {
		v := schema[k]
		switch {
		case unsupported(k), k == "type" && dropType, k == "description" && len(notes) > 0:
		case k == "properties" || k == "$defs" || k == "definitions":
			if m, ok := v.(map[string]any); ok {
				out := map[string]any{}
				for name, sub := range m {
					out[name] = filteredSubschema(sub)
				}
				v = out
			}
			result[k] = v
		case k == "items":
			result[k] = filteredSubschema(v)
		case (k == "anyOf" || k == "oneOf") && jsonvalue.List(v) != nil:
			result["anyOf"] = append(jsonvalue.List(result["anyOf"]), filteredBranches(v)...)
		case k == "allOf" && jsonvalue.List(v) != nil:
			result[k] = filteredBranches(v)
		case k == "$ref":
			if ref, ok := v.(string); ok {
				v = fragmentRef(ref)
			}
			result[k] = v
		default:
			result[k] = v
		}
	}
	if isObjectSchema(result) {
		result["additionalProperties"] = false
	}
	return result
}

func filteredSubschema(v any) any {
	if m, ok := v.(map[string]any); ok {
		return filterOutputSchema(m)
	}
	return v
}

func filteredBranches(v any) []any {
	list := jsonvalue.List(v)
	out := make([]any, len(list))
	for i, b := range list {
		out[i] = filteredSubschema(b)
	}
	return out
}
