package responsesbridge

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// Responses API tools and tool_choice into their Chat Completions form (LiteLLM's
// transform_responses_api_tools_to_chat_completion_tools, custom_tools.py and _transform_tool_choice).

const (
	namespaceDescriptionSeparator = "\n\n"
	maxToolNameLength             = 64
	toolNameHashLength            = 8
)

// namespaceMember is a function tool that a namespace tool holds.
type namespaceMember struct {
	namespace string
	name      string
}

// toolPlan is the Chat Completions form of a request's tools, with the name maps the history and
// the response need.
type toolPlan struct {
	chatTools        []map[string]any
	webSearchOptions map[string]any
	customNames      map[string]bool
	// memberChatNames maps a qualified "namespace__name" to the name the model sees.
	memberChatNames map[string]string
	// selfNamedMembers holds namespaces that contain a function of their own name.
	selfNamedMembers map[string]bool
	// returnedMembers maps a name the model may call back to the namespace member it stands for.
	returnedMembers map[string]namespaceMember
}

func qualifiedMemberName(namespace, name string) string {
	return namespace + "__" + name
}

// truncateToolName is truncate_tool_name: names over 64 characters keep a 55-character prefix and
// an 8-character hash of the whole name.
func truncateToolName(name string) string {
	if len(name) <= maxToolNameLength {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	prefix := maxToolNameLength - toolNameHashLength - 1
	return name[:prefix] + "_" + hex.EncodeToString(sum[:])[:toolNameHashLength]
}

func chatMemberName(namespace, name string) string {
	return truncateToolName(qualifiedMemberName(namespace, name))
}

func toolObjects(v any) []map[string]any {
	list, _ := jsonvalue.Array(v)
	var out []map[string]any
	for _, t := range list {
		if m, ok := jsonvalue.Object(t); ok {
			out = append(out, m)
		}
	}
	return out
}

// namespaceEntries lists (namespace, member) for every function tool inside a namespace tool.
func namespaceEntries(tools []map[string]any) []namespaceMember {
	var out []namespaceMember
	for _, tool := range tools {
		if tool["type"] != "namespace" {
			continue
		}
		ns := jsonvalue.TextOr(tool["name"], "")
		for _, member := range toolObjects(tool["tools"]) {
			if member["type"] == "function" {
				out = append(out, namespaceMember{ns, jsonvalue.TextOr(member["name"], "")})
			}
		}
	}
	return out
}

func validatedAllowedCallers(v any) ([]any, error) {
	if v == nil {
		return nil, nil
	}
	list, ok := jsonvalue.Array(v)
	if ok {
		for _, e := range list {
			if _, isStr := e.(string); !isStr {
				ok = false
				break
			}
		}
	}
	if !ok {
		return nil, invalidRequest("allowed_callers must be a list of strings", "")
	}
	return list, nil
}

func validatedDeferLoading(v any) (bool, error) {
	if v == nil {
		return false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, invalidRequest("defer_loading must be a boolean", "")
	}
	return b, nil
}

func functionChatTool(function map[string]any, allowedCallers []any, deferred bool) map[string]any {
	tool := map[string]any{"type": "function", "function": function}
	if allowedCallers != nil {
		tool["allowed_callers"] = allowedCallers
	}
	if deferred {
		tool["defer_loading"] = true
	}
	return tool
}

func customToolGrammarSuffix(format any) string {
	f, ok := jsonvalue.Object(format)
	if !ok {
		return ""
	}
	definition, _ := jsonvalue.Text(f["definition"])
	if definition == "" {
		return ""
	}
	syntax, _ := jsonvalue.Text(f["syntax"])
	return "\n\nFormat:\n```" + syntax + "\n" + definition + "\n```"
}

// customToFunctionTool is convert_custom_tool_to_function_tool: the model fills a single
// "content" string, and the grammar is written into the description.
func customToFunctionTool(tool map[string]any) (map[string]any, error) {
	name, _ := jsonvalue.Text(tool["name"])
	description, _ := jsonvalue.Text(tool["description"])
	description += customToolGrammarSuffix(tool["format"])
	callers, err := validatedAllowedCallers(tool["allowed_callers"])
	if err != nil {
		return nil, err
	}
	deferred, err := validatedDeferLoading(tool["defer_loading"])
	if err != nil {
		return nil, err
	}
	function := map[string]any{
		"name":        name,
		"description": description,
		"parameters": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"content": map[string]any{
					"type":        "string",
					"description": "The " + name + " content following the specified format",
				},
			},
			"required": []any{"content"},
		},
	}
	return functionChatTool(function, callers, deferred), nil
}

func objectParameters(v any) map[string]any {
	params, _ := jsonvalue.Object(jsonvalue.Clone(v))
	if params == nil {
		params = map[string]any{}
	}
	if _, ok := params["type"]; !ok {
		params["type"] = "object"
	}
	return params
}

func functionToolToChat(tool map[string]any) (map[string]any, error) {
	var strict any = false
	if jsonvalue.Truthy(tool["strict"]) {
		strict = jsonvalue.Clone(tool["strict"]) // as it is, boolean or not
	}
	chat := map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        jsonvalue.TextOr(tool["name"], ""),
			"description": jsonvalue.TextOr(tool["description"], ""),
			"parameters":  objectParameters(tool["parameters"]),
			"strict":      strict,
		},
	}
	if jsonvalue.Truthy(tool["cache_control"]) {
		chat["cache_control"] = jsonvalue.Clone(tool["cache_control"])
	}
	deferred, err := validatedDeferLoading(tool["defer_loading"])
	if err != nil {
		return nil, err
	}
	if deferred {
		chat["defer_loading"] = true
	}
	callers, err := validatedAllowedCallers(tool["allowed_callers"])
	if err != nil {
		return nil, err
	}
	if len(callers) > 0 {
		chat["allowed_callers"] = callers
	}
	if jsonvalue.Truthy(tool["input_examples"]) {
		chat["input_examples"] = jsonvalue.Clone(tool["input_examples"])
	}
	if v, ok := tool["eager_input_streaming"]; ok && v != nil {
		chat["eager_input_streaming"] = v
	}
	return chat, nil
}

func namespaceToChat(tool map[string]any) ([]map[string]any, error) {
	ns := jsonvalue.TextOr(tool["name"], "")
	nsDescription := jsonvalue.TextOr(tool["description"], "")
	var out []map[string]any
	for _, member := range toolObjects(tool["tools"]) {
		memberType := member["type"]
		if memberType != "function" && memberType != "custom" {
			continue
		}
		raw := jsonvalue.TextOr(member["description"], "")
		description := raw
		switch {
		case nsDescription != "" && raw != "":
			description = nsDescription + namespaceDescriptionSeparator + raw
		case nsDescription != "":
			description = nsDescription
		}
		if memberType == "custom" {
			custom := jsonvalue.CloneObject(member)
			custom["description"] = description
			chat, err := customToFunctionTool(custom)
			if err != nil {
				return nil, err
			}
			out = append(out, chat)
			continue
		}
		function := map[string]any{
			"name":        chatMemberName(ns, jsonvalue.TextOr(member["name"], "")),
			"description": description,
			"parameters":  objectParameters(member["parameters"]),
			"strict":      jsonvalue.Truthy(member["strict"]),
		}
		callers, err := validatedAllowedCallers(member["allowed_callers"])
		if err != nil {
			return nil, err
		}
		deferred, err := validatedDeferLoading(member["defer_loading"])
		if err != nil {
			return nil, err
		}
		out = append(out, functionChatTool(function, callers, deferred))
	}
	return out, nil
}

// planTools converts the request's tools. tool_search and MCP tools are left out of this port and
// rejected.
func planTools(raw any) (*toolPlan, error) {
	tools := toolObjects(raw)
	plan := &toolPlan{
		customNames:      map[string]bool{},
		memberChatNames:  map[string]string{},
		selfNamedMembers: map[string]bool{},
		returnedMembers:  map[string]namespaceMember{},
	}
	entries := namespaceEntries(tools)
	for _, e := range entries {
		plan.memberChatNames[qualifiedMemberName(e.namespace, e.name)] = chatMemberName(e.namespace, e.name)
		if e.namespace == e.name {
			plan.selfNamedMembers[e.namespace] = true
		}
	}
	if err := validateNamespaceCollisions(tools, plan.memberChatNames); err != nil {
		return nil, err
	}
	topLevel := map[string]bool{}
	for _, tool := range tools {
		if tool["type"] == "function" {
			topLevel[jsonvalue.TextOr(tool["name"], "")] = true
		}
	}
	unqualified := map[string]int{}
	for _, e := range entries {
		unqualified[e.name]++
	}
	for _, e := range entries {
		plan.returnedMembers[chatMemberName(e.namespace, e.name)] = e
		if unqualified[e.name] == 1 && !topLevel[e.name] {
			if _, taken := plan.returnedMembers[e.name]; !taken {
				plan.returnedMembers[e.name] = e
			}
		}
	}
	for _, tool := range tools {
		switch tool["type"] {
		case "function":
			chat, err := functionToolToChat(tool)
			if err != nil {
				return nil, err
			}
			plan.chatTools = append(plan.chatTools, chat)
		case "custom":
			plan.customNames[jsonvalue.TextOr(tool["name"], "")] = true
			chat, err := customToFunctionTool(tool)
			if err != nil {
				return nil, err
			}
			plan.chatTools = append(plan.chatTools, chat)
		case "namespace":
			for _, member := range toolObjects(tool["tools"]) {
				if member["type"] == "custom" {
					plan.customNames[jsonvalue.TextOr(member["name"], "")] = true
				}
			}
			chats, err := namespaceToChat(tool)
			if err != nil {
				return nil, err
			}
			plan.chatTools = append(plan.chatTools, chats...)
		case "web_search", "web_search_preview":
			plan.webSearchOptions = map[string]any{
				"search_context_size": tool["search_context_size"],
				"user_location":       truthyOrNil(tool["user_location"]),
			}
		case "computer_use", "image_generation", "local_shell", "shell":
			// No Chat Completions form: LiteLLM drops them.
		case "mcp":
			return nil, excluded("The mcp tool", "tools")
		case "tool_search":
			return nil, excluded("The tool_search tool", "tools")
		default:
			plan.chatTools = append(plan.chatTools, jsonvalue.CloneObject(tool))
		}
	}
	return plan, nil
}

func truthyOrNil(v any) any {
	if jsonvalue.Truthy(v) {
		return jsonvalue.Clone(v)
	}
	return nil
}

func validateNamespaceCollisions(tools []map[string]any, memberChatNames map[string]string) error {
	flattened := map[string]bool{}
	counts := map[string]int{}
	for qualified, chat := range memberChatNames {
		flattened[qualified] = true
		flattened[chat] = true
		counts[chat]++
	}
	var conflicting []string
	for _, tool := range tools {
		if tool["type"] != "function" {
			continue
		}
		if name := jsonvalue.TextOr(tool["name"], ""); flattened[name] && !slices.Contains(conflicting, name) {
			conflicting = append(conflicting, name)
		}
	}
	if len(conflicting) > 0 {
		slices.Sort(conflicting)
		return invalidRequest("Top-level function names conflict with flattened namespace tools: "+
			strings.Join(conflicting, ", "), "tools")
	}
	var shared []string
	for chat, n := range counts {
		if n > 1 {
			shared = append(shared, chat)
		}
	}
	if len(shared) > 0 {
		slices.Sort(shared)
		return invalidRequest("Flattened namespace tools share a name: "+strings.Join(shared, ", "), "tools")
	}
	return nil
}

// transformToolChoice is _transform_tool_choice: a Responses tool_choice in Chat Completions form.
func transformToolChoice(choice any) any {
	switch c := choice.(type) {
	case string:
		return c
	case map[string]any:
		if fn, ok := jsonvalue.Object(c["function"]); ok {
			if _, named := jsonvalue.Text(fn["name"]); named {
				return jsonvalue.Clone(c)
			}
		}
		switch c["type"] {
		case "auto", "none":
			return c["type"]
		case "required", "tool", "any":
			return "required"
		case "function":
			if name, ok := jsonvalue.Text(c["name"]); ok && name != "" {
				return map[string]any{"type": "function", "function": map[string]any{"name": name}}
			}
			return "required"
		case "custom":
			name, _ := jsonvalue.Text(c["name"])
			if name == "" {
				if custom, ok := jsonvalue.Object(c["custom"]); ok {
					name, _ = jsonvalue.Text(custom["name"])
				}
			}
			if name != "" {
				return map[string]any{"type": "function", "function": map[string]any{"name": name}}
			}
			return "required"
		}
		return jsonvalue.Clone(c)
	}
	return choice
}

// chatToolChoice maps a forced namespace member to the name the model sees.
func (p *toolPlan) chatToolChoice(choice any) any {
	chat := transformToolChoice(choice)
	if m, ok := jsonvalue.Object(chat); ok && m["type"] == "function" {
		if fn, ok := jsonvalue.Object(m["function"]); ok {
			if name, ok := jsonvalue.Text(fn["name"]); ok {
				if mapped, ok := p.memberChatNames[name]; ok {
					name = mapped
				}
				return map[string]any{"type": "function", "function": map[string]any{"name": name}}
			}
		}
	}
	return chat
}
