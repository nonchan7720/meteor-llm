package converse

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicmsg"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// Message conversion: _bedrock_converse_messages_pt with modify_params and user_continue_message
// unset, then place_tool_result_images and with_mistral_tool_use_ids.

const (
	documentPlaceholderText    = "."                                                         // BEDROCK_DOCUMENT_PLACEHOLDER_TEXT
	toolResultImagePlaceholder = "[Tool returned an image - see the following user message]" // TOOL_RESULT_IMAGE_PLACEHOLDER
)

// messages converts the chat messages (system messages already taken out) to Converse messages.
func (r *request) messages(msgs []map[string]any) ([]any, error) {
	if len(msgs) == 0 {
		return nil, translate.BadRequest("Bedrock needs at least one message that is not a system message")
	}
	toClaude := cmHas(r.model, capAcceptsRedactedThinking)
	dropSigned := cmHas(r.model, capRejectsSignedThinking)
	var contents []map[string]any
	appendUserTurn := func(blocks []any) {
		if len(contents) > 0 && contents[len(contents)-1]["role"] == "user" {
			last := contents[len(contents)-1]
			last["content"] = append(last["content"].([]any), blocks...)
			return
		}
		contents = append(contents, map[string]any{"role": "user", "content": blocks})
	}
	i := 0
	for i < len(msgs) {
		start := i
		var userContent []any
		for i < len(msgs) && msgs[i]["role"] == "user" {
			blocks, err := r.userBlocks(msgs[i])
			if err != nil {
				return nil, err
			}
			userContent = append(userContent, blocks...)
			i++
		}
		if len(userContent) > 0 {
			appendUserTurn(userContent)
		}
		var toolContent []any
		for i < len(msgs) && msgs[i]["role"] == "tool" {
			m := msgs[i]
			result, err := r.toolResult(m)
			if err != nil {
				return nil, err
			}
			toolContent = append(toolContent, result)
			var cc any
			if v, ok := m["cache_control"]; ok && v != nil {
				cc = v
			} else if parts, ok := jsonvalue.Array(m["content"]); ok {
				for _, p := range parts {
					if part, ok := jsonvalue.Object(p); ok && part["cache_control"] != nil {
						cc = part["cache_control"]
						break
					}
				}
			}
			if cc != nil {
				if cp := r.cachePoint(map[string]any{"cache_control": cc}); cp != nil {
					toolContent = append(toolContent, cp)
				}
			}
			i++
		}
		toolContent = dedupe(toolContent, "toolResult")
		if len(toolContent) > 0 {
			appendUserTurn(toolContent)
		}
		var assistantContent []any
		for i < len(msgs) && msgs[i]["role"] == "assistant" {
			blocks, err := r.assistantBlocks(msgs[i], toClaude, dropSigned)
			if err != nil {
				return nil, err
			}
			assistantContent = append(assistantContent, blocks...)
			i++
		}
		assistantContent = withoutRepeatedThinking(dedupe(assistantContent, "toolUse"))
		assistantContent = sortAssistantBlocks(assistantContent)
		if len(assistantContent) > 0 {
			contents = append(contents, map[string]any{"role": "assistant", "content": assistantContent})
		}
		if i == start {
			return nil, translate.BadRequest("cannot translate the message " + describeValue(msgs[i]) + " for Bedrock")
		}
	}
	renameDuplicateDocuments(contents)
	out := make([]any, 0, len(contents))
	for n, m := range contents {
		m = withDocumentText(m)
		if toClaude && n == len(contents)-1 {
			m = assistantRstripped(m)
		}
		if !cmHas(r.model, capToolResultImages) {
			m = toolResultImagesAsSiblings(m)
		}
		if cmHas(r.model, capMistralIds) {
			m = withMistralIDs(m)
		}
		out = append(out, m)
	}
	return out, nil
}

// userBlocks converts one user message (skip_empty_text_blocks, then each part).
func (r *request) userBlocks(m map[string]any) ([]any, error) {
	var blocks []any
	switch content := m["content"].(type) {
	case string:
		if content == "" {
			return nil, nil
		}
		blocks = append(blocks, map[string]any{"text": content})
		if cp := r.cachePoint(m); cp != nil {
			blocks = append(blocks, cp)
		}
	case []any:
		for _, el := range content {
			part, ok := jsonvalue.Object(el)
			if !ok {
				continue
			}
			if part["type"] == "text" && strings.TrimSpace(jsonvalue.TextOr(part["text"], "")) == "" {
				continue
			}
			block, err := r.userPart(part)
			if err != nil {
				return nil, err
			}
			if block != nil {
				blocks = append(blocks, block)
			}
			if cp := r.cachePoint(part); cp != nil {
				blocks = append(blocks, cp)
			}
		}
	}
	return blocks, nil
}

func (r *request) userPart(part map[string]any) (map[string]any, error) {
	switch part["type"] {
	case "text", "grounding_source", "query":
		return map[string]any{"text": part["text"]}, nil
	case "guarded_text":
		text, ok := part["text"].(string)
		if !ok {
			return nil, translate.BadRequest("the text of a guarded_text part must be a string, got " + jsonvalue.JSONType(part["text"]) + " (model " + r.model + ")")
		}
		return map[string]any{"guardContent": map[string]any{"text": map[string]any{"text": text}}}, nil
	case "image_url":
		url, format := imageURL(part["image_url"])
		return mediaBlock(url, format)
	case "file":
		return fileBlock(part)
	case "document":
		return documentBlock(part)
	}
	return nil, nil
}

func imageURL(v any) (string, string) {
	if m, ok := jsonvalue.Object(v); ok {
		url, _ := m["url"].(string)
		format, _ := m["format"].(string)
		return url, format
	}
	url, _ := v.(string)
	return url, ""
}

// supported{Image,Document,Video}Types are get_supported_{image,document,video}_types.
var (
	supportedImageTypes    = []string{"png", "jpeg", "gif", "webp"}
	supportedDocumentTypes = []string{"pdf", "csv", "doc", "docx", "xls", "xlsx", "html", "txt", "md"}
	supportedVideoTypes    = []string{"mp4", "mov", "mkv", "webm", "flv", "mpeg", "mpg", "wmv", "3gp"}
)

// documentExtensions is the document format LiteLLM's image picks for a MIME type (the first
// extension mimetypes.guess_all_extensions lists that Bedrock supports, or types/files.py's).
var documentExtensions = map[string]string{
	"application/pdf":    "pdf",
	"text/csv":           "csv",
	"application/msword": "doc",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document": "docx",
	"application/vnd.ms-excel": "xls",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet": "xlsx",
	"text/html":       "html",
	"text/plain":      "txt",
	"text/markdown":   "md",
	"text/x-markdown": "md",
}

var dataMime = regexp.MustCompile(`^data:(.*?);base64`)

// mediaBlock is BedrockImageProcessor.process_image_sync for a base64 data URL. http(s) URLs
// (which LiteLLM downloads) and s3:// URIs are not ported.
func mediaBlock(url, format string) (map[string]any, error) {
	if strings.HasPrefix(url, "s3://") {
		return nil, translate.BadRequest("s3:// media is not supported on Bedrock Converse: send the content base64-encoded.")
	}
	var data, mime, imageFormat string
	switch {
	case strings.Contains(url, "base64"):
		parts := strings.Split(url, ",")
		if len(parts) != 2 {
			return nil, translate.Internal("the base64 data URL holds more than one comma")
		}
		data = parts[1]
		if m := dataMime.FindStringSubmatch(parts[0]); m != nil {
			mime, _, _ = strings.Cut(m[1], ";")
			_, imageFormat, _ = strings.Cut(mime, "/")
			if mime == "" {
				return nil, translate.Internal("the data URL names no media type")
			}
			if !strings.Contains(mime, "/") {
				return nil, translate.Internal(fmt.Sprintf("the media type %q of the data URL has no subtype", mime))
			}
		} else {
			mime, imageFormat = "image/jpeg", "jpeg"
		}
	case strings.Contains(url, "http://") || strings.Contains(url, "https://"):
		return nil, translate.BadRequest("image and file URLs are not downloaded for Bedrock Converse: send the content base64-encoded.")
	default:
		return nil, translate.Internal("the image or file is neither a URL nor base64-encoded data")
	}
	if format != "" {
		mime = format
		parts := strings.SplitN(mime, "/", 3)
		if len(parts) < 2 {
			return nil, translate.Internal(fmt.Sprintf("the format %q is not a media type (type/subtype)", format))
		}
		imageFormat = parts[1]
	}
	imageFormat, err := validateFormat(mime, imageFormat)
	if err != nil {
		return nil, err
	}
	return bedrockBlock(map[string]any{"bytes": data}, mime, imageFormat, data), nil
}

func isDocumentMime(mime string) bool {
	return strings.HasPrefix(mime, "application") || strings.HasPrefix(mime, "text")
}

// validateFormat is BedrockImageProcessor.validate_format.
func validateFormat(mime, imageFormat string) (string, error) {
	if isDocumentMime(mime) {
		if ext, ok := documentExtensions[mime]; ok {
			return ext, nil
		}
		return "", translate.Internal("Bedrock does not take documents of type " + mime + "; it takes " + strings.Join(supportedDocumentTypes, ", "))
	}
	supported := append(slices.Clone(supportedVideoTypes), supportedImageTypes...)
	if !slices.Contains(supported, imageFormat) {
		return "", translate.Internal("Bedrock does not take the image or video format " + imageFormat + "; it takes " + strings.Join(supported, ", "))
	}
	return imageFormat, nil
}

// contentHash is the 16-hex-digit document name hash LiteLLM computes: sha256 of the first 64 KiB
// of the whitespace-free data and its length.
func contentHash(data string) string {
	normalized := strings.Join(strings.Fields(data), "")
	sample := normalized
	if len(sample) > 64*1024 {
		sample = sample[:64*1024]
	}
	h := sha256.New()
	h.Write([]byte(sample))
	h.Write([]byte(strconv.Itoa(len(normalized))))
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// bedrockBlock is BedrockImageProcessor._create_bedrock_block.
func bedrockBlock(source map[string]any, mime, format, data string) map[string]any {
	if isDocumentMime(mime) {
		return map[string]any{"document": map[string]any{
			"source": source, "format": format, "name": "DocumentPDFmessages_" + contentHash(data) + "_" + format,
		}}
	}
	for _, v := range supportedVideoTypes {
		if strings.HasPrefix(format, v) {
			name := format
			if format == "3gp" {
				name = "three_gp"
			}
			return map[string]any{"video": map[string]any{"source": source, "format": name}}
		}
	}
	return map[string]any{"image": map[string]any{"source": source, "format": format}}
}

// fileBlock is process_file_message.
func fileBlock(part map[string]any) (map[string]any, error) {
	file, ok := part["file"]
	if !ok || file == nil {
		return nil, translate.BadRequest("a content part of type file needs a file field")
	}
	f, _ := jsonvalue.Object(file)
	data, id := f["file_data"], f["file_id"]
	if data == nil && id == nil {
		return nil, translate.BadRequest("a file content part needs file_data or file_id, got " + describeValue(part))
	}
	url := jsonvalue.TextOr(id, "")
	if url == "" {
		url, _ = data.(string)
	}
	format, _ := f["format"].(string)
	return mediaBlock(url, format)
}

// documentBlock is _process_document_message (an Anthropic-style document block).
func documentBlock(part map[string]any) (map[string]any, error) {
	source, _ := jsonvalue.Object(part["source"])
	if t := source["type"]; t != "base64" {
		return nil, translate.Internal("Bedrock Converse takes only base64-encoded documents, got the source type " + describeValue(t) +
			": convert the document to base64")
	}
	mime, _ := source["media_type"].(string)
	data, _ := source["data"].(string)
	_, sub, _ := strings.Cut(mime, "/")
	format, err := validateFormat(mime, sub)
	if err != nil {
		return nil, err
	}
	return map[string]any{"document": map[string]any{
		"source": map[string]any{"bytes": data}, "format": format, "name": "Document_" + contentHash(data) + "_" + format,
	}}, nil
}

// toolUseIDInvalid are the characters Bedrock's toolUseId pattern [a-zA-Z0-9_.:-]+ rejects.
var toolUseIDInvalid = regexp.MustCompile(`[^a-zA-Z0-9_.:-]`)

// sanitizeToolUseID is _sanitize_bedrock_tool_use_id.
func sanitizeToolUseID(id string) string {
	sanitized := toolUseIDInvalid.ReplaceAllString(id, "_")
	if sanitized == id && len(sanitized) <= 64 {
		return sanitized
	}
	sum := sha256.Sum256([]byte(id))
	if len(sanitized) > 55 {
		sanitized = sanitized[:55]
	}
	return sanitized + "_" + hex.EncodeToString(sum[:])[:8]
}

// toolResult is _convert_to_bedrock_tool_call_result.
func (r *request) toolResult(m map[string]any) (map[string]any, error) {
	var content []any
	status := false
	if results, ok := jsonvalue.Array(m["search_results"]); ok {
		for _, res := range results {
			if obj, ok := jsonvalue.Object(res); ok {
				content = append(content, map[string]any{"searchResult": obj})
			}
		}
		status = len(content) > 0
	}
	if !status {
		content = nil
		switch c := m["content"].(type) {
		case string:
			content = []any{map[string]any{"text": c}}
		case []any:
			for _, el := range c {
				part, _ := jsonvalue.Object(el)
				switch part["type"] {
				case "text":
					content = append(content, map[string]any{"text": part["text"]})
				case "image_url":
					url, format := imageURL(part["image_url"])
					block, err := mediaBlock(url, format)
					if err != nil {
						return nil, err
					}
					content = append(content, block)
				case "file":
					block, err := fileBlock(part)
					if err != nil {
						return nil, err
					}
					content = append(content, block)
				case "tool_reference":
					if name, ok := part["tool_name"].(string); ok {
						content = append(content, map[string]any{"text": name})
					}
				}
			}
		}
	}
	if content == nil {
		content = []any{}
	}
	id := pytext.Str(m["tool_call_id"])
	if _, ok := m["tool_call_id"]; !ok {
		id = ""
	}
	result := map[string]any{"content": content, "toolUseId": sanitizeToolUseID(id)}
	if status {
		result["status"] = "success"
	}
	return map[string]any{"toolResult": result}, nil
}

// assistantBlocks converts one assistant message.
func (r *request) assistantBlocks(m map[string]any, toClaude, dropSigned bool) ([]any, error) {
	content := m["content"]
	if list, ok := jsonvalue.Array(content); ok {
		var kept []any
		for _, el := range list {
			if part, ok := jsonvalue.Object(el); ok && part["type"] == "text" && strings.TrimSpace(jsonvalue.TextOr(part["text"], "")) == "" {
				continue
			}
			kept = append(kept, el)
		}
		if len(kept) == 0 {
			content = nil
		} else {
			content = kept
		}
	}
	var blocks []any
	for _, tb := range thinkingInReplayOrder(content, m["thinking_blocks"]) {
		if toClaude && anthropicmsg.IsEncryptedReasoning(tb) {
			continue
		}
		if dropSigned && jsonvalue.Truthy(tb["signature"]) {
			continue
		}
		block := reasoningBlock(tb, toClaude)
		if rt, ok := jsonvalue.Object(block["reasoningText"]); ok && !jsonvalue.Truthy(rt["signature"]) {
			if text, _ := rt["text"].(string); strings.TrimSpace(text) != "" {
				blocks = append(blocks, map[string]any{"text": text})
			}
			continue
		}
		blocks = append(blocks, map[string]any{"reasoningContent": block})
	}
	switch c := content.(type) {
	case []any:
		for _, el := range c {
			part, ok := jsonvalue.Object(el)
			if !ok {
				continue
			}
			switch part["type"] {
			case "text":
				if strings.TrimSpace(jsonvalue.TextOr(part["text"], "")) != "" {
					blocks = append(blocks, map[string]any{"text": part["text"]})
				}
			case "guarded_text":
				text, _ := part["text"].(string)
				blocks = append(blocks, map[string]any{"guardContent": map[string]any{"text": map[string]any{"text": text}}})
			case "image_url":
				url, format := imageURL(part["image_url"])
				block, err := mediaBlock(url, format)
				if err != nil {
					return nil, err
				}
				blocks = append(blocks, block)
			}
			if cp := r.cachePoint(part); cp != nil {
				isThinking := part["type"] == "thinking" || part["type"] == "redacted_thinking"
				if !isThinking || !dropSigned || !jsonvalue.Truthy(part["signature"]) {
					blocks = append(blocks, cp)
				}
			}
		}
	case string:
		if strings.TrimSpace(c) != "" {
			blocks = append(blocks, map[string]any{"text": c})
		}
		if cp := r.cachePoint(m); cp != nil {
			blocks = append(blocks, cp)
		}
	}
	if calls, ok := jsonvalue.Array(m["tool_calls"]); ok && len(calls) > 0 {
		uses, err := r.toolUses(calls)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, uses...)
	}
	return blocks, nil
}

// toolUses is _convert_to_bedrock_tool_call_invoke.
func (r *request) toolUses(calls []any) ([]any, error) {
	var out []any
	for _, c := range calls {
		call, _ := jsonvalue.Object(c)
		fn, hasFn := jsonvalue.Object(call["function"])
		if !hasFn {
			continue
		}
		id := pytext.Str(call["id"])
		name := validToolName(jsonvalue.TextOr(fn["name"], ""))
		args, _ := fn["arguments"].(string)
		input := map[string]any{}
		if strings.TrimSpace(args) != "" {
			objects, whole, err := argumentObjects(args)
			if err != nil {
				return nil, err
			}
			switch {
			case whole:
				if len(objects) == 1 {
					input = objects[0]
				}
			case len(objects) > 1:
				return nil, translate.BadRequest("tool call " + strconv.Quote(name) + " carries " + strconv.Itoa(len(objects)) +
					" concatenated JSON argument objects, which are not split into separate Bedrock tool calls.")
			case len(objects) == 1:
				input = objects[0]
			}
		}
		out = append(out, map[string]any{"toolUse": map[string]any{"input": input, "name": name, "toolUseId": sanitizeToolUseID(id)}})
		if cc, ok := call["cache_control"]; ok && cc != nil {
			if cp := r.cachePoint(map[string]any{"cache_control": cc}); cp != nil {
				out = append(out, cp)
			}
		}
	}
	return out, nil
}

// argumentObjects parses tool-call arguments: whole is true when they are one JSON value (objects
// then holds it if it is an object); otherwise objects are the JSON values split_concatenated_json_objects
// reads off the front (a non-object value counts as {}).
func argumentObjects(args string) ([]map[string]any, bool, error) {
	dec := json.NewDecoder(strings.NewReader(args))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err == nil && !dec.More() {
		if _, err := dec.Token(); err != nil {
			if obj, ok := v.(map[string]any); ok {
				return []map[string]any{obj}, true, nil
			}
			return nil, true, nil
		}
	}
	var objects []map[string]any
	dec = json.NewDecoder(strings.NewReader(strings.TrimSpace(args)))
	dec.UseNumber()
	for {
		var x any
		if err := dec.Decode(&x); err != nil {
			break
		}
		obj, ok := x.(map[string]any)
		if !ok {
			obj = map[string]any{}
		}
		objects = append(objects, obj)
	}
	return objects, false, nil
}

// thinkingInReplayOrder is _thinking_in_replay_order: the thinking blocks of an assistant
// message in the order they were produced. Thinking items of a list content keep their place; the
// message's thinking_blocks that the content does not hold are put around the ones it does (all of
// them first when it holds none).
func thinkingInReplayOrder(content, thinkingBlocks any) []map[string]any {
	items, _ := jsonvalue.Array(content)
	blocks, _ := jsonvalue.Array(thinkingBlocks)
	var out []map[string]any
	for _, item := range withMissingThinkingBlocks(items, blocks) {
		if b, ok := jsonvalue.Object(item); ok && (b["type"] == "thinking" || b["type"] == "redacted_thinking") {
			out = append(out, b)
		}
	}
	return out
}

// withMissingThinkingBlocks is _with_missing_thinking_blocks.
func withMissingThinkingBlocks(content, blocks []any) []any {
	positions := map[string]int{}
	for i, item := range slices.Backward(content) {
		if id, ok := thinkingIdentity(item); ok {
			positions[id] = i
		}
	}
	var anchors []int
	ids := make([]string, len(blocks))
	for i, b := range blocks {
		id, ok := thinkingIdentity(b)
		ids[i] = id
		if _, found := positions[id]; ok && found {
			anchors = append(anchors, i)
		}
	}
	if len(anchors) == 0 {
		return append(slices.Clone(blocks), content...)
	}
	before := map[int][]any{}
	start := -1
	for _, end := range anchors {
		before[positions[ids[end]]] = blocks[start+1 : end]
		start = end
	}
	last := anchors[len(anchors)-1]
	after := map[int][]any{positions[ids[last]]: blocks[last+1:]}
	out := make([]any, 0, len(content)+len(blocks))
	for i, item := range content {
		out = append(out, before[i]...)
		out = append(out, item)
		out = append(out, after[i]...)
	}
	return out
}

// thinkingIdentity is _thinking_identity, written as a string: a redacted block by its data, a
// signed thinking block by its signature, any other thinking block by its text and signature.
func thinkingIdentity(item any) (string, bool) {
	b, ok := jsonvalue.Object(item)
	if !ok {
		return "", false
	}
	kind, _ := b["type"].(string)
	if kind != "thinking" && kind != "redacted_thinking" {
		return "", false
	}
	if data, ok := b["data"].(string); ok && kind == "redacted_thinking" {
		return "redacted\x00" + nativeRedactedData(data), true
	}
	if sig, ok := b["signature"].(string); ok && sig != "" && kind == "thinking" {
		return "signed\x00" + sig, true
	}
	field := func(v any) (string, bool) {
		switch x := v.(type) {
		case nil:
			return "N", true
		case string:
			return "S" + x, true
		}
		return "", false
	}
	text, ok1 := field(b["thinking"])
	sig, ok2 := field(b["signature"])
	if !ok1 || !ok2 {
		return "", false
	}
	return "unsigned\x00" + kind + "\x00" + text + "\x00" + sig, true
}

// reasoningBlock is _to_reasoning_content_block.
func reasoningBlock(tb map[string]any, toClaude bool) map[string]any {
	if data, ok := tb["data"].(string); ok && tb["type"] == "redacted_thinking" && toClaude && strings.TrimSpace(data) != "" {
		return map[string]any{"redactedContent": converseRedactedContent(data)}
	}
	text, _ := tb["thinking"].(string)
	if sig, ok := tb["signature"]; ok && sig != nil {
		return map[string]any{"reasoningText": map[string]any{"text": text, "signature": sig}}
	}
	return map[string]any{"reasoningText": map[string]any{"text": text}}
}

// nativeRedactedData is native_redacted_thinking_data: Converse's base64 wrapper is removed when
// the data is one.
func nativeRedactedData(data string) string {
	payload, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil || data == "" {
		return data
	}
	for _, b := range payload {
		if b > 0x7f {
			return data
		}
	}
	if _, err := base64.StdEncoding.Strict().DecodeString(string(payload)); err != nil {
		return data
	}
	if len(payload) == 0 {
		return data
	}
	return string(payload)
}

// converseRedactedContent is converse_redacted_content.
func converseRedactedContent(data string) string {
	return base64.StdEncoding.EncodeToString([]byte(nativeRedactedData(data)))
}

// dedupe is _deduplicate_bedrock_content_blocks.
func dedupe(blocks []any, key string) []any {
	seen := map[string]bool{}
	var out []any
	for _, b := range blocks {
		block, _ := jsonvalue.Object(b)
		if keyed, ok := jsonvalue.Object(block[key]); ok {
			if id, ok := keyed["toolUseId"].(string); ok && id != "" {
				if seen[id] {
					continue
				}
				seen[id] = true
			}
		}
		out = append(out, b)
	}
	return out
}

// withoutRepeatedThinking is _without_repeated_thinking over _reasoning_identity.
func withoutRepeatedThinking(blocks []any) []any {
	seen := map[string]bool{}
	var out []any
	for _, b := range blocks {
		block, _ := jsonvalue.Object(b)
		rc, _ := jsonvalue.Object(block["reasoningContent"])
		key := ""
		if red, ok := rc["redactedContent"]; ok {
			key = "r\x00" + pytext.Str(red)
		} else if rt, ok := jsonvalue.Object(rc["reasoningText"]); ok {
			if sig, ok := rt["signature"].(string); ok && sig != "" {
				key = "t\x00" + sig
			}
		}
		if key != "" {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		out = append(out, b)
	}
	return out
}

// sortAssistantBlocks is _sort_bedrock_assistant_content_blocks.
func sortAssistantBlocks(blocks []any) []any {
	rank := func(b any) int {
		block, _ := jsonvalue.Object(b)
		if _, ok := block["reasoningContent"]; ok {
			return 0
		}
		_, tool := block["toolUse"]
		_, cache := block["cachePoint"]
		if tool || cache {
			return 2
		}
		return 1
	}
	out := slices.Clone(blocks)
	slices.SortStableFunc(out, func(a, b any) int { return rank(a) - rank(b) })
	return out
}

// renameDuplicateDocuments is _rename_duplicate_bedrock_document_names.
func renameDuplicateDocuments(contents []map[string]any) {
	used := map[string]bool{}
	each := func(fn func(doc map[string]any, name string)) {
		for _, m := range contents {
			blocks, _ := jsonvalue.Array(m["content"])
			for _, b := range blocks {
				block, _ := jsonvalue.Object(b)
				if doc, ok := jsonvalue.Object(block["document"]); ok {
					if name, ok := doc["name"].(string); ok && name != "" {
						fn(doc, name)
					}
				}
			}
		}
	}
	each(func(_ map[string]any, name string) { used[name] = true })
	counts := map[string]int{}
	each(func(doc map[string]any, name string) {
		counts[name]++
		if counts[name] <= 1 {
			return
		}
		suffix := counts[name]
		newName := name + "_" + strconv.Itoa(suffix)
		for used[newName] {
			suffix++
			newName = name + "_" + strconv.Itoa(suffix)
		}
		used[newName] = true
		doc["name"] = newName
	})
}

// withDocumentText is _with_text_when_document_only.
func withDocumentText(m map[string]any) map[string]any {
	blocks, _ := jsonvalue.Array(m["content"])
	if m["role"] != "user" || len(blocks) == 0 {
		return m
	}
	hasDoc, hasText := false, false
	for _, b := range blocks {
		block, _ := jsonvalue.Object(b)
		if _, ok := block["document"]; ok {
			hasDoc = true
		}
		if _, ok := block["text"]; ok {
			hasText = true
		}
	}
	if !hasDoc || hasText {
		return m
	}
	cut := len(blocks)
	if last, _ := jsonvalue.Object(blocks[len(blocks)-1]); last != nil {
		if _, ok := last["cachePoint"]; ok {
			cut--
		}
	}
	out := append(append(append([]any{}, blocks[:cut]...), map[string]any{"text": documentPlaceholderText}), blocks[cut:]...)
	return map[string]any{"role": "user", "content": out}
}

// assistantRstripped is _assistant_turn_rstripped.
func assistantRstripped(m map[string]any) map[string]any {
	if m["role"] != "assistant" {
		return m
	}
	blocks, _ := jsonvalue.Array(m["content"])
	last := -1
	for i, b := range blocks {
		block, _ := jsonvalue.Object(b)
		if _, ok := block["text"].(string); ok {
			last = i
		} else if g, ok := jsonvalue.Object(block["guardContent"]); ok {
			if t, ok := jsonvalue.Object(g["text"]); ok {
				if _, ok := t["text"].(string); ok {
					last = i
				}
			}
		}
	}
	if last < 0 {
		return m
	}
	out := slices.Clone(blocks)
	block, _ := jsonvalue.Object(out[last])
	if text, ok := block["text"].(string); ok {
		out[last] = map[string]any{"text": strings.TrimRight(text, " \t\n\r\x0b\x0c")}
	} else {
		g, _ := jsonvalue.Object(block["guardContent"])
		t, _ := jsonvalue.Object(g["text"])
		text, _ := t["text"].(string)
		out[last] = map[string]any{"guardContent": map[string]any{"text": map[string]any{"text": strings.TrimRight(text, " \t\n\r\x0b\x0c")}}}
	}
	return map[string]any{"role": "assistant", "content": out}
}

// toolResultImagesAsSiblings is place_tool_result_images for a model that rejects images inside
// toolResult.content.
func toolResultImagesAsSiblings(m map[string]any) map[string]any {
	blocks, _ := jsonvalue.Array(m["content"])
	var out []any
	changed := false
	for _, b := range blocks {
		block, _ := jsonvalue.Object(b)
		tr, ok := jsonvalue.Object(block["toolResult"])
		if !ok {
			out = append(out, b)
			continue
		}
		parts, _ := jsonvalue.Array(tr["content"])
		var images, kept []any
		for _, p := range parts {
			part, _ := jsonvalue.Object(p)
			if img, ok := part["image"]; ok {
				images = append(images, img)
			} else {
				kept = append(kept, p)
			}
		}
		if len(images) == 0 {
			out = append(out, b)
			continue
		}
		changed = true
		if len(kept) == 0 {
			kept = []any{map[string]any{"text": toolResultImagePlaceholder}}
		}
		result := map[string]any{"content": kept, "toolUseId": tr["toolUseId"]}
		if s, ok := tr["status"]; ok && s != nil {
			result["status"] = s
		}
		out = append(out, map[string]any{"toolResult": result})
		for _, img := range images {
			out = append(out, map[string]any{"image": img})
		}
	}
	if !changed {
		return m
	}
	return map[string]any{"role": m["role"], "content": out}
}

var mistralID = regexp.MustCompile(`^[a-zA-Z0-9]{9}$`)

const mistralIDChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// mistralToolCallID is mistral_tool_call_id: an id Mistral accepts (9 alphanumerics), derived
// from a sha256 of any other id.
func mistralToolCallID(id string) string {
	if mistralID.MatchString(id) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	digest := new(big.Int).SetBytes(sum[:])
	base := big.NewInt(int64(len(mistralIDChars)))
	var b strings.Builder
	q := new(big.Int)
	rem := new(big.Int)
	for range 9 {
		q.QuoRem(digest, base, rem)
		b.WriteByte(mistralIDChars[rem.Int64()])
		digest = new(big.Int).Set(q)
	}
	return b.String()
}

// withMistralIDs is with_mistral_tool_use_ids.
func withMistralIDs(m map[string]any) map[string]any {
	blocks, _ := jsonvalue.Array(m["content"])
	out := make([]any, len(blocks))
	for i, b := range blocks {
		block, _ := jsonvalue.Object(b)
		switch {
		case block["toolUse"] != nil:
			tu, _ := jsonvalue.Object(block["toolUse"])
			tu = jsonvalue.CloneObject(tu)
			tu["toolUseId"] = mistralToolCallID(pytext.Str(tu["toolUseId"]))
			nb := jsonvalue.CloneObject(block)
			nb["toolUse"] = tu
			out[i] = nb
		case block["toolResult"] != nil:
			tr, _ := jsonvalue.Object(block["toolResult"])
			tr = jsonvalue.CloneObject(tr)
			tr["toolUseId"] = mistralToolCallID(pytext.Str(tr["toolUseId"]))
			nb := jsonvalue.CloneObject(block)
			nb["toolResult"] = tr
			out[i] = nb
		default:
			out[i] = b
		}
	}
	nm := jsonvalue.CloneObject(m)
	nm["content"] = out
	return nm
}
