package counttokens

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/tokens"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/anthropicmsg"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/messageschat"
)

// The litellm_count_source of a count the provider made, and of the proxy's own estimate (count_source_fields).
const (
	SourceProvider      = "provider"
	SourceLocalEstimate = "local_estimate"
)

// answer is the proxy's answer to a count: {"input_tokens": ..., **_provider_context_management(...),
// **count_source_fields(...)}, in LiteLLM's key order.
type answer struct {
	InputTokens       json.Number     `json:"input_tokens"`
	ContextManagement json.RawMessage `json:"context_management,omitempty"`
	CountSource       string          `json:"litellm_count_source"`
}

// Answer is the proxy's answer to Anthropic's count_tokens reply (a 200): its input_tokens as TokenCountResponse
// reads it (0 when the reply has none), its context_management when it is not null, and the count's source. Any
// other field of the reply is dropped. A reply that is no JSON object, or whose input_tokens is no integer, fails
// inside LiteLLM's counter, which answers it 500.
func Answer(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var reply map[string]any
	if err := dec.Decode(&reply); err != nil || reply == nil || dec.More() {
		return nil, translate.ServerError("CountTokens processing error: the provider's count_tokens reply is not a JSON object")
	}
	tokens, ok := inputTokens(reply)
	if !ok {
		return nil, translate.ServerError(fmt.Sprintf("1 validation error for TokenCountResponse\ntotal_tokens\n  Input should be a valid integer, got %s", jsonvalue.JSONType(reply["input_tokens"])))
	}
	out := answer{InputTokens: tokens, CountSource: SourceProvider}
	if cm := reply["context_management"]; cm != nil {
		b, err := translate.Marshal(cm)
		if err != nil {
			return nil, err
		}
		out.ContextManagement = b
	}
	return translate.Marshal(out)
}

// Estimate is the proxy's answer to a validated count of a model it has no deployment of: litellm.token_counter's
// tokens of the messages, system prompt and tools LiteLLM would send the model, with the encoding of its name. raw
// is the request's body. It fails with tokens.ErrOtherCount for a request LiteLLM counts with what this proxy does
// not have: another tokenizer, or an edit of context_management it runs itself.
func Estimate(raw []byte, counter *tokens.Counter) ([]byte, error) {
	body, keys, err := tokens.DecodeOrdered(raw)
	if err != nil {
		return nil, err
	}
	model, _ := body["model"].(string)
	messages, system, err := prepare(body)
	if err != nil {
		return nil, err
	}
	for _, e := range edits(anthropicContextManagement(body["context_management"])) {
		if typ := jsonvalue.Map(e)["type"]; typ == "clear_tool_uses_20250919" || typ == compactEdit {
			return nil, tokens.ErrOtherCount
		}
	}
	messages, system, err = routedConversation(model, messages, body["messages"], system)
	if err != nil {
		return nil, err
	}
	n, err := counter.Estimate(tokens.Request{
		Model: model, Messages: messages, System: system, Tools: jsonvalue.List(body["tools"]),
		ToolChoice: body["tool_choice"], Keys: keys,
	})
	if e, ok := errors.AsType[*tokens.UnsupportedError](err); ok {
		return nil, translate.BadRequest(e.Message)
	}
	if err != nil && !errors.Is(err, tokens.ErrOtherCount) {
		return nil, translate.ServerError(err.Error())
	}
	if err != nil {
		return nil, err
	}
	return translate.Marshal(answer{InputTokens: json.Number(strconv.Itoa(n)), CountSource: SourceLocalEstimate})
}

var (
	// bedrockClaude are the names without a provider that are a Bedrock Claude model's.
	bedrockClaude = regexp.MustCompile(`anthropic\.claude|^claude-sonnet-4-5-20250929-v1:0$`)
	// openAIName are the names OpenAI's models have: one LiteLLM's model map lists is OpenAI's, another a model of
	// no known provider.
	openAIName = regexp.MustCompile(`^(?:gpt-|o\d|ft:|chat|codex-|computer-use-|daybreak-|omni-|text-|tts-|whisper-|sora-)`)
)

// routedConversation is the messages and system prompt a /v1/messages call reaches the model with, by the API that
// serves it (messages_target): one that takes Messages gets them as they are, the others get no billing header of
// Claude Code, and Chat Completions gets the client's compaction blocks applied. It fails with
// tokens.ErrOtherCount when the model's name does not tell which of them it is and that changes the conversation.
func routedConversation(model string, messages []any, raw, system any) ([]any, any, error) {
	type conversation struct {
		messages []any
		system   any
	}
	native := conversation{messages, system}
	responses := conversation{messages, anthropicmsg.SystemWithoutBillingHeader(system)}
	chatMessages, chatSystem, err := messageschat.BridgedHistory(messages, raw, system)
	if err != nil {
		return nil, nil, err
	}
	chat := conversation{chatMessages, chatSystem}

	var possible []conversation
	provider, _, prefixed := strings.Cut(model, "/")
	switch {
	case prefixed && provider == "anthropic", !prefixed && bedrockClaude.MatchString(model):
		possible = []conversation{native}
	case prefixed && provider == "openai":
		possible = []conversation{responses}
	case prefixed:
		possible = []conversation{native, responses, chat}
	case openAIName.MatchString(model):
		possible = []conversation{responses, chat}
	default:
		possible = []conversation{chat}
	}
	for _, c := range possible[1:] {
		if !reflect.DeepEqual(c, possible[0]) {
			return nil, nil, tokens.ErrOtherCount
		}
	}
	return possible[0].messages, possible[0].system, nil
}

// integerString is the text pydantic's lax int takes: an integer, optionally with zeros after a decimal point.
var integerString = regexp.MustCompile(`^[+-]?\d+(\.0*)?$`)

// inputTokens is reply.get("input_tokens", 0) validated as TokenCountResponse's total_tokens (pydantic's lax int:
// an integer, a float with no fraction, a bool, or a string of an integer).
func inputTokens(reply map[string]any) (json.Number, bool) {
	v, ok := reply["input_tokens"]
	if !ok {
		return "0", true
	}
	switch x := v.(type) {
	case bool:
		if x {
			return "1", true
		}
		return "0", true
	case string:
		s := strings.TrimSpace(x)
		if !integerString.MatchString(s) {
			return "", false
		}
		s, _, _ = strings.Cut(s, ".")
		return integer(s)
	case json.Number:
		if jsonvalue.IsInt(x) {
			return integer(string(x))
		}
		f, ok := jsonvalue.Float(x)
		if !ok || math.IsInf(f, 0) || f != math.Trunc(f) {
			return "", false
		}
		n, _ := big.NewFloat(f).Int(nil)
		return json.Number(n.String()), true
	}
	return "", false
}

// integer is the integer literal s as Python's int prints it.
func integer(s string) (json.Number, bool) {
	n, ok := new(big.Int).SetString(strings.TrimPrefix(s, "+"), 10)
	if !ok {
		return "", false
	}
	return json.Number(n.String()), true
}

// errorTypes is ANTHROPIC_ERROR_TYPE_MAP, the error type of a status (api_error for any other).
var errorTypes = map[int]string{
	http.StatusBadRequest:            "invalid_request_error",
	http.StatusUnauthorized:          "authentication_error",
	http.StatusForbidden:             "permission_error",
	http.StatusNotFound:              "not_found_error",
	http.StatusRequestEntityTooLarge: "request_too_large",
	http.StatusTooManyRequests:       "rate_limit_error",
	http.StatusInternalServerError:   "api_error",
	529:                              "overloaded_error",
}

// ErrorType is AnthropicExceptionMapping.get_error_type.
func ErrorType(status int) string {
	if t, ok := errorTypes[status]; ok {
		return t
	}
	return "api_error"
}

// ErrorBody is the Anthropic error envelope LiteLLM's count_tokens answers a failure with
// (transform_to_anthropic_error, error_type unset): a message that is already an Anthropic error body is passed
// on as it is; any other is wrapped in one typed by the status, its message read from a provider's error object
// when it is one, with the error details of an Anthropic error body quoted inside it lifted next to it. The
// client's x-request-id is the request_id.
func ErrorBody(status int, message, requestID string) ([]byte, error) {
	parsed, _ := decodeObject(message)
	if isAnthropicError(parsed) {
		if requestID != "" {
			if _, ok := parsed["request_id"]; !ok {
				parsed["request_id"] = requestID
			}
		}
		return translate.Marshal(parsed)
	}
	text := any(message)
	if parsed != nil {
		text = messageOf(parsed, message)
	}
	detail := map[string]any{"type": ErrorType(status), "message": text}
	if details := embeddedDetails(message); details != nil {
		detail["details"] = details
	}
	body := map[string]any{"type": "error", "error": detail}
	if requestID != "" {
		body["request_id"] = requestID
	}
	return translate.Marshal(body)
}

// decodeObject is safe_json_loads of s when it is a JSON object.
func decodeObject(s string) (map[string]any, bool) {
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || dec.More() {
		return nil, false
	}
	m, ok := v.(map[string]any)
	return m, ok
}

// isAnthropicError is _is_anthropic_error_dict.
func isAnthropicError(m map[string]any) bool {
	if m == nil || m["type"] != "error" {
		return false
	}
	e, ok := m["error"].(map[string]any)
	if !ok {
		return false
	}
	_, hasType := e["type"]
	_, hasMessage := e["message"]
	return hasType && hasMessage
}

// messageOf is _extract_message_from_dict: Bedrock's detail.message, else Message or message, else the raw text.
func messageOf(m map[string]any, raw string) any {
	if d, ok := m["detail"].(map[string]any); ok {
		return jsonvalue.Get(d, "message", raw)
	}
	for _, k := range []string{"Message", "message"} {
		if v := m[k]; jsonvalue.Truthy(v) {
			return v
		}
	}
	return raw
}

// embeddedDetails is embedded_error_details: error.details of the Anthropic error body that starts at the first
// "{" of raw, when there is one.
func embeddedDetails(raw string) map[string]any {
	start := strings.Index(raw, "{")
	if start < 0 {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(raw[start:]))
	dec.UseNumber()
	var envelope map[string]any
	if dec.Decode(&envelope) != nil || envelope["type"] != "error" {
		return nil
	}
	e, ok := envelope["error"].(map[string]any)
	if !ok {
		return nil
	}
	details, _ := e["details"].(map[string]any)
	return details
}
