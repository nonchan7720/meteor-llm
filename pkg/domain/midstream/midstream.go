// Package midstream is what a streamed call does when its stream fails once it started, as
// LiteLLM's router does.
//
// Until the stream sent output (the Responses API's events past response.created, in_progress and
// queued; the Messages API's first content_block_delta), its events are held back: a failure is
// retried or sent to a fallback as if the deployment had refused the call, and the client never sees
// the failed stream. Once output went out, a Messages stream ends with its error. A Responses stream
// that sent text (and began no tool call) goes on with a fallback asked to continue the text where it
// stopped: the fallback's events follow the ones already sent (see Stitch).
//
// A Chat Completions stream is held back only until its first chunk, which LiteLLM's router reads before
// it answers. After it, a stream that generated nothing yet goes on with a fallback, whose whole answer
// follows the chunks already sent; one that did ends with its error.
package midstream

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/nonchan7720/meteor-llm/pkg/domain/hook"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
)

// MaxHeld is how many events are held back at most: past it, the stream counts as having sent
// output.
const MaxHeld = 200

// lifecycle are the Responses events that come before any output.
var lifecycle = []string{"response.created", "response.in_progress", "response.queued"}

// toolCalls are the output items that are a call of the client's tools.
var toolCalls = []string{
	"function_call", "custom_tool_call", "mcp_approval_request", "computer_call", "local_shell_call",
	"shell_call", "apply_patch_call",
}

// Progress is how far one deployment's stream got, read from the events the client gets.
type Progress struct {
	output   bool
	held     int
	text     strings.Builder
	all      strings.Builder
	toolCall bool
}

// See reads one event of the stream.
func (p *Progress) See(ct hook.CallType, data []byte) {
	var ev struct {
		Type  string          `json:"type"`
		Delta json.RawMessage `json:"delta"`
		Item  *struct {
			Type string `json:"type"`
		} `json:"item"`
	}
	if json.Unmarshal(data, &ev) != nil {
		return
	}
	switch ct {
	case hook.CallTypeResponses:
		if !slices.Contains(lifecycle, ev.Type) {
			p.output = true
		}
		switch ev.Type {
		case "response.output_text.delta":
			var s string
			if json.Unmarshal(ev.Delta, &s) == nil {
				p.text.WriteString(s)
				p.all.WriteString(s)
			}
		case "response.function_call_arguments.delta", "response.custom_tool_call_input.delta":
			p.toolCall = true
			var s string
			if json.Unmarshal(ev.Delta, &s) == nil {
				p.all.WriteString(s)
			}
		case "response.output_item.added", "response.output_item.done":
			if ev.Item != nil && slices.Contains(toolCalls, ev.Item.Type) {
				p.toolCall = true
			}
		}
	case hook.CallTypeCompletion:
		p.seeChat(data)
	case hook.CallTypeAnthropicMessages:
		if ev.Type == "content_block_delta" {
			p.output = true
			var d struct {
				Text        string `json:"text"`
				PartialJSON string `json:"partial_json"`
			}
			if json.Unmarshal(ev.Delta, &d) == nil {
				p.all.WriteString(d.Text + d.PartialJSON)
			}
		}
	}
	if !p.output && ct != hook.CallTypeCompletion {
		p.held++
		p.output = p.held >= MaxHeld
	}
}

// generatedFields are the fields of a chat delta whose value, if any, is generated content
// (_CONTENT_DELTA_KEYS); a refusal or a finish reason is none.
var generatedFields = []string{
	"content", "tool_calls", "function_call", "reasoning_content", "reasoning_details", "thinking_blocks",
	"reasoning_items", "audio", "images", "annotations",
}

// seeChat reads a chunk of a Chat Completions stream: output is what its first choice generated
// (_stream_chunks_have_generated_content).
func (p *Progress) seeChat(data []byte) {
	var chunk struct {
		Choices []struct {
			Delta map[string]any `json:"delta"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &chunk) != nil {
		return
	}
	for i, c := range chunk.Choices {
		for _, k := range generatedFields {
			p.output = p.output || i == 0 && jsonvalue.Truthy(c.Delta[k])
		}
	}
}

// Output is whether the stream sent output (or held back too many events to hold more).
func (p *Progress) Output() bool { return p.output }

// Text is the text the stream sent (its output_text deltas).
func (p *Progress) Text() string { return p.text.String() }

// Generated is all the stream generated: its text and the input of its tool calls. A cut stream's
// output tokens are estimated from it.
func (p *Progress) Generated() string { return p.all.String() }

// ToolCall is whether the stream began a call of the client's tools.
func (p *Progress) ToolCall() bool { return p.toolCall }

// Continuable is whether a failure of status (0 for none) lets a Responses stream that sent text
// continue on a fallback: the provider's own failure or a rate limit, as LiteLLM's
// MidStreamFallbackError is raised for.
func Continuable(status int) bool {
	return status == 0 || status == http.StatusTooManyRequests || status >= http.StatusInternalServerError
}

// ceilings are the request parameters that bound the output.
var ceilings = []string{"max_tokens", "max_completion_tokens", "max_output_tokens"}

// Continuation is a Responses call being continued on fallbacks: its input and the text the client
// got so far.
type Continuation struct {
	input any
	text  string
}

// NewContinuation starts the continuation of the call with request body.
func NewContinuation(body map[string]any) *Continuation {
	return &Continuation{input: body["input"]}
}

// Next is the request asking a fallback to continue, after body (the request last sent) was cut
// once it streamed text; text is all the text the client got so far, and tokens counts the tokens
// of a text. The input becomes the original one, then the text as the assistant's, then a request
// to continue it; the output limits shrink by the tokens of the text body's stream added. ok is false when the request may not be continued: it constrains the output
// (a format, a forced tool call, several choices) or its limits are spent.
func (c *Continuation) Next(body map[string]any, text string, tokens func(string) int) (map[string]any, bool) {
	if constrained(body) {
		return nil, false
	}
	next := maps.Clone(body)
	used := tokens(strings.TrimPrefix(text, c.text))
	if !reduce(next, used) {
		return nil, false
	}
	if extra, ok := body["extra_body"].(map[string]any); ok {
		extra = maps.Clone(extra)
		if !reduce(extra, used) {
			return nil, false
		}
		next["extra_body"] = extra
	}
	c.text = text
	next["input"] = append(inputItems(c.input),
		map[string]any{"type": "message", "role": "assistant", "content": []any{
			map[string]any{"type": "output_text", "text": c.text},
		}},
		c.instruction())
	return next, true
}

// Prefilled is body as a deployment that takes a partial answer as its own (a Claude prefill) gets
// it: without the request to continue. A body that is no continuation is returned as it is.
func (c *Continuation) Prefilled(body map[string]any) map[string]any {
	items, ok := body["input"].([]any)
	if !ok || len(items) == 0 || c.text == "" || !jsonEqual(items[len(items)-1], c.instruction()) {
		return body
	}
	out := maps.Clone(body)
	out["input"] = slices.Clone(items[:len(items)-1])
	return out
}

func (c *Continuation) instruction() map[string]any {
	seam := "It ends without trailing whitespace, so begin with a space if your first word starts a new word."
	if r := []rune(c.text); len(r) > 0 && isSpace(r[len(r)-1]) {
		seam = "It already ends with whitespace, so do not add another space before your first word."
	}
	ending := []rune(c.text)
	ending = ending[max(len(ending)-100, 0):]
	var quoted strings.Builder
	pytext.EncodeJSON(&quoted, string(ending), ", ", ": ", false)
	text := "The previous assistant response was interrupted mid-stream. It ended with " + quoted.String() +
		". Continue exactly where it stopped, so your first characters are the ones that would have come right " +
		"after it, and do not repeat any of its content. " + seam + " Your response must read as a seamless continuation."
	return map[string]any{"type": "message", "role": "user", "content": []any{
		map[string]any{"type": "input_text", "text": text},
	}}
}

// inputItems are a request's input as a list of items: a text is one user message, anything else
// but a list is dropped.
func inputItems(input any) []any {
	switch v := input.(type) {
	case string:
		return []any{map[string]any{"type": "message", "role": "user", "content": []any{
			map[string]any{"type": "input_text", "text": v},
		}}}
	case []any:
		return slices.Clone(v)
	}
	return []any{}
}

// constrained is a request whose output is constrained: text cannot simply go on.
func constrained(body map[string]any) bool {
	sent := maps.Clone(body)
	if extra, ok := body["extra_body"].(map[string]any); ok {
		maps.Copy(sent, extra)
	}
	textFormat := any(nil)
	if t, ok := sent["text"].(map[string]any); ok {
		textFormat = t["format"]
	}
	n, isInt := integer(sent["n"])
	return (isInt && n > 1) ||
		notText(sent["response_format"]) || notText(textFormat) ||
		sent["text_format"] != nil ||
		forcesToolCall(sent["tool_choice"]) ||
		sent["merge_reasoning_content_in_choices"] == true
}

// notText is a response format other than plain text.
func notText(format any) bool {
	if format == nil {
		return false
	}
	m, ok := format.(map[string]any)
	return !ok || len(m) != 1 || m["type"] != "text"
}

// forcesToolCall is a tool_choice that forces a tool call (allowed_tools in auto mode leaves text open).
func forcesToolCall(choice any) bool {
	if choice == "required" {
		return true
	}
	m, ok := choice.(map[string]any)
	return ok && (m["type"] != "allowed_tools" || m["mode"] != "auto")
}

// reduce takes used from the output limits of params; false when one is spent.
func reduce(params map[string]any, used int) bool {
	for _, k := range ceilings {
		n, ok := integer(params[k])
		if !ok {
			continue
		}
		left := n - int64(used)
		if left <= 0 {
			return false
		}
		params[k] = json.Number(strconv.FormatInt(left, 10))
	}
	return true
}

// integer is a whole JSON number.
func integer(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case int:
		return int64(n), true
	case int64:
		return n, true
	}
	return 0, false
}

func jsonEqual(a, b any) bool {
	x, err1 := translate.Marshal(a)
	y, err2 := translate.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

// isSpace is Python's str.isspace for one character.
func isSpace(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }

// resendable is the whitespace text ends with, which a fallback may send again: Anthropic strips it
// from a prefill, and the model then writes it back. None for text that is only whitespace.
func resendable(text string) string {
	trimmed := strings.TrimRightFunc(text, isSpace)
	if strings.TrimLeftFunc(trimmed, isSpace) == "" {
		return ""
	}
	return text[len(trimmed):]
}

// Text is the text the client got of the call so far.
func (c *Continuation) Text() string { return c.text }
