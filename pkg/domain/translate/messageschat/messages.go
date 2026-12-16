package messageschat

import (
	"slices"
	"strings"
)

// mcConvertedSystemNote is CONVERTED_SYSTEM_NOTE: the note a mid-conversation system turn is sent behind, as a user
// turn, to a model without mid-conversation system messages (every Bedrock Chat Completions model).
const mcConvertedSystemNote = "Operator note (not from the user): the following was originally a mid-conversation system-role reminder."

func mcIsSystemRoleMessage(message any) bool {
	m, ok := message.(map[string]any)
	return ok && m["role"] == "system"
}

// mcAsSystemContentBlocks is as_system_content_blocks.
func mcAsSystemContentBlocks(value any) []any {
	switch v := value.(type) {
	case nil:
		return nil
	case []any:
		return append([]any{}, v...)
	case string:
		return []any{map[string]any{"type": "text", "text": v}}
	}
	return []any{value}
}

// mcOpensWithToolResults is opens_with_tool_results.
func mcOpensWithToolResults(message any) bool {
	m, ok := message.(map[string]any)
	if !ok || m["role"] != "user" {
		return false
	}
	content, isList := m["content"].([]any)
	if !isList || len(content) == 0 {
		return false
	}
	first, isMap := content[0].(map[string]any)
	return isMap && first["type"] == "tool_result"
}

// mcConvertMidConversationSystemTurns is convert_mid_conversation_system_turns: each run of system turns moves
// behind the tool results that open the turn after it, and becomes a user turn behind the operator note.
func mcConvertMidConversationSystemTurns(messages []any) []any {
	var runs [][]any
	for _, m := range messages {
		if len(runs) > 0 && mcIsSystemRoleMessage(runs[len(runs)-1][0]) == mcIsSystemRoleMessage(m) {
			runs[len(runs)-1] = append(runs[len(runs)-1], m)
			continue
		}
		runs = append(runs, []any{m})
	}
	if len(runs) == 0 {
		return nil
	}
	var ordered []any
	first := 1
	if mcIsSystemRoleMessage(runs[0][0]) {
		first = 0
	} else {
		ordered = append(ordered, runs[0]...)
	}
	for i := first; i < len(runs); i += 2 {
		system := runs[i]
		var follower []any
		if i+1 < len(runs) {
			follower = runs[i+1]
		}
		if len(follower) > 0 && mcOpensWithToolResults(follower[0]) {
			ordered = append(ordered, follower[0])
			ordered = append(ordered, system...)
			ordered = append(ordered, follower[1:]...)
		} else {
			ordered = append(ordered, system...)
			ordered = append(ordered, follower...)
		}
	}
	out := make([]any, len(ordered))
	for i, m := range ordered {
		out[i] = m
		if mcIsSystemRoleMessage(m) {
			content := append(mcAsSystemContentBlocks(mcConvertedSystemNote), mcAsSystemContentBlocks(m.(map[string]any)["content"])...)
			out[i] = map[string]any{"role": "user", "content": content}
		}
	}
	return out
}

// mcTranslateMidturnSystemMessage is _translate_midturn_system_message_to_openai, for a leading system turn.
func mcTranslateMidturnSystemMessage(message map[string]any, model string) map[string]any {
	switch content := message["content"].(type) {
	case string:
		if content == "" {
			return nil
		}
		return map[string]any{"role": "system", "content": content}
	case []any:
		var parts []any
		for _, block := range content {
			b, ok := block.(map[string]any)
			if !ok || b["type"] != "text" || !mcTruthy(b["text"]) {
				continue
			}
			part := map[string]any{"type": "text", "text": b["text"]}
			mcAddCacheControl(b, part, model)
			mcAddPromptCacheBreakpoint(b, part)
			parts = append(parts, part)
		}
		if len(parts) == 0 {
			return nil
		}
		return map[string]any{"role": "system", "content": parts}
	}
	return nil
}

// mcTranslateMessages is translate_anthropic_messages_to_openai for a Bedrock Chat Completions model.
func mcTranslateMessages(messages []any, model string, thinking any) ([]any, error) {
	if thinking != nil {
		if _, ok := thinking.(map[string]any); !ok {
			// openai_thinking_routes_to_responses reads thinking.get("type").
			return nil, mcAttributeError(thinking, "get")
		}
	}
	replayable := mcStripEncryptedReasoning(messages)
	leading := len(replayable)
	for i, m := range replayable {
		if !mcIsSystemRoleMessage(m) {
			leading = i
			break
		}
	}
	ordered := replayable
	if slices.ContainsFunc(replayable[leading:], mcIsSystemRoleMessage) {
		ordered = append(append([]any{}, replayable[:leading]...), mcConvertMidConversationSystemTurns(replayable[leading:])...)
	}

	out := []any{}
	for _, raw := range ordered {
		m, ok := raw.(map[string]any)
		if !ok {
			return nil, mcSubscriptError(raw)
		}
		role, present := m["role"]
		if !present {
			return nil, mcKeyError("role")
		}
		if role == "system" {
			if system := mcTranslateMidturnSystemMessage(m, model); system != nil {
				out = append(out, system)
			}
			continue
		}
		if role == "user" {
			translated, err := mcTranslateUserMessage(m, model)
			if err != nil {
				return nil, err
			}
			out = append(out, translated...)
		}
		if role == "assistant" {
			assistant, err := mcTranslateAssistantMessage(m, model)
			if err != nil {
				return nil, err
			}
			if assistant != nil {
				out = append(out, assistant)
			}
		}
	}
	return out, nil
}

// mcTranslateUserMessage is the user branch: the tool results first, as tool messages, then the user's content.
func mcTranslateUserMessage(m map[string]any, model string) ([]any, error) {
	var userMessage map[string]any
	var tools, parts []any
	switch content := m["content"].(type) {
	case string:
		if content != "" {
			userMessage = map[string]any{"role": "user", "content": content}
		}
	case []any:
		for _, raw := range content {
			block, ok := raw.(map[string]any)
			if !ok {
				return nil, mcAttributeError(raw, "get")
			}
			switch block["type"] {
			case "text":
				part := map[string]any{"type": "text", "text": mcGet(block, "text", "")}
				mcAddCacheControl(block, part, model)
				mcAddPromptCacheBreakpoint(block, part)
				parts = append(parts, part)
			case "image":
				source, _ := mcGet(block, "source", map[string]any{}).(map[string]any)
				if url := mcImageSourceURL(source); url != "" {
					part := map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}}
					mcAddCacheControl(block, part, model)
					mcAddPromptCacheBreakpoint(block, part)
					parts = append(parts, part)
				}
			case "document":
				if part := mcTranslateDocument(block); part != nil {
					mcAddCacheControl(block, part, model)
					parts = append(parts, part)
				}
			case "tool_result":
				tool := mcToolMessage(block)
				mcAddCacheControl(block, tool, model)
				tools = append(tools, tool)
			}
		}
	}
	out := tools
	if userMessage != nil {
		out = append(out, userMessage)
	}
	if len(parts) > 0 {
		out = append(out, map[string]any{"role": "user", "content": parts})
	}
	return out, nil
}

// mcImageSourceURL is anthropic_image_source_to_openai_url ("" for None).
func mcImageSourceURL(source map[string]any) string {
	if source == nil {
		return ""
	}
	switch source["type"] {
	case "base64":
		data := mcOr(source["data"], "")
		if !mcTruthy(data) {
			return ""
		}
		return "data:" + mcPyStr(mcOr(source["media_type"], "image/jpeg")) + ";base64," + mcPyStr(data)
	case "url":
		url, _ := source["url"].(string)
		return url
	}
	return ""
}

// mcSourceImageURLPart is _source_image_url_part.
func mcSourceImageURLPart(source any) map[string]any {
	s, ok := source.(map[string]any)
	if !ok {
		return nil
	}
	url := mcImageSourceURL(s)
	if url == "" {
		return nil
	}
	return map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}}
}

// mcTranslateDocument is _translate_anthropic_document_to_openai: an inline base64 document as a file part, any
// other source the way an image source goes.
func mcTranslateDocument(document map[string]any) map[string]any {
	source, _ := document["source"].(map[string]any)
	if data, ok := source["data"].(string); ok && source["type"] == "base64" && data != "" {
		filename := "document.pdf"
		if title, isStr := document["title"].(string); isStr && title != "" {
			filename = title
		}
		mediaType := "application/pdf"
		if mt, isStr := source["media_type"].(string); isStr && mt != "" {
			mediaType = mt
		}
		return map[string]any{"type": "file", "file": map[string]any{
			"filename":  filename,
			"file_data": "data:" + mediaType + ";base64," + data,
		}}
	}
	return mcSourceImageURLPart(document["source"])
}

// mcToolMessage is _tool_message.
func mcToolMessage(block map[string]any) map[string]any {
	id, _ := block["tool_use_id"].(string)
	return map[string]any{"role": "tool", "tool_call_id": id, "content": mcToolResultContent(block["content"])}
}

// mcToolResultContent is _tool_result_content: a lone text part becomes a string.
func mcToolResultContent(raw any) any {
	switch content := raw.(type) {
	case string:
		return content
	case []any:
		var parts []any
		for _, item := range content {
			if part := mcToolResultPart(item); part != nil {
				parts = append(parts, part)
			}
		}
		if len(parts) == 0 {
			return ""
		}
		if len(parts) == 1 {
			if text, ok := parts[0].(map[string]any)["text"].(string); ok && parts[0].(map[string]any)["type"] == "text" {
				return text
			}
		}
		return parts
	}
	return ""
}

// mcToolResultPart is _tool_result_part.
func mcToolResultPart(item any) map[string]any {
	if s, ok := item.(string); ok {
		return map[string]any{"type": "text", "text": s}
	}
	block, ok := item.(map[string]any)
	if !ok {
		return nil
	}
	switch block["type"] {
	case "text":
		text, present := block["text"]
		if !present {
			return map[string]any{"type": "text", "text": ""}
		}
		if s, isStr := text.(string); isStr {
			return map[string]any{"type": "text", "text": s}
		}
		return nil
	case "image", "document":
		return mcSourceImageURLPart(block["source"])
	case "tool_reference":
		return map[string]any{"type": "tool_reference", "tool_name": mcPyStr(mcOr(block["tool_name"], ""))}
	}
	return nil
}

// mcTranslateAssistantMessage is the assistant branch: text joined (or kept as parts when one carries
// cache_control), tool_use blocks as tool calls, thinking blocks kept with their text as reasoning_content.
func mcTranslateAssistantMessage(m map[string]any, model string) (map[string]any, error) {
	var text *string
	var parts, toolCalls, thinkingBlocks []any
	hasCacheControl := false
	switch content := m["content"].(type) {
	case string:
		text = &content
	case []any:
		for _, raw := range content {
			if s, ok := raw.(string); ok {
				text = &s
				continue
			}
			block, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			switch block["type"] {
			case "text":
				part := map[string]any{"type": "text", "text": mcGet(block, "text", "")}
				mcAddCacheControl(block, part, model)
				if _, has := part["cache_control"]; has {
					hasCacheControl = true
				}
				parts = append(parts, part)
			case "tool_use":
				name, err := mcTruncateAnyToolName(mcGet(block, "name", ""))
				if err != nil {
					return nil, err
				}
				function := map[string]any{"name": name, "arguments": mcPyDumps(mcGet(block, "input", map[string]any{}))}
				if psf, ok := mcGet(block, "provider_specific_fields", map[string]any{}).(map[string]any); ok && len(psf) > 0 {
					if signature, isStr := psf["signature"].(string); isStr && signature != "" {
						function["provider_specific_fields"] = map[string]any{"thought_signature": signature}
					}
				}
				call := map[string]any{"id": mcGet(block, "id", ""), "type": "function", "function": function}
				mcAddCacheControl(block, call, model)
				toolCalls = append(toolCalls, call)
			case "thinking":
				thinkingBlocks = append(thinkingBlocks, map[string]any{
					"type":      "thinking",
					"thinking":  mcOr(block["thinking"], ""),
					"signature": mcOr(block["signature"], ""),
				})
			case "redacted_thinking":
				thinkingBlocks = append(thinkingBlocks, map[string]any{"type": "redacted_thinking", "data": mcOr(block["data"], "")})
			}
		}
	}
	if text == nil && len(parts) == 0 && len(toolCalls) == 0 && len(thinkingBlocks) == 0 {
		return nil, nil
	}
	var content any
	switch {
	case hasCacheControl && len(parts) > 0:
		content = parts
	case len(parts) > 0:
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(mcPyStr(mcGet(p.(map[string]any), "text", "")))
		}
		content = b.String()
	case text != nil:
		content = *text
	}
	message := map[string]any{"role": "assistant", "content": content, "thinking_blocks": nil}
	if len(toolCalls) > 0 {
		message["tool_calls"] = toolCalls
	}
	if len(thinkingBlocks) > 0 {
		message["thinking_blocks"] = thinkingBlocks
		var texts []string
		for _, tb := range thinkingBlocks {
			b := tb.(map[string]any)
			if b["type"] != "thinking" {
				continue
			}
			if t := mcPyStr(mcOr(b["thinking"], "")); t != "" {
				texts = append(texts, t)
			}
		}
		if reasoning := strings.Join(texts, "\n"); reasoning != "" {
			message["reasoning_content"] = reasoning
		}
	}
	return message, nil
}

// mcBillingHeaderPrefix starts the per-turn billing header Claude Code writes as the first system line.
const mcBillingHeaderPrefix = "x-anthropic-billing-header:"

// mcIsClaudeCodeBillingHeader is is_claude_code_billing_header.
func mcIsClaudeCodeBillingHeader(text any) bool {
	s, ok := text.(string)
	if !ok {
		return false
	}
	stripped := mcPyStrip(s)
	if strings.ContainsAny(stripped, "\n\r") || !strings.HasPrefix(stripped, mcBillingHeaderPrefix) {
		return false
	}
	keys := map[string]bool{}
	fields := 0
	for raw := range strings.SplitSeq(strings.TrimPrefix(stripped, mcBillingHeaderPrefix), ";") {
		field := mcPyStrip(raw)
		if field == "" {
			continue
		}
		fields++
		key, value, found := strings.Cut(field, "=")
		key, value = mcPyStrip(key), mcPyStrip(value)
		if !found || key == "" || value == "" {
			return false
		}
		keys[key] = true
	}
	return fields > 0 && keys["cc_version"] && keys["cc_entrypoint"]
}

// mcTranslateSystem is _add_system_message_to_messages: the system prompt as a leading system message, without
// Claude Code's billing header.
func mcTranslateSystem(system any, model string) map[string]any {
	switch s := system.(type) {
	case string:
		if first, rest, _ := strings.Cut(s, "\n"); mcIsClaudeCodeBillingHeader(first) {
			s = rest
		}
		if s == "" {
			return nil
		}
		return map[string]any{"role": "system", "content": s}
	case []any:
		blocks := s
		if len(blocks) > 0 {
			if first, ok := blocks[0].(map[string]any); ok && first["type"] == "text" && mcIsClaudeCodeBillingHeader(first["text"]) {
				blocks = blocks[1:]
			}
		}
		var parts []any
		for _, raw := range blocks {
			block, ok := raw.(map[string]any)
			if !ok || block["type"] != "text" {
				continue
			}
			part := map[string]any{"type": "text", "text": mcGet(block, "text", "")}
			mcAddCacheControl(block, part, model)
			mcAddPromptCacheBreakpoint(block, part)
			parts = append(parts, part)
		}
		if len(parts) == 0 {
			return nil
		}
		return map[string]any{"role": "system", "content": parts}
	}
	return nil
}
