package messagesbridge

import (
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// mbTranslation is fields for the Responses body and what of the request has no Responses equivalent.
type mbTranslation struct {
	fields      map[string]any
	unsupported []string
}

// mbIsWebSearchTool is LiteLLM's _is_web_search_tool.
func mbIsWebSearchTool(tool map[string]any) bool {
	toolType, _ := pyvalue.Get(tool, "type", "").(string)
	return strings.HasPrefix(toolType, "web_search") || tool["name"] == "web_search"
}

func mbIsMcpToolset(tool map[string]any) bool { return tool["type"] == "mcp_toolset" }

// mbWebSearchTool is LiteLLM's _web_search_tool: domain filters exist only on "web_search".
func mbWebSearchTool(tool map[string]any) map[string]any {
	filters := map[string]any{}
	for _, key := range []string{"allowed_domains", "blocked_domains"} {
		if v := tool[key]; v != nil {
			filters[key] = pyvalue.DeepCopy(v)
		}
	}
	out := map[string]any{"type": "web_search_preview"}
	if len(filters) > 0 {
		out = map[string]any{"type": "web_search", "filters": filters}
	}
	if location := tool["user_location"]; location != nil {
		out["user_location"] = pyvalue.DeepCopy(location)
	}
	return out
}

// mbResponsesTool is LiteLLM's _translate_tool_to_responses_api. Deferred tools are sent as plain functions
// (LiteLLM's "drop" mode), so defer_loading never reaches the Responses API.
func mbResponsesTool(tool map[string]any) map[string]any {
	if mbIsWebSearchTool(tool) {
		return mbWebSearchTool(tool)
	}
	out := map[string]any{"type": "function", "name": pyvalue.DeepCopy(pyvalue.Get(tool, "name", "")), "strict": pyvalue.Truthy(tool["strict"])}
	if description, ok := tool["description"]; ok {
		out["description"] = pyvalue.DeepCopy(description)
	}
	if schema, ok := tool["input_schema"]; ok {
		out["parameters"] = pyvalue.DeepCopy(schema)
	}
	return mbWithBreakpoint(out, tool["prompt_cache_breakpoint"])
}

func mbAllowedCallersUnsupported(tool map[string]any) []string {
	callers := tool["allowed_callers"]
	if callers == nil {
		return nil
	}
	if list, ok := callers.([]any); ok && len(list) == 1 && list[0] == "direct" {
		return nil
	}
	return []string{"allowed_callers on tool " + pyvalue.Repr(tool["name"])}
}

// mbMaxToolCalls is LiteLLM's _max_tool_calls: Responses caps every built-in tool call together, so max_uses maps
// only when web search is the one built-in tool.
func mbMaxToolCalls(tools []map[string]any, responsesTools []any) mbTranslation {
	var capped []map[string]any
	for _, tool := range tools {
		if mbIsWebSearchTool(tool) && tool["max_uses"] != nil {
			capped = append(capped, tool)
		}
	}
	if len(capped) == 0 {
		return mbTranslation{}
	}
	builtIn := 0
	for _, tool := range responsesTools {
		if tool.(map[string]any)["type"] != "function" {
			builtIn++
		}
	}
	if builtIn == 1 {
		return mbTranslation{fields: map[string]any{"max_tool_calls": pyvalue.DeepCopy(capped[0]["max_uses"])}}
	}
	var unsupported []string
	for _, tool := range capped {
		unsupported = append(unsupported, "max_uses on tool "+pyvalue.Repr(tool["name"])+" next to another built-in tool")
	}
	return mbTranslation{unsupported: unsupported}
}

// mbMcpAccess is which tools of an MCP server the request allows: all, only some (possibly none), or something the
// Responses API cannot express.
type mbMcpAccess struct {
	all          bool
	only         []string
	noEquivalent string
}

// mbLaxBool is a value as pydantic's lax bool validation reads it.
func mbLaxBool(v any) (bool, bool) {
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
	if f, ok := pyvalue.Number(v); ok {
		switch f {
		case 1:
			return true, true
		case 0:
			return false, true
		}
	}
	return false, false
}

// mbMcpServer is a validated mcp_servers entry (LiteLLM's AnthropicMcpServerTool).
type mbMcpServer struct {
	name, url     string
	authorization *string
	configuration map[string]any // validated tool_configuration, nil when absent
}

func mbParseMcpServer(requested any) (mbMcpServer, bool) {
	m, ok := requested.(map[string]any)
	if !ok || m["type"] != "url" {
		return mbMcpServer{}, false
	}
	url, okURL := m["url"].(string)
	name, okName := m["name"].(string)
	if !okURL || !okName {
		return mbMcpServer{}, false
	}
	server := mbMcpServer{name: name, url: url}
	if token, present := m["authorization_token"]; present {
		s, ok := token.(string)
		if !ok {
			return mbMcpServer{}, false
		}
		server.authorization = &s
	}
	if raw, present := m["tool_configuration"]; present {
		config, ok := raw.(map[string]any)
		if !ok {
			return mbMcpServer{}, false
		}
		server.configuration = map[string]any{}
		if allowed, present := config["allowed_tools"]; present && allowed != nil {
			list, ok := allowed.([]any)
			if !ok {
				return mbMcpServer{}, false
			}
			names := make([]any, 0, len(list))
			for _, n := range list {
				s, ok := n.(string)
				if !ok {
					return mbMcpServer{}, false
				}
				names = append(names, s)
			}
			server.configuration["allowed_tools"] = names
		}
		if enabled, present := config["enabled"]; present && enabled != nil {
			b, ok := mbLaxBool(enabled)
			if !ok {
				return mbMcpServer{}, false
			}
			server.configuration["enabled"] = b
		}
	}
	return server, true
}

// mbConfigurationAccess is LiteLLM's _configuration_access, from the deprecated tool_configuration.
func mbConfigurationAccess(configuration map[string]any) mbMcpAccess {
	if configuration == nil {
		return mbMcpAccess{all: true}
	}
	if configuration["enabled"] == false {
		return mbMcpAccess{only: []string{}}
	}
	allowed, ok := configuration["allowed_tools"].([]any)
	if !ok {
		return mbMcpAccess{all: true}
	}
	names := make([]string, 0, len(allowed))
	for _, n := range allowed {
		names = append(names, n.(string))
	}
	return mbMcpAccess{only: names}
}

// mbMcpToolConfig is a validated AnthropicMcpToolConfig; nil fields are unset.
type mbMcpToolConfig struct {
	enabled, deferLoading *bool
}

func mbParseMcpToolConfig(v any) (mbMcpToolConfig, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return mbMcpToolConfig{}, false
	}
	var config mbMcpToolConfig
	for key, field := range map[string]**bool{"enabled": &config.enabled, "defer_loading": &config.deferLoading} {
		if raw, present := m[key]; present {
			b, ok := mbLaxBool(raw)
			if !ok {
				return mbMcpToolConfig{}, false
			}
			*field = &b
		}
	}
	return config, true
}

// mbMcpToolset is a validated mcp_toolset entry (LiteLLM's AnthropicMcpToolset).
type mbMcpToolset struct {
	serverName    string
	defaultConfig mbMcpToolConfig
	configs       map[string]mbMcpToolConfig
}

func mbParseMcpToolset(tool map[string]any) (mbMcpToolset, bool) {
	name, ok := tool["mcp_server_name"].(string)
	if !ok || !mbIsMcpToolset(tool) {
		return mbMcpToolset{}, false
	}
	toolset := mbMcpToolset{serverName: name, configs: map[string]mbMcpToolConfig{}}
	if raw, present := tool["default_config"]; present {
		config, ok := mbParseMcpToolConfig(raw)
		if !ok {
			return mbMcpToolset{}, false
		}
		toolset.defaultConfig = config
	}
	if raw, present := tool["configs"]; present {
		configs, ok := raw.(map[string]any)
		if !ok {
			return mbMcpToolset{}, false
		}
		for toolName, rawConfig := range configs {
			config, ok := mbParseMcpToolConfig(rawConfig)
			if !ok {
				return mbMcpToolset{}, false
			}
			toolset.configs[toolName] = config
		}
	}
	return toolset, true
}

// mbToolsetAccess is LiteLLM's _toolset_access. Go maps keep no order, so tool names are sorted.
func mbToolsetAccess(toolset mbMcpToolset) mbMcpAccess {
	names := slices.Sorted(maps.Keys(toolset.configs))
	if enabled := toolset.defaultConfig.enabled; enabled != nil && !*enabled {
		only := []string{}
		for _, name := range names {
			if e := toolset.configs[name].enabled; e != nil && *e {
				only = append(only, name)
			}
		}
		return mbMcpAccess{only: only}
	}
	var disabled []string
	for _, name := range names {
		if e := toolset.configs[name].enabled; e != nil && !*e {
			disabled = append(disabled, name)
		}
	}
	if len(disabled) == 0 {
		return mbMcpAccess{all: true}
	}
	return mbMcpAccess{noEquivalent: "mcp_toolset " + pyvalue.ReprString(toolset.serverName) + " disabling " +
		strings.Join(disabled, ", ") + " while its other tools stay enabled"}
}

func mbToolsetDeferLoadingUnsupported(toolset mbMcpToolset) []string {
	deferred := toolset.defaultConfig.deferLoading != nil && *toolset.defaultConfig.deferLoading
	for _, config := range toolset.configs {
		if config.deferLoading != nil && *config.deferLoading {
			deferred = true
		}
	}
	if !deferred {
		return nil
	}
	return []string{"defer_loading on mcp_toolset " + pyvalue.ReprString(toolset.serverName)}
}

// mbMcpServerTools is the Responses mcp tool of one server and what of its access has no equivalent.
func mbMcpServerTools(server mbMcpServer, access mbMcpAccess, unsupported []string) ([]any, []string) {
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

// mbMcpServerTranslation is LiteLLM's _mcp_server_translation: one Responses mcp tool per server, its access read
// from the server's mcp_toolset entry in tools, else from the deprecated tool_configuration.
func mbMcpServerTranslation(requested any, tools []map[string]any) ([]any, []string) {
	server, ok := mbParseMcpServer(requested)
	if !ok {
		return nil, []string{"a malformed mcp_servers entry"}
	}
	var toolset map[string]any
	for _, tool := range tools {
		if mbIsMcpToolset(tool) && tool["mcp_server_name"] == server.name {
			toolset = tool
			break
		}
	}
	if toolset == nil {
		return mbMcpServerTools(server, mbConfigurationAccess(server.configuration), nil)
	}
	parsed, ok := mbParseMcpToolset(toolset)
	if !ok {
		return mbMcpServerTools(server, mbMcpAccess{noEquivalent: "the malformed mcp_toolset for " + pyvalue.ReprString(server.name)}, nil)
	}
	return mbMcpServerTools(server, mbToolsetAccess(parsed), mbToolsetDeferLoadingUnsupported(parsed))
}

// mbToolsetsNamingNoServer is LiteLLM's _toolsets_naming_no_server.
func mbToolsetsNamingNoServer(tools []map[string]any, servers []any) []string {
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
		if !mbIsMcpToolset(tool) {
			continue
		}
		serverName := tool["mcp_server_name"]
		if name, ok := serverName.(string); (ok && names[name]) || (serverName == nil && unnamed) {
			continue
		}
		unsupported = append(unsupported, "mcp_toolset "+pyvalue.Repr(tool["mcp_server_name"])+" without a matching mcp_servers entry")
	}
	return unsupported
}

// mbTranslateTools is LiteLLM's _translate_tools: the Responses tools of the request's tools and MCP servers.
func mbTranslateTools(body map[string]any, tools []map[string]any) mbTranslation {
	servers, _ := body["mcp_servers"].([]any)
	var responsesTools []any
	for _, tool := range tools {
		if !mbIsMcpToolset(tool) {
			responsesTools = append(responsesTools, mbResponsesTool(tool))
		}
	}
	var serverUnsupported []string
	for _, server := range servers {
		serverTools, unsupported := mbMcpServerTranslation(server, tools)
		responsesTools = append(responsesTools, serverTools...)
		serverUnsupported = append(serverUnsupported, unsupported...)
	}
	maxToolCalls := mbMaxToolCalls(tools, responsesTools)
	fields := map[string]any{}
	if len(responsesTools) > 0 {
		fields["tools"] = responsesTools
	}
	maps.Copy(fields, maxToolCalls.fields)
	var unsupported []string
	for _, tool := range tools {
		unsupported = append(unsupported, mbAllowedCallersUnsupported(tool)...)
	}
	unsupported = append(unsupported, serverUnsupported...)
	unsupported = append(unsupported, mbToolsetsNamingNoServer(tools, servers)...)
	unsupported = append(unsupported, maxToolCalls.unsupported...)
	return mbTranslation{fields: fields, unsupported: unsupported}
}

// mbToolChoice is LiteLLM's translate_tool_choice_to_responses_api.
func mbToolChoice(choice map[string]any) any {
	switch choice["type"] {
	case "any":
		return "required"
	case "tool":
		return map[string]any{"type": "function", "name": pyvalue.DeepCopy(pyvalue.Get(choice, "name", ""))}
	case "none":
		return "none"
	}
	return "auto"
}

// mbParallelToolCalls is LiteLLM's _parallel_tool_calls.
func mbParallelToolCalls(choice map[string]any) mbTranslation {
	if choice == nil || choice["type"] == "none" || choice["disable_parallel_tool_use"] != true {
		return mbTranslation{}
	}
	return mbTranslation{fields: map[string]any{"parallel_tool_calls": false}}
}

// mbServiceTier is LiteLLM's _service_tier: fast speed is OpenAI's priority tier.
func mbServiceTier(speed any) mbTranslation {
	switch speed {
	case nil, "standard":
		return mbTranslation{}
	case "fast":
		return mbTranslation{fields: map[string]any{"service_tier": "priority"}}
	}
	return mbTranslation{unsupported: []string{"speed " + pyvalue.Repr(speed)}}
}
