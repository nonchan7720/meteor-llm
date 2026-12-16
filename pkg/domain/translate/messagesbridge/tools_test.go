package messagesbridge_test

import (
	"testing"
)

const (
	// mbLookupTool is LiteLLM's LOOKUP_TOOL.
	mbLookupTool = `{"name": "lookup", "input_schema": {"type": "object", "properties": {}}}`
	// mbLookupFunction is what mbLookupTool translates to.
	mbLookupFunction = `{"type": "function", "name": "lookup", "strict": false, "parameters": {"type": "object", "properties": {}}}`
	// mbDocsServer is LiteLLM's DOCS_SERVER without its closing brace, so cases can add fields.
	mbDocsServer = `{"type": "url", "name": "docs", "url": "https://mcp.example.com/sse"`
	// mbDocsMcpTool is LiteLLM's DOCS_MCP_TOOL without its closing brace.
	mbDocsMcpTool = `{"type": "mcp", "server_label": "docs", "server_url": "https://mcp.example.com/sse", "require_approval": "never"`
	mbSFLocation  = `{"type": "approximate", "city": "San Francisco", "country": "US"}`
)

// mbTools is the tools the Anthropic tools (a JSON list) translate to, or nil when none are sent.
func mbTools(t *testing.T, tools string) any {
	t.Helper()
	return mbTranslate(t, mbRequest(t, `{"tools": `+tools+`}`))["tools"]
}

// Ported from TestTranslateToolsToResponsesAPI.
func TestMessagesBridgeTools(t *testing.T) {
	cases := []struct{ name, tools, want string }{
		{"regular_tool_with_description_and_schema",
			`[{"name": "get_weather", "description": "Get current weather for a city.",
			   "input_schema": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}}]`,
			`[{"type": "function", "name": "get_weather", "strict": false, "description": "Get current weather for a city.",
			   "parameters": {"type": "object", "properties": {"city": {"type": "string"}}, "required": ["city"]}}]`},
		{"tool_with_optional_properties_stays_non_strict",
			`[{"name": "search", "input_schema": {"type": "object", "properties": {"query": {"type": "string"}, "cursor": {"type": "string"}},
			   "required": ["query"], "additionalProperties": false}}]`,
			`[{"type": "function", "name": "search", "strict": false, "parameters": {"type": "object",
			   "properties": {"query": {"type": "string"}, "cursor": {"type": "string"}}, "required": ["query"], "additionalProperties": false}}]`},
		{"tool_forwards_explicit_strict_true",
			`[{"name": "search", "strict": true, "input_schema": {"type": "object", "properties": {"query": {"type": "string"}},
			   "required": ["query"], "additionalProperties": false}}]`,
			`[{"type": "function", "name": "search", "strict": true, "parameters": {"type": "object",
			   "properties": {"query": {"type": "string"}}, "required": ["query"], "additionalProperties": false}}]`},
		{"tool_without_description", `[{"name": "ping", "input_schema": {"type": "object", "properties": {}}}]`,
			`[{"type": "function", "name": "ping", "strict": false, "parameters": {"type": "object", "properties": {}}}]`},
		{"tool_without_input_schema", `[{"name": "no_schema_tool", "description": "Does something."}]`,
			`[{"type": "function", "name": "no_schema_tool", "strict": false, "description": "Does something."}]`},
		{"web_search_tool_by_name", `[{"name": "web_search", "type": "custom"}]`, `[{"type": "web_search_preview"}]`},
		{"web_search_tool_by_type_prefix", `[{"name": "search", "type": "web_search_20250305"}]`, `[{"type": "web_search_preview"}]`},
		{"multiple_tools_order_preserved",
			`[{"name": "tool_a", "description": "A"}, {"name": "web_search", "type": "custom"}, {"name": "tool_b", "description": "B"}]`,
			`[{"type": "function", "name": "tool_a", "strict": false, "description": "A"}, {"type": "web_search_preview"},
			  {"type": "function", "name": "tool_b", "strict": false, "description": "B"}]`},
		{"a_function_tool_keeps_its_prompt_cache_breakpoint",
			`[{"name": "lookup", "input_schema": {"type": "object", "properties": {}}, "prompt_cache_breakpoint": {"mode": "explicit", "ttl": "12h"}}]`,
			`[{"type": "function", "name": "lookup", "strict": false, "parameters": {"type": "object", "properties": {}},
			   "prompt_cache_breakpoint": {"mode": "explicit", "ttl": "12h"}}]`},
		{"drop_mode_sends_deferred_tools_as_plain_functions",
			`[{"name": "lookup", "input_schema": {"type": "object", "properties": {}}, "defer_loading": true}]`, `[` + mbLookupFunction + `]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mbSameJSON(t, mbTools(t, tc.tools), tc.want)
		})
	}
	t.Run("empty_tools_list", func(t *testing.T) {
		mbField(t, mbTranslate(t, mbRequest(t, `{"tools": []}`)), "tools", mbAbsent)
	})
}

// Ported from test_cache_control_cleanup_leaves_caller_schema_untouched: the output never shares the caller's schema.
func TestMessagesBridgeToolSchemaIsCopied(t *testing.T) {
	body := mbRequest(t, `{"tools": [{"name": "tag", "input_schema": {"type": "object", "properties": {"cache_control": {"type": "string"}}}}]}`)
	out := mbTranslate(t, body)
	params := out["tools"].([]any)[0].(map[string]any)["parameters"].(map[string]any)
	delete(params["properties"].(map[string]any), "cache_control")
	mbSameJSON(t, body["tools"], `[{"name": "tag", "input_schema": {"type": "object", "properties": {"cache_control": {"type": "string"}}}}]`)
}

// Ported from TestTranslateToolChoiceToResponsesAPI.
func TestMessagesBridgeToolChoice(t *testing.T) {
	cases := []struct{ choice, want string }{
		{`{"type": "auto"}`, `"auto"`},
		{`{"type": "any"}`, `"required"`},
		{`{"type": "none"}`, `"none"`},
		{`{"type": "tool", "name": "get_weather"}`, `{"type": "function", "name": "get_weather"}`},
	}
	for _, tc := range cases {
		t.Run(tc.choice, func(t *testing.T) {
			mbField(t, mbTranslate(t, mbRequest(t, `{"tool_choice": `+tc.choice+`}`)), "tool_choice", tc.want)
		})
	}
}

// Ported from test_an_mcp_server_becomes_a_responses_mcp_tool.
func TestMessagesBridgeMcpServer(t *testing.T) {
	cases := []struct{ name, server, want string }{
		{"every-tool", mbDocsServer + `}`, `[` + mbDocsMcpTool + `}]`},
		{"authorization-token", mbDocsServer + `, "authorization_token": "tok"}`, `[` + mbDocsMcpTool + `, "authorization": "tok"}]`},
		{"deprecated-allowed-tools", mbDocsServer + `, "tool_configuration": {"allowed_tools": ["search", "fetch"]}}`,
			`[` + mbDocsMcpTool + `, "allowed_tools": ["search", "fetch"]}]`},
		{"deprecated-enabled", mbDocsServer + `, "tool_configuration": {"enabled": true}}`, `[` + mbDocsMcpTool + `}]`},
		{"deprecated-disabled", mbDocsServer + `, "tool_configuration": {"enabled": false}}`, mbAbsent},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := mbTranslate(t, mbRequest(t, `{"mcp_servers": [`+tc.server+`]}`))
			mbField(t, out, "tools", tc.want)
			mbField(t, out, "mcp_servers", mbAbsent)
		})
	}
}

// Ported from test_an_mcp_toolset_sets_the_mcp_tools_allowlist_and_never_becomes_a_function_tool.
func TestMessagesBridgeMcpToolset(t *testing.T) {
	cases := []struct{ name, toolset, want string }{
		{"defaults", ``, `, ` + mbDocsMcpTool + `}`},
		{"enabled-nothing-disabled", `, "default_config": {"enabled": true}, "configs": {"search": {"enabled": true}}`, `, ` + mbDocsMcpTool + `}`},
		{"allowlist", `, "default_config": {"enabled": false}, "configs": {"search": {"enabled": true}, "fetch": {"enabled": false}, "list": {}}`,
			`, ` + mbDocsMcpTool + `, "allowed_tools": ["search"]}`},
		{"everything-disabled", `, "default_config": {"enabled": false}`, ``},
		{"defer-loading-off", `, "default_config": {"defer_loading": false}, "configs": {"search": {"defer_loading": false}}`, `, ` + mbDocsMcpTool + `}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := mbTranslate(t, mbRequest(t, `{"mcp_servers": [`+mbDocsServer+`, "tool_configuration": {"allowed_tools": ["ignored"]}}],
			  "tools": [`+mbLookupTool+`, {"type": "mcp_toolset", "mcp_server_name": "docs"`+tc.toolset+`}]}`))
			mbField(t, out, "tools", `[`+mbLookupFunction+tc.want+`]`)
		})
	}
}

// Ported from the 400 halves of LiteLLM's unsupported-tool tests (drop_params is never set here).
func TestMessagesBridgeUnsupportedToolsAnswer400(t *testing.T) {
	cases := []struct{ name, fields, want string }{
		{"mcp_toolset_naming_no_requested_server",
			`{"mcp_servers": [` + mbDocsServer + `}], "tools": [{"type": "mcp_toolset", "mcp_server_name": "other", "default_config": {"enabled": false}}]}`,
			"mcp_toolset 'other' without a matching mcp_servers entry"},
		{"toolset/denylist",
			`{"mcp_servers": [` + mbDocsServer + `}], "tools": [{"type": "mcp_toolset", "mcp_server_name": "docs", "configs": {"delete": {"enabled": false}, "drop": {"enabled": false}}}]}`,
			"mcp_toolset 'docs' disabling delete, drop while its other tools stay enabled"},
		{"toolset/default-defer-loading",
			`{"mcp_servers": [` + mbDocsServer + `}], "tools": [{"type": "mcp_toolset", "mcp_server_name": "docs", "default_config": {"defer_loading": true}}]}`,
			"defer_loading on mcp_toolset 'docs'"},
		{"toolset/tool-defer-loading",
			`{"mcp_servers": [` + mbDocsServer + `}], "tools": [{"type": "mcp_toolset", "mcp_server_name": "docs", "default_config": {"enabled": false},
			  "configs": {"search": {"enabled": true, "defer_loading": true}}}]}`,
			"defer_loading on mcp_toolset 'docs'"},
		{"toolset/malformed",
			`{"mcp_servers": [` + mbDocsServer + `}], "tools": [{"type": "mcp_toolset", "mcp_server_name": "docs", "configs": ["search"]}]}`,
			"the malformed mcp_toolset for 'docs'"},
		{"web_search_max_uses_next_to_another_built_in_tool",
			`{"mcp_servers": [` + mbDocsServer + `}], "tools": [{"type": "web_search_20250305", "name": "web_search", "max_uses": 2}]}`,
			"max_uses on tool 'web_search' next to another built-in tool"},
		{"allowed_callers/code_execution", `{"tools": [{"name": "lookup", "input_schema": {"type": "object", "properties": {}}, "allowed_callers": ["code_execution_20250825"]}]}`,
			"allowed_callers on tool 'lookup'"},
		{"allowed_callers/direct_and_code_execution",
			`{"tools": [{"name": "lookup", "input_schema": {"type": "object", "properties": {}}, "allowed_callers": ["direct", "code_execution_20250825"]}]}`,
			"allowed_callers on tool 'lookup'"},
		{"malformed_mcp_server/string", `{"mcp_servers": ["docs", ` + mbDocsServer + `}]}`, "a malformed mcp_servers entry"},
		{"malformed_mcp_server/number", `{"mcp_servers": [7, ` + mbDocsServer + `}]}`, "a malformed mcp_servers entry"},
		{"malformed_mcp_server/no-url", `{"mcp_servers": [{"type": "url", "name": "docs"}, ` + mbDocsServer + `}]}`, "a malformed mcp_servers entry"},
		{"malformed_mcp_server/tool-configuration-string",
			`{"mcp_servers": [` + mbDocsServer + `, "tool_configuration": "all"}, ` + mbDocsServer + `}]}`, "a malformed mcp_servers entry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := mbRejected(t, mbRequest(t, tc.fields))
			mbContains(t, msg, "litellm.UnsupportedParamsError: openai.gpt-5.1-codex is served through the OpenAI Responses API", tc.want)
		})
	}
}

// Ported from test_web_search_keeps_its_domain_filters_and_user_location.
func TestMessagesBridgeWebSearchFilters(t *testing.T) {
	cases := []struct{ name, fields, want string }{
		{"no-filters", ``, `{"type": "web_search_preview"}`},
		{"allowed-domains", `, "allowed_domains": ["docs.python.org"]`,
			`{"type": "web_search", "filters": {"allowed_domains": ["docs.python.org"]}}`},
		{"blocked-domains-and-location", `, "blocked_domains": ["example.com"], "allowed_domains": null, "user_location": ` + mbSFLocation,
			`{"type": "web_search", "filters": {"blocked_domains": ["example.com"]}, "user_location": ` + mbSFLocation + `}`},
		{"location-only", `, "user_location": ` + mbSFLocation, `{"type": "web_search_preview", "user_location": ` + mbSFLocation + `}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out := mbTranslate(t, mbRequest(t, `{"tools": [{"type": "web_search_20250305", "name": "web_search", "max_uses": 3`+tc.fields+`}]}`))
			mbField(t, out, "tools", `[`+tc.want+`]`)
			mbField(t, out, "max_tool_calls", `3`)
		})
	}
}

// Ported from test_web_search_max_uses_caps_tool_calls_next_to_function_tools.
func TestMessagesBridgeWebSearchMaxUses(t *testing.T) {
	for _, tc := range []struct{ name, maxUses, want string }{
		{"capped", `, "max_uses": 2`, `2`},
		{"no-cap", ``, mbAbsent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := mbTranslate(t, mbRequest(t, `{"tools": [`+mbLookupTool+`, {"type": "web_search_20250305", "name": "web_search"`+tc.maxUses+`}]}`))
			mbField(t, out, "max_tool_calls", tc.want)
		})
	}
}

// Ported from test_one_400_names_every_unsupported_field_and_how_to_drop_them: allowed_callers of only "direct" is fine.
func TestMessagesBridgeDirectOnlyAllowedCallersIsAccepted(t *testing.T) {
	out := mbTranslate(t, mbRequest(t, `{"tools": [{"name": "lookup", "input_schema": {"type": "object", "properties": {}}, "allowed_callers": ["direct"]}]}`))
	mbField(t, out, "tools", `[`+mbLookupFunction+`]`)
}
