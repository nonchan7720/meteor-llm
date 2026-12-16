package messagesbridge

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// mbBadRequest is LiteLLM's BadRequestError: a 400 whose message carries LiteLLM's prefix.
func mbBadRequest(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "litellm.BadRequestError: " + message}
}

// mbUnsupportedParams is LiteLLM's UnsupportedParamsError, also a 400.
func mbUnsupportedParams(message string) error {
	return &hook.HTTPError{StatusCode: http.StatusBadRequest, Detail: "litellm.UnsupportedParamsError: " + message}
}

// mbPreviousResponseIDUnsupported is the handler's answer to a previous_response_id.
const mbPreviousResponseIDUnsupported = "`previous_response_id` is not supported on the Messages API. Continue a " +
	"stored response on the Responses API (`/v1/responses`), or send the earlier turns in `messages`."

// mbMessageRoles are the roles a Messages API message may have.
var mbMessageRoles = map[string]bool{"user": true, "assistant": true, "system": true}

// mbMalformedMessage is LiteLLM's messages_with_valid_roles with drop_params off: the first message that is not an
// object or has no valid role.
func mbMalformedMessage(messages []any) error {
	for i, message := range messages {
		m, ok := message.(map[string]any)
		if !ok {
			return mbBadRequest(fmt.Sprintf("messages.%d: Input does not match the expected shape.", i))
		}
		role, present := m["role"]
		if !present {
			return mbBadRequest(fmt.Sprintf("messages.%d.role: Field required", i))
		}
		s, isString := role.(string)
		switch {
		case isString && mbMessageRoles[s]:
			continue
		case isString && s != "":
			return mbBadRequest(fmt.Sprintf(`messages: Unexpected role "%s". Allowed roles are "user", "assistant" or "system"`, s))
		default:
			return mbBadRequest(fmt.Sprintf("messages.%d.role: Input should be 'user', 'assistant', 'system'", i))
		}
	}
	return nil
}

// mbNonStringText reports whether block is a text block whose text is there but not a string.
func mbNonStringText(block any) bool {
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

// mbMalformedText is LiteLLM's reject_malformed_text with drop_params off: the first user text block, or text block
// inside a tool result, whose text is not a string.
func mbMalformedText(messages []any) error {
	for i, message := range messages {
		m, ok := message.(map[string]any)
		if !ok || m["role"] != "user" {
			continue
		}
		for j, block := range pyvalue.List(m["content"]) {
			if mbNonStringText(block) {
				return mbBadRequest(fmt.Sprintf("messages.%d.content.%d.text: Input should be a valid string", i, j))
			}
			if msg := mbToolResultTextError(block); msg != "" {
				return mbBadRequest(msg)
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
		label += " " + pyvalue.Str(id)
	}
	for k, item := range pyvalue.List(content) {
		if mbNonStringText(item) {
			return fmt.Sprintf("%s content.%d.text: Input should be a valid string", label, k)
		}
	}
	return ""
}

// mbClaudeCodeBillingHeaderPrefix starts the billing line Claude Code puts first in its system prompt.
const mbClaudeCodeBillingHeaderPrefix = "x-anthropic-billing-header:"

// mbIsClaudeCodeBillingHeader is LiteLLM's is_claude_code_billing_header.
func mbIsClaudeCodeBillingHeader(text any) bool {
	s, ok := text.(string)
	if !ok {
		return false
	}
	stripped := strings.TrimSpace(s)
	if strings.ContainsAny(stripped, "\n\r") || !strings.HasPrefix(stripped, mbClaudeCodeBillingHeaderPrefix) {
		return false
	}
	keys := map[string]bool{}
	fields := 0
	for raw := range strings.SplitSeq(strings.TrimPrefix(stripped, mbClaudeCodeBillingHeaderPrefix), ";") {
		field := strings.TrimSpace(raw)
		if field == "" {
			continue
		}
		fields++
		key, value, found := strings.Cut(field, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !found || key == "" || value == "" {
			return false
		}
		keys[key] = true
	}
	return fields > 0 && keys["cc_version"] && keys["cc_entrypoint"]
}

// mbSystemWithoutBillingHeader is LiteLLM's system_without_claude_code_billing_header: the system prompt without
// the billing line Claude Code adds, which changes every turn and would break the prompt cache. A system prompt
// that is neither a string nor a list is nil.
func mbSystemWithoutBillingHeader(system any) any {
	switch x := system.(type) {
	case string:
		firstLine, remainder, _ := strings.Cut(x, "\n")
		if mbIsClaudeCodeBillingHeader(firstLine) {
			return remainder
		}
		return x
	case []any:
		if len(x) > 0 {
			if first, ok := x[0].(map[string]any); ok && first["type"] == "text" && mbIsClaudeCodeBillingHeader(first["text"]) {
				return x[1:]
			}
		}
		return x
	default:
		return nil
	}
}
