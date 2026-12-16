package responsesbridge

import "testing"

const rbTestJSONSchemaRequest = `{"input": "Hi", "text": {"format": {"type": "json_schema", "name": "w",
	"schema": {"type": "object", "properties": {"a": {"type": "string"}}, "required": ["a"]}}}}`

// A model without native structured output answers a json_schema text format through the forced
// json_tool_call tool (LiteLLM's _create_json_tool_call_for_response_format); a model with it gets
// output_format with additionalProperties closed.
func TestRbStructuredOutputRequest(t *testing.T) {
	body := rbTestRequest(t, rbTestJSONSchemaRequest, "claude-3-7-sonnet-20250219")
	rbTestEqualJSON(t, map[string]any{"tools": body["tools"], "tool_choice": body["tool_choice"]}, `{
		"tools": [{"name": "json_tool_call", "input_schema": {"type": "object", "properties": {"a": {"type": "string"}}, "required": ["a"]}}],
		"tool_choice": {"type": "tool", "name": "json_tool_call"}}`)

	body = rbTestRequest(t, rbTestJSONSchemaRequest, "claude-sonnet-4-5")
	rbTestEqualJSON(t, body["output_format"], `{"type": "json_schema",
		"schema": {"type": "object", "properties": {"a": {"type": "string"}}, "required": ["a"], "additionalProperties": false}}`)
	if _, has := body["tools"]; has {
		t.Errorf("tools = %v", body["tools"])
	}
}

// The json_tool_call answer comes back as the message text, not as a function call, and the turn
// ends as "stop" (completed), with non-ASCII text kept as is.
func TestRbStructuredOutputResponse(t *testing.T) {
	rbTestFixIDs(t)
	out := rbTestResponse(t, `{"id": "msg_1", "model": "claude-3-7-sonnet-20250219", "stop_reason": "tool_use",
		"usage": {"input_tokens": 1, "output_tokens": 1},
		"content": [{"type": "tool_use", "id": "toolu_1", "name": "json_tool_call", "input": {"a": "ü"}}]}`, rbTestJSONSchemaRequest)
	if out["status"] != "completed" {
		t.Errorf("status = %v", out["status"])
	}
	rbTestEqualJSON(t, out["output"], `[{"type": "message", "id": "msg_uuid-1", "status": "completed", "role": "assistant",
		"content": [{"type": "output_text", "text": "{\"a\": \"ü\"}", "annotations": []}]}]`)
}
