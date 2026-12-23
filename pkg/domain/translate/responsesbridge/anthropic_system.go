package responsesbridge

import (
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/thinking"
)

// System messages of the Chat Completions pivot on the Anthropic wire (AnthropicConfig's
// translate_system_message and mid_conversation_system.py): the leading run becomes the top-level
// system parameter, a later one stays in the conversation where the model accepts it there, or
// becomes a user turn behind an operator note.

const convertedSystemNote = "Operator note (not from the user): the following was originally a mid-conversation system-role reminder."

// systemTextPart is a non-empty text part of a system message with its cache_control.
type systemTextPart struct {
	text         string
	cacheControl map[string]any
}

// leadingSystemRun splits the leading system messages off the conversation.
func leadingSystemRun(messages []map[string]any) (leading, rest []map[string]any) {
	n := 0
	for n < len(messages) && messages[n]["role"] == "system" {
		n++
	}
	return messages[:n], messages[n:]
}

// topLevelSystem is translate_system_message: blank text is skipped, cache_control is kept as sent.
func topLevelSystem(run []map[string]any) []any {
	var blocks []any
	for _, msg := range run {
		switch content := msg["content"].(type) {
		case string:
			if strings.TrimSpace(content) == "" {
				continue
			}
			block := map[string]any{"type": "text", "text": content}
			if cc, ok := msg["cache_control"]; ok {
				block["cache_control"] = jsonvalue.Clone(cc)
			}
			blocks = append(blocks, block)
		case []any:
			for _, p := range content {
				part, ok := jsonvalue.Object(p)
				if !ok {
					continue
				}
				text := part["text"]
				blank := !jsonvalue.Truthy(text)
				if s, isStr := text.(string); isStr {
					blank = strings.TrimSpace(s) == ""
				}
				if part["type"] == "text" && blank {
					continue
				}
				block := map[string]any{"type": part["type"], "text": text}
				if cc, ok := part["cache_control"]; ok {
					block["cache_control"] = jsonvalue.Clone(cc)
				}
				blocks = append(blocks, block)
			}
		}
	}
	return blocks
}

// normalizedCacheControl is _cache_control: only the ephemeral shape Anthropic accepts.
func normalizedCacheControl(v any) map[string]any {
	cc, ok := jsonvalue.Object(v)
	if !ok || cc["type"] != "ephemeral" {
		return nil
	}
	switch cc["ttl"] {
	case "1h", "5m":
		return map[string]any{"type": "ephemeral", "ttl": cc["ttl"]}
	}
	return map[string]any{"type": "ephemeral"}
}

func systemTextParts(msg map[string]any) []systemTextPart {
	switch content := msg["content"].(type) {
	case string:
		if content == "" {
			return nil
		}
		return []systemTextPart{{content, normalizedCacheControl(msg["cache_control"])}}
	case []any:
		var parts []systemTextPart
		for _, p := range content {
			part, ok := jsonvalue.Object(p)
			if !ok || part["type"] != "text" {
				continue
			}
			if text, ok := jsonvalue.Text(part["text"]); ok && text != "" {
				parts = append(parts, systemTextPart{text, normalizedCacheControl(part["cache_control"])})
			}
		}
		return parts
	}
	return nil
}

func (p systemTextPart) block() map[string]any {
	block := map[string]any{"type": "text", "text": p.text}
	if p.cacheControl != nil {
		block["cache_control"] = p.cacheControl
	}
	return block
}

// systemAsUser is system_message_as_user.
func systemAsUser(msg map[string]any) map[string]any {
	content := []any{map[string]any{"type": "text", "text": convertedSystemNote}}
	for _, part := range systemTextParts(msg) {
		content = append(content, part.block())
	}
	return map[string]any{"role": "user", "content": content}
}

func convertedUserTurns(run []map[string]any) []map[string]any {
	var out []map[string]any
	for _, msg := range run {
		if len(systemTextParts(msg)) > 0 {
			out = append(out, systemAsUser(msg))
		}
	}
	return out
}

func mergedSystemMessage(run []map[string]any) []map[string]any {
	var content []any
	for _, msg := range run {
		for _, part := range systemTextParts(msg) {
			content = append(content, part.block())
		}
	}
	if len(content) == 0 {
		return nil
	}
	return []map[string]any{{"role": "system", "content": content}}
}

// anthropicSystemMessage is anthropic_system_messages: the wire message of a kept system message.
func anthropicSystemMessage(msg map[string]any) []any {
	merged := mergedSystemMessage([]map[string]any{msg})
	if merged == nil {
		return nil
	}
	return []any{merged[0]}
}

func isUserType(msg map[string]any) bool {
	switch msg["role"] {
	case "user", "tool", "function":
		return true
	}
	return false
}

// placeMidConversationSystem is place_mid_conversation_system for the messages after the leading
// system run.
func placeMidConversationSystem(messages []map[string]any, flagged bool) []map[string]any {
	hasSystem := false
	for _, msg := range messages {
		if msg["role"] == "system" {
			hasSystem = true
			break
		}
	}
	if !hasSystem {
		return messages
	}
	if flagged {
		return placedForFlaggedModel(messages)
	}
	return convertedForUnflaggedModel(messages)
}

// convertedForUnflaggedModel turns every system message into a user turn in place; system messages
// among one turn's tool results follow the last of those results.
func convertedForUnflaggedModel(messages []map[string]any) []map[string]any {
	var out []map[string]any
	for start := 0; start < len(messages); {
		inSegment := func(m map[string]any) bool {
			return m["role"] == "system" || m["role"] == "tool" || m["role"] == "function"
		}
		end := start + 1
		for end < len(messages) && inSegment(messages[end]) == inSegment(messages[start]) {
			end++
		}
		var reminders []map[string]any
		for _, msg := range messages[start:end] {
			if msg["role"] == "system" {
				reminders = append(reminders, msg)
			} else {
				out = append(out, msg)
			}
		}
		out = append(out, convertedUserTurns(reminders)...)
		start = end
	}
	return out
}

// typeBlock is a maximal group of consecutive non-system messages of the same user-type-ness.
type typeBlock struct {
	isUser  bool
	indices []int
}

func userTypeBlocks(messages []map[string]any) []typeBlock {
	var blocks []typeBlock
	for i, msg := range messages {
		if msg["role"] == "system" {
			continue
		}
		isUser := isUserType(msg)
		if n := len(blocks); n > 0 && blocks[n-1].isUser == isUser {
			blocks[n-1].indices = append(blocks[n-1].indices, i)
			continue
		}
		blocks = append(blocks, typeBlock{isUser, []int{i}})
	}
	return blocks
}

// messageRenders: whether the prompt factory puts a block on the wire for the message.
func messageRenders(msg map[string]any) bool {
	switch msg["role"] {
	case "tool", "function":
		return true
	case "assistant":
		content := msg["content"]
		if _, isStr := content.(string); isStr {
			return true
		}
		parts, _ := jsonvalue.Array(content)
		for _, p := range parts {
			part, _ := jsonvalue.Object(p)
			partType, _ := jsonvalue.Text(part["type"])
			switch {
			case partType == "thinking" || partType == "redacted_thinking":
				if thinking.Verifiable(part) {
					return true
				}
			case partType == "text" || partType == "server_tool_use" || strings.HasSuffix(partType, "_tool_result"):
				return true
			}
		}
		blocks, _ := jsonvalue.Array(msg["thinking_blocks"])
		for _, b := range blocks {
			if block, ok := jsonvalue.Object(b); ok && thinking.Verifiable(block) {
				return true
			}
		}
		return jsonvalue.Truthy(msg["tool_calls"]) || jsonvalue.Truthy(msg["function_call"])
	}
	content := msg["content"]
	if _, isStr := content.(string); isStr || !jsonvalue.Truthy(content) {
		return true
	}
	parts, _ := jsonvalue.Array(content)
	for _, p := range parts {
		part, _ := jsonvalue.Object(p)
		switch part["type"] {
		case "text", "image_url", "document", "file":
			return true
		}
	}
	return false
}

// placedForFlaggedModel keeps system messages as role "system" where Anthropic accepts them: a
// run after a user turn stays there, a run after an assistant turn moves behind the user turn that
// follows it, and a run with no such anchor becomes user turns in place.
func placedForFlaggedModel(messages []map[string]any) []map[string]any {
	blocks := userTypeBlocks(messages)
	blockOf := map[int]int{}
	for bi, b := range blocks {
		for _, i := range b.indices {
			blockOf[i] = bi
		}
	}
	renders := func(b typeBlock) bool {
		for _, i := range b.indices {
			if messageRenders(messages[i]) {
				return true
			}
		}
		return false
	}
	// mayFollowFrom[i]: a system message placed before block i lands before an assistant turn or ends
	// the array.
	mayFollowFrom := make([]bool, len(blocks)+1)
	mayFollowFrom[len(blocks)] = true
	for bi := len(blocks) - 1; bi >= 0; bi-- {
		if renders(blocks[bi]) {
			mayFollowFrom[bi] = !blocks[bi].isUser
		} else {
			mayFollowFrom[bi] = mayFollowFrom[bi+1]
		}
	}
	anchorable := func(bi int) bool { return renders(blocks[bi]) && mayFollowFrom[bi+1] }

	anchoredRuns := map[int][][]int{}
	convertedAfter := map[int][]int{}
	for start := 0; start < len(messages); {
		if messages[start]["role"] != "system" {
			start++
			continue
		}
		end := start
		for end < len(messages) && messages[end]["role"] == "system" {
			end++
		}
		run := make([]int, 0, end-start)
		for i := start; i < end; i++ {
			run = append(run, i)
		}
		anchor := -1
		neighbour := end
		if start > 0 && isUserType(messages[start-1]) {
			neighbour = start - 1
		}
		if neighbour < len(messages) && isUserType(messages[neighbour]) && anchorable(blockOf[neighbour]) {
			anchor = blockOf[neighbour]
		}
		if anchor >= 0 {
			anchoredRuns[anchor] = append(anchoredRuns[anchor], run)
		} else {
			convertedAfter[start-1] = run
		}
		start = end
	}
	pick := func(indices []int) []map[string]any {
		out := make([]map[string]any, len(indices))
		for i, idx := range indices {
			out[i] = messages[idx]
		}
		return out
	}
	var out []map[string]any
	if run, ok := convertedAfter[-1]; ok {
		out = append(out, convertedUserTurns(pick(run))...)
	}
	for bi, b := range blocks {
		for _, i := range b.indices {
			out = append(out, messages[i])
			if run, ok := convertedAfter[i]; ok {
				out = append(out, convertedUserTurns(pick(run))...)
			}
		}
		if b.isUser {
			var anchored []map[string]any
			for _, run := range anchoredRuns[bi] {
				anchored = append(anchored, pick(run)...)
			}
			out = append(out, mergedSystemMessage(anchored)...)
		}
	}
	return out
}
