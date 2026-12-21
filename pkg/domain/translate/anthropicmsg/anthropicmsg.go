// Package anthropicmsg holds the checks LiteLLM applies to an Anthropic Messages request on every route, so
// the native relay (messagesbridge) and the Chat Completions adapter (messageschat) read a request alike.
package anthropicmsg

import (
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// NonStringText reports whether block is a text block whose text is present but not a string (_non_str_text).
func NonStringText(block any) bool {
	m, ok := block.(map[string]any)
	if !ok || m["type"] != "text" {
		return false
	}
	text, present := m["text"]
	if !present {
		return false
	}
	_, isString := text.(string)
	return !isString
}

// billingHeaderPrefix starts the per-turn billing header Claude Code writes as the first system line.
const billingHeaderPrefix = "x-anthropic-billing-header:"

// IsClaudeCodeBillingHeader is LiteLLM's is_claude_code_billing_header.
func IsClaudeCodeBillingHeader(text any) bool {
	s, ok := text.(string)
	if !ok {
		return false
	}
	stripped := pytext.Strip(s)
	if strings.ContainsAny(stripped, "\n\r") || !strings.HasPrefix(stripped, billingHeaderPrefix) {
		return false
	}
	keys := map[string]bool{}
	fields := 0
	for raw := range strings.SplitSeq(strings.TrimPrefix(stripped, billingHeaderPrefix), ";") {
		field := pytext.Strip(raw)
		if field == "" {
			continue
		}
		fields++
		key, value, found := strings.Cut(field, "=")
		key, value = pytext.Strip(key), pytext.Strip(value)
		if !found || key == "" || value == "" {
			return false
		}
		keys[key] = true
	}
	return fields > 0 && keys["cc_version"] && keys["cc_entrypoint"]
}

// encryptedReasoningPrefix is LiteLLM's ENCRYPTED_REASONING_SIGNATURE_PREFIX.
const encryptedReasoningPrefix = "litellm_encrypted_reasoning:"

// IsEncryptedReasoning is LiteLLM's is_encrypted_reasoning_block: a thinking block whose signature, or
// a redacted_thinking block whose data, carries Responses API encrypted reasoning.
func IsEncryptedReasoning(block map[string]any) bool {
	var field any
	switch block["type"] {
	case "thinking":
		field = block["signature"]
	case "redacted_thinking":
		field = block["data"]
	}
	s, ok := field.(string)
	return ok && strings.HasPrefix(s, encryptedReasoningPrefix)
}

// MapOpenAIContextManagement is AnthropicConfig.map_openai_context_management_to_anthropic: OpenAI's
// context_management (a list of compaction entries) as Anthropic's, an Anthropic one (an object with edits) as it
// is, or nil when it is neither.
func MapOpenAIContextManagement(cm any) any {
	if m, ok := cm.(map[string]any); ok {
		if _, ok := m["edits"]; ok {
			return cm
		}
	}
	var edits []any
	for _, entry := range jsonvalue.Maps(cm) {
		if entry["type"] != "compaction" {
			continue
		}
		edit := map[string]any{"type": "compact_20260112"}
		if threshold := entry["compact_threshold"]; threshold != nil {
			if n, ok := jsonvalue.Trunc(threshold); ok {
				edit["trigger"] = map[string]any{"type": "input_tokens", "value": n}
			}
		}
		for k, v := range entry {
			if k != "type" && k != "compact_threshold" {
				edit[k] = v
			}
		}
		edits = append(edits, edit)
	}
	if len(edits) == 0 {
		return nil
	}
	return map[string]any{"edits": edits}
}
