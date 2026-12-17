package messageschat

import (
	"encoding/base64"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicmsg"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// The block rewrites and checks LiteLLM's native /v1/messages entry (prepare_native_messages) applies to every
// request before it picks the Chat Completions route.

// mcUserContentBlocks is _user_content_blocks: the content blocks of a user message whose content is a list.
func mcUserContentBlocks(message any) []any {
	m, ok := message.(map[string]any)
	if !ok || m["role"] != "user" {
		return nil
	}
	content, present := m["content"]
	if !present {
		return nil
	}
	return mcList(content)
}

// mcNonStringText is the message of a text that is no string (anthropicmsg.NonStringText) at field.
func mcNonStringText(field string, block any) string {
	return fmt.Sprintf("%s.text: expected a string, got %s", field, pyvalue.JSONType(mcMap(block)["text"]))
}

// mcNonStringUserText is non_string_user_text_error: the first user text block whose text is no string, "" for none.
func mcNonStringUserText(messages []any) string {
	for i, message := range messages {
		for j, block := range mcUserContentBlocks(message) {
			if anthropicmsg.NonStringText(block) {
				return mcNonStringText(fmt.Sprintf("messages[%d].content[%d]", i, j), block)
			}
		}
	}
	return ""
}

// mcMalformedText is malformed_text_error: a non-string text in a user block or inside a tool_result, "" for none.
func mcMalformedText(messages []any) string {
	for i, message := range messages {
		for j, block := range mcUserContentBlocks(message) {
			if anthropicmsg.NonStringText(block) {
				return mcNonStringText(fmt.Sprintf("messages[%d].content[%d]", i, j), block)
			}
			m, ok := block.(map[string]any)
			if !ok || m["type"] != "tool_result" {
				continue
			}
			content, present := m["content"]
			if !present {
				continue
			}
			label := "the tool_result"
			if id, has := m["tool_use_id"]; has {
				label = "the tool_result for " + mcJSON(id)
			}
			for k, part := range mcList(content) {
				if anthropicmsg.NonStringText(part) {
					return mcNonStringText(fmt.Sprintf("%s: content[%d]", label, k), part)
				}
			}
		}
	}
	return ""
}

// mcNonStringSystemText is non_string_system_text_error: the first system text block whose text is no string, ""
// for none.
func mcNonStringSystemText(system any) string {
	for i, block := range mcList(system) {
		if anthropicmsg.NonStringText(block) {
			return mcNonStringText(fmt.Sprintf("system[%d]", i), block)
		}
	}
	return ""
}

// mcIsEmptyTextBlock is _is_empty_text_block.
func mcIsEmptyTextBlock(block any, fromUser bool) bool {
	m, ok := block.(map[string]any)
	if !ok || m["type"] != "text" {
		return false
	}
	text, present := m["text"]
	if !present {
		return true
	}
	if s, isStr := text.(string); isStr {
		return pyvalue.PyStrip(s) == ""
	}
	return !fromUser
}

// mcIsEmptyUnsignedThinkingBlock is is_empty_unsigned_thinking_block.
func mcIsEmptyUnsignedThinkingBlock(block any) bool {
	m, ok := block.(map[string]any)
	if !ok || m["type"] != "thinking" {
		return false
	}
	if s, isStr := m["thinking"].(string); isStr && pyvalue.PyStrip(s) != "" {
		return false
	}
	return !pyvalue.Truthy(m["signature"])
}

// mcStripEmptyContentBlocks is strip_empty_content_blocks_from_anthropic_messages.
func mcStripEmptyContentBlocks(messages []any) []any {
	out := make([]any, 0, len(messages))
	for _, message := range messages {
		m, ok := message.(map[string]any)
		content, isList := m["content"].([]any)
		if !ok || !isList {
			out = append(out, message)
			continue
		}
		fromUser := m["role"] == "user"
		var kept []any
		for _, block := range content {
			if !mcIsEmptyTextBlock(block, fromUser) && !mcIsEmptyUnsignedThinkingBlock(block) {
				kept = append(kept, block)
			}
		}
		switch {
		case len(kept) == len(content):
			out = append(out, message)
		case len(kept) > 0:
			out = append(out, mcWith(m, "content", kept))
		}
	}
	return out
}

// mcThoughtSignatureSeparator is THOUGHT_SIGNATURE_SEPARATOR.
const mcThoughtSignatureSeparator = "__thought__"

var mcInvalidToolUseIDChar = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// mcNormalizeToolUseID is normalize_anthropic_tool_use_id, the rename Bedrock gets up front.
func mcNormalizeToolUseID(raw string) string {
	base, _, _ := strings.Cut(raw, mcThoughtSignatureSeparator)
	sanitized := mcInvalidToolUseIDChar.ReplaceAllString(base, "_")
	if sanitized == "" {
		return "tool_use_id"
	}
	return sanitized
}

// mcSanitizeToolUseIDs is sanitize_tool_use_ids_in_anthropic_messages.
func mcSanitizeToolUseIDs(messages []any) []any {
	out := make([]any, len(messages))
	for i, message := range messages {
		out[i] = message
		m, ok := message.(map[string]any)
		content, isList := m["content"].([]any)
		if !ok || !isList {
			continue
		}
		changed := false
		blocks := make([]any, len(content))
		for j, block := range content {
			blocks[j] = block
			b, isMap := block.(map[string]any)
			if !isMap {
				continue
			}
			key := ""
			switch b["type"] {
			case "tool_use", "server_tool_use":
				key = "id"
			case "tool_result":
				key = "tool_use_id"
			}
			raw, isStr := b[key].(string)
			if key == "" || !isStr {
				continue
			}
			if renamed := mcNormalizeToolUseID(raw); renamed != raw {
				blocks[j] = mcWith(b, key, renamed)
				changed = true
			}
		}
		if changed {
			out[i] = mcWith(m, "content", blocks)
		}
	}
	return out
}

// mcReplayedWebSearchResult is a web_search_tool_result block LiteLLM can flatten: its content parsed.
type mcReplayedWebSearchResult struct {
	results   []map[string]string // nil when the content is an error
	errorCode string
	isError   bool
}

// mcOptionalStrFields reads the string fields of m, missing ones as "". It fails when one is present but not a str.
func mcOptionalStrFields(m map[string]any, keys ...string) (map[string]string, bool) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		v, present := m[k]
		if !present {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return nil, false
		}
		out[k] = s
	}
	return out, true
}

// mcFlattenableWebSearchResult is _flattenable_web_search_tool_result.
func mcFlattenableWebSearchResult(block any) (string, *mcReplayedWebSearchResult) {
	m, ok := block.(map[string]any)
	if !ok || m["type"] != "web_search_tool_result" {
		return "", nil
	}
	id, ok := m["tool_use_id"].(string)
	if !ok {
		return "", nil
	}
	switch content := m["content"].(type) {
	case []any:
		parsed := &mcReplayedWebSearchResult{results: []map[string]string{}}
		for _, item := range content {
			r, isMap := item.(map[string]any)
			if !isMap || r["type"] != "web_search_result" {
				return "", nil
			}
			fields, valid := mcOptionalStrFields(r, "url", "title", "snippet", "encrypted_content")
			if !valid {
				return "", nil
			}
			parsed.results = append(parsed.results, fields)
		}
		for _, r := range parsed.results {
			if r["encrypted_content"] != "" {
				return "", nil
			}
		}
		return id, parsed
	case map[string]any:
		if content["type"] != "web_search_tool_result_error" {
			return "", nil
		}
		fields, valid := mcOptionalStrFields(content, "error_code")
		if !valid {
			return "", nil
		}
		return id, &mcReplayedWebSearchResult{isError: true, errorCode: fields["error_code"]}
	}
	return "", nil
}

// mcReplayedServerToolUse is _replayed_server_tool_use: the id and query of a server_tool_use block.
func mcReplayedServerToolUse(block any) (id, query string, ok bool) {
	m, isMap := block.(map[string]any)
	if !isMap || m["type"] != "server_tool_use" {
		return "", "", false
	}
	id, ok = m["id"].(string)
	if !ok {
		return "", "", false
	}
	input, present := m["input"]
	if !present {
		return id, "", true
	}
	in, isMap := input.(map[string]any)
	if !isMap {
		return "", "", false
	}
	fields, valid := mcOptionalStrFields(in, "query")
	if !valid {
		return "", "", false
	}
	return id, fields["query"], true
}

// mcRenderWebSearchResults is _render_web_search_results.
func mcRenderWebSearchResults(query string, parsed *mcReplayedWebSearchResult) string {
	header := "Web search results:"
	if query != "" {
		header = "Web search results for '" + query + "':"
	}
	if parsed.isError {
		code := parsed.errorCode
		if code == "" {
			code = "unavailable"
		}
		return header + "\n\nSearch failed: " + code
	}
	if len(parsed.results) == 0 {
		return header + "\n\nNo results were returned."
	}
	entries := make([]string, len(parsed.results))
	for i, r := range parsed.results {
		var lines []string
		for _, line := range [][2]string{{"Title: ", r["title"]}, {"URL: ", r["url"]}, {"Snippet: ", r["snippet"]}} {
			if line[1] != "" {
				lines = append(lines, line[0]+line[1])
			}
		}
		entries[i] = strings.Join(lines, "\n")
	}
	body := strings.Join(entries, "\n\n")
	if body == "" {
		return header
	}
	return header + "\n\n" + body
}

// mcFlattenWebSearchResults is flatten_unencrypted_web_search_results_in_anthropic_messages.
func mcFlattenWebSearchResults(messages []any) []any {
	out := make([]any, len(messages))
	for i, message := range messages {
		out[i] = message
		m, ok := message.(map[string]any)
		content, isList := m["content"].([]any)
		if !ok || !isList {
			continue
		}
		flattenable := map[string]bool{}
		for _, block := range content {
			if id, parsed := mcFlattenableWebSearchResult(block); parsed != nil {
				flattenable[id] = true
			}
		}
		if len(flattenable) == 0 {
			continue
		}
		queries := map[string]string{}
		for _, block := range content {
			if id, query, isUse := mcReplayedServerToolUse(block); isUse {
				queries[id] = query
			}
		}
		rewritten := make([]any, 0, len(content))
		for _, block := range content {
			if id, parsed := mcFlattenableWebSearchResult(block); parsed != nil {
				rewritten = append(rewritten, map[string]any{"type": "text", "text": mcRenderWebSearchResults(queries[id], parsed)})
				continue
			}
			if id, _, isUse := mcReplayedServerToolUse(block); isUse && flattenable[id] {
				continue
			}
			rewritten = append(rewritten, block)
		}
		out[i] = mcWith(m, "content", rewritten)
	}
	return out
}

// mcEncryptedReasoningPrefix is ENCRYPTED_REASONING_SIGNATURE_PREFIX.
const mcEncryptedReasoningPrefix = "litellm_encrypted_reasoning:"

// mcIsEncryptedReasoningBlock is is_encrypted_reasoning_block.
func mcIsEncryptedReasoningBlock(block any) bool {
	m, ok := block.(map[string]any)
	if !ok {
		return false
	}
	var field any
	switch m["type"] {
	case "thinking":
		field = m["signature"]
	case "redacted_thinking":
		field = m["data"]
	}
	s, isStr := field.(string)
	return isStr && strings.HasPrefix(s, mcEncryptedReasoningPrefix)
}

// mcIsUnsignableThinkingBlock is is_unsignable_thinking_block.
func mcIsUnsignableThinkingBlock(block any) bool {
	if mcIsEncryptedReasoningBlock(block) {
		return true
	}
	m, ok := block.(map[string]any)
	if !ok || m["type"] != "thinking" {
		return false
	}
	s, isStr := m["signature"].(string)
	return !isStr || s == ""
}

// mcB64DecodeStrict is Python's base64.b64decode(data, validate=True).
func mcB64DecodeStrict(data string) ([]byte, bool) {
	if strings.ContainsAny(data, "\r\n") {
		return nil, false
	}
	b, err := base64.StdEncoding.DecodeString(data)
	return b, err == nil
}

// mcNativeRedactedThinkingData is native_redacted_thinking_data: Claude's own data of a redacted_thinking block a
// Bedrock Converse reply carried base64-wrapped.
func mcNativeRedactedThinkingData(data string) string {
	payload, ok := mcB64DecodeStrict(data)
	if !ok {
		return data
	}
	for _, c := range payload {
		if c > 0x7f {
			return data
		}
	}
	if _, ok := mcB64DecodeStrict(string(payload)); !ok || len(payload) == 0 {
		return data
	}
	return string(payload)
}

// mcStripEncryptedReasoning is strip_encrypted_reasoning_blocks_from_anthropic_messages.
func mcStripEncryptedReasoning(messages []any) []any {
	out := make([]any, 0, len(messages))
	for _, message := range messages {
		m, ok := message.(map[string]any)
		content, isList := m["content"].([]any)
		if !ok || !isList {
			out = append(out, message)
			continue
		}
		kept := make([]any, 0, len(content))
		for _, block := range content {
			if mcIsEncryptedReasoningBlock(block) {
				continue
			}
			if b, isMap := block.(map[string]any); isMap && b["type"] == "redacted_thinking" {
				if data, isStr := b["data"].(string); isStr {
					block = mcWith(b, "data", mcNativeRedactedThinkingData(data))
				}
			}
			kept = append(kept, block)
		}
		switch {
		case mcEqual(kept, content):
			out = append(out, message)
		case len(kept) > 0:
			out = append(out, mcWith(m, "content", kept))
		}
	}
	return out
}

// mcStripUnsignableThinkingForClaude is strip_unsignable_thinking_blocks_for_claude on Bedrock: a Claude model
// verifies thinking signatures, so blocks it cannot verify go.
func mcStripUnsignableThinkingForClaude(messages []any, model string) []any {
	if !strings.Contains(strings.ToLower(model), "claude") {
		return messages
	}
	out := make([]any, 0, len(messages))
	for _, message := range messages {
		m, ok := message.(map[string]any)
		content, isList := m["content"].([]any)
		if !ok || !isList {
			out = append(out, message)
			continue
		}
		kept := make([]any, 0, len(content))
		for _, block := range content {
			if !mcIsUnsignableThinkingBlock(block) {
				kept = append(kept, block)
			}
		}
		switch {
		case len(kept) == len(content):
			out = append(out, message)
		case len(kept) > 0:
			out = append(out, mcWith(m, "content", kept))
		}
	}
	return out
}

// mcCompactSummaryPrefix is COMPACT_SUMMARY_SYSTEM_PREFIX.
const mcCompactSummaryPrefix = "Previous conversation summary: "

// mcApplyClientCompaction is apply_client_compaction_block_history: everything before the latest compaction block
// goes, its summary is prepended to the system prompt and the compaction blocks are stripped. It fails, as LiteLLM
// does, on a message that is not an object; raw is the messages as the client sent them, for the error.
func mcApplyClientCompaction(messages []any, raw, system any) ([]any, any, error) {
	msgIdx, blkIdx := -1, -1
	for i := len(messages) - 1; i >= 0 && msgIdx < 0; i-- {
		m, ok := messages[i].(map[string]any)
		if !ok {
			return nil, nil, mcNotObjects("messages", raw, messages[i])
		}
		content, isList := m["content"].([]any)
		if !isList {
			continue
		}
		for j, block := range slices.Backward(content) {
			if b, isMap := block.(map[string]any); isMap && b["type"] == "compaction" {
				msgIdx, blkIdx = i, j
				break
			}
		}
	}
	if msgIdx < 0 {
		return messages, system, nil
	}
	original := messages[msgIdx].(map[string]any)
	content := original["content"].([]any)
	block := content[blkIdx].(map[string]any)
	sliced := append([]any{mcWith(original, "content", append([]any{}, content[blkIdx:]...))}, messages[msgIdx+1:]...)

	if summary, ok := mcOr(block["content"], "").(string); ok && summary != "" {
		augmented, err := mcAugmentSystemWithSummary(system, summary)
		if err != nil {
			return nil, nil, err
		}
		system = augmented
	}
	downstream := make([]any, 0, len(sliced))
	for _, message := range sliced {
		m := message.(map[string]any)
		content, isList := m["content"].([]any)
		if !isList {
			downstream = append(downstream, m)
			continue
		}
		var filtered []any
		for _, b := range content {
			if bm, isMap := b.(map[string]any); isMap && bm["type"] == "compaction" {
				continue
			}
			filtered = append(filtered, b)
		}
		if len(filtered) > 0 {
			downstream = append(downstream, mcWith(m, "content", filtered))
		}
	}
	if len(downstream) == 0 {
		downstream = mcSelectLastUserQuestion(sliced)
	}
	return downstream, system, nil
}

// mcAugmentSystemWithSummary is _augment_system_with_summary.
func mcAugmentSystemWithSummary(system any, summary string) (any, error) {
	prefix := mcCompactSummaryPrefix + summary + "\n\n"
	switch s := system.(type) {
	case nil:
		return pyvalue.PyRStrip(prefix), nil
	case string:
		return prefix + s, nil
	case []any:
		for i, block := range s {
			b, ok := block.(map[string]any)
			if !ok || b["type"] != "text" {
				continue
			}
			existing := mcOr(mcGet(b, "text", ""), "")
			out := append([]any{}, s...)
			out[i] = mcWith(b, "text", prefix+pyvalue.PyStr(existing))
			return out, nil
		}
		return append([]any{map[string]any{"type": "text", "text": pyvalue.PyRStrip(prefix)}}, s...), nil
	}
	// Python iterates any other system value as its blocks: a dict's keys, none of them a text block.
	items, err := mcItems("system", system)
	if err != nil {
		return nil, err
	}
	return append([]any{map[string]any{"type": "text", "text": pyvalue.PyRStrip(prefix)}}, items...), nil
}

// mcSelectLastUserQuestion is _select_last_user_question.
func mcSelectLastUserQuestion(messages []any) []any {
	for _, raw := range slices.Backward(messages) {
		m := raw.(map[string]any)
		if m["role"] != "user" {
			continue
		}
		if content, isList := m["content"].([]any); isList {
			var filtered []any
			for _, b := range content {
				if bm, isMap := b.(map[string]any); isMap && bm["type"] == "tool_result" {
					continue
				}
				filtered = append(filtered, b)
			}
			if len(filtered) == 0 {
				continue
			}
			if len(filtered) < len(content) {
				return []any{mcWith(m, "content", filtered)}
			}
		}
		return []any{m}
	}
	return []any{map[string]any{"role": "user", "content": "Please continue based on the conversation summary above."}}
}
