package bedrockinvoke

import (
	"encoding/base64"
	"maps"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// billingHeaderPrefix starts the system block Claude Code bills by, which Bedrock refuses.
const billingHeaderPrefix = "x-anthropic-billing-header:"

// convertedSystemNote opens the user turn a mid-conversation system message becomes.
const convertedSystemNote = "Operator note (not from the user): the following was originally a " +
	"mid-conversation system-role reminder."

// encryptedReasoningPrefix marks the signature of a thinking block carrying another provider's encrypted
// reasoning (a turn the Responses API served).
const encryptedReasoningPrefix = "litellm_encrypted_reasoning:"

// withoutBillingHeader is the system prompt without its billing header text blocks, nil when nothing is left.
func withoutBillingHeader(system any) any {
	switch s := system.(type) {
	case string:
		if strings.HasPrefix(s, billingHeaderPrefix) {
			return nil
		}
	case []any:
		var kept []any
		for _, b := range s {
			if m, ok := b.(map[string]any); ok {
				text, _ := pyvalue.Get(m, "text", "").(string)
				if pyvalue.Get(m, "type", "") == "text" && strings.HasPrefix(text, billingHeaderPrefix) {
					continue
				}
			}
			kept = append(kept, b)
		}
		if len(kept) == 0 {
			return nil
		}
		return kept
	}
	return system
}

// systemBlocks are the content blocks of a system prompt or a system message's content.
func systemBlocks(v any) []any {
	switch x := v.(type) {
	case nil:
		return nil
	case []any:
		return x
	case string:
		return []any{map[string]any{"type": "text", "text": x}}
	}
	return []any{v}
}

func isSystemMessage(m any) bool { return pyvalue.Map(m)["role"] == "system" }

// normalizeSystemMessages moves the leading system messages into the system prompt and, on a model that
// takes no system message mid-conversation, turns the others into user turns, placed after the tool
// results they would separate from their tool use. The system prompt loses its billing header blocks.
func normalizeSystemMessages(c capabilities, req map[string]any) {
	messages, ok := req["messages"].([]any)
	if !ok {
		return
	}
	leading := 0
	for leading < len(messages) && isSystemMessage(messages[leading]) {
		leading++
	}
	remaining := messages[leading:]
	if !c.midSystem {
		remaining = convertSystemTurns(remaining)
	}
	req["messages"] = remaining
	system := systemBlocks(req["system"])
	for _, m := range messages[:leading] {
		system = append(system, systemBlocks(pyvalue.Map(m)["content"])...)
	}
	if filtered, ok := withoutBillingHeader(system).([]any); ok && len(filtered) > 0 {
		req["system"] = filtered
	} else {
		delete(req, "system")
	}
}

// convertSystemTurns turns each system message into a user turn opening with LiteLLM's operator note; a
// run of them followed by a turn of tool results goes after that turn.
func convertSystemTurns(messages []any) []any {
	var runs [][]any
	for i, m := range messages {
		if i == 0 || isSystemMessage(m) != isSystemMessage(messages[i-1]) {
			runs = append(runs, nil)
		}
		runs[len(runs)-1] = append(runs[len(runs)-1], m)
	}
	var ordered []any
	first := 0
	if len(runs) > 0 && !isSystemMessage(runs[0][0]) {
		ordered = append(ordered, runs[0]...)
		first = 1
	}
	for i := first; i < len(runs); i += 2 {
		var follower []any
		if i+1 < len(runs) {
			follower = runs[i+1]
		}
		if len(follower) > 0 && opensWithToolResults(follower[0]) {
			ordered = append(ordered, follower[0])
			ordered = append(ordered, runs[i]...)
			ordered = append(ordered, follower[1:]...)
		} else {
			ordered = append(ordered, runs[i]...)
			ordered = append(ordered, follower...)
		}
	}
	out := make([]any, len(ordered))
	for i, m := range ordered {
		if isSystemMessage(m) {
			content := []any{map[string]any{"type": "text", "text": convertedSystemNote}}
			m = map[string]any{"role": "user", "content": append(content, systemBlocks(pyvalue.Map(m)["content"])...)}
		}
		out[i] = m
	}
	return out
}

func opensWithToolResults(m any) bool {
	msg := pyvalue.Map(m)
	content := pyvalue.List(msg["content"])
	return msg["role"] == "user" && len(content) > 0 && pyvalue.Map(content[0])["type"] == "tool_result"
}

// withContent is messages with the content blocks of each message rewritten by blocks, which returns the
// blocks kept and whether it changed any; a message left without blocks is dropped.
func withContent(messages []any, blocks func(msg map[string]any, content []any) ([]any, bool)) []any {
	out := make([]any, 0, len(messages))
	for _, m := range messages {
		msg, ok := m.(map[string]any)
		content, isList := msg["content"].([]any)
		if !ok || !isList {
			out = append(out, m)
			continue
		}
		kept, changed := blocks(msg, content)
		switch {
		case !changed:
			out = append(out, m)
		case len(kept) > 0:
			msg = maps.Clone(msg)
			msg["content"] = kept
			out = append(out, msg)
		}
	}
	return out
}

// withoutAdvisorExchanges drops the advisor's tool use and result pairs from the assistant turns, which
// Anthropic refuses without the advisor tool.
func withoutAdvisorExchanges(messages []any) []any {
	return withContent(messages, func(msg map[string]any, content []any) ([]any, bool) {
		ids := map[string]bool{}
		for _, b := range pyvalue.Maps(content) {
			if id, ok := b["id"].(string); ok && b["type"] == "server_tool_use" && b["name"] == "advisor" {
				ids[id] = true
			}
		}
		if msg["role"] != "assistant" || len(ids) == 0 {
			return nil, false
		}
		var kept []any
		for _, b := range content {
			m := pyvalue.Map(b)
			id, _ := m["id"].(string)
			useID, _ := m["tool_use_id"].(string)
			if m["type"] == "server_tool_use" && m["name"] == "advisor" && ids[id] || m["type"] == "advisor_tool_result" && ids[useID] {
				continue
			}
			kept = append(kept, b)
		}
		return kept, true
	})
}

// encryptedReasoning is whether a block is a thinking or redacted_thinking block carrying another
// provider's encrypted reasoning.
func encryptedReasoning(b map[string]any) bool {
	var field any
	switch b["type"] {
	case "thinking":
		field = b["signature"]
	case "redacted_thinking":
		field = b["data"]
	}
	s, ok := field.(string)
	return ok && strings.HasPrefix(s, encryptedReasoningPrefix)
}

// withoutEncryptedReasoning drops the blocks carrying another provider's encrypted reasoning, and unwraps
// the redacted_thinking data Bedrock Converse wrapped in base64.
func withoutEncryptedReasoning(messages []any) []any {
	return withContent(messages, func(_ map[string]any, content []any) ([]any, bool) {
		var kept []any
		changed := false
		for _, b := range content {
			m, ok := b.(map[string]any)
			if ok && encryptedReasoning(m) {
				changed = true
				continue
			}
			if data, isString := m["data"].(string); ok && isString && m["type"] == "redacted_thinking" {
				if payload := converseWrapped(data); payload != "" && payload != data {
					m = maps.Clone(m)
					m["data"] = payload
					b, changed = m, true
				}
			}
			kept = append(kept, b)
		}
		return kept, changed
	})
}

// converseWrapped is the base64 payload data wraps when data is the base64 of base64 ASCII, else "".
func converseWrapped(data string) string {
	decoded, err := strictBase64(data)
	if err != nil {
		return ""
	}
	for _, c := range decoded {
		if c >= 0x80 {
			return ""
		}
	}
	if _, err := strictBase64(string(decoded)); err != nil {
		return ""
	}
	return string(decoded)
}

// strictBase64 is Python's base64.b64decode(s, validate=True).
func strictBase64(s string) ([]byte, error) {
	if strings.ContainsAny(s, "\r\n") {
		return nil, base64.CorruptInputError(0)
	}
	return base64.StdEncoding.DecodeString(s)
}

// withoutUnsignedThinking drops the thinking blocks Claude cannot verify: without a signature, or carrying
// another provider's encrypted reasoning.
func withoutUnsignedThinking(messages []any) []any {
	return withContent(messages, func(_ map[string]any, content []any) ([]any, bool) {
		var kept []any
		for _, b := range content {
			m, ok := b.(map[string]any)
			if ok && encryptedReasoning(m) {
				continue
			}
			if sig, _ := m["signature"].(string); ok && m["type"] == "thinking" && sig == "" {
				continue
			}
			kept = append(kept, b)
		}
		return kept, len(kept) != len(content)
	})
}

// anthropicContextManagement is OpenAI's context_management (a list of compaction entries) as Anthropic's,
// an Anthropic one as it is, or nil when it is neither.
func anthropicContextManagement(cm any) any {
	if m, ok := cm.(map[string]any); ok {
		if _, ok := m["edits"]; ok {
			return cm
		}
	}
	var edits []any
	for _, entry := range pyvalue.Maps(cm) {
		if entry["type"] != "compaction" {
			continue
		}
		edit := map[string]any{"type": "compact_20260112"}
		if threshold := entry["compact_threshold"]; threshold != nil {
			if n, ok := pyvalue.Int(threshold); ok {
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
