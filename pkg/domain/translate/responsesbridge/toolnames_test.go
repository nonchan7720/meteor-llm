package responsesbridge

import (
	"strings"
	"testing"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// Ported from LiteLLM test_anthropic_chat_transformation.py
// (test_basic_sanitize_anthropic_tool_name_replaces_invalid_chars).
func TestRbBasicSanitizeToolName(t *testing.T) {
	tests := map[string]string{
		"github_openapi_mcp-actions/download-job-logs-for-workflow-run": "github_openapi_mcp-actions_download-job-logs-for-workflow-run",
		"foo.bar:baz qux": "foo_bar_baz_qux",
		"plain_tool-1":    "plain_tool-1",
		"":                "",
	}
	for in, want := range tests {
		if got := basicSanitizeToolName(in); got != want {
			t.Errorf("basicSanitizeToolName(%q) = %q, want %q", in, got, want)
		}
	}
	if got := basicSanitizeToolName(strings.Repeat("a/", 200)); len(got) > 128 {
		t.Errorf("len = %d, want <= 128", len(got))
	}
}

// Ported from LiteLLM test_build_anthropic_tool_name_maps_*.
func TestRbToolNameMaps(t *testing.T) {
	tests := []struct {
		name        string
		names       []string
		wantForward string
		wantReverse string
	}{
		{"no collisions", []string{"fine_name", "actions/download-job-logs-for-workflow-run", "pulls/list-files"},
			`{"actions/download-job-logs-for-workflow-run": "actions_download-job-logs-for-workflow-run", "pulls/list-files": "pulls_list-files"}`,
			`{"actions_download-job-logs-for-workflow-run": "actions/download-job-logs-for-workflow-run", "pulls_list-files": "pulls/list-files"}`},
		{"collision with an existing valid name", []string{"foo_bar", "foo/bar"},
			`{"foo/bar": "foo_bar_2"}`, `{"foo_bar_2": "foo/bar"}`},
		{"two rewrites to the same target", []string{"foo/bar", "foo.bar"},
			`{"foo/bar": "foo_bar", "foo.bar": "foo_bar_2"}`, `{"foo_bar": "foo/bar", "foo_bar_2": "foo.bar"}`},
		{"three-way collision", []string{"foo_bar", "foo/bar", "foo.bar"},
			`{"foo/bar": "foo_bar_2", "foo.bar": "foo_bar_3"}`, `{"foo_bar_2": "foo/bar", "foo_bar_3": "foo.bar"}`},
		{"reverse order collision", []string{"foo/bar", "foo_bar"},
			`{"foo/bar": "foo_bar_2"}`, `{"foo_bar_2": "foo/bar"}`},
		{"duplicate originals", []string{"foo/bar", "foo/bar"},
			`{"foo/bar": "foo_bar"}`, `{"foo_bar": "foo/bar"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			forward, reverse := toolNameMaps(tt.names)
			testEqualJSON(t, forward, tt.wantForward)
			testEqualJSON(t, reverse, tt.wantReverse)
		})
	}
}

// Ported from LiteLLM test_rewrite_tool_names_in_messages_uses_forward_map and
// test_rewrite_tool_names_in_messages_leaves_unmapped_names_alone: the caller's messages are not
// mutated, and names outside the forward map are left alone.
func TestRbRewriteToolNames(t *testing.T) {
	call := func(name string) map[string]any {
		return map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{
			"id": "call_1", "type": "function", "function": map[string]any{"name": name, "arguments": "{}"},
		}}}
	}
	name := func(msg map[string]any) any {
		calls, _ := jsonvalue.Array(msg["tool_calls"])
		first, _ := jsonvalue.Object(calls[0])
		function, _ := jsonvalue.Object(first["function"])
		return function["name"]
	}
	messages := []map[string]any{
		{"role": "user", "content": "go"},
		call("actions/download-job-logs-for-workflow-run"),
		{"role": "tool", "tool_call_id": "call_1", "content": "ok"},
	}
	out := rewriteToolNames(messages, map[string]string{
		"actions/download-job-logs-for-workflow-run": "actions_download-job-logs-for-workflow-run",
	})
	if got := name(messages[1]); got != "actions/download-job-logs-for-workflow-run" {
		t.Errorf("input mutated: %v", got)
	}
	if got := name(out[1]); got != "actions_download-job-logs-for-workflow-run" {
		t.Errorf("rewritten name = %v", got)
	}

	unmapped := []map[string]any{call("foo_bar")}
	out = rewriteToolNames(unmapped, map[string]string{"foo/bar": "foo_bar_2"})
	if got := name(out[0]); got != "foo_bar" {
		t.Errorf("unmapped name rewritten to %v", got)
	}
}

// Ported from LiteLLM test_transform_parsed_response_reverse_maps_tool_names and
// test_transform_parsed_response_does_not_rewrite_unmapped_names, through the bridge: the tool
// name goes out sanitized and comes back as the client declared it.
func TestRbToolNamesRoundTrip(t *testing.T) {
	testFixIDs(t)
	req := `{"input": "fetch the logs", "tools": [
		{"type": "function", "name": "actions/download-job-logs-for-workflow-run", "parameters": {"type": "object", "properties": {"job_id": {"type": "integer"}}}},
		{"type": "function", "name": "foo_bar", "parameters": {"type": "object", "properties": {}}}]}`
	body := testRequest(t, req, "claude-sonnet-4-5")
	tools, _ := jsonvalue.Array(body["tools"])
	var names []string
	for _, tool := range tools {
		m, _ := jsonvalue.Object(tool)
		names = append(names, jsonvalue.TextOr(m["name"], ""))
	}
	testEqualJSON(t, names, `["actions_download-job-logs-for-workflow-run", "foo_bar"]`)

	resp := testDecode(t, `{"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-sonnet-4-5",
		"stop_reason": "tool_use", "usage": {"input_tokens": 10, "output_tokens": 5}, "content": [
		{"type": "tool_use", "id": "toolu_1", "name": "actions_download-job-logs-for-workflow-run", "input": {"job_id": 123}},
		{"type": "tool_use", "id": "toolu_2", "name": "foo_bar", "input": {}}]}`)
	out, err := ToResponsesResponse(resp, testDecode(t, req), "claude-sonnet-4-5", answeredRequest)
	if err != nil {
		t.Fatal(err)
	}
	testEqualJSON(t, out["output"], `[
		{"type": "function_call", "name": "actions/download-job-logs-for-workflow-run", "arguments": "{\"job_id\": 123}",
		 "call_id": "toolu_1", "id": "fc_toolu_1", "status": "completed"},
		{"type": "function_call", "name": "foo_bar", "arguments": "{}", "call_id": "toolu_2", "id": "fc_toolu_2", "status": "completed"}]`)
}
