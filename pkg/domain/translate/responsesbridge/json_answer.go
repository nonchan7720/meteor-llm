package responsesbridge

import (
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// JSON mode answers (LiteLLM's _convert_tool_response_to_message and the response-format helpers of
// litellm/llms/base_llm/base_utils.py): when a response_format becomes the json_tool_call tool, the
// tool's input is the answer, possibly split across several calls or wrapped in an envelope.

// rbAnswerSchema is ResponseFormatSchema: what the json tool's input schema declares.
type rbAnswerSchema struct {
	declared         map[string]bool
	required         map[string]bool
	allowsUndeclared bool
}

func rbStringSet(v any) map[string]bool {
	set := map[string]bool{}
	list, ok := pyvalue.Array(v)
	if !ok {
		return set
	}
	for _, item := range list {
		s, isStr := item.(string)
		if !isStr {
			return map[string]bool{}
		}
		set[s] = true
	}
	return set
}

// rbNewAnswerSchema is response_format_schema; nil when the schema is no object or its properties
// are no object.
func rbNewAnswerSchema(v any) *rbAnswerSchema {
	document, ok := pyvalue.Object(v)
	if !ok {
		return nil
	}
	properties := map[string]any{}
	if p, present := document["properties"]; present {
		if properties, ok = pyvalue.Object(p); !ok {
			return nil
		}
	}
	s := &rbAnswerSchema{declared: map[string]bool{}, required: rbStringSet(document["required"])}
	for k := range properties {
		s.declared[k] = true
	}
	for k := range s.required {
		s.declared[k] = true
	}
	additional := document["additionalProperties"]
	_, additionalIsObject := pyvalue.Object(additional)
	pattern, _ := pyvalue.Object(document["patternProperties"])
	s.allowsUndeclared = additional == true || additionalIsObject || len(pattern) > 0
	return s
}

func (s *rbAnswerSchema) acceptsLoneUndeclaredKey() bool {
	return s.allowsUndeclared && len(s.required) == 0
}

// rbAnswerObject is decoded_answer_object: the JSON object a string holds, else nil.
func rbAnswerObject(text string) map[string]any {
	v, err := rbDecodeJSON(text)
	if err != nil {
		return nil
	}
	m, _ := pyvalue.Object(v)
	return m
}

// rbAnswerJSON is response_format_answer_json (json.dumps without ASCII escaping).
func rbAnswerJSON(v any) string {
	var b strings.Builder
	pyvalue.WritePyJSON(&b, v, ", ", ": ", false)
	return b.String()
}

// rbJSONModeContent is _convert_tool_response_to_message for the json_tool_call calls; ok is false
// when the first call carries no arguments.
func rbJSONModeContent(calls []map[string]any, schema *rbAnswerSchema) (string, bool) {
	arguments := make([]string, len(calls))
	for i, call := range calls {
		function, _ := pyvalue.Object(call["function"])
		arguments[i], _ = pyvalue.Text(function["arguments"])
	}
	first, _ := pyvalue.Object(calls[0]["function"])
	if first["arguments"] == nil {
		return "", false
	}
	if schema != nil {
		if split := rbSplitAnswer(arguments, schema); split != nil {
			return rbAnswerJSON(split), true
		}
	}
	payload := rbAnswerObject(arguments[0])
	if payload == nil {
		return arguments[0], true
	}
	if schema != nil {
		return rbAnswerJSON(rbUnwrapEnvelope(payload, schema, rbResponseFormatToolName)), true
	}
	if values := payload["values"]; values != nil {
		return pyvalue.PyDumps(values), true
	}
	return pyvalue.PyDumps(payload), true
}

type rbEnvelopeLayer struct {
	inner        map[string]any
	namesTheTool bool
}

func rbLabelKeys(payload map[string]any, schema *rbAnswerSchema) map[string]bool {
	keys := map[string]bool{}
	if len(schema.required) == 0 {
		return keys
	}
	for k, v := range payload {
		if _, isStr := v.(string); isStr && !schema.declared[k] {
			keys[k] = true
		}
	}
	return keys
}

// rbEnvelopeLayerOf is _envelope_layer: the object a single wrapper key holds, beside keys that only
// name the tool or label the answer.
func rbEnvelopeLayerOf(payload map[string]any, schema *rbAnswerSchema, toolName string) *rbEnvelopeLayer {
	labels := map[string]bool{}
	for _, k := range []string{"name", "tool_name"} {
		if v, ok := payload[k]; ok && v == toolName {
			labels[k] = true
		}
	}
	namesTheTool := len(labels) > 0
	if !namesTheTool {
		labels = rbLabelKeys(payload, schema)
	}
	var wrappers []string
	for k := range payload {
		if !labels[k] {
			wrappers = append(wrappers, k)
		}
	}
	if len(wrappers) != 1 || schema.declared[wrappers[0]] {
		return nil
	}
	wrapped := payload[wrappers[0]]
	inner, _ := pyvalue.Object(wrapped)
	if s, isStr := wrapped.(string); isStr && namesTheTool {
		inner = rbAnswerObject(s)
	}
	if inner == nil {
		return nil
	}
	return &rbEnvelopeLayer{inner, namesTheTool}
}

func (s *rbAnswerSchema) sharesAKey(candidate map[string]any) bool {
	if s.acceptsLoneUndeclaredKey() {
		return false
	}
	for k := range candidate {
		if s.declared[k] {
			return true
		}
	}
	return false
}

// rbUnwrapEnvelope is unwrap_response_format_envelope.
func rbUnwrapEnvelope(payload map[string]any, schema *rbAnswerSchema, toolName string) any {
	if contents, ok := rbEnvelopeContents(payload, schema, toolName); ok {
		return contents
	}
	return payload
}

// rbEnvelopeContents is response_format_envelope_contents: the answer inside an envelope; ok is
// false when the payload is no envelope (None).
func rbEnvelopeContents(payload map[string]any, schema *rbAnswerSchema, toolName string) (any, bool) {
	var layers []*rbEnvelopeLayer
	for layer := rbEnvelopeLayerOf(payload, schema, toolName); layer != nil; layer = rbEnvelopeLayerOf(layer.inner, schema, toolName) {
		layers = append(layers, layer)
		if len(schema.declared) == 0 {
			break
		}
	}
	for _, layer := range layers {
		if schema.sharesAKey(layer.inner) {
			return layer.inner, true
		}
	}
	for _, layer := range layers {
		if layer.namesTheTool {
			return layer.inner, true
		}
	}
	if !schema.declared["values"] {
		if values := payload["values"]; values != nil {
			return values, true
		}
	}
	return nil, false
}

// rbSplitAnswer is split_response_format_answer: an answer the model spread over several calls.
func rbSplitAnswer(encoded []string, schema *rbAnswerSchema) map[string]any {
	if len(encoded) < 2 {
		return nil
	}
	blocks := make([]map[string]any, len(encoded))
	for i, e := range encoded {
		if blocks[i] = rbAnswerObject(e); blocks[i] == nil {
			return nil
		}
	}
	if named := rbSplitAnswerFields(blocks, schema); named != nil {
		return named
	}
	return rbMergedPartialAnswers(blocks, schema)
}

func rbSameKeys(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	for k := range a {
		if _, ok := b[k]; !ok {
			return false
		}
	}
	return true
}

// rbSplitAnswerFields is _split_answer_fields: every call names one schema field and carries its value.
func rbSplitAnswerFields(blocks []map[string]any, schema *rbAnswerSchema) map[string]any {
	for k := range blocks[0] {
		if schema.declared[k] {
			return nil
		}
	}
	for _, b := range blocks {
		if !rbSameKeys(b, blocks[0]) {
			return nil
		}
	}
	nameKey := ""
	var fieldNames []string
	matches := 0
	for k := range blocks[0] {
		var names []string
		distinct := map[string]bool{}
		for _, b := range blocks {
			if s, isStr := b[k].(string); isStr && schema.declared[s] {
				names = append(names, s)
				distinct[s] = true
			}
		}
		if len(distinct) == len(blocks) {
			nameKey, fieldNames = k, names
			matches++
		}
	}
	if matches != 1 {
		return nil
	}
	var rest []string
	for k := range blocks[0] {
		if k != nameKey {
			rest = append(rest, k)
		}
	}
	valueKey := ""
	if len(rest) == 1 {
		valueKey = rest[0]
	} else {
		var varying []string
		for _, k := range rest {
			first, isStr := blocks[0][k].(string)
			repeated := isStr
			for _, b := range blocks {
				if s, ok := b[k].(string); !ok || s != first {
					repeated = false
				}
			}
			if !repeated {
				varying = append(varying, k)
			}
		}
		if len(varying) != 1 {
			return nil
		}
		valueKey = varying[0]
	}
	out := map[string]any{}
	for i, name := range fieldNames {
		out[name] = blocks[i][valueKey]
	}
	return out
}

// rbMergedPartialAnswers is _merged_partial_answers: disjoint pieces of one schema object.
func rbMergedPartialAnswers(blocks []map[string]any, schema *rbAnswerSchema) map[string]any {
	merged := map[string]any{}
	total := 0
	for _, b := range blocks {
		total += len(b)
		for k, v := range b {
			if !schema.declared[k] {
				return nil
			}
			merged[k] = v
		}
	}
	if len(merged) != total {
		return nil
	}
	return merged
}
