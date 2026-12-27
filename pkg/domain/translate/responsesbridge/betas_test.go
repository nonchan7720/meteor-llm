package responsesbridge

import (
	"slices"
	"testing"
)

// The Anthropic request of a structured output, a web fetch or a memory tool needs its beta.
func TestAnthropicBetas(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		want       []string
	}{
		{"plain", `{"messages": []}`, nil},
		{"output_format", `{"output_format": {"type": "json_schema", "schema": {}}}`, []string{"structured-outputs-2025-11-13"}},
		{"output_config.format", `{"output_config": {"format": {"type": "json_schema"}}}`, []string{"structured-outputs-2025-11-13"}},
		{"output_config without a format", `{"output_config": {"effort": "low"}}`, nil},
		{"web fetch", `{"tools": [{"type": "web_fetch_20250910", "name": "web_fetch"}]}`, []string{"web-fetch-2025-09-10"}},
		{"memory", `{"tools": [{"type": "memory_20250818", "name": "memory"}]}`, []string{"context-management-2025-06-27"}},
		{"context management", `{"context_management": {"edits": [{"type": "compact_20260112"}, {"type": "clear_tool_uses_20250919"}]}}`,
			[]string{"compact-2026-01-12", "context-management-2025-06-27"}},
		{"context management as a list", `{"context_management": [{"type": "y"}]}`, []string{"context-management-2025-06-27"}},
		{"thinking updates", `{"thinking": {"type": "adaptive", "display": "updates"}}`, []string{"thinking-display-updates-2026-08-18"}},
		{"advisor", `{"tools": [{"type": "advisor_20260301", "name": "advisor"}]}`, []string{"advisor-tool-2026-03-01"}},
		{"several, once each", `{"output_format": {}, "tools": [{"type": "web_fetch_20250910"}, {"type": "web_fetch_20250910"}]}`,
			[]string{"web-fetch-2025-09-10", "structured-outputs-2025-11-13"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := AnthropicBetas(testDecode(t, tt.body)); !slices.Equal(got, tt.want) {
				t.Errorf("AnthropicBetas = %q, want %q", got, tt.want)
			}
		})
	}
}

// A Responses request with a JSON schema on a model with native structured output asks for the beta.
func TestStructuredOutputNeedsItsBeta(t *testing.T) {
	body := testRequest(t, `{"input": "Hi", "text": {"format": {"type": "json_schema", "name": "x",
		"schema": {"type": "object", "properties": {"a": {"type": "string"}}, "required": ["a"], "additionalProperties": false}}}}`,
		"claude-sonnet-4-5-20250929")
	if _, ok := body["output_format"]; !ok {
		t.Fatalf("no output_format: %v", body)
	}
	if got := AnthropicBetas(body); !slices.Contains(got, "structured-outputs-2025-11-13") {
		t.Errorf("AnthropicBetas = %q", got)
	}
}
