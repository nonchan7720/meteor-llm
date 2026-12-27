package responsesbridge

import (
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/thinking"
)

// Reasoning items (LiteLLM's reasoning_items.py): their encrypted_content carries Claude's signed
// thinking blocks (see package thinking).

const reasoningItemPrefix = "rs_"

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
		blocks = thinking.Decode(thinking.Unwrap(enc))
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

// dropUnsignedThinking takes the reasoning out of req, for a Claude model, when it asks the model to go on with a tool call
// whose thinking a guardrail masked: the masked block is not sent back, as it is not what Anthropic
// signed, and with a thinking budget Anthropic refuses such a turn without its block. The model then
// answers without thinking, and is sent none of the thinking before either. Adaptive thinking needs no
// block.
func dropUnsignedThinking(req map[string]any, model string) {
	items, _ := jsonvalue.Array(req["input"])
	if !goesOnFromMasked(items) || isAdaptiveThinkingModel(model) {
		return
	}
	delete(req, "reasoning")
	delete(req, "thinking")
	delete(req, "reasoning_effort")
	for _, it := range items {
		if item, ok := jsonvalue.Object(it); ok && item["type"] == "reasoning" {
			delete(item, "encrypted_content")
		}
	}
}

// goesOnFromMasked is whether items end in a turn whose last thinking, before a tool call, is masked, or one of
// its blocks. What the user says beside the result of the call is of the same turn.
func goesOnFromMasked(items []any) bool {
	calls := false
	for _, it := range slices.Backward(items) {
		item, _ := jsonvalue.Object(it)
		switch item["type"] {
		case "reasoning":
			encrypted, _ := jsonvalue.Text(item["encrypted_content"])
			return calls && thinking.Masked(encrypted)
		case "function_call", "custom_tool_call":
			calls = true
		case nil, "message":
			switch role := item["role"]; {
			case role == "assistant" && !calls, role == "user" && calls:
				return false
			}
		}
	}
	return false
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
