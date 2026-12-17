package messagesbridge

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicmsg"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
)

// describe is a request value as a message quotes it: its JSON text.
func describe(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "an unprintable value"
	}
	return string(b)
}

// name is a name taken from the request (an id, a tool's name) as a message shows it: a string as
// it is, any other value as JSON.
func name(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return describe(v)
}

// previousResponseIDUnsupported is the handler's answer to a previous_response_id.
const previousResponseIDUnsupported = "`previous_response_id` is not supported on the Messages API. Continue a " +
	"stored response on the Responses API (`/v1/responses`), or send the earlier turns in `messages`."

// messageRoles are the roles a Messages API message may have.
var messageRoles = map[string]bool{"user": true, "assistant": true, "system": true}

// malformedMessage is LiteLLM's messages_with_valid_roles with drop_params off: the first message that is not an
// object or has no valid role. A missing role is worded as a missing parameter, which the logs report it as.
func malformedMessage(messages []any) error {
	for i, message := range messages {
		m, ok := message.(map[string]any)
		if !ok {
			return translate.BadRequest(fmt.Sprintf("messages[%d] must be an object, got %s", i, jsonvalue.JSONType(message)))
		}
		role, present := m["role"]
		if !present {
			return translate.BadRequest(fmt.Sprintf("missing required parameter: messages[%d].role", i))
		}
		if s, ok := role.(string); !ok || !messageRoles[s] {
			return translate.BadRequest(fmt.Sprintf("messages[%d].role %s is none of user, assistant and system", i, describe(role)))
		}
	}
	return nil
}

// malformedText is LiteLLM's reject_malformed_text with drop_params off: the first user text block, or text block
// inside a tool result, whose text is not a string.
func malformedText(messages []any) error {
	for i, message := range messages {
		m, ok := message.(map[string]any)
		if !ok || m["role"] != "user" {
			continue
		}
		for j, block := range jsonvalue.List(m["content"]) {
			if anthropicmsg.NonStringText(block) {
				return translate.BadRequest(fmt.Sprintf("messages[%d].content[%d].text must be a string, got %s",
					i, j, jsonvalue.JSONType(jsonvalue.Map(block)["text"])))
			}
			if msg := toolResultTextError(block); msg != "" {
				return translate.BadRequest(msg)
			}
		}
	}
	return nil
}

func toolResultTextError(block any) string {
	m, ok := block.(map[string]any)
	if !ok || m["type"] != "tool_result" {
		return ""
	}
	content, present := m["content"]
	if !present {
		return ""
	}
	label := "tool_result"
	if id, ok := m["tool_use_id"]; ok {
		label += " " + name(id)
	}
	for k, item := range jsonvalue.List(content) {
		if anthropicmsg.NonStringText(item) {
			return fmt.Sprintf("%s: content[%d].text must be a string, got %s", label, k, jsonvalue.JSONType(jsonvalue.Map(item)["text"]))
		}
	}
	return ""
}

// systemWithoutBillingHeader is LiteLLM's system_without_claude_code_billing_header: the system prompt without
// the billing line Claude Code adds, which changes every turn and would break the prompt cache. A system prompt
// that is neither a string nor a list is nil.
func systemWithoutBillingHeader(system any) any {
	switch x := system.(type) {
	case string:
		firstLine, remainder, _ := strings.Cut(x, "\n")
		if anthropicmsg.IsClaudeCodeBillingHeader(firstLine) {
			return remainder
		}
		return x
	case []any:
		if len(x) > 0 {
			if first, ok := x[0].(map[string]any); ok && first["type"] == "text" && anthropicmsg.IsClaudeCodeBillingHeader(first["text"]) {
				return x[1:]
			}
		}
		return x
	default:
		return nil
	}
}
