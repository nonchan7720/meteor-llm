package converse

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// Message conversion: _bedrock_converse_messages_pt with modify_params and user_continue_message
// unset, then place_tool_result_images and with_mistral_tool_use_ids.

const (
	cvDocumentPlaceholderText    = "."                                                         // BEDROCK_DOCUMENT_PLACEHOLDER_TEXT
	cvToolResultImagePlaceholder = "[Tool returned an image - see the following user message]" // TOOL_RESULT_IMAGE_PLACEHOLDER
)

// messages converts the chat messages (system messages already taken out) to Converse messages.
func (r *cvRequest) messages(msgs []map[string]any) ([]any, error) {
	if len(msgs) == 0 {
		return nil, cvBadRequest("Invalid Message bedrock requires at least one non-system message")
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
			} else if parts, ok := pyvalue.Array(m["content"]); ok {
				for _, p := range parts {
					if part, ok := pyvalue.Object(p); ok && part["cache_control"] != nil {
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
		toolContent = cvDedupe(toolContent, "toolResult")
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
		assistantContent = cvWithoutRepeatedThinking(cvDedupe(assistantContent, "toolUse"))
		assistantContent = cvSortAssistantBlocks(assistantContent)
		if len(assistantContent) > 0 {
			contents = append(contents, map[string]any{"role": "assistant", "content": assistantContent})
		}
		if i == start {
			return nil, cvBadRequest("Invalid Message passed in " + cvPyRepr(msgs[i]))
		}
	}
	cvRenameDuplicateDocuments(contents)
	out := make([]any, 0, len(contents))
	for n, m := range contents {
		m = cvWithDocumentText(m)
		if toClaude && n == len(contents)-1 {
			m = cvAssistantRstripped(m)
		}
		if !cmHas(r.model, capToolResultImages) {
			m = cvToolResultImagesAsSiblings(m)
		}
		if cmHas(r.model, capMistralIds) {
			m = cvWithMistralIDs(m)
		}
		out = append(out, m)
	}
	return out, nil
}

// userBlocks converts one user message (skip_empty_text_blocks, then each part).
func (r *cvRequest) userBlocks(m map[string]any) ([]any, error) {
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
			part, ok := pyvalue.Object(el)
			if !ok {
				continue
			}
			if part["type"] == "text" && strings.TrimSpace(pyvalue.TextOr(part["text"], "")) == "" {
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

func (r *cvRequest) userPart(part map[string]any) (map[string]any, error) {
	switch part["type"] {
	case "text", "grounding_source", "query":
		return map[string]any{"text": part["text"]}, nil
	case "guarded_text":
		text, ok := part["text"].(string)
		if !ok {
			return nil, cvBadRequest("guarded_text content must be a string. Got " + cvPyRepr(part["text"]) + " for model=" + r.model)
		}
		return map[string]any{"guardContent": map[string]any{"text": map[string]any{"text": text}}}, nil
	case "image_url":
		url, format := cvImageURL(part["image_url"])
		return cvMediaBlock(url, format)
	case "file":
		return cvFileBlock(part)
	case "document":
		return cvDocumentBlock(part)
	}
	return nil, nil
}

func cvImageURL(v any) (string, string) {
	if m, ok := pyvalue.Object(v); ok {
		url, _ := m["url"].(string)
		format, _ := m["format"].(string)
		return url, format
	}
	url, _ := v.(string)
	return url, ""
}

// cvSupported{Image,Document,Video}Types are get_supported_{image,document,video}_types.
var (
	cvSupportedImageTypes    = []string{"png", "jpeg", "gif", "webp"}
	cvSupportedDocumentTypes = []string{"pdf", "csv", "doc", "docx", "xls", "xlsx", "html", "txt", "md"}
	cvSupportedVideoTypes    = []string{"mp4", "mov", "mkv", "webm", "flv", "mpeg", "mpg", "wmv", "3gp"}
)

// cvDocumentExtensions is the document format LiteLLM's image picks for a MIME type (the first
// extension mimetypes.guess_all_extensions lists that Bedrock supports, or types/files.py's).
var cvDocumentExtensions = map[string]string{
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

var cvDataMime = regexp.MustCompile(`^data:(.*?);base64`)

// cvMediaBlock is BedrockImageProcessor.process_image_sync for a base64 data URL. http(s) URLs
// (which LiteLLM downloads) and s3:// URIs are not ported.
func cvMediaBlock(url, format string) (map[string]any, error) {
	if strings.HasPrefix(url, "s3://") {
		return nil, cvBadRequest("s3:// media is not supported by this gateway on Bedrock Converse: send the content base64-encoded.")
	}
	var data, mime, imageFormat string
	switch {
	case strings.Contains(url, "base64"):
		parts := strings.Split(url, ",")
		if len(parts) != 2 {
			return nil, cvInternal("too many values to unpack (expected 2)")
		}
		data = parts[1]
		if m := cvDataMime.FindStringSubmatch(parts[0]); m != nil {
			mime, _, _ = strings.Cut(m[1], ";")
			_, imageFormat, _ = strings.Cut(mime, "/")
			if !strings.Contains(mime, "/") {
				return nil, cvInternal("list index out of range")
			}
		} else {
			mime, imageFormat = "image/jpeg", "jpeg"
		}
	case strings.Contains(url, "http://") || strings.Contains(url, "https://"):
		return nil, cvBadRequest("Image and file URLs are not downloaded by this gateway on Bedrock Converse: send the content base64-encoded.")
	default:
		return nil, cvInternal("Unsupported image type. Expected either image url or base64 encoded string")
	}
	if format != "" {
		mime = format
		parts := strings.SplitN(mime, "/", 3)
		if len(parts) < 2 {
			return nil, cvInternal("list index out of range")
		}
		imageFormat = parts[1]
	}
	imageFormat, err := cvValidateFormat(mime, imageFormat)
	if err != nil {
		return nil, err
	}
	return cvBedrockBlock(map[string]any{"bytes": data}, mime, imageFormat, data), nil
}

func cvIsDocumentMime(mime string) bool {
	return strings.HasPrefix(mime, "application") || strings.HasPrefix(mime, "text")
}

// cvValidateFormat is BedrockImageProcessor.validate_format.
func cvValidateFormat(mime, imageFormat string) (string, error) {
	if cvIsDocumentMime(mime) {
		if ext, ok := cvDocumentExtensions[mime]; ok {
			return ext, nil
		}
		return "", cvInternal("No supported extensions for MIME type: " + mime + ". Supported formats: " + cvPyRepr(cvStrings(cvSupportedDocumentTypes)))
	}
	supported := append(slices.Clone(cvSupportedVideoTypes), cvSupportedImageTypes...)
	if !slices.Contains(supported, imageFormat) {
		return "", cvInternal("Unsupported image format: " + imageFormat + ". Supported formats: " + cvPyRepr(cvStrings(supported)))
	}
	return imageFormat, nil
}

func cvStrings(list []string) []any {
	out := make([]any, len(list))
	for i, s := range list {
		out[i] = s
	}
	return out
}

// cvContentHash is the 16-hex-digit document name hash LiteLLM computes: sha256 of the first 64 KiB
// of the whitespace-free data and its length.
func cvContentHash(data string) string {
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

// cvBedrockBlock is BedrockImageProcessor._create_bedrock_block.
func cvBedrockBlock(source map[string]any, mime, format, data string) map[string]any {
	if cvIsDocumentMime(mime) {
		return map[string]any{"document": map[string]any{
			"source": source, "format": format, "name": "DocumentPDFmessages_" + cvContentHash(data) + "_" + format,
		}}
	}
	for _, v := range cvSupportedVideoTypes {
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

// cvFileBlock is process_file_message.
func cvFileBlock(part map[string]any) (map[string]any, error) {
	file, ok := part["file"]
	if !ok || file == nil {
		return nil, cvBadRequest("Content block has type='file' but is missing the required 'file' field")
	}
	f, _ := pyvalue.Object(file)
	data, id := f["file_data"], f["file_id"]
	if data == nil && id == nil {
		return nil, cvBadRequest("file_data and file_id cannot both be None. Got=" + cvPyRepr(part))
	}
	url := pyvalue.TextOr(id, "")
	if url == "" {
		url, _ = data.(string)
	}
	format, _ := f["format"].(string)
	return cvMediaBlock(url, format)
}

// cvDocumentBlock is _process_document_message (an Anthropic-style document block).
func cvDocumentBlock(part map[string]any) (map[string]any, error) {
	source, _ := pyvalue.Object(part["source"])
	if t := source["type"]; t != "base64" {
		return nil, cvInternal("Bedrock Converse only supports base64-encoded document sources, got '" + pyvalue.PyStr(t) +
			"'. Please convert the document to base64 before sending to Bedrock.")
	}
	mime, _ := source["media_type"].(string)
	data, _ := source["data"].(string)
	_, sub, _ := strings.Cut(mime, "/")
	format, err := cvValidateFormat(mime, sub)
	if err != nil {
		return nil, err
	}
	return map[string]any{"document": map[string]any{
		"source": map[string]any{"bytes": data}, "format": format, "name": "Document_" + cvContentHash(data) + "_" + format,
	}}, nil
}

// cvToolUseIDInvalid are the characters Bedrock's toolUseId pattern [a-zA-Z0-9_.:-]+ rejects.
var cvToolUseIDInvalid = regexp.MustCompile(`[^a-zA-Z0-9_.:-]`)

// cvSanitizeToolUseID is _sanitize_bedrock_tool_use_id.
func cvSanitizeToolUseID(id string) string {
	sanitized := cvToolUseIDInvalid.ReplaceAllString(id, "_")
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
func (r *cvRequest) toolResult(m map[string]any) (map[string]any, error) {
	var content []any
	status := false
	if results, ok := pyvalue.Array(m["search_results"]); ok {
		for _, res := range results {
			if obj, ok := pyvalue.Object(res); ok {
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
				part, _ := pyvalue.Object(el)
				switch part["type"] {
				case "text":
					content = append(content, map[string]any{"text": part["text"]})
				case "image_url":
					url, format := cvImageURL(part["image_url"])
					block, err := cvMediaBlock(url, format)
					if err != nil {
						return nil, err
					}
					content = append(content, block)
				case "file":
					block, err := cvFileBlock(part)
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
	id := pyvalue.PyStr(m["tool_call_id"])
	if _, ok := m["tool_call_id"]; !ok {
		id = ""
	}
	result := map[string]any{"content": content, "toolUseId": cvSanitizeToolUseID(id)}
	if status {
		result["status"] = "success"
	}
	return map[string]any{"toolResult": result}, nil
}

// assistantBlocks converts one assistant message.
func (r *cvRequest) assistantBlocks(m map[string]any, toClaude, dropSigned bool) ([]any, error) {
	content := m["content"]
	if list, ok := pyvalue.Array(content); ok {
		var kept []any
		for _, el := range list {
			if part, ok := pyvalue.Object(el); ok && part["type"] == "text" && strings.TrimSpace(pyvalue.TextOr(part["text"], "")) == "" {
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
	for _, tb := range cvThinkingInReplayOrder(content, m["thinking_blocks"]) {
		if toClaude && cvIsEncryptedReasoning(tb) {
			continue
		}
		if dropSigned && pyvalue.Truthy(tb["signature"]) {
			continue
		}
		block := cvReasoningBlock(tb, toClaude)
		if rt, ok := pyvalue.Object(block["reasoningText"]); ok && !pyvalue.Truthy(rt["signature"]) {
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
			part, ok := pyvalue.Object(el)
			if !ok {
				continue
			}
			switch part["type"] {
			case "text":
				if strings.TrimSpace(pyvalue.TextOr(part["text"], "")) != "" {
					blocks = append(blocks, map[string]any{"text": part["text"]})
				}
			case "guarded_text":
				text, _ := part["text"].(string)
				blocks = append(blocks, map[string]any{"guardContent": map[string]any{"text": map[string]any{"text": text}}})
			case "image_url":
				url, format := cvImageURL(part["image_url"])
				block, err := cvMediaBlock(url, format)
				if err != nil {
					return nil, err
				}
				blocks = append(blocks, block)
			}
			if cp := r.cachePoint(part); cp != nil {
				isThinking := part["type"] == "thinking" || part["type"] == "redacted_thinking"
				if !isThinking || !dropSigned || !pyvalue.Truthy(part["signature"]) {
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
	if calls, ok := pyvalue.Array(m["tool_calls"]); ok && len(calls) > 0 {
		uses, err := r.toolUses(calls)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, uses...)
	}
	return blocks, nil
}

// toolUses is _convert_to_bedrock_tool_call_invoke.
func (r *cvRequest) toolUses(calls []any) ([]any, error) {
	var out []any
	for _, c := range calls {
		call, _ := pyvalue.Object(c)
		fn, hasFn := pyvalue.Object(call["function"])
		if !hasFn {
			continue
		}
		id := pyvalue.PyStr(call["id"])
		name := cvValidToolName(pyvalue.TextOr(fn["name"], ""))
		args, _ := fn["arguments"].(string)
		input := map[string]any{}
		if strings.TrimSpace(args) != "" {
			objects, whole, err := cvArgumentObjects(args)
			if err != nil {
				return nil, err
			}
			switch {
			case whole:
				if len(objects) == 1 {
					input = objects[0]
				}
			case len(objects) > 1:
				return nil, cvBadRequest("Tool call '" + name + "' carries " + strconv.Itoa(len(objects)) +
					" concatenated JSON argument objects, which this gateway does not split into separate Bedrock tool calls.")
			case len(objects) == 1:
				input = objects[0]
			}
		}
		out = append(out, map[string]any{"toolUse": map[string]any{"input": input, "name": name, "toolUseId": cvSanitizeToolUseID(id)}})
		if cc, ok := call["cache_control"]; ok && cc != nil {
			if cp := r.cachePoint(map[string]any{"cache_control": cc}); cp != nil {
				out = append(out, cp)
			}
		}
	}
	return out, nil
}

// cvArgumentObjects parses tool-call arguments: whole is true when they are one JSON value (objects
// then holds it if it is an object); otherwise objects are the JSON values split_concatenated_json_objects
// reads off the front (a non-object value counts as {}).
func cvArgumentObjects(args string) ([]map[string]any, bool, error) {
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

// cvThinkingInReplayOrder is _thinking_in_replay_order: the thinking blocks of an assistant
// message in the order they were produced. Thinking items of a list content keep their place; the
// message's thinking_blocks that the content does not hold are put around the ones it does (all of
// them first when it holds none).
func cvThinkingInReplayOrder(content, thinkingBlocks any) []map[string]any {
	items, _ := pyvalue.Array(content)
	blocks, _ := pyvalue.Array(thinkingBlocks)
	var out []map[string]any
	for _, item := range cvWithMissingThinkingBlocks(items, blocks) {
		if b, ok := pyvalue.Object(item); ok && (b["type"] == "thinking" || b["type"] == "redacted_thinking") {
			out = append(out, b)
		}
	}
	return out
}

// cvWithMissingThinkingBlocks is _with_missing_thinking_blocks.
func cvWithMissingThinkingBlocks(content, blocks []any) []any {
	positions := map[string]int{}
	for i, item := range slices.Backward(content) {
		if id, ok := cvThinkingIdentity(item); ok {
			positions[id] = i
		}
	}
	var anchors []int
	ids := make([]string, len(blocks))
	for i, b := range blocks {
		id, ok := cvThinkingIdentity(b)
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

// cvThinkingIdentity is _thinking_identity, written as a string: a redacted block by its data, a
// signed thinking block by its signature, any other thinking block by its text and signature.
func cvThinkingIdentity(item any) (string, bool) {
	b, ok := pyvalue.Object(item)
	if !ok {
		return "", false
	}
	kind, _ := b["type"].(string)
	if kind != "thinking" && kind != "redacted_thinking" {
		return "", false
	}
	if data, ok := b["data"].(string); ok && kind == "redacted_thinking" {
		return "redacted\x00" + cvNativeRedactedData(data), true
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

// cvEncryptedReasoningPrefix is ENCRYPTED_REASONING_SIGNATURE_PREFIX.
const cvEncryptedReasoningPrefix = "litellm_encrypted_reasoning:"

// cvIsEncryptedReasoning is is_encrypted_reasoning_block: a thinking block whose signature, or a
// redacted block whose data, carries Responses API encrypted reasoning.
func cvIsEncryptedReasoning(block map[string]any) bool {
	var field any
	switch block["type"] {
	case "thinking":
		field = block["signature"]
	case "redacted_thinking":
		field = block["data"]
	}
	s, ok := field.(string)
	return ok && strings.HasPrefix(s, cvEncryptedReasoningPrefix)
}

// cvReasoningBlock is _to_reasoning_content_block.
func cvReasoningBlock(tb map[string]any, toClaude bool) map[string]any {
	if data, ok := tb["data"].(string); ok && tb["type"] == "redacted_thinking" && toClaude && strings.TrimSpace(data) != "" {
		return map[string]any{"redactedContent": cvConverseRedactedContent(data)}
	}
	text, _ := tb["thinking"].(string)
	if sig, ok := tb["signature"]; ok && sig != nil {
		return map[string]any{"reasoningText": map[string]any{"text": text, "signature": sig}}
	}
	return map[string]any{"reasoningText": map[string]any{"text": text}}
}

// cvNativeRedactedData is native_redacted_thinking_data: Converse's base64 wrapper is removed when
// the data is one.
func cvNativeRedactedData(data string) string {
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

// cvConverseRedactedContent is converse_redacted_content.
func cvConverseRedactedContent(data string) string {
	return base64.StdEncoding.EncodeToString([]byte(cvNativeRedactedData(data)))
}

// cvDedupe is _deduplicate_bedrock_content_blocks.
func cvDedupe(blocks []any, key string) []any {
	seen := map[string]bool{}
	var out []any
	for _, b := range blocks {
		block, _ := pyvalue.Object(b)
		if keyed, ok := pyvalue.Object(block[key]); ok {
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

// cvWithoutRepeatedThinking is _without_repeated_thinking over _reasoning_identity.
func cvWithoutRepeatedThinking(blocks []any) []any {
	seen := map[string]bool{}
	var out []any
	for _, b := range blocks {
		block, _ := pyvalue.Object(b)
		rc, _ := pyvalue.Object(block["reasoningContent"])
		key := ""
		if red, ok := rc["redactedContent"]; ok {
			key = "r\x00" + pyvalue.PyStr(red)
		} else if rt, ok := pyvalue.Object(rc["reasoningText"]); ok {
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

// cvSortAssistantBlocks is _sort_bedrock_assistant_content_blocks.
func cvSortAssistantBlocks(blocks []any) []any {
	rank := func(b any) int {
		block, _ := pyvalue.Object(b)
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

// cvRenameDuplicateDocuments is _rename_duplicate_bedrock_document_names.
func cvRenameDuplicateDocuments(contents []map[string]any) {
	used := map[string]bool{}
	each := func(fn func(doc map[string]any, name string)) {
		for _, m := range contents {
			blocks, _ := pyvalue.Array(m["content"])
			for _, b := range blocks {
				block, _ := pyvalue.Object(b)
				if doc, ok := pyvalue.Object(block["document"]); ok {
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

// cvWithDocumentText is _with_text_when_document_only.
func cvWithDocumentText(m map[string]any) map[string]any {
	blocks, _ := pyvalue.Array(m["content"])
	if m["role"] != "user" || len(blocks) == 0 {
		return m
	}
	hasDoc, hasText := false, false
	for _, b := range blocks {
		block, _ := pyvalue.Object(b)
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
	if last, _ := pyvalue.Object(blocks[len(blocks)-1]); last != nil {
		if _, ok := last["cachePoint"]; ok {
			cut--
		}
	}
	out := append(append(append([]any{}, blocks[:cut]...), map[string]any{"text": cvDocumentPlaceholderText}), blocks[cut:]...)
	return map[string]any{"role": "user", "content": out}
}

// cvAssistantRstripped is _assistant_turn_rstripped.
func cvAssistantRstripped(m map[string]any) map[string]any {
	if m["role"] != "assistant" {
		return m
	}
	blocks, _ := pyvalue.Array(m["content"])
	last := -1
	for i, b := range blocks {
		block, _ := pyvalue.Object(b)
		if _, ok := block["text"].(string); ok {
			last = i
		} else if g, ok := pyvalue.Object(block["guardContent"]); ok {
			if t, ok := pyvalue.Object(g["text"]); ok {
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
	block, _ := pyvalue.Object(out[last])
	if text, ok := block["text"].(string); ok {
		out[last] = map[string]any{"text": strings.TrimRight(text, " \t\n\r\x0b\x0c")}
	} else {
		g, _ := pyvalue.Object(block["guardContent"])
		t, _ := pyvalue.Object(g["text"])
		text, _ := t["text"].(string)
		out[last] = map[string]any{"guardContent": map[string]any{"text": map[string]any{"text": strings.TrimRight(text, " \t\n\r\x0b\x0c")}}}
	}
	return map[string]any{"role": "assistant", "content": out}
}

// cvToolResultImagesAsSiblings is place_tool_result_images for a model that rejects images inside
// toolResult.content.
func cvToolResultImagesAsSiblings(m map[string]any) map[string]any {
	blocks, _ := pyvalue.Array(m["content"])
	var out []any
	changed := false
	for _, b := range blocks {
		block, _ := pyvalue.Object(b)
		tr, ok := pyvalue.Object(block["toolResult"])
		if !ok {
			out = append(out, b)
			continue
		}
		parts, _ := pyvalue.Array(tr["content"])
		var images, kept []any
		for _, p := range parts {
			part, _ := pyvalue.Object(p)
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
			kept = []any{map[string]any{"text": cvToolResultImagePlaceholder}}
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

var cvMistralID = regexp.MustCompile(`^[a-zA-Z0-9]{9}$`)

const cvMistralIDChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// cvMistralToolCallID is mistral_tool_call_id: an id Mistral accepts (9 alphanumerics), derived
// from a sha256 of any other id.
func cvMistralToolCallID(id string) string {
	if cvMistralID.MatchString(id) {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	digest := new(big.Int).SetBytes(sum[:])
	base := big.NewInt(int64(len(cvMistralIDChars)))
	var b strings.Builder
	q := new(big.Int)
	rem := new(big.Int)
	for range 9 {
		q.QuoRem(digest, base, rem)
		b.WriteByte(cvMistralIDChars[rem.Int64()])
		digest = new(big.Int).Set(q)
	}
	return b.String()
}

// cvWithMistralIDs is with_mistral_tool_use_ids.
func cvWithMistralIDs(m map[string]any) map[string]any {
	blocks, _ := pyvalue.Array(m["content"])
	out := make([]any, len(blocks))
	for i, b := range blocks {
		block, _ := pyvalue.Object(b)
		switch {
		case block["toolUse"] != nil:
			tu, _ := pyvalue.Object(block["toolUse"])
			tu = pyvalue.CloneObject(tu)
			tu["toolUseId"] = cvMistralToolCallID(pyvalue.PyStr(tu["toolUseId"]))
			nb := pyvalue.CloneObject(block)
			nb["toolUse"] = tu
			out[i] = nb
		case block["toolResult"] != nil:
			tr, _ := pyvalue.Object(block["toolResult"])
			tr = pyvalue.CloneObject(tr)
			tr["toolUseId"] = cvMistralToolCallID(pyvalue.PyStr(tr["toolUseId"]))
			nb := pyvalue.CloneObject(block)
			nb["toolResult"] = tr
			out[i] = nb
		default:
			out[i] = b
		}
	}
	nm := pyvalue.CloneObject(m)
	nm["content"] = out
	return nm
}
