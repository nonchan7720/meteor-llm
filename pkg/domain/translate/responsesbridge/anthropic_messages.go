package responsesbridge

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// Chat Completions messages into Anthropic Messages turns (LiteLLM's anthropic_messages_pt and the
// converters it calls): consecutive user and tool messages merge into one user turn, consecutive
// assistant messages into one assistant turn.

const (
	rbServerToolUsePrefix   = "srvtoolu_"
	rbEmptyTextPlaceholder  = "[System: Empty message content sanitised to satisfy protocol]"
	rbToolUseIDFallback     = "tool_use_id"
	rbToolNameMaxLength     = 128
	rbNoMessagesErrorPrefix = "Anthropic requires at least one non-system message. Either provide one, or set " +
		"`litellm.modify_params = True` // `litellm_settings::modify_params: True` to add the dummy user message - "
)

var (
	rbInvalidToolUseIDChars = regexp.MustCompile(`[^a-zA-Z0-9_-]`)
	rbDataURIMediaType      = regexp.MustCompile(`^data:([^;,]+)`)
)

func rbSanitizeToolUseID(id string) string {
	if s := rbInvalidToolUseIDChars.ReplaceAllString(id, "_"); s != "" {
		return s
	}
	return rbToolUseIDFallback
}

func rbIsPDFMediaType(mediaType string) bool {
	bare, _, _ := strings.Cut(mediaType, ";")
	switch strings.ToLower(strings.TrimSpace(bare)) {
	case "application/pdf", "application/x-pdf":
		return true
	}
	return false
}

// rbImageSource is convert_to_anthropic_image_obj for a data URI.
func rbImageSource(url string, format string) (mediaType, data string, err error) {
	_, after, found := strings.Cut(url, "data:")
	if found {
		var ok bool
		mediaType, data, ok = strings.Cut(after, ";base64,")
		if ok && !strings.Contains(data, ";base64,") {
			if format != "" {
				mediaType = format
			} else {
				mediaType = strings.ReplaceAll(mediaType, `\/`, "/")
			}
			return mediaType, data, nil
		}
	}
	return "", "", rbInvalidRequest(`Image url not in expected format. Example Expected input - "image_url": `+
		`"data:image/jpeg;base64,{base64_image}". Supported formats - ['image/jpeg', 'image/png', 'image/gif', `+
		`'image/webp'].`, "input")
}

// rbBase64Block is anthropic_content_element_factory.
func rbBase64Block(mediaType, data string) map[string]any {
	if rbIsPDFMediaType(mediaType) {
		return map[string]any{"type": "document", "source": map[string]any{
			"type": "base64", "media_type": "application/pdf", "data": data,
		}}
	}
	return map[string]any{"type": "image", "source": map[string]any{
		"type": "base64", "media_type": mediaType, "data": data,
	}}
}

// rbImageBlock is create_anthropic_image_param. A URL source is sent for http(s) links (LiteLLM
// downloads http:// links first; this port does not fetch anything).
func rbImageBlock(imageURL any) (map[string]any, error) {
	url, format := "", ""
	if s, ok := imageURL.(string); ok {
		url = s
	} else if m, ok := pyvalue.Object(imageURL); ok {
		url, _ = pyvalue.Text(m["url"])
		format, _ = pyvalue.Text(m["format"])
	}
	if strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://") {
		source := map[string]any{"type": "url", "url": url}
		if format != "" && rbIsPDFMediaType(format) {
			return map[string]any{"type": "document", "source": source}, nil
		}
		return map[string]any{"type": "image", "source": source}, nil
	}
	mediaType, data, err := rbImageSource(url, format)
	if err != nil {
		return nil, err
	}
	return rbBase64Block(mediaType, data), nil
}

// rbFileBlock is anthropic_process_openai_file_message.
func rbFileBlock(part map[string]any) (map[string]any, error) {
	file, ok := pyvalue.Object(part["file"])
	if !ok {
		return nil, rbInvalidRequest("Content block has type='file' but is missing the required 'file' field", "input")
	}
	format, _ := pyvalue.Text(file["format"])
	if data, ok := pyvalue.Text(file["file_data"]); ok && data != "" {
		if strings.HasPrefix(data, "http") {
			return map[string]any{"type": "document", "source": map[string]any{"type": "url", "url": data}}, nil
		}
		mediaType, payload, err := rbImageSource(data, format)
		if err != nil {
			return nil, err
		}
		return map[string]any{"type": "document", "source": map[string]any{
			"type": "base64", "media_type": mediaType, "data": payload,
		}}, nil
	}
	fileID, _ := pyvalue.Text(file["file_id"])
	if fileID == "" {
		return nil, rbInvalidRequest("Either file_data or file_id must be present in the file message: "+pyvalue.PyRepr(part), "input")
	}
	switch {
	case format == "application/pdf" || format == "text/plain":
		return map[string]any{"type": "document", "source": map[string]any{"type": "file", "file_id": fileID}}, nil
	case format == "image/jpeg" || format == "image/png" || format == "image/gif" || format == "image/webp":
		return map[string]any{"type": "image", "source": map[string]any{"type": "file", "file_id": fileID}}, nil
	case format == "" && strings.HasPrefix(fileID, "http"):
		return map[string]any{"type": "document", "source": map[string]any{"type": "url", "url": fileID}}, nil
	}
	return map[string]any{"type": "container_upload", "file_id": fileID}, nil
}

// rbWithCacheControl is add_cache_control_to_content: a dict cache_control on the source carries over.
func rbWithCacheControl(block map[string]any, source map[string]any) map[string]any {
	if cc, ok := pyvalue.Object(source["cache_control"]); ok {
		block["cache_control"] = pyvalue.Clone(cc)
	}
	return block
}

// rbToolResultBlock is convert_to_anthropic_tool_result.
func rbToolResultBlock(msg map[string]any) (map[string]any, error) {
	var content any = ""
	switch c := msg["content"].(type) {
	case string:
		content = c
	case []any:
		list := []any{}
		for _, p := range c {
			part, ok := pyvalue.Object(p)
			if !ok {
				continue
			}
			switch part["type"] {
			case "text":
				block := map[string]any{"type": "text", "text": part["text"]}
				if cc := part["cache_control"]; cc != nil {
					block["cache_control"] = pyvalue.Clone(cc)
				}
				list = append(list, block)
			case "image_url":
				url := part["image_url"]
				if m, ok := pyvalue.Object(url); ok {
					url = m["url"]
				}
				var block map[string]any
				var err error
				if s, ok := url.(string); ok && rbIsDocumentDataURI(s) {
					block, err = rbFileBlock(map[string]any{"type": "file", "file": map[string]any{"file_data": s}})
				} else {
					block, err = rbImageBlock(part["image_url"])
				}
				if err != nil {
					return nil, err
				}
				list = append(list, rbWithCacheControl(block, part))
			case "tool_reference":
				list = append(list, map[string]any{"type": "tool_reference", "tool_name": part["tool_name"]})
			case "file":
				block, err := rbFileBlock(part)
				if err != nil {
					return nil, err
				}
				list = append(list, rbWithCacheControl(block, part))
			}
		}
		content = list
	}
	result := map[string]any{
		"type":        "tool_result",
		"tool_use_id": rbSanitizeToolUseID(pyvalue.TextOr(msg["tool_call_id"], "")),
		"content":     content,
	}
	if cc := msg["cache_control"]; cc != nil {
		result["cache_control"] = pyvalue.Clone(cc)
	}
	return result, nil
}

func rbIsDocumentDataURI(url string) bool {
	m := rbDataURIMediaType.FindStringSubmatch(url)
	return m != nil && (m[1] == "application/pdf" || m[1] == "text/plain")
}

// rbIsEmptyTextBlock: a text block whose text is missing, not a string, or blank.
func rbIsEmptyTextBlock(v any) bool {
	block, ok := pyvalue.Object(v)
	if !ok || block["type"] != "text" {
		return false
	}
	text, isStr := block["text"].(string)
	return !isStr || strings.TrimSpace(text) == ""
}

// rbSanitizeEmptyText is _sanitize_empty_text_content: empty user or assistant text becomes a
// placeholder, or is dropped from an assistant turn that carries something else.
func rbSanitizeEmptyText(msg map[string]any) map[string]any {
	if msg["role"] != "user" && msg["role"] != "assistant" {
		return msg
	}
	content := msg["content"]
	str, isStr := content.(string)
	list, isList := content.([]any)
	empty := isStr && strings.TrimSpace(str) == ""
	for _, b := range list {
		empty = empty || rbIsEmptyTextBlock(b)
	}
	if !empty {
		return msg
	}
	dropEmpty := msg["role"] == "assistant" && rbCarriesNonText(msg)
	out := pyvalue.CloneObject(msg)
	switch {
	case isStr && dropEmpty:
		out["content"] = nil
	case isStr:
		out["content"] = rbEmptyTextPlaceholder
	case isList && dropEmpty:
		kept := []any{}
		for _, b := range list {
			if !rbIsEmptyTextBlock(b) {
				kept = append(kept, b)
			}
		}
		out["content"] = kept
	default:
		rewritten := make([]any, len(list))
		for i, b := range list {
			rewritten[i] = b
			if rbIsEmptyTextBlock(b) {
				block, _ := pyvalue.Object(b)
				block = pyvalue.CloneObject(block)
				block["text"] = rbEmptyTextPlaceholder
				rewritten[i] = block
			}
		}
		out["content"] = rewritten
	}
	return out
}

func rbCarriesNonText(msg map[string]any) bool {
	calls, _ := pyvalue.Array(msg["tool_calls"])
	for _, c := range calls {
		if call, ok := pyvalue.Object(c); ok && call["type"] == "function" {
			return true
		}
	}
	list, _ := pyvalue.Array(msg["content"])
	for _, b := range list {
		block, ok := pyvalue.Object(b)
		if !ok {
			continue
		}
		blockType, _ := pyvalue.Text(block["type"])
		switch {
		case blockType == "thinking" || blockType == "redacted_thinking":
			if rbVerifiableThinkingBlock(block) {
				return true
			}
		case blockType == "server_tool_use" || strings.HasSuffix(blockType, "_tool_result"):
			return true
		}
	}
	return false
}

func rbEmptyTextPlaceholderFor(msg map[string]any) map[string]any {
	return rbWithCacheControl(map[string]any{"type": "text", "text": rbEmptyTextPlaceholder}, msg)
}

// rbUserContentBlocks converts one user message's content.
func rbUserContentBlocks(msg map[string]any, toolResultFollows bool) ([]any, error) {
	var out []any
	switch content := msg["content"].(type) {
	case string:
		if content != "" {
			return []any{rbWithCacheControl(map[string]any{"type": "text", "text": content}, msg)}, nil
		}
	case []any:
		if len(content) == 0 {
			break
		}
		for _, p := range content {
			part, ok := pyvalue.Object(p)
			if !ok {
				continue
			}
			switch part["type"] {
			case "image_url":
				block, err := rbImageBlock(part["image_url"])
				if err != nil {
					return nil, err
				}
				out = append(out, rbWithCacheControl(block, part))
			case "text":
				out = append(out, rbWithCacheControl(map[string]any{"type": "text", "text": part["text"]}, part))
			case "document":
				out = append(out, rbWithCacheControl(pyvalue.CloneObject(part), part))
			case "file":
				block, err := rbFileBlock(part)
				if err != nil {
					return nil, err
				}
				out = append(out, rbWithCacheControl(block, part))
			}
		}
		return out, nil
	}
	// No content: a cache breakpoint on it keeps a placeholder unless a tool result follows.
	if !toolResultFollows && pyvalue.Truthy(msg["cache_control"]) {
		return []any{rbEmptyTextPlaceholderFor(msg)}, nil
	}
	return nil, nil
}

// rbParseToolArguments is parse_tool_call_arguments_object: empty arguments are {}, truncated JSON
// is repaired by closing its brackets, and a JSON string holding an object is unwrapped.
func rbParseToolArguments(arguments any, toolName string) (any, error) {
	s, _ := arguments.(string)
	if strings.TrimSpace(s) == "" {
		return map[string]any{}, nil
	}
	parsed, err := rbDecodeJSON(s)
	if err != nil {
		repaired, ok := rbRepairJSON(s)
		if !ok {
			return nil, rbInvalidRequest("Failed to parse tool call arguments for tool '"+toolName+
				"' (Anthropic tool invoke). Error: "+err.Error()+". Arguments: "+s, "input")
		}
		parsed = repaired
	}
	if inner, isStr := parsed.(string); isStr {
		if decoded, err := rbDecodeJSON(inner); err == nil {
			if obj, ok := pyvalue.Object(decoded); ok {
				return obj, nil
			}
		}
	}
	return parsed, nil
}

// rbDecodeJSON decodes exactly one JSON value, numbers as json.Number.
func rbDecodeJSON(s string) (any, error) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err == nil {
		return nil, errors.New("extra data after the JSON value")
	}
	return v, nil
}

// rbRepairJSON is _attempt_json_repair.
func rbRepairJSON(s string) (any, bool) {
	stripped := strings.TrimRight(s, " \t\n\r\f\v")
	if stripped == "" {
		return nil, false
	}
	var closers []byte
	inString, escaped := false, false
	for i := 0; i < len(stripped); i++ {
		ch := stripped[i]
		if escaped {
			escaped = false
			continue
		}
		switch {
		case ch == '\\':
			if inString {
				escaped = true
			}
		case ch == '"':
			inString = !inString
		case inString:
		case ch == '{':
			closers = append(closers, '}')
		case ch == '[':
			closers = append(closers, ']')
		case ch == '}' || ch == ']':
			if n := len(closers); n > 0 && closers[n-1] == ch {
				closers = closers[:n-1]
			}
		}
	}
	if len(closers) == 0 {
		return nil, false
	}
	candidate := []byte(strings.TrimRight(stripped, ","))
	for _, closer := range slices.Backward(closers) {
		candidate = append(candidate, closer)
	}
	v, err := rbDecodeJSON(string(candidate))
	return v, err == nil
}

// rbToolInvokeBlocks is convert_to_anthropic_tool_invoke without server tool results: a srvtoolu_
// call the client did not answer is replayed as server_tool_use, every other call as tool_use.
func rbToolInvokeBlocks(calls []any, answered map[string]bool) ([]map[string]any, error) {
	var out []map[string]any
	for _, c := range calls {
		call, ok := pyvalue.Object(c)
		if !ok || call["type"] != "function" {
			continue
		}
		id, _ := pyvalue.Text(call["id"])
		function, _ := pyvalue.Object(call["function"])
		name, _ := pyvalue.Text(function["name"])
		input, err := rbParseToolArguments(function["arguments"], name)
		if err != nil {
			return nil, err
		}
		if strings.HasPrefix(id, rbServerToolUsePrefix) && !answered[id] {
			out = append(out, map[string]any{"type": "server_tool_use", "id": id, "name": name, "input": input})
			continue
		}
		block := map[string]any{"type": "tool_use", "id": rbSanitizeToolUseID(id), "name": name, "input": input}
		out = append(out, rbWithCacheControl(block, call))
	}
	return out, nil
}

// rbPausedTurnReplay is _paused_turn_replay: a turn that ends in server tool calls that never ran
// (no client tool call beside them) keeps only its last one, and only as the final message; its
// thinking is not replayed.
func rbPausedTurnReplay(invokes []map[string]any, thinking []any, final bool) ([]map[string]any, []any) {
	var unrun []string
	for _, b := range invokes {
		if b["type"] == "tool_use" {
			return invokes, thinking
		}
		if b["type"] == "server_tool_use" {
			unrun = append(unrun, pyvalue.TextOr(b["id"], ""))
		}
	}
	if len(unrun) == 0 {
		return invokes, thinking
	}
	keep := ""
	if final {
		keep = unrun[len(unrun)-1]
	}
	var kept []map[string]any
	for _, b := range invokes {
		if b["type"] != "server_tool_use" || (final && pyvalue.TextOr(b["id"], "") == keep) {
			kept = append(kept, b)
		}
	}
	return kept, nil
}

// rbReplayableThinking is _replayable_thinking_blocks: blocks Anthropic can verify, without the
// stream-only index key.
func rbReplayableThinking(v any) []any {
	blocks, _ := pyvalue.Array(v)
	var out []any
	for _, b := range blocks {
		block, ok := pyvalue.Object(b)
		if !ok || !rbVerifiableThinkingBlock(block) {
			continue
		}
		block = pyvalue.CloneObject(block)
		delete(block, "index")
		out = append(out, block)
	}
	return out
}

// rbThinkingIdentity is _thinking_identity; ok is false for anything but a thinking block.
func rbThinkingIdentity(v any) (string, bool) {
	block, ok := pyvalue.Object(v)
	if !ok {
		return "", false
	}
	switch block["type"] {
	case "redacted_thinking":
		if data, ok := pyvalue.Text(block["data"]); ok {
			return "redacted\x00" + data, true
		}
	case "thinking":
		if sig, ok := pyvalue.Text(block["signature"]); ok && sig != "" {
			return "signed\x00" + sig, true
		}
	default:
		return "", false
	}
	return "unsigned\x00" + pyvalue.PyDumpsCompact([]any{block["type"], block["thinking"], block["signature"]}), true
}

func rbWithoutRepeatedThinking(blocks []any) []any {
	seen := map[string]bool{}
	out := make([]any, 0, len(blocks))
	for _, b := range blocks {
		if id, ok := rbThinkingIdentity(b); ok {
			if seen[id] {
				continue
			}
			seen[id] = true
		}
		out = append(out, b)
	}
	return out
}

// rbAssistantTurnBlocks converts one assistant message, deduplicating tool ids across the run.
func rbAssistantTurnBlocks(msg map[string]any, answered, uniqueIDs map[string]bool, final bool) ([]any, error) {
	var out []any
	add := func(block map[string]any) {
		if id, ok := pyvalue.Text(block["id"]); ok && id != "" {
			if uniqueIDs[id] {
				return
			}
			uniqueIDs[id] = true
		}
		out = append(out, block)
	}
	hasThinking := msg["thinking_blocks"] != nil
	thinking := rbReplayableThinking(msg["thinking_blocks"])
	calls, _ := pyvalue.Array(msg["tool_calls"])
	invokes, err := rbToolInvokeBlocks(calls, answered)
	if err != nil {
		return nil, err
	}
	serverCalls := false
	for _, c := range calls {
		call, _ := pyvalue.Object(c)
		if id, _ := pyvalue.Text(call["id"]); strings.HasPrefix(id, rbServerToolUsePrefix) {
			serverCalls = true
		}
	}
	invokes, thinking = rbPausedTurnReplay(invokes, thinking, final)
	list, isList := msg["content"].([]any)
	text, _ := msg["content"].(string)

	if hasThinking && serverCalls && !isList {
		// Interleaved mode with no server tool results to pair: thinking, text, then the client tool
		// calls, and the paused server call last.
		out = append(out, thinking...)
		if text != "" {
			out = append(out, rbWithCacheControl(map[string]any{"type": "text", "text": text}, msg))
		}
		for _, b := range invokes {
			if b["type"] == "tool_use" {
				add(b)
			}
		}
		for _, b := range invokes {
			if b["type"] != "tool_use" {
				add(b)
			}
		}
		return out, nil
	}
	if isList {
		for _, item := range append(append([]any{}, thinking...), list...) {
			part, ok := pyvalue.Object(item)
			if !ok {
				continue
			}
			partType, _ := pyvalue.Text(part["type"])
			switch {
			case partType == "thinking" || partType == "redacted_thinking":
				out = append(out, rbReplayableThinking([]any{part})...)
			case partType == "text":
				if t, _ := pyvalue.Text(part["text"]); t != "" {
					out = append(out, rbWithCacheControl(map[string]any{"type": "text", "text": t}, part))
				}
			case partType == "server_tool_use" || strings.HasSuffix(partType, "_tool_result"):
				out = append(out, part)
			}
		}
	} else {
		out = append(out, thinking...)
		if text != "" {
			out = append(out, rbWithCacheControl(map[string]any{"type": "text", "text": text}, msg))
		}
	}
	for _, b := range invokes {
		add(b)
	}
	return out, nil
}

// rbAnthropicMessages is anthropic_messages_pt for the conversation after the leading system run.
func rbAnthropicMessages(messages []map[string]any) ([]any, error) {
	sanitized := make([]map[string]any, len(messages))
	answered := map[string]bool{}
	for i, msg := range messages {
		sanitized[i] = rbSanitizeEmptyText(msg)
		if id, ok := pyvalue.Text(msg["tool_call_id"]); ok {
			answered[id] = true
		}
	}
	messages = sanitized
	if len(messages) == 0 {
		return nil, rbInvalidRequest(rbNoMessagesErrorPrefix+"{'role': 'user', 'content': 'Please continue.'}.", "input")
	}
	// inTurnFromHere[j]: message j is in a user turn that holds a tool result at j or later.
	inTurnFromHere := make([]bool, len(messages)+1)
	for j := len(messages) - 1; j >= 0; j-- {
		isTool := messages[j]["role"] == "tool" || messages[j]["role"] == "function"
		inTurnFromHere[j] = rbIsUserType(messages[j]) && (inTurnFromHere[j+1] || isTool)
	}
	var out []any
	for i := 0; i < len(messages); {
		start := i
		var userContent []any
		for i < len(messages) && rbIsUserType(messages[i]) {
			msg := messages[i]
			if msg["role"] == "user" {
				blocks, err := rbUserContentBlocks(msg, inTurnFromHere[i+1])
				if err != nil {
					return nil, err
				}
				userContent = append(userContent, blocks...)
			} else {
				block, err := rbToolResultBlock(msg)
				if err != nil {
					return nil, err
				}
				userContent = append(userContent, block)
			}
			i++
		}
		if len(userContent) > 0 {
			out = append(out, map[string]any{"role": "user", "content": userContent})
		} else {
			for j := i - 1; j >= start; j-- {
				if messages[j]["role"] == "user" && !pyvalue.Truthy(messages[j]["content"]) {
					out = append(out, map[string]any{"role": "user", "content": []any{rbEmptyTextPlaceholderFor(messages[j])}})
					break
				}
			}
		}
		uniqueIDs := map[string]bool{}
		var assistantContent []any
		for i < len(messages) && messages[i]["role"] == "assistant" {
			blocks, err := rbAssistantTurnBlocks(messages[i], answered, uniqueIDs, i == len(messages)-1)
			if err != nil {
				return nil, err
			}
			assistantContent = append(assistantContent, blocks...)
			i++
		}
		if len(assistantContent) > 0 {
			out = append(out, map[string]any{"role": "assistant", "content": rbWithoutRepeatedThinking(assistantContent)})
		}
		for i < len(messages) && messages[i]["role"] == "system" {
			out = append(out, rbAnthropicSystemMessage(messages[i])...)
			i++
		}
		if i == start {
			return nil, rbInvalidRequest("Invalid Message passed in "+pyvalue.PyRepr(messages[i]), "input")
		}
	}
	if len(out) == 0 {
		return out, nil
	}
	if last, _ := pyvalue.Object(out[len(out)-1]); last["role"] == "assistant" {
		blocks, _ := pyvalue.Array(last["content"])
		for _, b := range blocks {
			if block, ok := pyvalue.Object(b); ok && block["type"] == "text" {
				if t, ok := pyvalue.Text(block["text"]); ok {
					block["text"] = strings.TrimRightFunc(t, rbIsPySpace)
				}
			}
		}
	}
	return out, nil
}

// rbIsPySpace matches the characters Python's str.rstrip() strips.
func rbIsPySpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}
