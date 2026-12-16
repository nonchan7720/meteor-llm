package messagesbridge

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// mbIncompleteStreamMessage is LiteLLM's INCOMPLETE_STREAM_ERROR_MESSAGE, the error a stream that ends without its
// terminal event closes with.
const mbIncompleteStreamMessage = "Provider stream ended before emitting a message_stop event; the response is " +
	"incomplete and any partial content (e.g. tool_use input JSON) may be truncated."

// NewMessagesStream translates the Responses API event stream answering a Messages request (body is the client's
// Messages request; requestModel the model name the client asked for) into the Messages API's events, as LiteLLM's
// AnthropicResponsesStreamWrapper does.
//
// The body is not read: what LiteLLM takes from the request for the stream (the client tool-search tool's name, the
// context-management edits it emulates) is not ported.
func NewMessagesStream(_ map[string]any, requestModel string) translate.Stream {
	return &mbStream{
		model:                 requestModel,
		messageID:             "msg_" + ids.UUID(),
		currentBlock:          -1,
		itemBlocks:            map[string]int{},
		pendingTools:          map[string]bool{},
		settledToolInputs:     map[int]bool{},
		thinkingWithoutItemID: -1,
	}
}

// mbStream is LiteLLM's AnthropicResponsesStreamWrapper: the state one translated stream keeps.
type mbStream struct {
	model     string
	messageID string
	// currentBlock is the index of the last content block opened, -1 before the first.
	currentBlock int
	// itemBlocks is the content block each output item id opened.
	itemBlocks map[string]int
	// pendingTools are the item ids of the function calls opened as tool_use blocks.
	pendingTools map[string]bool
	// settledToolInputs are the blocks whose tool input was streamed or closed.
	settledToolInputs map[int]bool
	// thinkingWithoutItemID is the thinking block reasoning deltas without an item id opened, -1 when none is open.
	thinkingWithoutItemID int
	summarySent           mbSentThinking
	reasoningTextSent     mbSentThinking
	sentMessageStart      bool
	sentMessageStop       bool
	failed                bool
	refusalText           string
	queue                 []map[string]any
}

// Event translates one upstream event. LiteLLM's iterator sends message_start before it reads the upstream, and
// reads no further once the stream failed.
func (s *mbStream) Event(_ string, data []byte, emit translate.Emit) error {
	if s.failed {
		return nil
	}
	s.startMessage()
	if err := s.process(data); err != nil {
		return err
	}
	return s.flush(emit)
}

// Close ends the stream: one that ended without its terminal event, or before any event, closes with an error.
func (s *mbStream) Close(emit translate.Emit) error {
	s.startMessage()
	if !s.sentMessageStop && !s.failed {
		s.fail(500, mbIncompleteStreamMessage)
	}
	return s.flush(emit)
}

func (s *mbStream) startMessage() {
	if s.sentMessageStart {
		return
	}
	s.sentMessageStart = true
	s.queue = append(s.queue, map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            s.messageID,
			"type":          "message",
			"role":          "assistant",
			"content":       []any{},
			"model":         s.model,
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage": map[string]any{
				"input_tokens":                0,
				"output_tokens":               0,
				"cache_creation_input_tokens": 0,
				"cache_read_input_tokens":     0,
			},
		},
	})
}

// flush emits the queued events, each under its type.
func (s *mbStream) flush(emit translate.Emit) error {
	queue := s.queue
	s.queue = nil
	for _, chunk := range queue {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(chunk); err != nil {
			return fmt.Errorf("messagesbridge: encode %v event: %w", chunk["type"], err)
		}
		name, _ := chunk["type"].(string)
		emit(name, bytes.TrimSuffix(b.Bytes(), []byte("\n")))
	}
	return nil
}

// process decodes one upstream event and queues what it translates to. Like LiteLLM's Responses stream, it skips
// [DONE] and data that is not a JSON object, and reads an object with an error but no type as an error event.
func (s *mbStream) process(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || string(data) == "[DONE]" {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return fmt.Errorf("messagesbridge: upstream event is not JSON: %w", err)
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("messagesbridge: upstream event is not JSON: data after the value")
	}
	event, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	eventType := event["type"]
	if _, hasError := event["error"]; eventType == nil && hasError {
		eventType = "error"
	}
	switch eventType {
	case "response.created":
		s.startMessage()
	case "response.output_item.added":
		s.itemAdded(event)
	case "response.refusal.delta":
		s.refusalDelta(event)
	case "response.output_text.delta":
		itemID, hasID := mbItemID(event["item_id"])
		s.queueDelta(s.textBlock(itemID, hasID), map[string]any{"type": "text_delta", "text": pyvalue.Get(event, "delta", "")})
	case "response.reasoning_summary_part.added":
		s.summaryPartAdded(event)
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		s.reasoningDelta(event, eventType == "response.reasoning_summary_text.delta")
	case "response.function_call_arguments.delta":
		s.argumentsDelta(event)
	case "response.function_call_arguments.done":
		s.streamUnstreamedToolInput(event["item_id"], event["arguments"])
	case "response.output_item.done":
		s.itemDone(pyvalue.Map(event["item"]))
	case "response.failed":
		s.fail(mbStreamErrorStatusAndMessage(pyvalue.Map(event["response"])["error"]))
	case "error":
		s.fail(mbStreamErrorStatusAndMessage(mbErrorEventError(event)))
	case "response.completed", "response.incomplete":
		s.complete(pyvalue.Map(event["response"]))
	}
	return nil
}

// mbItemID is an item id LiteLLM keys a block by: a non-empty string.
func mbItemID(v any) (string, bool) {
	id, ok := v.(string)
	return id, ok && id != ""
}

// blockOf is the block an event's item id names, or, without an id, the block opened last; -1 when there is none.
func (s *mbStream) blockOf(itemID string, hasID bool) int {
	if !hasID {
		return s.currentBlock
	}
	if index, ok := s.itemBlocks[itemID]; ok {
		return index
	}
	return -1
}

// openBlock queues a content_block_start for the next block, kept under the item id when there is one.
func (s *mbStream) openBlock(itemID string, hasID bool, block map[string]any) int {
	s.currentBlock++
	if hasID {
		s.itemBlocks[itemID] = s.currentBlock
	}
	s.queue = append(s.queue, map[string]any{"type": "content_block_start", "index": s.currentBlock, "content_block": block})
	return s.currentBlock
}

func (s *mbStream) queueDelta(index int, delta map[string]any) {
	s.queue = append(s.queue, map[string]any{"type": "content_block_delta", "index": index, "delta": delta})
}

func (s *mbStream) queueStop(index int) {
	s.queue = append(s.queue, map[string]any{"type": "content_block_stop", "index": index})
}

// textBlock is the block a text delta goes to, a text block opened for it when there is none: some providers skip
// response.output_item.added.
func (s *mbStream) textBlock(itemID string, hasID bool) int {
	if index := s.blockOf(itemID, hasID); index >= 0 {
		return index
	}
	return s.openBlock(itemID, hasID, map[string]any{"type": "text", "text": ""})
}

// itemAdded opens a text block for a message and a tool_use block for a function call; other items open theirs
// when their content arrives, or when they are done.
func (s *mbStream) itemAdded(event map[string]any) {
	item := pyvalue.Map(event["item"])
	itemID, hasID := mbItemID(item["id"])
	switch item["type"] {
	case "message":
		s.openBlock(itemID, hasID, map[string]any{"type": "text", "text": ""})
	case "function_call":
		if hasID {
			s.pendingTools[itemID] = true
		}
		s.openBlock(itemID, hasID, map[string]any{
			"type":  "tool_use",
			"id":    mbOr(item["call_id"], ""),
			"name":  mbOr(item["name"], ""),
			"input": map[string]any{},
		})
	}
}

// refusalDelta streams refusal text as text, and keeps it for the stop details.
func (s *mbStream) refusalDelta(event map[string]any) {
	delta, ok := pyvalue.Get(event, "delta", "").(string)
	if !ok || delta == "" {
		return
	}
	s.refusalText += delta
	itemID, hasID := mbItemID(event["item_id"])
	s.queueDelta(s.textBlock(itemID, hasID), map[string]any{"type": "text_delta", "text": delta})
}

// summaryPartAdded separates a reasoning item's summary parts inside its one thinking block.
func (s *mbStream) summaryPartAdded(event map[string]any) {
	itemID, isString := event["item_id"].(string)
	index, ok := s.itemBlocks[itemID]
	if !isString || !ok || !mbNonZeroInt(event["summary_index"]) {
		return
	}
	s.queueDelta(index, map[string]any{"type": "thinking_delta", "thinking": mbReasoningSummarySeparator})
}

// mbNonZeroInt is whether v is a Python int (bool included) other than 0.
func mbNonZeroInt(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	if !pyvalue.IsInt(v) {
		return false
	}
	n, ok := pyvalue.Number(v)
	return ok && n != 0
}

// reasoningDelta streams reasoning summary or raw reasoning text as thinking, opening the thinking block on the
// first non-empty delta so a reasoning item without text leaves no empty thinking block.
func (s *mbStream) reasoningDelta(event map[string]any, summary bool) {
	itemID, hasID := mbItemID(event["item_id"])
	delta := pyvalue.Get(event, "delta", "")
	index := s.blockOf(itemID, hasID)
	if index < 0 {
		if !pyvalue.Truthy(delta) {
			return
		}
		index = s.openBlock(itemID, hasID, map[string]any{"type": "thinking", "thinking": "", "signature": ""})
		if !hasID {
			s.thinkingWithoutItemID = index
			s.summarySent = mbSentThinking{}
			s.reasoningTextSent = mbSentThinking{}
		}
	}
	if text, isString := delta.(string); isString && !hasID && index == s.thinkingWithoutItemID {
		if summary {
			s.summarySent.add(text)
		} else {
			s.reasoningTextSent.add(text)
		}
	}
	s.queueDelta(index, map[string]any{"type": "thinking_delta", "thinking": delta})
}

// argumentsDelta streams function call arguments as the tool_use block's input JSON.
func (s *mbStream) argumentsDelta(event map[string]any) {
	itemID, hasID := mbItemID(event["item_id"])
	index := s.currentBlock
	if known, ok := s.itemBlocks[itemID]; hasID && ok {
		index = known
	}
	delta := pyvalue.Get(event, "delta", "")
	if pyvalue.Truthy(delta) {
		s.settledToolInputs[index] = true
	}
	s.queueDelta(index, map[string]any{"type": "input_json_delta", "partial_json": delta})
}

// streamUnstreamedToolInput streams a function call's whole arguments when no delta streamed them.
func (s *mbStream) streamUnstreamedToolInput(itemID, arguments any) {
	id, ok := itemID.(string)
	if !ok || !s.pendingTools[id] {
		return
	}
	index := s.itemBlocks[id]
	args, isString := arguments.(string)
	if s.settledToolInputs[index] || !isString || args == "" {
		return
	}
	s.settledToolInputs[index] = true
	s.queueDelta(index, map[string]any{"type": "input_json_delta", "partial_json": args})
}

// itemDone closes an item's block: a reasoning item carries its signature, an MCP call streams whole.
func (s *mbStream) itemDone(item map[string]any) {
	itemID, hasID := mbItemID(item["id"])
	switch item["type"] {
	case "reasoning":
		s.closeReasoningItem(item, itemID, hasID)
		return
	case "mcp_call":
		s.mcpCall(item)
		return
	}
	index := s.blockOf(itemID, hasID)
	if index < 0 {
		return
	}
	if item["type"] == "function_call" {
		s.streamUnstreamedToolInput(item["id"], item["arguments"])
	}
	s.settledToolInputs[index] = true
	s.queueStop(index)
}

// mcpCall streams an MCP call the Responses API ran as its mcp_tool_use and mcp_tool_result blocks.
func (s *mbStream) mcpCall(item map[string]any) {
	blocks := mbMcpBlocks(item)
	toolUse, result := blocks[0].(map[string]any), blocks[1].(map[string]any)
	started := maps.Clone(toolUse)
	started["input"] = map[string]any{}
	use := s.openBlock("", false, started)
	s.queueDelta(use, map[string]any{"type": "input_json_delta", "partial_json": pyvalue.Dumps(toolUse["input"])})
	s.queueStop(use)
	s.queueStop(s.openBlock("", false, result))
}

// closeReasoningItem closes the thinking block a reasoning item's deltas streamed, with the text the deltas left
// out and the encrypted reasoning as its signature, or streams the whole item when no delta streamed it.
func (s *mbStream) closeReasoningItem(item map[string]any, itemID string, hasID bool) {
	stillOpen := -1
	if s.thinkingWithoutItemID == s.currentBlock {
		stillOpen = s.currentBlock
	}
	s.thinkingWithoutItemID = -1
	streamed := s.blockOf(itemID, hasID)
	leftOut, continues := "", false
	if streamed < 0 && stillOpen >= 0 {
		leftOut, continues = s.thinkingLeftOut(item)
	}
	index := streamed
	if continues {
		index = stillOpen
	}
	if index < 0 {
		if stillOpen >= 0 {
			s.queueStop(stillOpen)
		}
		s.replayWholeReasoningItem(item, itemID, hasID)
		return
	}
	if leftOut != "" {
		s.queueDelta(index, map[string]any{"type": "thinking_delta", "thinking": leftOut})
	}
	signature := ""
	if enc, ok := item["encrypted_content"].(string); ok && enc != "" {
		signature = mbEncryptedReasoningPrefix + enc
	}
	s.queueDelta(index, map[string]any{"type": "signature_delta", "signature": signature})
	s.queueStop(index)
}

// thinkingLeftOut is the text of a whole reasoning item past what its deltas without an item id streamed, when the
// item continues them.
func (s *mbStream) thinkingLeftOut(item map[string]any) (string, bool) {
	parts, sent := item["content"], &s.reasoningTextSent
	if pyvalue.Truthy(item["summary"]) {
		parts, sent = item["summary"], &s.summarySent
	}
	var whole []byte
	for _, part := range pyvalue.List(parts) {
		whole = append(whole, pyvalue.Str(mbOr(pyvalue.Map(part)["text"], ""))...)
	}
	return sent.leftOutOf(string(whole))
}

// replayWholeReasoningItem streams a reasoning item no delta streamed as one closed thinking block, or a redacted
// one when it has no text.
func (s *mbStream) replayWholeReasoningItem(item map[string]any, itemID string, hasID bool) {
	block := mbThinkingBlock(pyvalue.List(mbOr(item["summary"], item["content"])), item["encrypted_content"])
	if block == nil {
		return
	}
	if block["type"] == "redacted_thinking" {
		s.queueStop(s.openBlock(itemID, hasID, block))
		return
	}
	index := s.openBlock(itemID, hasID, map[string]any{"type": "thinking", "thinking": "", "signature": ""})
	s.queueDelta(index, map[string]any{"type": "thinking_delta", "thinking": block["thinking"]})
	s.queueDelta(index, map[string]any{"type": "signature_delta", "signature": block["signature"]})
	s.queueStop(index)
}

// complete ends the message with its stop reason and usage.
func (s *mbStream) complete(response map[string]any) {
	output := pyvalue.List(response["output"])
	refusal, refused := mbRefusalText(output)
	if !refused && s.refusalText != "" {
		refusal, refused = s.refusalText, true
	}
	hasToolCall := false
	for _, item := range output {
		if pyvalue.Map(item)["type"] == "function_call" {
			hasToolCall = true
		}
	}
	delta := map[string]any{"stop_sequence": nil}
	switch {
	case response["status"] == "incomplete":
		delta["stop_reason"] = "max_tokens"
	case refused:
		delta["stop_reason"] = "refusal"
		delta["stop_details"] = map[string]any{"type": "refusal", "category": nil, "explanation": refusal}
	case hasToolCall:
		delta["stop_reason"] = "tool_use"
	default:
		delta["stop_reason"] = "end_turn"
	}
	s.queue = append(s.queue,
		map[string]any{"type": "message_delta", "delta": delta, "usage": mbUsage(pyvalue.Map(response["usage"]))},
		map[string]any{"type": "message_stop"})
	s.sentMessageStop = true
}

// fail ends the stream with an error event.
func (s *mbStream) fail(status int, message string) {
	s.failed = true
	s.queue = append(s.queue, mbAnthropicError(status, message))
}

// mbSentThinking is LiteLLM's _SentThinking: what a thinking block streamed, kept as a digest and a length in code
// points so a long stream is not buffered again.
type mbSentThinking struct {
	digest hash.Hash
	chars  int
}

func (t *mbSentThinking) add(thinking string) {
	if t.digest == nil {
		t.digest = sha256.New()
	}
	t.digest.Write([]byte(thinking))
	t.chars += utf8.RuneCountInString(thinking)
}

// leftOutOf is whole past what was streamed, when whole starts with it.
func (t *mbSentThinking) leftOutOf(whole string) (string, bool) {
	if t.chars == 0 {
		return "", false
	}
	head := pyvalue.FirstRunes(whole, t.chars)
	sum := sha256.Sum256([]byte(head))
	if !bytes.Equal(sum[:], t.digest.Sum(nil)) {
		return "", false
	}
	return whole[len(head):], true
}
