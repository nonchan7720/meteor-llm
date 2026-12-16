package messagesbridge_test

import (
	"testing"
)

const (
	mbContactSchema = `{"type": "object", "properties": {"name": {"type": "string"}, "email": {"type": "string"}},
	  "required": ["name", "email"], "additionalProperties": false}`
	mbOptionalNickname = `{"type": "object", "properties": {"name": {"type": "string"}, "nickname": {"type": "string", "default": "none"},
	  "address": {"type": "object", "properties": {"city": {"type": "string"}}}}, "required": ["name"]}`
	mbAnswer       = `{"type": "object", "properties": {"text": {"type": "string"}}}`
	mbClosedAnswer = `{"type": "object", "properties": {"text": {"type": "string"}}, "required": ["text"], "additionalProperties": false}`
)

// mbTextFormat is the text.format the top-level fields translate to, or nil when text is left out.
func mbTextFormat(t *testing.T, fields string) any {
	t.Helper()
	text, ok := mbTranslate(t, mbRequest(t, fields))["text"].(map[string]any)
	if !ok {
		return nil
	}
	return mbSortRequired(text["format"])
}

// mbSameFormat compares a text.format with the expectation, the order of "required" aside.
func mbSameFormat(t *testing.T, got any, want string) {
	t.Helper()
	if want == "null" {
		if got != nil {
			t.Errorf("got %s, want no text format", mbCanon(t, got))
		}
		return
	}
	mbSameJSON(t, got, mbCanon(t, mbSortRequired(mbDecode(t, want))))
}

func mbStrictFormat(schema string) string {
	return `{"type": "json_schema", "name": "structured_output", "schema": ` + schema + `, "strict": true}`
}

func mbLooseFormat(schema string) string {
	return `{"type": "json_schema", "name": "structured_output", "schema": ` + schema + `, "strict": false}`
}

// Ported from TestOutputConfigStructuredOutput.
func TestMessagesBridgeStructuredOutput(t *testing.T) {
	cases := []struct{ name, fields, want string }{
		{"output_config_format_json_schema_converted",
			`{"output_config": {"format": {"type": "json_schema", "schema": ` + mbContactSchema + `}}}`, mbStrictFormat(mbContactSchema)},
		{"output_config_format_explicit_strict_true_is_preserved",
			`{"output_config": {"format": {"type": "json_schema", "schema": ` + mbContactSchema + `, "strict": true}}}`, mbStrictFormat(mbContactSchema)},
		{"output_config_format_explicit_strict_false_is_preserved",
			`{"output_config": {"format": {"type": "json_schema", "schema": ` + mbContactSchema + `, "strict": false}}}`, mbLooseFormat(mbContactSchema)},
		{"output_config_without_format_does_not_set_text", `{"output_config": {"effort": "high"}}`, `null`},
		{"output_format_still_works", `{"output_format": {"type": "json_schema", "schema": ` + mbContactSchema + `}}`, mbStrictFormat(mbContactSchema)},
		{"output_format_explicit_strict_false_is_preserved",
			`{"output_format": {"type": "json_schema", "schema": ` + mbContactSchema + `, "strict": false}}`, mbLooseFormat(mbContactSchema)},
		{"output_format_explicit_strict_true_is_preserved",
			`{"output_format": {"type": "json_schema", "schema": ` + mbContactSchema + `, "strict": true}}`, mbStrictFormat(mbContactSchema)},
		{"default_strict/output_format/strict_null",
			`{"output_format": {"type": "json_schema", "schema": ` + mbContactSchema + `, "strict": null}}`, mbStrictFormat(mbContactSchema)},
		{"default_strict/output_config/strict_null",
			`{"output_config": {"format": {"type": "json_schema", "schema": ` + mbContactSchema + `, "strict": null}}}`, mbStrictFormat(mbContactSchema)},
		{"output_format_takes_precedence_over_output_config",
			`{"output_format": {"type": "json_schema", "schema": ` + mbContactSchema + `, "strict": false},
			  "output_config": {"format": {"type": "json_schema", "schema": {"type": "object", "properties": {"id": {"type": "integer"}}}, "strict": true}}}`,
			mbLooseFormat(mbContactSchema)},
		{"schema-with-a-map-goes-up-as-is",
			`{"output_format": {"type": "json_schema", "schema": {"type": "object", "properties": {"name": {"type": "string"}, "tags": {"type": "object", "additionalProperties": {"type": "string"}}}}}}`,
			mbLooseFormat(`{"type": "object", "properties": {"name": {"type": "string"}, "tags": {"type": "object", "additionalProperties": {"type": "string"}}}}`)},
		{"schema-with-a-free-form-object-goes-up-as-is",
			`{"output_format": {"type": "json_schema", "schema": {"type": "object", "properties": {"name": {"type": "string"}, "metadata": {"type": "object"}}}}}`,
			mbLooseFormat(`{"type": "object", "properties": {"name": {"type": "string"}, "metadata": {"type": "object"}}}`)},
		{"open-object-under-items-goes-up-as-is",
			`{"output_format": {"type": "json_schema", "schema": {"type": "object", "properties": {"rows": {"type": "array", "items": {"type": "object"}}}}}}`,
			mbLooseFormat(`{"type": "object", "properties": {"rows": {"type": "array", "items": {"type": "object"}}}}`)},
		{"open-object-under-defs-goes-up-as-is",
			`{"output_format": {"type": "json_schema", "schema": {"type": "object", "properties": {"row": {"$ref": "#/$defs/Row"}}, "$defs": {"Row": {"type": "object"}}}}}`,
			mbLooseFormat(`{"type": "object", "properties": {"row": {"$ref": "#/$defs/Row"}}, "$defs": {"Row": {"type": "object"}}}`)},
		{"open-object-under-any-of-goes-up-as-is",
			`{"output_format": {"type": "json_schema", "schema": {"type": "object", "properties": {"value": {"anyOf": [{"type": "string"}, {"type": ["object", "null"]}]}}}}}`,
			mbLooseFormat(`{"type": "object", "properties": {"value": {"anyOf": [{"type": "string"}, {"type": ["object", "null"]}]}}}`)},
		{"unset-strict-closes-every-object", `{"output_config": {"format": {"type": "json_schema", "schema": ` + mbOptionalNickname + `}}}`,
			mbStrictFormat(`{"type": "object", "properties": {"name": {"type": "string"}, "nickname": {"type": "string", "default": "none"},
			  "address": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"], "additionalProperties": false}},
			  "required": ["name", "nickname", "address"], "additionalProperties": false}`)},
		{"explicit-strict-false-keeps-the-schema",
			`{"output_format": {"type": "json_schema", "schema": ` + mbOptionalNickname + `, "strict": false}}`, mbLooseFormat(mbOptionalNickname)},
		{"not-json-schema", `{"output_format": {"type": "text"}}`, `null`},
		{"empty-schema", `{"output_format": {"type": "json_schema", "schema": {}}}`, `null`},
		{"root-ref-keeps-defs", `{"output_format": {"type": "json_schema", "schema": {"$ref": "#/$defs/Answer", "$defs": {"Answer": ` + mbAnswer + `}}}}`,
			mbStrictFormat(`{"$ref": "#/$defs/Answer", "$defs": {"Answer": ` + mbClosedAnswer + `}}`)},
		{"strict_schema_keeps_properties_named_like_schema_keywords",
			`{"output_format": {"type": "json_schema", "schema": {"type": "object", "properties": {"default": {"type": "string"}, "$ref": {"type": "string"},
			  "properties": {"type": "object", "properties": {"x": {"type": "integer"}}}, "mode": {"enum": [{"type": "object"}, "fast"]}}}}}`,
			mbStrictFormat(`{"type": "object", "properties": {"default": {"type": "string"}, "$ref": {"type": "string"},
			  "properties": {"type": "object", "properties": {"x": {"type": "integer"}}, "required": ["x"], "additionalProperties": false},
			  "mode": {"enum": [{"type": "object"}, "fast"]}}, "required": ["default", "$ref", "properties", "mode"], "additionalProperties": false}`)},
		{"non_strict_schema_is_forwarded_unchanged",
			`{"output_format": {"type": "json_schema", "strict": false, "schema": {"type": "object",
			  "properties": {"entry": {"type": "object", "properties": {"value": {"type": "string"}}}}, "additionalProperties": true}}}`,
			mbLooseFormat(`{"type": "object", "properties": {"entry": {"type": "object", "properties": {"value": {"type": "string"}}}}, "additionalProperties": true}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mbSameFormat(t, mbTextFormat(t, tc.fields), tc.want)
		})
	}
}

// Ported from test_strict_schema_closes_every_object_like_messages_to_chat_adapter (regression for LiteLLM #51200).
func TestMessagesBridgeStrictSchemaClosesEveryObject(t *testing.T) {
	open := func(properties, required string) string {
		return `{"type": "object", "properties": ` + properties + `, "required": ` + required + `, "additionalProperties": true}`
	}
	closed := func(properties, required string) string {
		return `{"type": "object", "properties": ` + properties + `, "required": ` + required + `, "additionalProperties": false}`
	}
	openMaybe := `{"type": ["object", "null"], "properties": {"flag": {"type": "boolean"}}, "required": [], "additionalProperties": true}`
	closedMaybe := `{"type": ["object", "null"], "properties": {"flag": {"type": "boolean"}}, "required": ["flag"], "additionalProperties": false}`
	schema := `{"type": "object", "properties": {
	    "entry": ` + open(`{"value": {"type": "string"}, "note": {"type": "string"}}`, `["value"]`) + `,
	    "rows": {"type": "array", "items": ` + open(`{"id": {"type": "integer"}}`, `[]`) + `},
	    "choice": {"anyOf": [` + open(`{"a": {"type": "string"}}`, `[]`) + `, {"type": "null"}]},
	    "ref": {"$ref": "#/$defs/Item"},
	    "maybe": ` + openMaybe + `},
	  "required": ["entry"], "additionalProperties": true,
	  "$defs": {"Item": ` + open(`{"label": {"type": "string"}}`, `[]`) + `}}`
	expected := `{"type": "object", "properties": {
	    "entry": ` + closed(`{"value": {"type": "string"}, "note": {"type": "string"}}`, `["value", "note"]`) + `,
	    "rows": {"type": "array", "items": ` + closed(`{"id": {"type": "integer"}}`, `["id"]`) + `},
	    "choice": {"anyOf": [` + closed(`{"a": {"type": "string"}}`, `["a"]`) + `, {"type": "null"}]},
	    "ref": {"$ref": "#/$defs/Item"},
	    "maybe": ` + closedMaybe + `},
	  "required": ["entry", "rows", "choice", "ref", "maybe"], "additionalProperties": false,
	  "$defs": {"Item": ` + closed(`{"label": {"type": "string"}}`, `["label"]`) + `}}`
	for _, strict := range []string{``, `, "strict": true`} {
		for _, wrap := range []struct{ name, prefix, suffix string }{
			{"output_format", `{"output_format": `, `}`},
			{"output_config", `{"output_config": {"format": `, `}}`},
		} {
			t.Run(wrap.name+strict, func(t *testing.T) {
				body := mbRequest(t, wrap.prefix+`{"type": "json_schema", "schema": `+schema+strict+`}`+wrap.suffix)
				before := mbCanon(t, body)
				text, _ := mbTranslate(t, body)["text"].(map[string]any)
				mbSameFormat(t, mbSortRequired(text["format"]), mbStrictFormat(expected))
				if after := mbCanon(t, body); after != before {
					t.Errorf("the request changed:\n%s\n%s", before, after)
				}
			})
		}
	}
}

// Ported from test_schema_that_openai_strict_mode_rejects_goes_up_as_is.
func TestMessagesBridgeSchemaStrictModeRejectsGoesUpAsIs(t *testing.T) {
	for name, field := range map[string]string{
		"url-format":           `{"type": "string", "format": "uri", "minLength": 1, "maxLength": 2083}`,
		"all-of-ref":           `{"allOf": [{"$ref": "#/$defs/Answer"}], "description": "The answer"}`,
		"ref-with-description": `{"$ref": "#/$defs/Answer", "description": "The answer"}`,
		"const-without-type":   `{"const": "done"}`,
		"one-of":               `{"oneOf": [{"type": "string"}, {"type": "integer"}]}`,
		"unique-items":         `{"type": "array", "items": {"type": "string"}, "uniqueItems": true}`,
		"untyped-items":        `{"type": "array", "items": {}}`,
		"array-without-items":  `{"type": "array"}`,
	} {
		t.Run(name, func(t *testing.T) {
			schema := `{"type": "object", "properties": {"field": ` + field + `}, "$defs": {"Answer": ` + mbAnswer + `}}`
			mbSameFormat(t, mbTextFormat(t, `{"output_format": {"type": "json_schema", "schema": `+schema+`}}`), mbLooseFormat(schema))
		})
	}
}

// Ported from test_schema_within_openai_strict_mode_goes_up_strict.
func TestMessagesBridgeSchemaWithinStrictModeGoesUpStrict(t *testing.T) {
	fields := `{
	  "when": {"type": "string", "format": "date-time", "title": "When", "examples": ["2026-01-01T00:00:00Z"]},
	  "size": {"enum": ["s", "m"], "description": "Shirt size"},
	  "code": {"type": "string", "pattern": "^[a-z]+$", "minLength": 1, "maxLength": 9},
	  "count": {"type": "integer", "minimum": 0, "maximum": 9, "multipleOf": 1, "default": 1},
	  "tags": {"type": "array", "items": {"type": "string"}, "minItems": 1, "maxItems": 3},
	  "answer": {"anyOf": [{"$ref": "#/$defs/Answer"}, {"type": "null"}]}}`
	got := mbTextFormat(t, `{"output_format": {"type": "json_schema", "schema": {"type": "object", "properties": `+fields+`, "$defs": {"Answer": `+mbAnswer+`}}}}`)
	mbSameFormat(t, got, mbStrictFormat(`{"type": "object", "properties": `+fields+`, "$defs": {"Answer": `+mbClosedAnswer+`},
	  "required": ["when", "size", "code", "count", "tags", "answer"], "additionalProperties": false}`))
}

// Ported from test_translate_request_does_not_mutate_input_schema.
func TestMessagesBridgeStructuredOutputDoesNotMutateSchema(t *testing.T) {
	for _, strict := range []string{``, `, "strict": false`} {
		t.Run("strict"+strict, func(t *testing.T) {
			body := mbRequest(t, `{"output_format": {"type": "json_schema", "schema": {"type": "object",
			  "properties": {"x": {"type": "number", "default": 1}}, "required": []}`+strict+`}}`)
			before := mbCanon(t, body)
			out := mbTranslate(t, body)
			schema := out["text"].(map[string]any)["format"].(map[string]any)["schema"].(map[string]any)
			schema["mutated"] = true
			if after := mbCanon(t, body); after != before {
				t.Errorf("the request changed:\n%s\n%s", before, after)
			}
		})
	}
}
