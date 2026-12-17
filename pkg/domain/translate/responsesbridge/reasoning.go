package responsesbridge

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// Reasoning items (LiteLLM's reasoning_items.py): Claude's signed thinking blocks travel inside a
// Responses reasoning item's encrypted_content as a compact JSON array, so the next request can send
// them back for Anthropic to verify.

const (
	reasoningItemPrefix = "rs_"
	wrappedEncPrefix    = "litellm_enc:"
)

// verifiableThinkingBlock: a thinking block with a signature, or a redacted block with data.
func verifiableThinkingBlock(block map[string]any) bool {
	switch block["type"] {
	case "thinking":
		return jsonvalue.Truthy(block["signature"])
	case "redacted_thinking":
		return jsonvalue.Truthy(block["data"])
	}
	return false
}

// encodeThinkingBlocks keeps the verifiable blocks; ok is false when none is left.
func encodeThinkingBlocks(blocks []any) (string, bool) {
	var kept []any
	for _, b := range blocks {
		if m, ok := jsonvalue.Object(b); ok && verifiableThinkingBlock(m) {
			kept = append(kept, m)
		}
	}
	if len(kept) == 0 {
		return "", false
	}
	return pytext.DumpsCompact(kept), true
}

// decodeThinkingBlocks reads the verifiable blocks back from a JSON array; nil when there are
// none (an opaque provider blob, a single object, an array of something else).
func decodeThinkingBlocks(encrypted any) []any {
	s, ok := jsonvalue.Text(encrypted)
	if !ok || strings.TrimSpace(s) == "" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var members []any
	if err := dec.Decode(&members); err != nil || dec.More() {
		return nil
	}
	var blocks []any
	for _, m := range members {
		if block, ok := jsonvalue.Object(m); ok && verifiableThinkingBlock(block) {
			blocks = append(blocks, block)
		}
	}
	return blocks
}

// unwrapEncryptedContent strips the "litellm_enc:{base64 model id};" prefix LiteLLM's routing adds
// (ResponsesAPIRequestUtils.unwrap_encrypted_content_with_model_id).
func unwrapEncryptedContent(content string) string {
	if !strings.HasPrefix(content, wrappedEncPrefix) {
		return content
	}
	meta, original, found := strings.Cut(content, ";")
	if !found {
		return content
	}
	encoded := strings.TrimPrefix(meta, wrappedEncPrefix)
	if missing := len(encoded) % 4; missing != 0 {
		encoded += strings.Repeat("=", 4-missing)
	}
	if _, err := base64.StdEncoding.DecodeString(encoded); err != nil {
		return content
	}
	return original
}

// reasoningTextFromContent: the plaintext of a reasoning item's content (a non-blank string, or
// its text blocks stripped and joined by newlines).
func reasoningTextFromContent(item map[string]any) string {
	switch c := item["content"].(type) {
	case string:
		if strings.TrimSpace(c) != "" {
			return c
		}
	case []any:
		var parts []string
		for _, b := range c {
			block, ok := jsonvalue.Object(b)
			if !ok || block["type"] == "encrypted_content" || block["type"] == "redacted_thinking" {
				continue
			}
			if t, ok := jsonvalue.Text(block["text"]); ok && strings.TrimSpace(t) != "" {
				parts = append(parts, strings.TrimSpace(t))
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func reasoningTextFromSummary(item map[string]any) string {
	summary, _ := jsonvalue.Array(item["summary"])
	var parts []string
	for _, b := range summary {
		block, ok := jsonvalue.Object(b)
		if !ok {
			continue
		}
		if t, ok := jsonvalue.Text(block["text"]); ok && strings.TrimSpace(t) != "" {
			parts = append(parts, strings.TrimSpace(t))
		}
	}
	return strings.Join(parts, "\n")
}

// reasoningItemMessage turns a reasoning input item into an assistant message carrying only
// reasoning_content and thinking_blocks; ok is false when the item carries neither.
func reasoningItemMessage(item map[string]any) (map[string]any, bool) {
	text := reasoningTextFromContent(item)
	if text == "" {
		text = reasoningTextFromSummary(item)
	}
	var blocks []any
	if enc, ok := jsonvalue.Text(item["encrypted_content"]); ok {
		blocks = decodeThinkingBlocks(unwrapEncryptedContent(enc))
	}
	if text == "" && len(blocks) == 0 {
		return nil, false
	}
	msg := map[string]any{"role": "assistant", "content": nil}
	if text != "" {
		msg["reasoning_content"] = text
	}
	if len(blocks) > 0 {
		msg["thinking_blocks"] = blocks
	}
	return msg, true
}

// mergeReasoningOnlyMessages moves each reasoning-only assistant message onto the assistant
// message right after it (LiteLLM's _merge_reasoning_only_assistant_messages). An assistant message
// keeps only its newest thinking block unless it carries Claude's own server tool steps; reasoning
// not followed by an assistant message stays a message of its own.
func mergeReasoningOnlyMessages(messages []map[string]any) []map[string]any {
	type pendingReasoning struct {
		text   string
		blocks []any
	}
	var merged []map[string]any
	var pending []pendingReasoning
	standalone := func() map[string]any {
		var texts []string
		var blocks []any
		for _, p := range pending {
			if p.text != "" {
				texts = append(texts, p.text)
			}
			blocks = append(blocks, p.blocks...)
		}
		msg := map[string]any{"role": "assistant", "content": nil}
		if len(texts) > 0 {
			msg["reasoning_content"] = strings.Join(texts, "\n")
		}
		if len(blocks) > 0 {
			msg["thinking_blocks"] = blocks[len(blocks)-1:]
		}
		return msg
	}
	for _, msg := range messages {
		ownBlocks, _ := jsonvalue.Array(msg["thinking_blocks"])
		ownText, _ := jsonvalue.Text(msg["reasoning_content"])
		if msg["role"] == "assistant" && msg["content"] == nil && !jsonvalue.Truthy(msg["tool_calls"]) &&
			(ownText != "" || len(ownBlocks) > 0) {
			pending = append(pending, pendingReasoning{ownText, ownBlocks})
			continue
		}
		if msg["role"] == "assistant" {
			applyPendingReasoning(msg, func() ([]string, []any) {
				var texts []string
				var blocks []any
				for _, p := range pending {
					if p.text != "" {
						texts = append(texts, p.text)
					}
					blocks = append(blocks, p.blocks...)
				}
				return texts, blocks
			})
			pending = nil
		} else if len(pending) > 0 {
			merged = append(merged, standalone())
			pending = nil
		}
		merged = append(merged, msg)
	}
	if len(pending) > 0 {
		merged = append(merged, standalone())
	}
	return merged
}

func applyPendingReasoning(msg map[string]any, pending func() ([]string, []any)) {
	texts, pendingBlocks := pending()
	ownBlocks, _ := jsonvalue.Array(msg["thinking_blocks"])
	blocks := append(append([]any{}, pendingBlocks...), ownBlocks...)
	keepsEvery := len(blocks) <= serverToolSteps(msg)+1
	if len(texts) > 0 {
		if existing, _ := jsonvalue.Text(msg["reasoning_content"]); existing != "" {
			texts = append(texts, existing)
		}
		msg["reasoning_content"] = strings.Join(texts, "\n")
	}
	if len(pendingBlocks) > 0 || (len(ownBlocks) > 1 && !keepsEvery) {
		if keepsEvery {
			msg["thinking_blocks"] = blocks
		} else {
			msg["thinking_blocks"] = blocks[len(blocks)-1:]
		}
	}
}

func serverToolSteps(msg map[string]any) int {
	if _, isList := msg["content"].([]any); isList {
		return 0
	}
	n := 0
	calls, _ := jsonvalue.Array(msg["tool_calls"])
	for _, c := range calls {
		call, _ := jsonvalue.Object(c)
		if id, _ := jsonvalue.Text(call["id"]); strings.HasPrefix(id, serverToolUsePrefix) {
			n++
		}
	}
	return n
}
