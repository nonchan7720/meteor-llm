package messagesbridge

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicmsg"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// mbDescribe is a request value as a message quotes it: its JSON text.
func mbDescribe(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "an unprintable value"
	}
	return string(b)
}

// mbName is a name taken from the request (an id, a tool's name) as a message shows it: a string as
// it is, any other value as JSON.
func mbName(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return mbDescribe(v)
}

// mbPreviousResponseIDUnsupported is the handler's answer to a previous_response_id.
const mbPreviousResponseIDUnsupported = "`previous_response_id` is not supported on the Messages API. Continue a " +
	"stored response on the Responses API (`/v1/responses`), or send the earlier turns in `messages`."

// mbMessageRoles are the roles a Messages API message may have.
var mbMessageRoles = map[string]bool{"user": true, "assistant": true, "system": true}

// mbMalformedMessage is LiteLLM's messages_with_valid_roles with drop_params off: the first message that is not an
// object or has no valid role. A missing role is worded as a missing parameter, which the logs report it as.
func mbMalformedMessage(messages []any) error {
	for i, message := range messages {
		m, ok := message.(map[string]any)
		if !ok {
			return translate.BadRequest(fmt.Sprintf("messages[%d] must be an object, got %s", i, pyvalue.JSONType(message)))
		}
		role, present := m["role"]
		if !present {
			return translate.BadRequest(fmt.Sprintf("missing required parameter: messages[%d].role", i))
		}
		if s, ok := role.(string); !ok || !mbMessageRoles[s] {
			return translate.BadRequest(fmt.Sprintf("messages[%d].role %s is none of user, assistant and system", i, mbDescribe(role)))
		}
	}
	return nil
}

// mbMalformedText is LiteLLM's reject_malformed_text with drop_params off: the first user text block, or text block
// inside a tool result, whose text is not a string.
func mbMalformedText(messages []any) error {
	for i, message := range messages {
		m, ok := message.(map[string]any)
		if !ok || m["role"] != "user" {
			continue
		}
		for j, block := range pyvalue.List(m["content"]) {
			if anthropicmsg.NonStringText(block) {
				return translate.BadRequest(fmt.Sprintf("messages[%d].content[%d].text must be a string, got %s",
					i, j, pyvalue.JSONType(pyvalue.Map(block)["text"])))
			}
			if msg := mbToolResultTextError(block); msg != "" {
				return translate.BadRequest(msg)
			}
		}
	}
	return nil
}

func mbToolResultTextError(block any) string {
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
		label += " " + mbName(id)
	}
	for k, item := range pyvalue.List(content) {
		if anthropicmsg.NonStringText(item) {
			return fmt.Sprintf("%s: content[%d].text must be a string, got %s", label, k, pyvalue.JSONType(pyvalue.Map(item)["text"]))
		}
	}
	return ""
}

// mbSystemWithoutBillingHeader is LiteLLM's system_without_claude_code_billing_header: the system prompt without
// the billing line Claude Code adds, which changes every turn and would break the prompt cache. A system prompt
// that is neither a string nor a list is nil.
func mbSystemWithoutBillingHeader(system any) any {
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
