package responsesbridge

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// Responses API tools and tool_choice into their Chat Completions form (LiteLLM's
// transform_responses_api_tools_to_chat_completion_tools, custom_tools.py and _transform_tool_choice).

const (
	rbNamespaceDescriptionSeparator = "\n\n"
	rbMaxToolNameLength             = 64
	rbToolNameHashLength            = 8
)

// rbNamespaceMember is a function tool that a namespace tool holds.
type rbNamespaceMember struct {
	namespace string
	name      string
}

// rbToolPlan is the Chat Completions form of a request's tools, with the name maps the history and
// the response need.
type rbToolPlan struct {
	chatTools        []map[string]any
	webSearchOptions map[string]any
	customNames      map[string]bool
	// memberChatNames maps a qualified "namespace__name" to the name the model sees.
	memberChatNames map[string]string
	// selfNamedMembers holds namespaces that contain a function of their own name.
	selfNamedMembers map[string]bool
	// returnedMembers maps a name the model may call back to the namespace member it stands for.
	returnedMembers map[string]rbNamespaceMember
}

func rbQualifiedMemberName(namespace, name string) string {
	return namespace + "__" + name
}

// rbTruncateToolName is truncate_tool_name: names over 64 characters keep a 55-character prefix and
// an 8-character hash of the whole name.
func rbTruncateToolName(name string) string {
	if len(name) <= rbMaxToolNameLength {
		return name
	}
	sum := sha256.Sum256([]byte(name))
	prefix := rbMaxToolNameLength - rbToolNameHashLength - 1
	return name[:prefix] + "_" + hex.EncodeToString(sum[:])[:rbToolNameHashLength]
}

func rbChatMemberName(namespace, name string) string {
	return rbTruncateToolName(rbQualifiedMemberName(namespace, name))
}

func rbToolObjects(v any) []map[string]any {
	list, _ := pyvalue.Array(v)
	var out []map[string]any
	for _, t := range list {
		if m, ok := pyvalue.Object(t); ok {
			out = append(out, m)
		}
	}
	return out
}

// rbNamespaceEntries lists (namespace, member) for every function tool inside a namespace tool.
func rbNamespaceEntries(tools []map[string]any) []rbNamespaceMember {
	var out []rbNamespaceMember
	for _, tool := range tools {
		if tool["type"] != "namespace" {
			continue
		}
		ns := pyvalue.TextOr(tool["name"], "")
		for _, member := range rbToolObjects(tool["tools"]) {
			if member["type"] == "function" {
				out = append(out, rbNamespaceMember{ns, pyvalue.TextOr(member["name"], "")})
			}
		}
	}
	return out
}

func rbValidatedAllowedCallers(v any) ([]any, error) {
	if v == nil {
		return nil, nil
	}
	list, ok := pyvalue.Array(v)
	if ok {
		for _, e := range list {
			if _, isStr := e.(string); !isStr {
				ok = false
				break
			}
		}
	}
	if !ok {
		return nil, rbInvalidRequest("allowed_callers must be a list of strings", "")
	}
	return list, nil
}

func rbValidatedDeferLoading(v any) (bool, error) {
	if v == nil {
		return false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, rbInvalidRequest("defer_loading must be a boolean", "")
	}
	return b, nil
}

func rbFunctionChatTool(function map[string]any, allowedCallers []any, deferred bool) map[string]any {
	tool := map[string]any{"type": "function", "function": function}
	if allowedCallers != nil {
		tool["allowed_callers"] = allowedCallers
	}
	if deferred {
		tool["defer_loading"] = true
	}
	return tool
}

func rbCustomToolGrammarSuffix(format any) string {
	f, ok := pyvalue.Object(format)
	if !ok {
		return ""
	}
	definition, _ := pyvalue.Text(f["definition"])
	if definition == "" {
		return ""
	}
	syntax, _ := pyvalue.Text(f["syntax"])
	return "\n\nFormat:\n```" + syntax + "\n" + definition + "\n```"
}

// rbCustomToFunctionTool is convert_custom_tool_to_function_tool: the model fills a single
// "content" string, and the grammar is written into the description.
func rbCustomToFunctionTool(tool map[string]any) (map[string]any, error) {
	name, _ := pyvalue.Text(tool["name"])
	description, _ := pyvalue.Text(tool["description"])
	description += rbCustomToolGrammarSuffix(tool["format"])
	callers, err := rbValidatedAllowedCallers(tool["allowed_callers"])
	if err != nil {
		return nil, err
	}
	deferred, err := rbValidatedDeferLoading(tool["defer_loading"])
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
	return rbFunctionChatTool(function, callers, deferred), nil
}

func rbObjectParameters(v any) map[string]any {
	params, _ := pyvalue.Object(pyvalue.Clone(v))
	if params == nil {
		params = map[string]any{}
	}
	if _, ok := params["type"]; !ok {
		params["type"] = "object"
	}
	return params
}

func rbFunctionToolToChat(tool map[string]any) (map[string]any, error) {
	chat := map[string]any{
		"type": "function",
		"function": map[string]any{
			"name":        pyvalue.TextOr(tool["name"], ""),
			"description": pyvalue.TextOr(tool["description"], ""),
			"parameters":  rbObjectParameters(tool["parameters"]),
			"strict":      pyvalue.Truthy(tool["strict"]),
		},
	}
	if pyvalue.Truthy(tool["cache_control"]) {
		chat["cache_control"] = pyvalue.Clone(tool["cache_control"])
	}
	deferred, err := rbValidatedDeferLoading(tool["defer_loading"])
	if err != nil {
		return nil, err
	}
	if deferred {
		chat["defer_loading"] = true
	}
	callers, err := rbValidatedAllowedCallers(tool["allowed_callers"])
	if err != nil {
		return nil, err
	}
	if len(callers) > 0 {
		chat["allowed_callers"] = callers
	}
	if pyvalue.Truthy(tool["input_examples"]) {
		chat["input_examples"] = pyvalue.Clone(tool["input_examples"])
	}
	if v, ok := tool["eager_input_streaming"]; ok && v != nil {
		chat["eager_input_streaming"] = v
	}
	return chat, nil
}

func rbNamespaceToChat(tool map[string]any) ([]map[string]any, error) {
	ns := pyvalue.TextOr(tool["name"], "")
	nsDescription := pyvalue.TextOr(tool["description"], "")
	var out []map[string]any
	for _, member := range rbToolObjects(tool["tools"]) {
		memberType := member["type"]
		if memberType != "function" && memberType != "custom" {
			continue
		}
		raw := pyvalue.TextOr(member["description"], "")
		description := raw
		switch {
		case nsDescription != "" && raw != "":
			description = nsDescription + rbNamespaceDescriptionSeparator + raw
		case nsDescription != "":
			description = nsDescription
		}
		if memberType == "custom" {
			custom := pyvalue.CloneObject(member)
			custom["description"] = description
			chat, err := rbCustomToFunctionTool(custom)
			if err != nil {
				return nil, err
			}
			out = append(out, chat)
			continue
		}
		function := map[string]any{
			"name":        rbChatMemberName(ns, pyvalue.TextOr(member["name"], "")),
			"description": description,
			"parameters":  rbObjectParameters(member["parameters"]),
			"strict":      pyvalue.Truthy(member["strict"]),
		}
		callers, err := rbValidatedAllowedCallers(member["allowed_callers"])
		if err != nil {
			return nil, err
		}
		deferred, err := rbValidatedDeferLoading(member["defer_loading"])
		if err != nil {
			return nil, err
		}
		out = append(out, rbFunctionChatTool(function, callers, deferred))
	}
	return out, nil
}

// rbPlanTools converts the request's tools. tool_search and MCP tools are left out of this port and
// rejected.
func rbPlanTools(raw any) (*rbToolPlan, error) {
	tools := rbToolObjects(raw)
	plan := &rbToolPlan{
		customNames:      map[string]bool{},
		memberChatNames:  map[string]string{},
		selfNamedMembers: map[string]bool{},
		returnedMembers:  map[string]rbNamespaceMember{},
	}
	entries := rbNamespaceEntries(tools)
	for _, e := range entries {
		plan.memberChatNames[rbQualifiedMemberName(e.namespace, e.name)] = rbChatMemberName(e.namespace, e.name)
		if e.namespace == e.name {
			plan.selfNamedMembers[e.namespace] = true
		}
	}
	if err := rbValidateNamespaceCollisions(tools, plan.memberChatNames); err != nil {
		return nil, err
	}
	topLevel := map[string]bool{}
	for _, tool := range tools {
		if tool["type"] == "function" {
			topLevel[pyvalue.TextOr(tool["name"], "")] = true
		}
	}
	unqualified := map[string]int{}
	for _, e := range entries {
		unqualified[e.name]++
	}
	for _, e := range entries {
		plan.returnedMembers[rbChatMemberName(e.namespace, e.name)] = e
		if unqualified[e.name] == 1 && !topLevel[e.name] {
			if _, taken := plan.returnedMembers[e.name]; !taken {
				plan.returnedMembers[e.name] = e
			}
		}
	}
	for _, tool := range tools {
		switch tool["type"] {
		case "function":
			chat, err := rbFunctionToolToChat(tool)
			if err != nil {
				return nil, err
			}
			plan.chatTools = append(plan.chatTools, chat)
		case "custom":
			plan.customNames[pyvalue.TextOr(tool["name"], "")] = true
			chat, err := rbCustomToFunctionTool(tool)
			if err != nil {
				return nil, err
			}
			plan.chatTools = append(plan.chatTools, chat)
		case "namespace":
			for _, member := range rbToolObjects(tool["tools"]) {
				if member["type"] == "custom" {
					plan.customNames[pyvalue.TextOr(member["name"], "")] = true
				}
			}
			chats, err := rbNamespaceToChat(tool)
			if err != nil {
				return nil, err
			}
			plan.chatTools = append(plan.chatTools, chats...)
		case "web_search", "web_search_preview":
			plan.webSearchOptions = map[string]any{
				"search_context_size": tool["search_context_size"],
				"user_location":       rbTruthyOrNil(tool["user_location"]),
			}
		case "computer_use", "image_generation", "local_shell", "shell":
			// No Chat Completions form: LiteLLM drops them.
		case "mcp":
			return nil, rbExcluded("The mcp tool", "tools")
		case "tool_search":
			return nil, rbExcluded("The tool_search tool", "tools")
		default:
			plan.chatTools = append(plan.chatTools, pyvalue.CloneObject(tool))
		}
	}
	return plan, nil
}

func rbTruthyOrNil(v any) any {
	if pyvalue.Truthy(v) {
		return pyvalue.Clone(v)
	}
	return nil
}

func rbValidateNamespaceCollisions(tools []map[string]any, memberChatNames map[string]string) error {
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
		if name := pyvalue.TextOr(tool["name"], ""); flattened[name] && !slices.Contains(conflicting, name) {
			conflicting = append(conflicting, name)
		}
	}
	if len(conflicting) > 0 {
		slices.Sort(conflicting)
		return rbInvalidRequest("Top-level function names conflict with flattened namespace tools: "+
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
		return rbInvalidRequest("Flattened namespace tools share a name: "+strings.Join(shared, ", "), "tools")
	}
	return nil
}

// rbTransformToolChoice is _transform_tool_choice: a Responses tool_choice in Chat Completions form.
func rbTransformToolChoice(choice any) any {
	switch c := choice.(type) {
	case string:
		return c
	case map[string]any:
		if fn, ok := pyvalue.Object(c["function"]); ok {
			if _, named := pyvalue.Text(fn["name"]); named {
				return pyvalue.Clone(c)
			}
		}
		switch c["type"] {
		case "auto", "none":
			return c["type"]
		case "required", "tool", "any":
			return "required"
		case "function":
			if name, ok := pyvalue.Text(c["name"]); ok && name != "" {
				return map[string]any{"type": "function", "function": map[string]any{"name": name}}
			}
			return "required"
		case "custom":
			name, _ := pyvalue.Text(c["name"])
			if name == "" {
				if custom, ok := pyvalue.Object(c["custom"]); ok {
					name, _ = pyvalue.Text(custom["name"])
				}
			}
			if name != "" {
				return map[string]any{"type": "function", "function": map[string]any{"name": name}}
			}
			return "required"
		}
		return pyvalue.Clone(c)
	}
	return choice
}

// rbChatToolChoice maps a forced namespace member to the name the model sees.
func (p *rbToolPlan) rbChatToolChoice(choice any) any {
	chat := rbTransformToolChoice(choice)
	if m, ok := pyvalue.Object(chat); ok && m["type"] == "function" {
		if fn, ok := pyvalue.Object(m["function"]); ok {
			if name, ok := pyvalue.Text(fn["name"]); ok {
				if mapped, ok := p.memberChatNames[name]; ok {
					name = mapped
				}
				return map[string]any{"type": "function", "function": map[string]any{"name": name}}
			}
		}
	}
	return chat
}
