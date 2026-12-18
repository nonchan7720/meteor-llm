package responsesbridge

import (
	"fmt"
	"maps"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// Responses API instructions and input items into Chat Completions messages (LiteLLM's
// transform_responses_api_input_to_messages and the item converters around it).

var rbToolOutputItemTypes = map[string]bool{
	"function_call_output": true, "custom_tool_call_output": true, "computer_call_output": true, "tool_result": true,
}

var rbToolCallItemTypes = map[string]bool{"function_call": true, "custom_tool_call": true}

// rbCheckMessageRoles is missing_role.py plus the role type check: a message item needs a string
// role.
func rbCheckMessageRoles(input any) error {
	items, isList := pyvalue.Array(input)
	if !isList {
		if m, ok := pyvalue.Object(input); ok {
			items = []any{m}
		}
	}
	for i, it := range items {
		item, ok := pyvalue.Object(it)
		if !ok {
			continue
		}
		param := fmt.Sprintf("input[%d].role", i)
		if !isList {
			param = "input.role"
		}
		role, present := item["role"]
		if !pyvalue.Truthy(role) {
			_, hasContent := item["content"]
			if item["type"] == "message" || (item["type"] == nil && hasContent) {
				return rbInvalidRequest("Missing required parameter: '"+param+"'.", param)
			}
			continue
		}
		if _, isStr := role.(string); present && !isStr {
			return rbInvalidRequest(fmt.Sprintf("Invalid type for '%s': expected a string, got %s",
				param, pyvalue.PyTypeName(role)), param)
		}
	}
	return nil
}

// rbInputToMessages builds the Chat Completions messages of a Responses request.
func rbInputToMessages(body map[string]any, plan *rbToolPlan) ([]map[string]any, error) {
	var messages []map[string]any
	if instructions := body["instructions"]; pyvalue.Truthy(instructions) {
		messages = append(messages, map[string]any{"role": "system", "content": pyvalue.Clone(instructions)})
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
	converted, err := rbConvertInputItems(items, plan)
	if err != nil {
		return nil, err
	}
	messages = append(messages, rbMergeReasoningOnlyMessages(converted)...)
	return rbUnpairedToolOutputsAsUserTurns(messages), nil
}

func rbConvertInputItems(items []any, plan *rbToolPlan) ([]map[string]any, error) {
	var messages []map[string]any
	seenCallIDs := map[string]bool{}
	for _, it := range items {
		item, ok := pyvalue.Object(it)
		if !ok {
			continue
		}
		itemType, _ := pyvalue.Text(item["type"])
		converted, err := rbConvertInputItem(item, plan)
		if err != nil {
			return nil, err
		}
		if rbToolCallItemTypes[itemType] {
			if id := pyvalue.TextOr(item["call_id"], pyvalue.TextOr(item["id"], "")); id != "" {
				seenCallIDs[id] = true
			}
			if n := len(messages); n > 0 && messages[n-1]["role"] == "assistant" {
				last := messages[n-1]
				for _, msg := range converted {
					calls, _ := pyvalue.Array(msg["tool_calls"])
					existing, _ := pyvalue.Array(last["tool_calls"])
					last["tool_calls"] = append(existing, calls...)
				}
				continue
			}
		}
		if rbToolOutputItemTypes[itemType] {
			messages = append(messages, converted...)
			continue
		}
		if merged, ok := rbMergedTrailingAssistant(messages, converted, itemType == "web_search_call"); ok {
			messages[len(messages)-1] = merged
			continue
		}
		messages = append(messages, converted...)
	}
	return messages, nil
}

// rbMergedTrailingAssistant keeps replayed text on the assistant turn that made tool calls (or
// replayed a hosted search), so the tool results still follow the calls.
func rbMergedTrailingAssistant(messages, converted []map[string]any, hostedSearch bool) (map[string]any, bool) {
	if len(messages) == 0 || len(converted) != 1 {
		return nil, false
	}
	last, next := messages[len(messages)-1], converted[0]
	if last["role"] != "assistant" || next["role"] != "assistant" {
		return nil, false
	}
	if (!pyvalue.Truthy(last["tool_calls"]) && !hostedSearch) || pyvalue.Truthy(next["tool_calls"]) {
		return nil, false
	}
	nextContent := next["content"]
	if nextContent == nil {
		return nil, false
	}
	merged := maps.Clone(last)
	prevContent := last["content"]
	if nextStr, isStr := nextContent.(string); isStr && !pyvalue.Truthy(prevContent) {
		merged["content"] = nextStr
		if cc := rbFirstNonNil(next["cache_control"], last["cache_control"]); cc != nil {
			merged["cache_control"] = cc
		}
		return merged, true
	}
	var blocks []any
	if pyvalue.Truthy(prevContent) {
		blocks = append(blocks, rbContentBlocksCarrying(prevContent, last["cache_control"])...)
	}
	blocks = append(blocks, rbContentBlocksCarrying(nextContent, next["cache_control"])...)
	merged["content"] = blocks
	delete(merged, "cache_control")
	return merged, true
}

func rbFirstNonNil(values ...any) any {
	for _, v := range values {
		if v != nil {
			return v
		}
	}
	return nil
}

func rbContentBlocksCarrying(content, cacheControl any) []any {
	var blocks []any
	switch c := content.(type) {
	case string:
		blocks = []any{map[string]any{"type": "text", "text": c}}
	case []any:
		blocks = append(blocks, c...)
	}
	if cacheControl != nil && len(blocks) > 0 {
		if last, ok := pyvalue.Object(blocks[len(blocks)-1]); ok {
			last = maps.Clone(last)
			last["cache_control"] = cacheControl
			blocks[len(blocks)-1] = last
		}
	}
	return blocks
}

func rbConvertInputItem(item map[string]any, plan *rbToolPlan) ([]map[string]any, error) {
	itemType, _ := pyvalue.Text(item["type"])
	switch {
	case itemType == "web_search_call":
		replay := map[string]any{}
		for k, v := range item {
			if v != nil {
				replay[k] = v
			}
		}
		return []map[string]any{{"role": "assistant", "content": "Hosted web search: " + pyvalue.PydanticJSON(replay)}}, nil
	case rbToolOutputItemTypes[itemType]:
		msg := map[string]any{
			"role":         "tool",
			"content":      rbToolOutputToChatContent(item["output"]),
			"tool_call_id": rbPyStrOrEmpty(item["call_id"]),
		}
		if cc := item["cache_control"]; pyvalue.Truthy(cc) {
			msg["cache_control"] = pyvalue.Clone(cc)
		}
		return []map[string]any{msg}, nil
	case rbToolCallItemTypes[itemType]:
		return []map[string]any{rbFunctionCallMessage(item, plan)}, nil
	case itemType == "compaction":
		return nil, rbExcluded("A compaction input item", "input")
	case itemType == "tool_search_call" || itemType == "tool_search_output":
		return nil, rbExcluded("A tool_search input item", "input")
	case itemType == "reasoning":
		if msg, ok := rbReasoningItemMessage(item); ok {
			return []map[string]any{msg}, nil
		}
		return nil, nil
	}
	content, present := item["content"]
	if !present || content == nil {
		return nil, nil
	}
	role := pyvalue.TextOr(item["role"], "user")
	value := rbResponsesContentToChat(content)
	msg := map[string]any{"role": role, "content": value}
	if cc := item["cache_control"]; pyvalue.Truthy(cc) {
		if list, isList := value.([]any); isList {
			msg["content"] = rbContentBlocksCarrying(list, pyvalue.Clone(cc))
		} else {
			msg["cache_control"] = pyvalue.Clone(cc)
		}
	}
	return []map[string]any{msg}, nil
}

func rbPyStrOrEmpty(v any) string {
	if !pyvalue.Truthy(v) {
		return ""
	}
	return pyvalue.PyStr(v)
}

// rbFunctionCallMessage turns a function_call or custom_tool_call item into an assistant tool call.
func rbFunctionCallMessage(item map[string]any, plan *rbToolPlan) map[string]any {
	itemType := item["type"]
	arguments := rbSerializeToolArguments(item["arguments"])
	if arguments == "" && itemType == "custom_tool_call" {
		if input := pyvalue.TextOr(item["input"], ""); input != "" {
			arguments = pyvalue.PyDumps(map[string]any{"content": input})
		}
	}
	rawName := pyvalue.TextOr(item["name"], "")
	namespace := pyvalue.TextOr(item["namespace"], "")
	deferredTopLevel := namespace == rawName && !plan.selfNamedMembers[rawName]
	name := rawName
	if namespace != "" && !deferredTopLevel && itemType != "custom_tool_call" {
		name = rbChatMemberName(namespace, rawName)
	} else if mapped, ok := plan.memberChatNames[rawName]; ok {
		name = mapped
	}
	call := map[string]any{
		"id":       pyvalue.TextOr(item["call_id"], pyvalue.TextOr(item["id"], "")),
		"type":     "function",
		"function": map[string]any{"name": name, "arguments": arguments},
		"index":    0,
	}
	if cc := item["cache_control"]; pyvalue.Truthy(cc) {
		call["cache_control"] = pyvalue.Clone(cc)
	}
	return map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{call}}
}

// rbSerializeToolArguments is serialize_tool_call_arguments: a JSON string as is, an object encoded.
func rbSerializeToolArguments(v any) string {
	switch a := v.(type) {
	case nil:
		return ""
	case string:
		return a
	}
	return pyvalue.PyDumps(v)
}

// rbToolOutputToChatContent is tool_output_to_chat_content.
func rbToolOutputToChatContent(output any) any {
	switch o := output.(type) {
	case nil:
		return ""
	case string:
		return o
	case map[string]any:
		if media := rbResponsesMediaPart(o); media != nil {
			return []any{media}
		}
		return pyvalue.PyDumps(o)
	case []any:
		var blocks []any
		var texts []string
		nonText := false
		for _, p := range o {
			part, ok := pyvalue.Object(p)
			if !ok {
				continue
			}
			switch part["type"] {
			case "input_text", "output_text", "text":
				if t, ok := pyvalue.Text(part["text"]); ok {
					texts = append(texts, t)
					if t != "" {
						blocks = append(blocks, map[string]any{"type": "text", "text": t})
					}
				}
			default:
				if media := rbResponsesMediaPart(part); media != nil {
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
		return pyvalue.PyDumps(o)
	}
	return pyvalue.PyDumps(output)
}

// rbResponsesMediaPart converts an input_image or input_file part; nil for anything else.
func rbResponsesMediaPart(part map[string]any) map[string]any {
	switch part["type"] {
	case "input_image":
		return rbResponsesImagePart(part)
	case "input_file":
		return rbResponsesFilePart(part)
	}
	return nil
}

func rbResponsesImagePart(item map[string]any) map[string]any {
	source := item["image_url"]
	if source == nil {
		source = item["url"]
	}
	fields, isObj := pyvalue.Object(source)
	url := source
	if isObj {
		url = fields["url"]
	}
	if url == nil {
		url = ""
	}
	format := rbFirstTruthy(fields["format"], fields["mime_type"], fields["content_type"],
		item["format"], item["mime_type"], item["content_type"])
	detail, ok := pyvalue.Text(rbFirstTruthy(fields["detail"], item["detail"]))
	if !ok {
		detail = "auto"
	}
	imageURL := map[string]any{"url": url, "detail": detail}
	if format != nil {
		imageURL["format"] = format
	}
	part := map[string]any{"type": "image_url", "image_url": imageURL}
	if cc, ok := item["cache_control"]; ok {
		part["cache_control"] = pyvalue.Clone(cc)
	}
	return part
}

func rbFirstTruthy(values ...any) any {
	for _, v := range values {
		if pyvalue.Truthy(v) {
			return v
		}
	}
	return nil
}

func rbResponsesFilePart(item map[string]any) map[string]any {
	fields := map[string]any{}
	if nested, ok := pyvalue.Object(item["file"]); ok {
		maps.Copy(fields, nested)
	}
	for k, v := range item {
		if k != "file" && v != nil {
			fields[k] = v
		}
	}
	file := map[string]any{}
	for _, k := range []string{"file_data", "filename", "detail"} {
		if pyvalue.Truthy(fields[k]) {
			file[k] = fields[k]
		}
	}
	if id := rbFirstTruthy(fields["file_id"], fields["file_url"]); id != nil {
		file["file_id"] = id
	}
	if format := rbFirstTruthy(fields["format"], fields["mime_type"], fields["content_type"]); format != nil {
		file["format"] = format
	}
	part := map[string]any{"type": "file", "file": file}
	if cc, ok := item["cache_control"]; ok {
		part["cache_control"] = pyvalue.Clone(cc)
	}
	return part
}

// rbResponsesContentToChat is _transform_responses_api_content_to_chat_completion_content.
func rbResponsesContentToChat(content any) any {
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
				if converted := rbResponsesPartToChat(part); converted != nil {
					out = append(out, converted)
				}
			}
		}
		return out
	}
	return pyvalue.Clone(content)
}

func rbResponsesPartToChat(part map[string]any) map[string]any {
	partType, _ := pyvalue.Text(part["type"])
	switch partType {
	case "input_image":
		return rbResponsesImagePart(part)
	case "input_file":
		return rbResponsesFilePart(part)
	case "input_audio":
		// Anthropic takes no audio; the prompt factory skips the part.
		return map[string]any{"type": "input_audio", "input_audio": pyvalue.Clone(part["input_audio"])}
	case "refusal":
		if refusal, ok := pyvalue.Text(part["refusal"]); ok {
			return map[string]any{"type": "text", "text": refusal}
		}
		return nil
	case "encrypted_content":
		if part["encrypted_content"] == nil {
			return nil
		}
		return map[string]any{"type": "text", "text": pyvalue.PyStr(part["encrypted_content"])}
	}
	text, present := part["text"]
	if !present || text == nil {
		return nil
	}
	out := map[string]any{"type": rbChatContentType(partType), "text": text}
	if cc, ok := part["cache_control"]; ok {
		out["cache_control"] = pyvalue.Clone(cc)
	}
	return out
}

var rbValidChatContentTypes = map[string]bool{
	"text": true, "image_url": true, "input_audio": true, "audio_url": true, "document": true,
	"guarded_text": true, "video_url": true, "file": true, "thinking": true, "redacted_thinking": true,
}

func rbChatContentType(partType string) string {
	if partType == "" {
		return "text"
	}
	if stripped, ok := strings.CutPrefix(partType, "input_"); ok {
		if rbValidChatContentTypes[stripped] {
			return stripped
		}
		if stripped == "audio" {
			return "input_audio"
		}
		return "text"
	}
	if rbValidChatContentTypes[partType] {
		return partType
	}
	return "text"
}

// rbUnpairedToolOutputsAsUserTurns: a tool output that answers no call of the assistant turn before
// it reaches the model as a user turn carrying its content.
func rbUnpairedToolOutputsAsUserTurns(messages []map[string]any) []map[string]any {
	answerable := map[string]bool{}
	var previous map[string]any
	out := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		if msg["role"] == "tool" && !answerable[pyvalue.TextOr(msg["tool_call_id"], "")] {
			out = append(out, rbToolOutputAsUserTurn(msg))
		} else {
			out = append(out, msg)
		}
		if msg["role"] == "assistant" {
			if previous == nil || previous["role"] != "assistant" {
				answerable = map[string]bool{}
			}
			calls, _ := pyvalue.Array(msg["tool_calls"])
			for _, c := range calls {
				call, _ := pyvalue.Object(c)
				if id := pyvalue.TextOr(call["id"], ""); id != "" {
					answerable[id] = true
				}
			}
		}
		previous = msg
	}
	return out
}

func rbToolOutputAsUserTurn(tool map[string]any) map[string]any {
	content := tool["content"]
	if content == nil {
		content = ""
	}
	if list, ok := pyvalue.Array(content); ok {
		parts := make([]any, len(list))
		for i, p := range list {
			parts[i] = p
			if part, ok := pyvalue.Object(p); ok && part["type"] == "tool_reference" {
				if name, ok := pyvalue.Text(part["tool_name"]); ok {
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
