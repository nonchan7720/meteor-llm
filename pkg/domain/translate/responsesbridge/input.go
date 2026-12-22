package responsesbridge

import (
	"fmt"
	"maps"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// Responses API instructions and input items into Chat Completions messages (LiteLLM's
// transform_responses_api_input_to_messages and the item converters around it).

var toolOutputItemTypes = map[string]bool{
	"function_call_output": true, "custom_tool_call_output": true, "computer_call_output": true, "tool_result": true,
}

var toolCallItemTypes = map[string]bool{"function_call": true, "custom_tool_call": true}

// checkMessageRoles is missing_role.py plus the role type check: a message item needs a string
// role.
func checkMessageRoles(input any) error {
	items, isList := jsonvalue.Array(input)
	if !isList {
		if m, ok := jsonvalue.Object(input); ok {
			items = []any{m}
		}
	}
	for i, it := range items {
		item, ok := jsonvalue.Object(it)
		if !ok {
			continue
		}
		param := fmt.Sprintf("input[%d].role", i)
		if !isList {
			param = "input.role"
		}
		role, present := item["role"]
		if !jsonvalue.Truthy(role) {
			_, hasContent := item["content"]
			if item["type"] == "message" || (item["type"] == nil && hasContent) {
				return invalidRequest("Missing required parameter: '"+param+"'.", param)
			}
			continue
		}
		if _, isStr := role.(string); present && !isStr {
			return invalidRequest(fmt.Sprintf("Invalid type for '%s': expected a string, got %s",
				param, jsonvalue.JSONType(role)), param)
		}
	}
	return nil
}

// inputToMessages builds the Chat Completions messages of a Responses request, to send to a model.
func inputToMessages(body map[string]any, plan *toolPlan) ([]map[string]any, error) {
	return convertInput(body, plan, false)
}

// convertInput builds the Chat Completions messages of a Responses request. inspect is LiteLLM's
// conversion for callers that only read the messages (replay_reasoning off): a reasoning item stays
// readable text, and tool outputs stay tool messages.
func convertInput(body map[string]any, plan *toolPlan, inspect bool) ([]map[string]any, error) {
	var messages []map[string]any
	if instructions := body["instructions"]; jsonvalue.Truthy(instructions) {
		messages = append(messages, map[string]any{"role": "system", "content": jsonvalue.Clone(instructions)})
	}
	var items []any
	switch in := body["input"].(type) {
	case string:
		return append(messages, map[string]any{"role": "user", "content": in}), nil
	case map[string]any:
		items = []any{in}
	case []any:
		items = in
	}
	converted, err := convertInputItems(items, plan, inspect)
	if err != nil {
		return nil, err
	}
	if inspect {
		return append(messages, converted...), nil
	}
	messages = append(messages, mergeReasoningOnlyMessages(converted)...)
	return unpairedToolOutputsAsUserTurns(messages), nil
}

func convertInputItems(items []any, plan *toolPlan, inspect bool) ([]map[string]any, error) {
	var messages []map[string]any
	seenCallIDs := map[string]bool{}
	for _, it := range items {
		item, ok := jsonvalue.Object(it)
		if !ok {
			continue
		}
		itemType, _ := jsonvalue.Text(item["type"])
		converted, err := convertInputItem(item, plan, inspect)
		if err != nil {
			return nil, err
		}
		if toolCallItemTypes[itemType] {
			if id := jsonvalue.TextOr(item["call_id"], jsonvalue.TextOr(item["id"], "")); id != "" {
				seenCallIDs[id] = true
			}
			if n := len(messages); n > 0 && messages[n-1]["role"] == "assistant" {
				last := messages[n-1]
				for _, msg := range converted {
					calls, _ := jsonvalue.Array(msg["tool_calls"])
					existing, _ := jsonvalue.Array(last["tool_calls"])
					last["tool_calls"] = append(existing, calls...)
				}
				continue
			}
		}
		if toolOutputItemTypes[itemType] {
			messages = append(messages, converted...)
			continue
		}
		if merged, ok := mergedTrailingAssistant(messages, converted, itemType == "web_search_call"); ok {
			messages[len(messages)-1] = merged
			continue
		}
		messages = append(messages, converted...)
	}
	return messages, nil
}

// mergedTrailingAssistant keeps replayed text on the assistant turn that made tool calls (or
// replayed a hosted search), so the tool results still follow the calls.
func mergedTrailingAssistant(messages, converted []map[string]any, hostedSearch bool) (map[string]any, bool) {
	if len(messages) == 0 || len(converted) != 1 {
		return nil, false
	}
	last, next := messages[len(messages)-1], converted[0]
	if last["role"] != "assistant" || next["role"] != "assistant" {
		return nil, false
	}
	if (!jsonvalue.Truthy(last["tool_calls"]) && !hostedSearch) || jsonvalue.Truthy(next["tool_calls"]) {
		return nil, false
	}
	nextContent := next["content"]
	if nextContent == nil {
		return nil, false
	}
	merged := maps.Clone(last)
	prevContent := last["content"]
	if nextStr, isStr := nextContent.(string); isStr && !jsonvalue.Truthy(prevContent) {
		merged["content"] = nextStr
		if cc := firstNonNil(next["cache_control"], last["cache_control"]); cc != nil {
			merged["cache_control"] = cc
		}
		return merged, true
	}
	var blocks []any
	if jsonvalue.Truthy(prevContent) {
		blocks = append(blocks, contentBlocksCarrying(prevContent, last["cache_control"])...)
	}
	blocks = append(blocks, contentBlocksCarrying(nextContent, next["cache_control"])...)
	merged["content"] = blocks
	delete(merged, "cache_control")
	return merged, true
}

func firstNonNil(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

func contentBlocksCarrying(content, cacheControl any) []any {
	var blocks []any
	switch c := content.(type) {
	case string:
		blocks = []any{map[string]any{"type": "text", "text": c}}
	case []any:
		blocks = append(blocks, c...)
	}
	if cacheControl != nil && len(blocks) > 0 {
		if last, ok := jsonvalue.Object(blocks[len(blocks)-1]); ok {
			last = maps.Clone(last)
			last["cache_control"] = cacheControl
			blocks[len(blocks)-1] = last
		}
	}
	return blocks
}

func convertInputItem(item map[string]any, plan *toolPlan, inspect bool) ([]map[string]any, error) {
	itemType, _ := jsonvalue.Text(item["type"])
	switch {
	case itemType == "web_search_call":
		replay := map[string]any{}
		for k, v := range item {
			if v != nil {
				replay[k] = v
			}
		}
		return []map[string]any{{"role": "assistant", "content": "Hosted web search: " + pytext.PydanticJSON(replay)}}, nil
	case toolOutputItemTypes[itemType]:
		msg := map[string]any{
			"role":         "tool",
			"content":      toolOutputToChatContent(item["output"]),
			"tool_call_id": pyStrOrEmpty(item["call_id"]),
		}
		if cc := item["cache_control"]; jsonvalue.Truthy(cc) {
			msg["cache_control"] = jsonvalue.Clone(cc)
		}
		return []map[string]any{msg}, nil
	case toolCallItemTypes[itemType]:
		return []map[string]any{functionCallMessage(item, plan)}, nil
	case inspect && (itemType == "compaction" || itemType == "tool_search_call" || itemType == "tool_search_output"):
		// meteor-llm reads neither when it only inspects the request
		return nil, nil
	case itemType == "compaction":
		return nil, excluded("A compaction input item", "input")
	case itemType == "tool_search_call" || itemType == "tool_search_output":
		return nil, excluded("A tool_search input item", "input")
	case itemType == "reasoning" && inspect:
		return inspectedReasoning(item), nil
	case itemType == "reasoning":
		if msg, ok := reasoningItemMessage(item); ok {
			return []map[string]any{msg}, nil
		}
		return nil, nil
	}
	content, present := item["content"]
	if !present || content == nil {
		return nil, nil
	}
	role := jsonvalue.TextOr(item["role"], "user")
	value := responsesContentToChat(content)
	msg := map[string]any{"role": role, "content": value}
	if cc := item["cache_control"]; jsonvalue.Truthy(cc) {
		if list, isList := value.([]any); isList {
			msg["content"] = contentBlocksCarrying(list, jsonvalue.Clone(cc))
		} else {
			msg["cache_control"] = jsonvalue.Clone(cc)
		}
	}
	return []map[string]any{msg}, nil
}

// inspectedReasoning is a reasoning item as a reader sees it: its content when that has text, else
// its summary's text, else its content, as a message of the item's role (user by default).
func inspectedReasoning(item map[string]any) []map[string]any {
	var text any
	switch {
	case reasoningTextFromContent(item) != "":
		text = item["content"]
	case reasoningTextFromSummary(item) != "":
		text = reasoningTextFromSummary(item)
	default:
		text = item["content"]
	}
	if text == nil {
		return nil
	}
	role := "user"
	if jsonvalue.Truthy(item["role"]) {
		role = pytext.Str(item["role"])
	}
	return []map[string]any{{"role": role, "content": responsesContentToChat(text)}}
}

func pyStrOrEmpty(v any) string {
	if !jsonvalue.Truthy(v) {
		return ""
	}
	return pytext.Str(v)
}

// functionCallMessage turns a function_call or custom_tool_call item into an assistant tool call.
func functionCallMessage(item map[string]any, plan *toolPlan) map[string]any {
	itemType := item["type"]
	arguments := serializeToolArguments(item["arguments"])
	if arguments == "" && itemType == "custom_tool_call" {
		if input := jsonvalue.TextOr(item["input"], ""); input != "" {
			arguments = pytext.Dumps(map[string]any{"content": input})
		}
	}
	rawName := jsonvalue.TextOr(item["name"], "")
	namespace := jsonvalue.TextOr(item["namespace"], "")
	deferredTopLevel := namespace == rawName && !plan.selfNamedMembers[rawName]
	name := rawName
	if namespace != "" && !deferredTopLevel && itemType != "custom_tool_call" {
		name = chatMemberName(namespace, rawName)
	} else if mapped, ok := plan.memberChatNames[rawName]; ok {
		name = mapped
	}
	call := map[string]any{
		"id":       jsonvalue.TextOr(item["call_id"], jsonvalue.TextOr(item["id"], "")),
		"type":     "function",
		"function": map[string]any{"name": name, "arguments": arguments},
		"index":    0,
	}
	if cc := item["cache_control"]; jsonvalue.Truthy(cc) {
		call["cache_control"] = jsonvalue.Clone(cc)
	}
	return map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{call}}
}

// serializeToolArguments is serialize_tool_call_arguments: a JSON string as is, an object encoded.
func serializeToolArguments(v any) string {
	switch a := v.(type) {
	case nil:
		return ""
	case string:
		return a
	}
	return pytext.Dumps(v)
}

// toolOutputToChatContent is tool_output_to_chat_content.
func toolOutputToChatContent(output any) any {
	switch o := output.(type) {
	case nil:
		return ""
	case string:
		return o
	case map[string]any:
		if media := responsesMediaPart(o); media != nil {
			return []any{media}
		}
		return pytext.Dumps(o)
	case []any:
		var blocks []any
		var texts []string
		nonText := false
		for _, p := range o {
			part, ok := jsonvalue.Object(p)
			if !ok {
				continue
			}
			switch part["type"] {
			case "input_text", "output_text", "text":
				if t, ok := jsonvalue.Text(part["text"]); ok {
					texts = append(texts, t)
					if t != "" {
						blocks = append(blocks, map[string]any{"type": "text", "text": t})
					}
				}
			default:
				if media := responsesMediaPart(part); media != nil {
					blocks = append(blocks, media)
					nonText = true
				}
			}
		}
		if nonText {
			return blocks
		}
		joined := strings.Join(texts, "")
		if joined != "" || len(texts) == len(o) {
			return joined
		}
		return pytext.Dumps(o)
	}
	return pytext.Dumps(output)
}

// responsesMediaPart converts an input_image or input_file part; nil for anything else.
func responsesMediaPart(part map[string]any) map[string]any {
	switch part["type"] {
	case "input_image":
		return responsesImagePart(part)
	case "input_file":
		return responsesFilePart(part)
	}
	return nil
}

func responsesImagePart(item map[string]any) map[string]any {
	source := item["image_url"]
	if source == nil {
		source = item["url"]
	}
	fields, isObj := jsonvalue.Object(source)
	url := source
	if isObj {
		url = fields["url"]
	}
	if url == nil {
		url = ""
	}
	format := firstTruthy(fields["format"], fields["mime_type"], fields["content_type"],
		item["format"], item["mime_type"], item["content_type"])
	detail, ok := jsonvalue.Text(firstTruthy(fields["detail"], item["detail"]))
	if !ok {
		detail = "auto"
	}
	imageURL := map[string]any{"url": url, "detail": detail}
	if format != nil {
		imageURL["format"] = format
	}
	part := map[string]any{"type": "image_url", "image_url": imageURL}
	if cc, ok := item["cache_control"]; ok {
		part["cache_control"] = jsonvalue.Clone(cc)
	}
	return part
}

func firstTruthy(values ...any) any {
	for _, v := range values {
		if jsonvalue.Truthy(v) {
			return v
		}
	}
	return nil
}

func responsesFilePart(item map[string]any) map[string]any {
	fields := map[string]any{}
	if nested, ok := jsonvalue.Object(item["file"]); ok {
		maps.Copy(fields, nested)
	}
	for k, v := range item {
		if k != "file" && v != nil {
			fields[k] = v
		}
	}
	file := map[string]any{}
	for _, k := range []string{"file_data", "filename", "detail"} {
		if jsonvalue.Truthy(fields[k]) {
			file[k] = fields[k]
		}
	}
	if id := firstTruthy(fields["file_id"], fields["file_url"]); id != nil {
		file["file_id"] = id
	}
	if format := firstTruthy(fields["format"], fields["mime_type"], fields["content_type"]); format != nil {
		file["format"] = format
	}
	part := map[string]any{"type": "file", "file": file}
	if cc, ok := item["cache_control"]; ok {
		part["cache_control"] = jsonvalue.Clone(cc)
	}
	return part
}

// responsesContentToChat is _transform_responses_api_content_to_chat_completion_content.
func responsesContentToChat(content any) any {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		out := []any{}
		for _, p := range c {
			switch part := p.(type) {
			case string:
				out = append(out, part)
			case map[string]any:
				if converted := responsesPartToChat(part); converted != nil {
					out = append(out, converted)
				}
			}
		}
		return out
	}
	return jsonvalue.Clone(content)
}

func responsesPartToChat(part map[string]any) map[string]any {
	partType, _ := jsonvalue.Text(part["type"])
	switch partType {
	case "input_image":
		return responsesImagePart(part)
	case "input_file":
		return responsesFilePart(part)
	case "input_audio":
		// Anthropic takes no audio; the prompt factory skips the part.
		return map[string]any{"type": "input_audio", "input_audio": jsonvalue.Clone(part["input_audio"])}
	case "refusal":
		if refusal, ok := jsonvalue.Text(part["refusal"]); ok {
			return map[string]any{"type": "text", "text": refusal}
		}
		return nil
	case "encrypted_content":
		if part["encrypted_content"] == nil {
			return nil
		}
		return map[string]any{"type": "text", "text": pytext.Str(part["encrypted_content"])}
	}
	text, present := part["text"]
	if !present || text == nil {
		return nil
	}
	out := map[string]any{"type": chatContentType(partType), "text": text}
	if cc, ok := part["cache_control"]; ok {
		out["cache_control"] = jsonvalue.Clone(cc)
	}
	return out
}

var validChatContentTypes = map[string]bool{
	"text": true, "image_url": true, "input_audio": true, "audio_url": true, "document": true,
	"guarded_text": true, "video_url": true, "file": true, "thinking": true, "redacted_thinking": true,
}

func chatContentType(partType string) string {
	if partType == "" {
		return "text"
	}
	if stripped, ok := strings.CutPrefix(partType, "input_"); ok {
		if validChatContentTypes[stripped] {
			return stripped
		}
		if stripped == "audio" {
			return "input_audio"
		}
		return "text"
	}
	if validChatContentTypes[partType] {
		return partType
	}
	return "text"
}

// unpairedToolOutputsAsUserTurns: a tool output that answers no call of the assistant turn before
// it reaches the model as a user turn carrying its content.
func unpairedToolOutputsAsUserTurns(messages []map[string]any) []map[string]any {
	answerable := map[string]bool{}
	var previous map[string]any
	out := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		if msg["role"] == "tool" && !answerable[jsonvalue.TextOr(msg["tool_call_id"], "")] {
			out = append(out, toolOutputAsUserTurn(msg))
		} else {
			out = append(out, msg)
		}
		if msg["role"] == "assistant" {
			if previous == nil || previous["role"] != "assistant" {
				answerable = map[string]bool{}
			}
			calls, _ := jsonvalue.Array(msg["tool_calls"])
			for _, c := range calls {
				call, _ := jsonvalue.Object(c)
				if id := jsonvalue.TextOr(call["id"], ""); id != "" {
					answerable[id] = true
				}
			}
		}
		previous = msg
	}
	return out
}

func toolOutputAsUserTurn(tool map[string]any) map[string]any {
	content := tool["content"]
	if content == nil {
		content = ""
	}
	if list, ok := jsonvalue.Array(content); ok {
		parts := make([]any, len(list))
		for i, p := range list {
			parts[i] = p
			if part, ok := jsonvalue.Object(p); ok && part["type"] == "tool_reference" {
				if name, ok := jsonvalue.Text(part["tool_name"]); ok {
					parts[i] = map[string]any{"type": "text", "text": "[tool reference: " + name + "]"}
				}
			}
		}
		content = parts
	}
	msg := map[string]any{"role": "user", "content": content}
	if cc := tool["cache_control"]; cc != nil {
		msg["cache_control"] = cc
	}
	return msg
}
