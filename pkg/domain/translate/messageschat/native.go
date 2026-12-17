package messageschat

import (
	"encoding/base64"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicmsg"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// The block rewrites and checks LiteLLM's native /v1/messages entry (prepare_native_messages) applies to every
// request before it picks the Chat Completions route.

// userContentBlocks is _user_content_blocks: the content blocks of a user message whose content is a list.
func userContentBlocks(message any) []any {
	m, ok := message.(map[string]any)
	if !ok || m["role"] != "user" {
		return nil
	}
	content, present := m["content"]
	if !present {
		return nil
	}
	return list(content)
}

// nonStringText is the message of a text that is no string (anthropicmsg.NonStringText) at field.
func nonStringText(field string, block any) string {
	return fmt.Sprintf("%s.text: expected a string, got %s", field, jsonvalue.JSONType(asMap(block)["text"]))
}

// nonStringUserText is non_string_user_text_error: the first user text block whose text is no string, "" for none.
func nonStringUserText(messages []any) string {
	for i, message := range messages {
		for j, block := range userContentBlocks(message) {
			if anthropicmsg.NonStringText(block) {
				return nonStringText(fmt.Sprintf("messages[%d].content[%d]", i, j), block)
			}
		}
	}
	return ""
}

// malformedText is malformed_text_error: a non-string text in a user block or inside a tool_result, "" for none.
func malformedText(messages []any) string {
	for i, message := range messages {
		for j, block := range userContentBlocks(message) {
			if anthropicmsg.NonStringText(block) {
				return nonStringText(fmt.Sprintf("messages[%d].content[%d]", i, j), block)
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
				label = "the tool_result for " + jsonText(id)
			}
			for k, part := range list(content) {
				if anthropicmsg.NonStringText(part) {
					return nonStringText(fmt.Sprintf("%s: content[%d]", label, k), part)
				}
			}
		}
	}
	return ""
}

// nonStringSystemText is non_string_system_text_error: the first system text block whose text is no string, ""
// for none.
func nonStringSystemText(system any) string {
	for i, block := range list(system) {
		if anthropicmsg.NonStringText(block) {
			return nonStringText(fmt.Sprintf("system[%d]", i), block)
		}
	}
	return ""
}

// isEmptyTextBlock is _is_empty_text_block.
func isEmptyTextBlock(block any, fromUser bool) bool {
	m, ok := block.(map[string]any)
	if !ok || m["type"] != "text" {
		return false
	}
	text, present := m["text"]
	if !present {
		return true
	}
	if s, isStr := text.(string); isStr {
		return pytext.Strip(s) == ""
	}
	return !fromUser
}

// isEmptyUnsignedThinkingBlock is is_empty_unsigned_thinking_block.
func isEmptyUnsignedThinkingBlock(block any) bool {
	m, ok := block.(map[string]any)
	if !ok || m["type"] != "thinking" {
		return false
	}
	if s, isStr := m["thinking"].(string); isStr && pytext.Strip(s) != "" {
		return false
	}
	return !jsonvalue.Truthy(m["signature"])
}

// stripEmptyContentBlocks is strip_empty_content_blocks_from_anthropic_messages.
func stripEmptyContentBlocks(messages []any) []any {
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
			if !isEmptyTextBlock(block, fromUser) && !isEmptyUnsignedThinkingBlock(block) {
				kept = append(kept, block)
			}
		}
		switch {
		case len(kept) == len(content):
			out = append(out, message)
		case len(kept) > 0:
			out = append(out, with(m, "content", kept))
		}
	}
	return out
}

// thoughtSignatureSeparator is THOUGHT_SIGNATURE_SEPARATOR.
const thoughtSignatureSeparator = "__thought__"

var invalidToolUseIDChar = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// normalizeToolUseID is normalize_anthropic_tool_use_id, the rename Bedrock gets up front.
func normalizeToolUseID(raw string) string {
	base, _, _ := strings.Cut(raw, thoughtSignatureSeparator)
	sanitized := invalidToolUseIDChar.ReplaceAllString(base, "_")
	if sanitized == "" {
		return "tool_use_id"
	}
	return sanitized
}

// sanitizeToolUseIDs is sanitize_tool_use_ids_in_anthropic_messages.
func sanitizeToolUseIDs(messages []any) []any {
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
			if renamed := normalizeToolUseID(raw); renamed != raw {
				blocks[j] = with(b, key, renamed)
				changed = true
			}
		}
		if changed {
			out[i] = with(m, "content", blocks)
		}
	}
	return out
}

// replayedWebSearchResult is a web_search_tool_result block LiteLLM can flatten: its content parsed.
type replayedWebSearchResult struct {
	results   []map[string]string // nil when the content is an error
	errorCode string
	isError   bool
}

// optionalStrFields reads the string fields of m, missing ones as "". It fails when one is present but not a str.
func optionalStrFields(m map[string]any, keys ...string) (map[string]string, bool) {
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

// flattenableWebSearchResult is _flattenable_web_search_tool_result.
func flattenableWebSearchResult(block any) (string, *replayedWebSearchResult) {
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
		parsed := &replayedWebSearchResult{results: []map[string]string{}}
		for _, item := range content {
			r, isMap := item.(map[string]any)
			if !isMap || r["type"] != "web_search_result" {
				return "", nil
			}
			fields, valid := optionalStrFields(r, "url", "title", "snippet", "encrypted_content")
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
		fields, valid := optionalStrFields(content, "error_code")
		if !valid {
			return "", nil
		}
		return id, &replayedWebSearchResult{isError: true, errorCode: fields["error_code"]}
	}
	return "", nil
}

// replayedServerToolUse is _replayed_server_tool_use: the id and query of a server_tool_use block.
func replayedServerToolUse(block any) (id, query string, ok bool) {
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
	fields, valid := optionalStrFields(in, "query")
	if !valid {
		return "", "", false
	}
	return id, fields["query"], true
}

// renderWebSearchResults is _render_web_search_results.
func renderWebSearchResults(query string, parsed *replayedWebSearchResult) string {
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

// flattenWebSearchResults is flatten_unencrypted_web_search_results_in_anthropic_messages.
func flattenWebSearchResults(messages []any) []any {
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
			if id, parsed := flattenableWebSearchResult(block); parsed != nil {
				flattenable[id] = true
			}
		}
		if len(flattenable) == 0 {
			continue
		}
		queries := map[string]string{}
		for _, block := range content {
			if id, query, isUse := replayedServerToolUse(block); isUse {
				queries[id] = query
			}
		}
		rewritten := make([]any, 0, len(content))
		for _, block := range content {
			if id, parsed := flattenableWebSearchResult(block); parsed != nil {
				rewritten = append(rewritten, map[string]any{"type": "text", "text": renderWebSearchResults(queries[id], parsed)})
				continue
			}
			if id, _, isUse := replayedServerToolUse(block); isUse && flattenable[id] {
				continue
			}
			rewritten = append(rewritten, block)
		}
		out[i] = with(m, "content", rewritten)
	}
	return out
}

// encryptedReasoningPrefix is ENCRYPTED_REASONING_SIGNATURE_PREFIX.
const encryptedReasoningPrefix = "litellm_encrypted_reasoning:"

// isEncryptedReasoningBlock is is_encrypted_reasoning_block.
func isEncryptedReasoningBlock(block any) bool {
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
	return isStr && strings.HasPrefix(s, encryptedReasoningPrefix)
}

// isUnsignableThinkingBlock is is_unsignable_thinking_block.
func isUnsignableThinkingBlock(block any) bool {
	if isEncryptedReasoningBlock(block) {
		return true
	}
	m, ok := block.(map[string]any)
	if !ok || m["type"] != "thinking" {
		return false
	}
	s, isStr := m["signature"].(string)
	return !isStr || s == ""
}

// b64DecodeStrict is Python's base64.b64decode(data, validate=True).
func b64DecodeStrict(data string) ([]byte, bool) {
	if strings.ContainsAny(data, "\r\n") {
		return nil, false
	}
	b, err := base64.StdEncoding.DecodeString(data)
	return b, err == nil
}

// nativeRedactedThinkingData is native_redacted_thinking_data: Claude's own data of a redacted_thinking block a
// Bedrock Converse reply carried base64-wrapped.
func nativeRedactedThinkingData(data string) string {
	payload, ok := b64DecodeStrict(data)
	if !ok {
		return data
	}
	for _, c := range payload {
		if c > 0x7f {
			return data
		}
	}
	if _, ok := b64DecodeStrict(string(payload)); !ok || len(payload) == 0 {
		return data
	}
	return string(payload)
}

// stripEncryptedReasoning is strip_encrypted_reasoning_blocks_from_anthropic_messages.
func stripEncryptedReasoning(messages []any) []any {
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
			if isEncryptedReasoningBlock(block) {
				continue
			}
			if b, isMap := block.(map[string]any); isMap && b["type"] == "redacted_thinking" {
				if data, isStr := b["data"].(string); isStr {
					block = with(b, "data", nativeRedactedThinkingData(data))
				}
			}
			kept = append(kept, block)
		}
		switch {
		case equal(kept, content):
			out = append(out, message)
		case len(kept) > 0:
			out = append(out, with(m, "content", kept))
		}
	}
	return out
}

// stripUnsignableThinkingForClaude is strip_unsignable_thinking_blocks_for_claude on Bedrock: a Claude model
// verifies thinking signatures, so blocks it cannot verify go.
func stripUnsignableThinkingForClaude(messages []any, model string) []any {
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
			if !isUnsignableThinkingBlock(block) {
				kept = append(kept, block)
			}
		}
		switch {
		case len(kept) == len(content):
			out = append(out, message)
		case len(kept) > 0:
			out = append(out, with(m, "content", kept))
		}
	}
	return out
}

// compactSummaryPrefix is COMPACT_SUMMARY_SYSTEM_PREFIX.
const compactSummaryPrefix = "Previous conversation summary: "

// applyClientCompaction is apply_client_compaction_block_history: everything before the latest compaction block
// goes, its summary is prepended to the system prompt and the compaction blocks are stripped. It fails, as LiteLLM
// does, on a message that is not an object; raw is the messages as the client sent them, for the error.
func applyClientCompaction(messages []any, raw, system any) ([]any, any, error) {
	msgIdx, blkIdx := -1, -1
	for i := len(messages) - 1; i >= 0 && msgIdx < 0; i-- {
		m, ok := messages[i].(map[string]any)
		if !ok {
			return nil, nil, notObjects("messages", raw, messages[i])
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
	sliced := append([]any{with(original, "content", append([]any{}, content[blkIdx:]...))}, messages[msgIdx+1:]...)

	if summary, ok := or(block["content"], "").(string); ok && summary != "" {
		augmented, err := augmentSystemWithSummary(system, summary)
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
			downstream = append(downstream, with(m, "content", filtered))
		}
	}
	if len(downstream) == 0 {
		downstream = selectLastUserQuestion(sliced)
	}
	return downstream, system, nil
}

// augmentSystemWithSummary is _augment_system_with_summary.
func augmentSystemWithSummary(system any, summary string) (any, error) {
	prefix := compactSummaryPrefix + summary + "\n\n"
	switch s := system.(type) {
	case nil:
		return pytext.RStrip(prefix), nil
	case string:
		return prefix + s, nil
	case []any:
		for i, block := range s {
			b, ok := block.(map[string]any)
			if !ok || b["type"] != "text" {
				continue
			}
			existing := or(get(b, "text", ""), "")
			out := append([]any{}, s...)
			out[i] = with(b, "text", prefix+pytext.Str(existing))
			return out, nil
		}
		return append([]any{map[string]any{"type": "text", "text": pytext.RStrip(prefix)}}, s...), nil
	}
	// Python iterates any other system value as its blocks: a dict's keys, none of them a text block.
	items, err := items("system", system)
	if err != nil {
		return nil, err
	}
	return append([]any{map[string]any{"type": "text", "text": pytext.RStrip(prefix)}}, items...), nil
}

// selectLastUserQuestion is _select_last_user_question.
func selectLastUserQuestion(messages []any) []any {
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
				return []any{with(m, "content", filtered)}
			}
		}
		return []any{m}
	}
	return []any{map[string]any{"role": "user", "content": "Please continue based on the conversation summary above."}}
}
