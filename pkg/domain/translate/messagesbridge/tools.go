package messagesbridge

import (
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// translation is fields for the Responses body and what of the request has no Responses equivalent.
type translation struct {
	fields      map[string]any
	unsupported []string
}

// isWebSearchTool is LiteLLM's _is_web_search_tool.
func isWebSearchTool(tool map[string]any) bool {
	toolType, _ := jsonvalue.Get(tool, "type", "").(string)
	return strings.HasPrefix(toolType, "web_search") || tool["name"] == "web_search"
}

func isMcpToolset(tool map[string]any) bool { return tool["type"] == "mcp_toolset" }

// webSearchTool is LiteLLM's _web_search_tool: domain filters exist only on "web_search".
func webSearchTool(tool map[string]any) map[string]any {
	filters := map[string]any{}
	for _, key := range []string{"allowed_domains", "blocked_domains"} {
		if v := tool[key]; v != nil {
			filters[key] = jsonvalue.Clone(v)
		}
	}
	out := map[string]any{"type": "web_search_preview"}
	if len(filters) > 0 {
		out = map[string]any{"type": "web_search", "filters": filters}
	}
	if location := tool["user_location"]; location != nil {
		out["user_location"] = jsonvalue.Clone(location)
	}
	return out
}

// responsesTool is LiteLLM's _translate_tool_to_responses_api. Deferred tools are sent as plain functions
// (LiteLLM's "drop" mode), so defer_loading never reaches the Responses API.
func responsesTool(tool map[string]any) map[string]any {
	if isWebSearchTool(tool) {
		return webSearchTool(tool)
	}
	out := map[string]any{"type": "function", "name": jsonvalue.Clone(jsonvalue.Get(tool, "name", "")), "strict": jsonvalue.Truthy(tool["strict"])}
	if description, ok := tool["description"]; ok {
		out["description"] = jsonvalue.Clone(description)
	}
	if schema, ok := tool["input_schema"]; ok {
		out["parameters"] = jsonvalue.Clone(schema)
	}
	return withBreakpoint(out, tool["prompt_cache_breakpoint"])
}

func allowedCallersUnsupported(tool map[string]any) []string {
	callers := tool["allowed_callers"]
	if callers == nil {
		return nil
	}
	if list, ok := callers.([]any); ok && len(list) == 1 && list[0] == "direct" {
		return nil
	}
	return []string{"allowed_callers on tool " + describe(tool["name"])}
}

// maxToolCalls is LiteLLM's _max_tool_calls: Responses caps every built-in tool call together, so max_uses maps
// only when web search is the one built-in tool.
func maxToolCalls(tools []map[string]any, responsesTools []any) translation {
	var capped []map[string]any
	for _, tool := range tools {
		if isWebSearchTool(tool) && tool["max_uses"] != nil {
			capped = append(capped, tool)
		}
	}
	if len(capped) == 0 {
		return translation{}
	}
	builtIn := 0
	for _, tool := range responsesTools {
		if tool.(map[string]any)["type"] != "function" {
			builtIn++
		}
	}
	if builtIn == 1 {
		return translation{fields: map[string]any{"max_tool_calls": jsonvalue.Clone(capped[0]["max_uses"])}}
	}
	var unsupported []string
	for _, tool := range capped {
		unsupported = append(unsupported, "max_uses on tool "+describe(tool["name"])+" next to another built-in tool")
	}
	return translation{unsupported: unsupported}
}

// mcpAccess is which tools of an MCP server the request allows: all, only some (possibly none), or something the
// Responses API cannot express.
type mcpAccess struct {
	all          bool
	only         []string
	noEquivalent string
}

// laxBool is a value as pydantic's lax bool validation reads it.
func laxBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		switch strings.ToLower(x) {
		case "1", "on", "t", "true", "y", "yes":
			return true, true
		case "0", "off", "f", "false", "n", "no":
			return false, true
		}
		return false, false
	}
	if f, ok := jsonvalue.Float(v); ok {
		switch f {
		case 1:
			return true, true
		case 0:
			return false, true
		}
	}
	return false, false
}

// mcpServer is a validated mcp_servers entry (LiteLLM's AnthropicMcpServerTool).
type mcpServer struct {
	name, url     string
	authorization *string
	configuration map[string]any // validated tool_configuration, nil when absent
}

func parseMcpServer(requested any) (mcpServer, bool) {
	m, ok := requested.(map[string]any)
	if !ok || m["type"] != "url" {
		return mcpServer{}, false
	}
	url, okURL := m["url"].(string)
	name, okName := m["name"].(string)
	if !okURL || !okName {
		return mcpServer{}, false
	}
	server := mcpServer{name: name, url: url}
	if token, present := m["authorization_token"]; present {
		s, ok := token.(string)
		if !ok {
			return mcpServer{}, false
		}
		server.authorization = &s
	}
	if raw, present := m["tool_configuration"]; present {
		config, ok := raw.(map[string]any)
		if !ok {
			return mcpServer{}, false
		}
		server.configuration = map[string]any{}
		if allowed, present := config["allowed_tools"]; present && allowed != nil {
			list, ok := allowed.([]any)
			if !ok {
				return mcpServer{}, false
			}
			names := make([]any, 0, len(list))
			for _, n := range list {
				s, ok := n.(string)
				if !ok {
					return mcpServer{}, false
				}
				names = append(names, s)
			}
			server.configuration["allowed_tools"] = names
		}
		if enabled, present := config["enabled"]; present && enabled != nil {
			b, ok := laxBool(enabled)
			if !ok {
				return mcpServer{}, false
			}
			server.configuration["enabled"] = b
		}
	}
	return server, true
}

// configurationAccess is LiteLLM's _configuration_access, from the deprecated tool_configuration.
func configurationAccess(configuration map[string]any) mcpAccess {
	if configuration == nil {
		return mcpAccess{all: true}
	}
	if configuration["enabled"] == false {
		return mcpAccess{only: []string{}}
	}
	allowed, ok := configuration["allowed_tools"].([]any)
	if !ok {
		return mcpAccess{all: true}
	}
	names := make([]string, 0, len(allowed))
	for _, n := range allowed {
		names = append(names, n.(string))
	}
	return mcpAccess{only: names}
}

// mcpToolConfig is a validated AnthropicMcpToolConfig; nil fields are unset.
type mcpToolConfig struct {
	enabled, deferLoading *bool
}

func parseMcpToolConfig(v any) (mcpToolConfig, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return mcpToolConfig{}, false
	}
	var config mcpToolConfig
	for key, field := range map[string]**bool{"enabled": &config.enabled, "defer_loading": &config.deferLoading} {
		if raw, present := m[key]; present {
			b, ok := laxBool(raw)
			if !ok {
				return mcpToolConfig{}, false
			}
			*field = &b
		}
	}
	return config, true
}

// mcpToolset is a validated mcp_toolset entry (LiteLLM's AnthropicMcpToolset).
type mcpToolset struct {
	serverName    string
	defaultConfig mcpToolConfig
	configs       map[string]mcpToolConfig
}

func parseMcpToolset(tool map[string]any) (mcpToolset, bool) {
	name, ok := tool["mcp_server_name"].(string)
	if !ok || !isMcpToolset(tool) {
		return mcpToolset{}, false
	}
	toolset := mcpToolset{serverName: name, configs: map[string]mcpToolConfig{}}
	if raw, present := tool["default_config"]; present {
		config, ok := parseMcpToolConfig(raw)
		if !ok {
			return mcpToolset{}, false
		}
		toolset.defaultConfig = config
	}
	if raw, present := tool["configs"]; present {
		configs, ok := raw.(map[string]any)
		if !ok {
			return mcpToolset{}, false
		}
		for toolName, rawConfig := range configs {
			config, ok := parseMcpToolConfig(rawConfig)
			if !ok {
				return mcpToolset{}, false
			}
			toolset.configs[toolName] = config
		}
	}
	return toolset, true
}

// toolsetAccess is LiteLLM's _toolset_access. Go maps keep no order, so tool names are sorted.
func toolsetAccess(toolset mcpToolset) mcpAccess {
	names := slices.Sorted(maps.Keys(toolset.configs))
	if enabled := toolset.defaultConfig.enabled; enabled != nil && !*enabled {
		only := []string{}
		for _, name := range names {
			if e := toolset.configs[name].enabled; e != nil && *e {
				only = append(only, name)
			}
		}
		return mcpAccess{only: only}
	}
	var disabled []string
	for _, name := range names {
		if e := toolset.configs[name].enabled; e != nil && !*e {
			disabled = append(disabled, name)
		}
	}
	if len(disabled) == 0 {
		return mcpAccess{all: true}
	}
	return mcpAccess{noEquivalent: "mcp_toolset " + describe(toolset.serverName) + " disabling " +
		strings.Join(disabled, ", ") + " while its other tools stay enabled"}
}

func toolsetDeferLoadingUnsupported(toolset mcpToolset) []string {
	deferred := toolset.defaultConfig.deferLoading != nil && *toolset.defaultConfig.deferLoading
	for _, config := range toolset.configs {
		if config.deferLoading != nil && *config.deferLoading {
			deferred = true
		}
	}
	if !deferred {
		return nil
	}
	return []string{"defer_loading on mcp_toolset " + describe(toolset.serverName)}
}

// mcpServerTools is the Responses mcp tool of one server and what of its access has no equivalent.
func mcpServerTools(server mcpServer, access mcpAccess, unsupported []string) ([]any, []string) {
	if access.noEquivalent != "" {
		return nil, append(unsupported, access.noEquivalent)
	}
	if !access.all && len(access.only) == 0 {
		return nil, unsupported
	}
	tool := map[string]any{"type": "mcp", "server_label": server.name, "server_url": server.url, "require_approval": "never"}
	if server.authorization != nil {
		tool["authorization"] = *server.authorization
	}
	if !access.all {
		allowed := make([]any, 0, len(access.only))
		for _, name := range access.only {
			allowed = append(allowed, name)
		}
		tool["allowed_tools"] = allowed
	}
	return []any{tool}, unsupported
}

// mcpServerTranslation is LiteLLM's _mcp_server_translation: one Responses mcp tool per server, its access read
// from the server's mcp_toolset entry in tools, else from the deprecated tool_configuration.
func mcpServerTranslation(requested any, tools []map[string]any) ([]any, []string) {
	server, ok := parseMcpServer(requested)
	if !ok {
		return nil, []string{"a malformed mcp_servers entry"}
	}
	var toolset map[string]any
	for _, tool := range tools {
		if isMcpToolset(tool) && tool["mcp_server_name"] == server.name {
			toolset = tool
			break
		}
	}
	if toolset == nil {
		return mcpServerTools(server, configurationAccess(server.configuration), nil)
	}
	parsed, ok := parseMcpToolset(toolset)
	if !ok {
		return mcpServerTools(server, mcpAccess{noEquivalent: "the malformed mcp_toolset for " + describe(server.name)}, nil)
	}
	return mcpServerTools(server, toolsetAccess(parsed), toolsetDeferLoadingUnsupported(parsed))
}

// toolsetsNamingNoServer is LiteLLM's _toolsets_naming_no_server.
func toolsetsNamingNoServer(tools []map[string]any, servers []any) []string {
	names := map[string]bool{}
	unnamed := false // Python's set of names then holds None, which a toolset without a name matches.
	for _, server := range servers {
		m, _ := server.(map[string]any)
		if name, ok := m["name"].(string); ok {
			names[name] = true
		} else {
			unnamed = true
		}
	}
	var unsupported []string
	for _, tool := range tools {
		if !isMcpToolset(tool) {
			continue
		}
		serverName := tool["mcp_server_name"]
		if name, ok := serverName.(string); (ok && names[name]) || (serverName == nil && unnamed) {
			continue
		}
		unsupported = append(unsupported, "mcp_toolset "+describe(tool["mcp_server_name"])+" without a matching mcp_servers entry")
	}
	return unsupported
}

// translateTools is LiteLLM's _translate_tools: the Responses tools of the request's tools and MCP servers.
func translateTools(body map[string]any, tools []map[string]any) translation {
	servers, _ := body["mcp_servers"].([]any)
	var responsesTools []any
	for _, tool := range tools {
		if !isMcpToolset(tool) {
			responsesTools = append(responsesTools, responsesTool(tool))
		}
	}
	var serverUnsupported []string
	for _, server := range servers {
		serverTools, unsupported := mcpServerTranslation(server, tools)
		responsesTools = append(responsesTools, serverTools...)
		serverUnsupported = append(serverUnsupported, unsupported...)
	}
	maxToolCalls := maxToolCalls(tools, responsesTools)
	fields := map[string]any{}
	if len(responsesTools) > 0 {
		fields["tools"] = responsesTools
	}
	maps.Copy(fields, maxToolCalls.fields)
	var unsupported []string
	for _, tool := range tools {
		unsupported = append(unsupported, allowedCallersUnsupported(tool)...)
	}
	unsupported = append(unsupported, serverUnsupported...)
	unsupported = append(unsupported, toolsetsNamingNoServer(tools, servers)...)
	unsupported = append(unsupported, maxToolCalls.unsupported...)
	return translation{fields: fields, unsupported: unsupported}
}

// responsesToolChoice is LiteLLM's translate_tool_choice_to_responses_api.
func responsesToolChoice(choice map[string]any) any {
	switch choice["type"] {
	case "any":
		return "required"
	case "tool":
		return map[string]any{"type": "function", "name": jsonvalue.Clone(jsonvalue.Get(choice, "name", ""))}
	case "none":
		return "none"
	}
	return "auto"
}

// parallelToolCalls is LiteLLM's _parallel_tool_calls.
func parallelToolCalls(choice map[string]any) translation {
	if choice == nil || choice["type"] == "none" || choice["disable_parallel_tool_use"] != true {
		return translation{}
	}
	return translation{fields: map[string]any{"parallel_tool_calls": false}}
}

// serviceTier is LiteLLM's _service_tier: fast speed is OpenAI's priority tier.
func serviceTier(speed any) translation {
	switch speed {
	case nil, "standard":
		return translation{}
	case "fast":
		return translation{fields: map[string]any{"service_tier": "priority"}}
	}
	return translation{unsupported: []string{"speed " + describe(speed)}}
}
