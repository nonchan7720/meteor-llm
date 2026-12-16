package messageschat

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// StreamWrapper translates a Chat Completions stream (LiteLLM's ModelResponseStream chunks, as dumped) into the
// Anthropic Messages server-sent events LiteLLM's AnthropicStreamWrapper writes, with its _CombinedChunkSplitter
// in front: Chunk takes one upstream chunk, Close ends the stream.
type StreamWrapper struct {
	model   string
	id      string
	mapping map[string]string
	started bool
	closed  bool
	queue   []map[string]any

	// _CombinedChunkSplitter
	heldCalls        map[int64]mcHeldCall
	liveCallIndex    *int64
	heldSignature    map[string]any
	unsignedThinking string
	thinkingIndex    *int64

	// AnthropicStreamWrapper
	sentContentBlockStart      bool
	sentContentBlockFinish     bool
	blockType                  string
	blockStart                 map[string]any
	thinkingBlockIndex         *int64
	thinkingBlockClosed        bool
	sentLastMessage            bool
	holdingStop                map[string]any
	queuedUsage                bool
	blockIndex                 int64
	refusalText                string
	pausedTurn                 bool
	claudeRefusalStopDetails   map[string]any
	unsignedThinkingBlockIndex *int64
}

// mcHeldCall is a tool call the splitter holds: the chunk that opened it and the call so far.
type mcHeldCall struct {
	template map[string]any
	part     mcToolCallPart
}

// NewStreamWrapper starts the translation of the stream answering the Messages request body; requestModel is
// the client's model, reported on message_start as LiteLLM's proxy restamps it.
func NewStreamWrapper(body map[string]any, requestModel string) *StreamWrapper {
	return &StreamWrapper{
		model:      requestModel,
		id:         "msg_" + ids.UUID(),
		mapping:    mcToolNameMapping(body["tools"]),
		heldCalls:  map[int64]mcHeldCall{},
		blockType:  "text",
		blockStart: map[string]any{"type": "text", "text": ""},
	}
}

// Chunk translates one upstream chunk and emits the events it completes.
func (s *StreamWrapper) Chunk(chunk map[string]any, emit translate.Emit) error {
	if s.closed {
		return nil
	}
	s.start()
	for _, piece := range s.expand(chunk) {
		s.process(piece)
	}
	return s.flush(emit)
}

// Close ends the stream: what the splitter still holds, the held message_delta and message_stop.
func (s *StreamWrapper) Close(emit translate.Emit) error {
	if s.closed {
		return nil
	}
	s.start()
	s.closed = true
	for _, piece := range append(s.endThinkingRun(), s.releaseHeldCalls()...) {
		s.process(piece)
	}
	if !s.queuedUsage && s.holdingStop != nil {
		if !s.sentContentBlockFinish {
			s.push(map[string]any{"type": "content_block_stop", "index": s.blockIndex})
			s.sentContentBlockFinish = true
		}
		s.push(s.holdingStop)
		s.holdingStop = nil
	}
	if !s.sentLastMessage {
		s.sentLastMessage = true
		s.push(map[string]any{"type": "message_stop"})
	}
	return s.flush(emit)
}

func (s *StreamWrapper) push(event map[string]any) { s.queue = append(s.queue, event) }

func (s *StreamWrapper) start() {
	if s.started {
		return
	}
	s.started = true
	s.push(map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id":            s.id,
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

// flush emits the queued events, each under its type, through _signed_thinking_event.
func (s *StreamWrapper) flush(emit translate.Emit) error {
	for len(s.queue) > 0 {
		event := s.queue[0]
		s.queue = s.queue[1:]
		event = s.signedThinkingEvent(event)
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(event); err != nil {
			return fmt.Errorf("messageschat: encode %v event: %w", event["type"], err)
		}
		name, _ := event["type"].(string)
		emit(name, bytes.TrimSuffix(b.Bytes(), []byte("\n")))
	}
	return nil
}

// signedThinkingEvent is _signed_thinking_event: a thinking block that ends without a signature_delta gets an
// empty one before its content_block_stop.
func (s *StreamWrapper) signedThinkingEvent(event map[string]any) map[string]any {
	index, isInt := event["index"].(int64)
	if !isInt {
		return event
	}
	switch event["type"] {
	case "content_block_start":
		if block, ok := event["content_block"].(map[string]any); ok && block["type"] == "thinking" {
			s.unsignedThinkingBlockIndex = &index
		}
	case "content_block_delta":
		if delta, ok := event["delta"].(map[string]any); ok && delta["type"] == "signature_delta" && mcSameIndex(&index, s.unsignedThinkingBlockIndex) {
			s.unsignedThinkingBlockIndex = nil
		}
	case "content_block_stop":
		if mcSameIndex(&index, s.unsignedThinkingBlockIndex) {
			s.unsignedThinkingBlockIndex = nil
			s.queue = append([]map[string]any{event}, s.queue...)
			return map[string]any{
				"type":  "content_block_delta",
				"index": index,
				"delta": map[string]any{"type": "signature_delta", "signature": ""},
			}
		}
	}
	return event
}

func mcSameIndex(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// mcIndex is an int index (isinstance(value, int)), or nil.
func mcIndex(value any) *int64 {
	if _, isBool := value.(bool); isBool {
		return nil
	}
	if i, ok := pyvalue.PyInt(value); ok {
		return &i
	}
	return nil
}

// --- chunk accessors ---

func mcChoices(chunk map[string]any) []any { return mcList(chunk["choices"]) }

func mcFirstChoice(chunk map[string]any) map[string]any {
	choices := mcChoices(chunk)
	if len(choices) == 0 {
		return nil
	}
	return mcMap(choices[0])
}

func mcDelta(choice map[string]any) map[string]any { return mcMap(choice["delta"]) }

// mcHasDelta is whether a choice carries a delta object.
func mcHasDelta(choice map[string]any) bool {
	_, ok := choice["delta"].(map[string]any)
	return ok
}

// mcSetDelta replaces the first choice's delta with a fresh Delta holding only the given fields.
func mcSetDelta(chunk map[string]any, fields map[string]any) {
	delta := map[string]any{}
	for k, v := range fields {
		if v != nil {
			delta[k] = v
		}
	}
	mcMap(mcChoices(chunk)[0])["delta"] = delta
}

func mcCopyChunk(chunk map[string]any) map[string]any { return pyvalue.Clone(chunk).(map[string]any) }

func mcClearUsage(chunk map[string]any) { delete(chunk, "usage") }

// mcIsBlankDelta is _is_blank_delta.
func mcIsBlankDelta(chunk map[string]any) bool {
	choice := mcFirstChoice(chunk)
	if choice["finish_reason"] != nil {
		return false
	}
	delta := mcDelta(choice)
	if pyvalue.Truthy(delta["tool_calls"]) || pyvalue.Truthy(delta["content"]) || pyvalue.Truthy(delta["reasoning_content"]) {
		return false
	}
	if _, ok := mcRefusalReplyText(delta); ok {
		return false
	}
	for _, block := range mcList(delta["thinking_blocks"]) {
		if _, isMap := block.(map[string]any); isMap && !mcIsEmptyUnsignedThinkingBlock(block) {
			return false
		}
	}
	return true
}

// --- _CombinedChunkSplitter ---

// mcIsCombined is _is_combined: a chunk carrying content and a finish_reason.
func mcIsCombined(chunk map[string]any) bool {
	choice := mcFirstChoice(chunk)
	if choice == nil || choice["finish_reason"] == nil || !mcHasDelta(choice) {
		return false
	}
	delta := mcDelta(choice)
	if pyvalue.Truthy(delta["content"]) || pyvalue.Truthy(delta["tool_calls"]) || pyvalue.Truthy(delta["reasoning_content"]) || pyvalue.Truthy(delta["thinking_blocks"]) {
		return true
	}
	_, refusal := mcRefusalReplyText(delta)
	return refusal
}

// mcSplit is _split: a combined chunk as a content chunk and a finish chunk.
func mcSplit(chunk map[string]any) []map[string]any {
	if !mcIsCombined(chunk) {
		return []map[string]any{chunk}
	}
	content := mcCopyChunk(chunk)
	delete(mcFirstChoice(content), "finish_reason")
	mcClearUsage(content)
	finish := mcCopyChunk(chunk)
	delta := mcDelta(mcFirstChoice(finish))
	for _, k := range []string{"content", "tool_calls", "reasoning_content", "thinking_blocks"} {
		delete(delta, k)
	}
	return []map[string]any{content, finish}
}

// mcUnsignedThinkingText is _unsigned_thinking_text.
func mcUnsignedThinkingText(blocks []any) string {
	var b strings.Builder
	for _, raw := range blocks {
		if block, ok := raw.(map[string]any); ok && pyvalue.Truthy(block["signature"]) {
			return ""
		}
	}
	for _, raw := range blocks {
		if block, ok := raw.(map[string]any); ok && block["type"] == "thinking" {
			s, _ := block["thinking"].(string)
			b.WriteString(s)
		}
	}
	return b.String()
}

// mcSplitByPayloadKind is _split_by_payload_kind: one chunk per payload kind, thinking then text then tool calls.
func mcSplitByPayloadKind(chunk map[string]any) []map[string]any {
	choices := mcChoices(chunk)
	if len(choices) != 1 || !mcHasDelta(mcMap(choices[0])) {
		return []map[string]any{chunk}
	}
	delta := mcDelta(mcMap(choices[0]))
	if calls := mcList(delta["tool_calls"]); len(calls) > 0 && !slices.ContainsFunc(calls, func(call any) bool {
		return pyvalue.Truthy(mcMap(mcMap(call)["function"])["name"])
	}) {
		return []map[string]any{chunk}
	}
	var groups []string
	if pyvalue.Truthy(delta["reasoning_content"]) || pyvalue.Truthy(delta["thinking_blocks"]) {
		groups = append(groups, "reasoning")
	}
	if pyvalue.Truthy(delta["content"]) {
		groups = append(groups, "content")
	}
	if pyvalue.Truthy(delta["tool_calls"]) {
		groups = append(groups, "tool_calls")
	}
	if len(groups) <= 1 {
		return []map[string]any{chunk}
	}
	pieces := make([]map[string]any, 0, len(groups))
	for i, group := range groups {
		piece := mcCopyChunk(chunk)
		copied := mcDelta(mcFirstChoice(piece))
		fields := map[string]any{}
		if i == 0 {
			fields["role"] = copied["role"]
		}
		switch group {
		case "reasoning":
			reasoning, blocks := copied["reasoning_content"], copied["thinking_blocks"]
			if pyvalue.Truthy(blocks) {
				if unsigned := mcUnsignedThinkingText(mcList(blocks)); unsigned != "" {
					reasoning, blocks = unsigned, nil
				}
			}
			if pyvalue.Truthy(reasoning) {
				fields["reasoning_content"] = reasoning
			}
			if pyvalue.Truthy(blocks) {
				fields["thinking_blocks"] = blocks
			}
		case "content":
			fields["content"] = copied["content"]
		case "tool_calls":
			fields["tool_calls"] = copied["tool_calls"]
		}
		mcSetDelta(piece, fields)
		pieces = append(pieces, piece)
	}
	return pieces
}

// mcToolCallPart is _ToolCallPart: the fragments of one tool call, by index.
type mcToolCallPart struct {
	index     int64
	id        string
	callType  string
	name      string
	arguments string
}

func (p mcToolCallPart) extended(parts []mcToolCallPart) mcToolCallPart {
	for _, part := range parts {
		if part.index == p.index {
			p.arguments += part.arguments
		}
	}
	return p
}

func (p mcToolCallPart) toolCall() map[string]any {
	function := map[string]any{"arguments": p.arguments}
	if p.name != "" {
		function["name"] = p.name
	}
	call := map[string]any{"function": function, "index": p.index, "type": "function"}
	if p.callType != "" {
		call["type"] = p.callType
	}
	if p.id != "" {
		call["id"] = p.id
	}
	return call
}

// mcToolCallParts is _tool_call_parts: the tool calls of a delta grouped by index, in order of appearance.
func mcToolCallParts(toolCalls []any) []mcToolCallPart {
	var order []int64
	byIndex := map[int64][]map[string]any{}
	for position, raw := range toolCalls {
		index := int64(position)
		call := mcMap(raw)
		if i := mcIndex(call["index"]); i != nil {
			index = *i
		}
		if _, seen := byIndex[index]; !seen {
			order = append(order, index)
		}
		byIndex[index] = append(byIndex[index], call)
	}
	parts := make([]mcToolCallPart, 0, len(order))
	for _, index := range order {
		part := mcToolCallPart{index: index}
		for _, call := range byIndex[index] {
			function := mcMap(call["function"])
			if s, _ := call["id"].(string); s != "" && part.id == "" {
				part.id = s
			}
			if s, _ := call["type"].(string); s != "" && part.callType == "" {
				part.callType = s
			}
			if s, _ := function["name"].(string); s != "" && part.name == "" {
				part.name = s
			}
			s, _ := function["arguments"].(string)
			part.arguments += s
		}
		parts = append(parts, part)
	}
	return parts
}

// mcWithToolCall is _with_tool_call.
func mcWithToolCall(chunk map[string]any, part mcToolCallPart, keepRole bool) map[string]any {
	piece := mcCopyChunk(chunk)
	fields := map[string]any{"tool_calls": []any{part.toolCall()}}
	if keepRole {
		fields["role"] = mcDelta(mcFirstChoice(piece))["role"]
	}
	mcSetDelta(piece, fields)
	return piece
}

// releaseHeldCalls is _release_held_calls.
func (s *StreamWrapper) releaseHeldCalls() []map[string]any {
	indexes := slices.Sorted(maps.Keys(s.heldCalls))
	released := make([]map[string]any, 0, len(indexes))
	for _, index := range indexes {
		held := s.heldCalls[index]
		released = append(released, mcWithToolCall(held.template, held.part, false))
	}
	s.heldCalls = map[int64]mcHeldCall{}
	s.liveCallIndex = nil
	return released
}

// routeToolCalls is _route_tool_calls: only the first call a chunk opens streams live; later ones are held and
// written whole on the next chunk without tool calls, or at the end.
func (s *StreamWrapper) routeToolCalls(chunk map[string]any) []map[string]any {
	choices := mcChoices(chunk)
	var toolCalls []any
	if len(choices) == 1 {
		toolCalls = mcList(mcDelta(mcMap(choices[0]))["tool_calls"])
	}
	if len(toolCalls) == 0 {
		if len(choices) > 0 {
			return append(s.releaseHeldCalls(), chunk)
		}
		return []map[string]any{chunk}
	}
	parts := mcToolCallParts(toolCalls)
	held := s.heldCalls
	if len(held) == 0 && len(parts) == 1 {
		if parts[0].name != "" {
			index := parts[0].index
			s.liveCallIndex = &index
		}
		return []map[string]any{chunk}
	}
	var newParts []mcToolCallPart
	for _, part := range parts {
		if _, isHeld := held[part.index]; !isHeld {
			newParts = append(newParts, part)
		}
	}
	liveIndex := s.liveCallIndex
	if liveIndex == nil {
		for _, part := range newParts {
			if part.name != "" {
				index := part.index
				liveIndex = &index
				break
			}
		}
	}
	s.liveCallIndex = liveIndex
	next := make(map[int64]mcHeldCall, len(held))
	for index, call := range held {
		next[index] = mcHeldCall{template: call.template, part: call.part.extended(parts)}
	}
	var live []mcToolCallPart
	for _, part := range newParts {
		isLive := liveIndex != nil && part.index == *liveIndex
		if part.name == "" || isLive {
			live = append(live, part)
		} else {
			next[part.index] = mcHeldCall{template: chunk, part: part}
		}
	}
	s.heldCalls = next
	out := make([]map[string]any, 0, len(live))
	for position, part := range live {
		out = append(out, mcWithToolCall(chunk, part, position == 0))
	}
	return out
}

// mcThinkingBlockFields are the keys a thinking block keeps through LiteLLM's TypedDict validation.
var mcThinkingBlockFields = map[string][]string{
	"thinking":          {"type", "thinking", "signature", "cache_control", "index"},
	"redacted_thinking": {"type", "data", "cache_control", "index"},
}

// mcWithThinkingBlock is _with_thinking_block.
func mcWithThinkingBlock(chunk map[string]any, block map[string]any, keepRole bool) map[string]any {
	piece := mcCopyChunk(chunk)
	fields := map[string]any{"thinking_blocks": []any{block}}
	if keepRole {
		fields["role"] = mcDelta(mcFirstChoice(piece))["role"]
	}
	if block["type"] == "thinking" && pyvalue.Truthy(block["thinking"]) {
		fields["reasoning_content"] = block["thinking"]
	}
	mcSetDelta(piece, fields)
	return piece
}

// mcSplitThinkingBlocks is _split_thinking_blocks: one chunk per thinking block.
func mcSplitThinkingBlocks(chunk map[string]any) []map[string]any {
	choices := mcChoices(chunk)
	if len(choices) != 1 {
		return []map[string]any{chunk}
	}
	delta := mcDelta(mcMap(choices[0]))
	blocks := mcList(delta["thinking_blocks"])
	if len(blocks) < 2 || pyvalue.Truthy(delta["content"]) || pyvalue.Truthy(delta["tool_calls"]) {
		return []map[string]any{chunk}
	}
	out := make([]map[string]any, 0, len(blocks))
	for position, raw := range blocks {
		block := mcMap(raw)
		validated := map[string]any{}
		for _, k := range mcThinkingBlockFields[mcString(block["type"])] {
			if v, ok := block[k]; ok {
				validated[k] = pyvalue.Clone(v)
			}
		}
		out = append(out, mcWithThinkingBlock(chunk, validated, position == 0))
	}
	return out
}

// mcWithoutSiblingFinish is _without_sibling_finish: a finish_reason on a choice other than the first is dropped.
func mcWithoutSiblingFinish(chunk map[string]any) map[string]any {
	choices := mcChoices(chunk)
	if len(choices) != 1 {
		return chunk
	}
	choice := mcMap(choices[0])
	if index, ok := pyvalue.Float(choice["index"]); choice["index"] == nil || choice["index"] == false || (ok && index == 0) || choice["finish_reason"] == nil {
		return chunk
	}
	unfinished := mcCopyChunk(chunk)
	delete(mcFirstChoice(unfinished), "finish_reason")
	return unfinished
}

// mcCarriesOnlyUnrenderableReasoningDetails is _carries_only_unrenderable_reasoning_details.
func mcCarriesOnlyUnrenderableReasoningDetails(chunk map[string]any) bool {
	choices := mcChoices(chunk)
	return len(choices) == 1 && chunk["usage"] == nil &&
		pyvalue.Truthy(mcDelta(mcMap(choices[0]))["reasoning_details"]) && mcIsBlankDelta(chunk)
}

// expand is _CombinedChunkSplitter._expand.
func (s *StreamWrapper) expand(chunk map[string]any) []map[string]any {
	if mcCarriesOnlyUnrenderableReasoningDetails(chunk) {
		return nil
	}
	var split []map[string]any
	for _, combined := range mcSplit(mcWithoutSiblingFinish(chunk)) {
		split = append(split, mcSplitByPayloadKind(combined)...)
	}
	var blocks []map[string]any
	for _, c := range split {
		blocks = append(blocks, mcSplitThinkingBlocks(c)...)
	}
	var signed []map[string]any
	for _, c := range blocks {
		signed = append(signed, s.deferSignature(c)...)
	}
	var out []map[string]any
	for _, c := range signed {
		out = append(out, s.routeToolCalls(c)...)
	}
	return out
}

// endThinkingRun is _end_thinking_run.
func (s *StreamWrapper) endThinkingRun() []map[string]any {
	held := s.heldSignature
	s.heldSignature = nil
	s.unsignedThinking = ""
	s.thinkingIndex = nil
	if held == nil {
		return nil
	}
	return []map[string]any{held}
}

// mcThinkingPiece is _ThinkingPiece.
type mcThinkingPiece struct {
	text      string
	signature string
	index     *int64
}

func mcThinkingPieceOf(chunk map[string]any) *mcThinkingPiece {
	choices := mcChoices(chunk)
	if len(choices) != 1 || mcMap(choices[0])["finish_reason"] != nil {
		return nil
	}
	delta := mcDelta(mcMap(choices[0]))
	if pyvalue.Truthy(delta["content"]) || pyvalue.Truthy(delta["tool_calls"]) {
		return nil
	}
	blocks := mcList(delta["thinking_blocks"])
	if len(blocks) == 0 {
		if reasoning, _ := delta["reasoning_content"].(string); reasoning != "" {
			return &mcThinkingPiece{text: reasoning}
		}
		return nil
	}
	if len(blocks) != 1 {
		return nil
	}
	block, ok := blocks[0].(map[string]any)
	if !ok || block["type"] != "thinking" {
		return nil
	}
	text, _ := block["thinking"].(string)
	signature, _ := block["signature"].(string)
	return &mcThinkingPiece{text: text, signature: signature, index: mcIndex(block["index"])}
}

func (p *mcThinkingPiece) block(text, signature string) map[string]any {
	var sig any
	if signature != "" {
		sig = signature
	}
	block := map[string]any{"type": "thinking", "thinking": text, "signature": sig}
	if p.index != nil {
		block["index"] = *p.index
	}
	return block
}

// deferSignature is _defer_signature: a signed thinking chunk that still carries new text streams the text now
// and its signature once the thinking block ends.
func (s *StreamWrapper) deferSignature(chunk map[string]any) []map[string]any {
	piece := mcThinkingPieceOf(chunk)
	var released []map[string]any
	if piece == nil || !mcSameIndex(piece.index, s.thinkingIndex) {
		released = s.endThinkingRun()
	}
	if piece == nil {
		return append(released, chunk)
	}
	s.thinkingIndex = piece.index
	if piece.signature == "" {
		s.unsignedThinking += piece.text
		return append(released, chunk)
	}
	s.heldSignature = nil
	if piece.text == "" || piece.text == s.unsignedThinking {
		return append(released, chunk)
	}
	signatureChunk := mcWithThinkingBlock(chunk, piece.block("", piece.signature), false)
	mcClearUsage(signatureChunk)
	s.heldSignature = signatureChunk
	return append(released, mcWithThinkingBlock(chunk, piece.block(piece.text, ""), true))
}

// --- AnthropicStreamWrapper ---

// process is one pass of AnthropicStreamWrapper's loop (the async path) over a chunk from the splitter.
func (s *StreamWrapper) process(chunk map[string]any) {
	if len(mcChoices(chunk)) == 0 {
		if s.holdingStop != nil && chunk["usage"] != nil {
			s.push(s.mergeUsage(chunk))
			s.queuedUsage = true
			s.holdingStop = nil
		}
		return
	}
	shouldStart := s.shouldStartNewContentBlock(chunk)
	opening := !s.sentContentBlockStart
	if opening && mcIsBlankDelta(chunk) {
		return
	}
	if opening {
		s.sentContentBlockStart = true
		s.sentContentBlockFinish = false
		s.push(map[string]any{"type": "content_block_start", "index": s.blockIndex, "content_block": s.blockStart})
	} else if shouldStart {
		s.blockIndex++
	}
	willMerge := s.holdingStop != nil && chunk["usage"] != nil
	processed := s.withStopReasonFields(s.translateChunk(chunk))
	if willMerge {
		s.push(s.mergeUsage(chunk))
		s.queuedUsage = true
		s.holdingStop = nil
		return
	}
	if s.queuedUsage {
		return
	}
	if shouldStart && !opening && !s.sentContentBlockFinish {
		s.push(map[string]any{"type": "content_block_stop", "index": max(s.blockIndex-1, 0)})
		s.push(map[string]any{"type": "content_block_start", "index": s.blockIndex, "content_block": s.blockStart})
		if mcDeltaHasContent(processed) {
			s.push(processed)
		}
		s.sentContentBlockFinish = false
		return
	}
	if processed["type"] == "content_block_delta" && !mcDeltaHasContent(processed) {
		return
	}
	if processed["type"] == "message_delta" && !s.sentContentBlockFinish {
		s.push(map[string]any{"type": "content_block_stop", "index": s.blockIndex})
		s.sentContentBlockFinish = true
		if mcMap(processed["delta"])["stop_reason"] != nil {
			s.holdingStop = processed
		} else {
			s.push(processed)
		}
		return
	}
	s.push(processed)
}

// mergeUsage is _merge_usage_into_held_stop_reason_chunk.
func (s *StreamWrapper) mergeUsage(chunk map[string]any) map[string]any {
	merged := mcCopy(s.holdingStop)
	if _, ok := merged["delta"]; !ok {
		merged["delta"] = map[string]any{}
	}
	merged["usage"] = mcUsage(mcMap(chunk["usage"]))
	return merged
}

// withStopReasonFields is _with_stop_reason_fields.
func (s *StreamWrapper) withStopReasonFields(processed map[string]any) map[string]any {
	if processed["type"] != "message_delta" {
		return processed
	}
	delta := mcMap(processed["delta"])
	switch {
	case s.pausedTurn:
		return mcWith(processed, "delta", mcWith(delta, "stop_reason", "pause_turn"))
	case delta["stop_reason"] == "refusal" && s.claudeRefusalStopDetails != nil:
		return mcWith(processed, "delta", mcWith(delta, "stop_details", s.claudeRefusalStopDetails))
	case s.refusalText == "" || delta["stop_reason"] == "max_tokens":
		return processed
	}
	refusal := mcWith(mcWith(delta, "stop_reason", "refusal"), "stop_details", mcRefusalStopDetails(s.refusalText, true))
	return mcWith(processed, "delta", refusal)
}

// mcDeltaPayloadFields maps a content_block_delta type to its payload field.
var mcDeltaPayloadFields = map[string]string{
	"text_delta":       "text",
	"input_json_delta": "partial_json",
	"thinking_delta":   "thinking",
	"signature_delta":  "signature",
}

// mcDeltaHasContent is _delta_has_content.
func mcDeltaHasContent(processed map[string]any) bool {
	if processed["type"] != "content_block_delta" {
		return false
	}
	delta, ok := processed["delta"].(map[string]any)
	if !ok {
		return false
	}
	field, known := mcDeltaPayloadFields[mcString(delta["type"])]
	return known && pyvalue.Truthy(delta[field])
}

// recordStopFields is _record_anthropic_stop_fields.
func (s *StreamWrapper) recordStopFields(delta map[string]any) {
	if mcAnthropicStopReason(delta) == "pause_turn" {
		s.pausedTurn = true
	}
	if details := mcAnthropicRefusalStopDetails(delta); details != nil {
		s.claudeRefusalStopDetails = details
	}
}

// mcFirstThinkingBlock is _first_thinking_block.
func mcFirstThinkingBlock(chunk map[string]any) map[string]any {
	choice := mcFirstChoice(chunk)
	if choice == nil {
		return nil
	}
	blocks := mcList(mcDelta(choice)["thinking_blocks"])
	if len(blocks) == 0 {
		return nil
	}
	block, _ := blocks[0].(map[string]any)
	return block
}

// shouldStartNewContentBlock is _should_start_new_content_block.
func (s *StreamWrapper) shouldStartNewContentBlock(chunk map[string]any) bool {
	choice := mcFirstChoice(chunk)
	delta := mcDelta(choice)
	s.recordStopFields(delta)
	if choice["finish_reason"] != nil {
		return false
	}
	if refusal, ok := mcRefusalReplyText(delta); ok {
		s.refusalText += refusal
	}
	blockType, start := mcStreamContentBlockStart(mcChoices(chunk))
	if blockType == "tool_use" {
		if name, _ := start["name"].(string); name != "" {
			if original, ok := s.mapping[name]; ok {
				start["name"] = original
			}
		}
	}
	thinkingBlock := mcFirstThinkingBlock(chunk)
	var thinkingIndex *int64
	if thinkingBlock != nil {
		thinkingIndex = mcIndex(thinkingBlock["index"])
	}
	previous := s.thinkingBlockIndex
	followsClosed := s.thinkingBlockClosed && blockType == "thinking"
	s.thinkingBlockClosed = thinkingIndex != nil && pyvalue.Truthy(thinkingBlock["signature"])
	if thinkingIndex != nil || blockType != s.blockType || followsClosed {
		s.thinkingBlockIndex = thinkingIndex
	}
	if blockType != s.blockType {
		s.blockType = blockType
		s.blockStart = start
		return true
	}
	if followsClosed || (thinkingIndex != nil && previous != nil && *thinkingIndex != *previous) {
		s.blockStart = start
		return true
	}
	if blockType == "tool_use" && pyvalue.Truthy(start["name"]) {
		s.blockStart = start
		return true
	}
	return false
}

// mcStreamedToolCallSignature is _streamed_tool_call_signature.
func mcStreamedToolCallSignature(rawID string, call map[string]any) string {
	if _, signature, found := strings.Cut(rawID, mcThoughtSignatureSeparator); found {
		return signature
	}
	return mcToolCallSignature(call)
}

// mcStreamContentBlockStart is translate_streaming_openai_chunk_to_anthropic_content_block.
func mcStreamContentBlockStart(choices []any) (string, map[string]any) {
	for _, raw := range choices {
		delta := mcDelta(mcMap(raw))
		if calls := mcList(delta["tool_calls"]); len(calls) > 0 {
			call := mcMap(calls[0])
			rawID, _ := call["id"].(string)
			if rawID == "" {
				rawID = ids.UUID()
			}
			name, _ := mcMap(call["function"])["name"].(string)
			block := map[string]any{"type": "tool_use", "id": mcToolUseID(rawID), "name": name, "input": map[string]any{}}
			if signature := mcStreamedToolCallSignature(rawID, call); signature != "" {
				block["provider_specific_fields"] = map[string]any{"signature": signature}
			}
			return "tool_use", block
		}
		if content, _ := delta["content"].(string); content != "" {
			return "text", map[string]any{"type": "text", "text": ""}
		}
		if _, ok := mcRefusalReplyText(delta); ok {
			return "text", map[string]any{"type": "text", "text": ""}
		}
		if blocks := mcStreamedThinkingBlocks(delta); len(blocks) > 0 {
			block := blocks[0]
			switch block["type"] {
			case "redacted_thinking":
				data, _ := block["data"].(string)
				return "redacted_thinking", map[string]any{"type": "redacted_thinking", "data": data}
			case "thinking":
				thinking, _ := block["thinking"].(string)
				signature, _ := block["signature"].(string)
				if signature == "" {
					thinking = ""
				}
				return "thinking", map[string]any{"type": "thinking", "thinking": thinking, "signature": signature}
			}
			continue
		}
		if pyvalue.Truthy(delta["reasoning_content"]) {
			return "thinking", map[string]any{"type": "thinking", "thinking": "", "signature": ""}
		}
	}
	return "text", map[string]any{"type": "text", "text": ""}
}

// mcStreamedThinkingBlocks is _streamed_thinking_blocks: the mapping entries of a delta's thinking_blocks.
func mcStreamedThinkingBlocks(delta map[string]any) []map[string]any {
	var out []map[string]any
	for _, raw := range mcList(delta["thinking_blocks"]) {
		if block, ok := raw.(map[string]any); ok && len(block) > 0 {
			out = append(out, block)
		}
	}
	return out
}

// translateChunk is translate_streaming_openai_response_to_anthropic.
func (s *StreamWrapper) translateChunk(chunk map[string]any) map[string]any {
	choice := mcFirstChoice(chunk)
	if finish := choice["finish_reason"]; finish != nil {
		usage := map[string]any{"input_tokens": 0, "output_tokens": 0}
		if u, ok := chunk["usage"].(map[string]any); ok {
			usage = mcUsage(u)
		}
		return map[string]any{
			"type":  "message_delta",
			"delta": map[string]any{"stop_reason": mcFinishReasonToStopReason(finish)},
			"usage": usage,
		}
	}
	return map[string]any{"type": "content_block_delta", "index": s.blockIndex, "delta": mcStreamDelta(mcChoices(chunk))}
}

// mcStreamDelta is _translate_streaming_openai_chunk_to_anthropic.
func mcStreamDelta(choices []any) map[string]any {
	var text, reasoning, signature strings.Builder
	var partialJSON *string
	for _, raw := range choices {
		delta := mcDelta(mcMap(raw))
		if content, _ := delta["content"].(string); content != "" {
			text.WriteString(content)
		}
		if calls := mcList(delta["tool_calls"]); len(calls) > 0 {
			partial := ""
			for _, call := range calls {
				if arguments, ok := mcMap(mcMap(call)["function"])["arguments"].(string); ok {
					partial += arguments
				}
			}
			partialJSON = &partial
		} else if blocks := mcStreamedThinkingBlocks(delta); len(blocks) > 0 {
			for _, block := range blocks {
				if block["type"] == "thinking" {
					t, _ := block["thinking"].(string)
					sig, _ := block["signature"].(string)
					reasoning.WriteString(t)
					signature.WriteString(sig)
				}
			}
		} else if r, ok := delta["reasoning_content"].(string); ok {
			reasoning.WriteString(r)
		}
	}
	switch {
	case partialJSON != nil:
		return map[string]any{"type": "input_json_delta", "partial_json": *partialJSON}
	case signature.Len() > 0:
		return map[string]any{"type": "signature_delta", "signature": signature.String()}
	case reasoning.Len() > 0:
		return map[string]any{"type": "thinking_delta", "thinking": reasoning.String()}
	}
	for _, raw := range choices {
		if refusal, ok := mcRefusalReplyText(mcDelta(mcMap(raw))); ok {
			text.WriteString(refusal)
		}
	}
	return map[string]any{"type": "text_delta", "text": text.String()}
}
