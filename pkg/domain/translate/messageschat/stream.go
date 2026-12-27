package messageschat

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/shared/ids"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/jsonvalue"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pytext"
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
	heldCalls        map[int64]heldCall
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

// heldCall is a tool call the splitter holds: the chunk that opened it and the call so far.
type heldCall struct {
	template map[string]any
	part     toolCallPart
}

// NewStreamWrapper starts the translation of the stream answering the Messages request body; requestModel is
// the client's model, reported on message_start as LiteLLM's proxy restamps it.
func NewStreamWrapper(body map[string]any, requestModel string) *StreamWrapper {
	return &StreamWrapper{
		model:      requestModel,
		id:         "msg_" + ids.UUID(),
		mapping:    toolNameMapping(body["tools"]),
		heldCalls:  map[int64]heldCall{},
		blockType:  "text",
		blockStart: map[string]any{"type": "text", "text": ""},
	}
}

// Start emits message_start, which LiteLLM's AnthropicStreamWrapper sends before it reads a chunk.
func (s *StreamWrapper) Start(emit translate.Emit) error {
	s.start()
	return s.flush(emit)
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
		data, err := translate.Marshal(event)
		if err != nil {
			return fmt.Errorf("messageschat: encode %v event: %w", event["type"], err)
		}
		name, _ := event["type"].(string)
		emit(name, data)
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
		if delta, ok := event["delta"].(map[string]any); ok && delta["type"] == "signature_delta" && sameIndex(&index, s.unsignedThinkingBlockIndex) {
			s.unsignedThinkingBlockIndex = nil
		}
	case "content_block_stop":
		if sameIndex(&index, s.unsignedThinkingBlockIndex) {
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

func sameIndex(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// intIndex is an int index (isinstance(value, int)), or nil.
func intIndex(value any) *int64 {
	if _, isBool := value.(bool); isBool {
		return nil
	}
	if i, ok := pytext.Int(value); ok {
		return &i
	}
	return nil
}

// --- chunk accessors ---

func choices(chunk map[string]any) []any { return list(chunk["choices"]) }

func firstChoice(chunk map[string]any) map[string]any {
	choices := choices(chunk)
	if len(choices) == 0 {
		return nil
	}
	return asMap(choices[0])
}

func deltaOf(choice map[string]any) map[string]any { return asMap(choice["delta"]) }

// hasDelta is whether a choice carries a delta object.
func hasDelta(choice map[string]any) bool {
	_, ok := choice["delta"].(map[string]any)
	return ok
}

// setDelta replaces the first choice's delta with a fresh Delta holding only the given fields.
func setDelta(chunk map[string]any, fields map[string]any) {
	delta := map[string]any{}
	for k, v := range fields {
		if v != nil {
			delta[k] = v
		}
	}
	asMap(choices(chunk)[0])["delta"] = delta
}

func copyChunk(chunk map[string]any) map[string]any { return jsonvalue.Clone(chunk).(map[string]any) }

func clearUsage(chunk map[string]any) { delete(chunk, "usage") }

// isBlankDelta is _is_blank_delta.
func isBlankDelta(chunk map[string]any) bool {
	choice := firstChoice(chunk)
	if choice["finish_reason"] != nil {
		return false
	}
	delta := deltaOf(choice)
	if jsonvalue.Truthy(delta["tool_calls"]) || jsonvalue.Truthy(delta["content"]) || jsonvalue.Truthy(delta["reasoning_content"]) {
		return false
	}
	if _, ok := refusalReplyText(delta); ok {
		return false
	}
	for _, block := range list(delta["thinking_blocks"]) {
		if _, isMap := block.(map[string]any); isMap && !isEmptyUnsignedThinkingBlock(block) {
			return false
		}
	}
	return true
}

// --- _CombinedChunkSplitter ---

// isCombined is _is_combined: a chunk carrying content and a finish_reason.
func isCombined(chunk map[string]any) bool {
	choice := firstChoice(chunk)
	if choice == nil || choice["finish_reason"] == nil || !hasDelta(choice) {
		return false
	}
	delta := deltaOf(choice)
	if jsonvalue.Truthy(delta["content"]) || jsonvalue.Truthy(delta["tool_calls"]) || jsonvalue.Truthy(delta["reasoning_content"]) || jsonvalue.Truthy(delta["thinking_blocks"]) {
		return true
	}
	_, refusal := refusalReplyText(delta)
	return refusal
}

// splitChunk is _split: a combined chunk as a content chunk and a finish chunk.
func splitChunk(chunk map[string]any) []map[string]any {
	if !isCombined(chunk) {
		return []map[string]any{chunk}
	}
	content := copyChunk(chunk)
	delete(firstChoice(content), "finish_reason")
	clearUsage(content)
	finish := copyChunk(chunk)
	delta := deltaOf(firstChoice(finish))
	for _, k := range []string{"content", "tool_calls", "reasoning_content", "thinking_blocks"} {
		delete(delta, k)
	}
	return []map[string]any{content, finish}
}

// unsignedThinkingText is _unsigned_thinking_text.
func unsignedThinkingText(blocks []any) string {
	var b strings.Builder
	for _, raw := range blocks {
		if block, ok := raw.(map[string]any); ok && jsonvalue.Truthy(block["signature"]) {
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

// splitByPayloadKind is _split_by_payload_kind: one chunk per payload kind, thinking then text then tool calls.
func splitByPayloadKind(chunk map[string]any) []map[string]any {
	choices := choices(chunk)
	if len(choices) != 1 || !hasDelta(asMap(choices[0])) {
		return []map[string]any{chunk}
	}
	delta := deltaOf(asMap(choices[0]))
	if calls := list(delta["tool_calls"]); len(calls) > 0 && !slices.ContainsFunc(calls, func(call any) bool {
		return jsonvalue.Truthy(asMap(asMap(call)["function"])["name"])
	}) {
		return []map[string]any{chunk}
	}
	var groups []string
	if jsonvalue.Truthy(delta["reasoning_content"]) || jsonvalue.Truthy(delta["thinking_blocks"]) {
		groups = append(groups, "reasoning")
	}
	if jsonvalue.Truthy(delta["content"]) {
		groups = append(groups, "content")
	}
	if jsonvalue.Truthy(delta["tool_calls"]) {
		groups = append(groups, "tool_calls")
	}
	if len(groups) <= 1 {
		return []map[string]any{chunk}
	}
	pieces := make([]map[string]any, 0, len(groups))
	for i, group := range groups {
		piece := copyChunk(chunk)
		copied := deltaOf(firstChoice(piece))
		fields := map[string]any{}
		if i == 0 {
			fields["role"] = copied["role"]
		}
		switch group {
		case "reasoning":
			reasoning, blocks := copied["reasoning_content"], copied["thinking_blocks"]
			if jsonvalue.Truthy(blocks) {
				if unsigned := unsignedThinkingText(list(blocks)); unsigned != "" {
					reasoning, blocks = unsigned, nil
				}
			}
			if jsonvalue.Truthy(reasoning) {
				fields["reasoning_content"] = reasoning
			}
			if jsonvalue.Truthy(blocks) {
				fields["thinking_blocks"] = blocks
			}
		case "content":
			fields["content"] = copied["content"]
		case "tool_calls":
			fields["tool_calls"] = copied["tool_calls"]
		}
		setDelta(piece, fields)
		pieces = append(pieces, piece)
	}
	return pieces
}

// toolCallPart is _ToolCallPart: the fragments of one tool call, by index.
type toolCallPart struct {
	index     int64
	id        string
	callType  string
	name      string
	arguments string
}

func (p toolCallPart) extended(parts []toolCallPart) toolCallPart {
	for _, part := range parts {
		if part.index == p.index {
			p.arguments += part.arguments
		}
	}
	return p
}

func (p toolCallPart) toolCall() map[string]any {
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

// toolCallParts is _tool_call_parts: the tool calls of a delta grouped by index, in order of appearance.
func toolCallParts(toolCalls []any) []toolCallPart {
	var order []int64
	byIndex := map[int64][]map[string]any{}
	for position, raw := range toolCalls {
		index := int64(position)
		call := asMap(raw)
		if i := intIndex(call["index"]); i != nil {
			index = *i
		}
		if _, seen := byIndex[index]; !seen {
			order = append(order, index)
		}
		byIndex[index] = append(byIndex[index], call)
	}
	parts := make([]toolCallPart, 0, len(order))
	for _, index := range order {
		part := toolCallPart{index: index}
		for _, call := range byIndex[index] {
			function := asMap(call["function"])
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

// withToolCall is _with_tool_call.
func withToolCall(chunk map[string]any, part toolCallPart, keepRole bool) map[string]any {
	piece := copyChunk(chunk)
	fields := map[string]any{"tool_calls": []any{part.toolCall()}}
	if keepRole {
		fields["role"] = deltaOf(firstChoice(piece))["role"]
	}
	setDelta(piece, fields)
	return piece
}

// releaseHeldCalls is _release_held_calls.
func (s *StreamWrapper) releaseHeldCalls() []map[string]any {
	indexes := slices.Sorted(maps.Keys(s.heldCalls))
	released := make([]map[string]any, 0, len(indexes))
	for _, index := range indexes {
		held := s.heldCalls[index]
		released = append(released, withToolCall(held.template, held.part, false))
	}
	s.heldCalls = map[int64]heldCall{}
	s.liveCallIndex = nil
	return released
}

// routeToolCalls is _route_tool_calls: only the first call a chunk opens streams live; later ones are held and
// written whole on the next chunk without tool calls, or at the end.
func (s *StreamWrapper) routeToolCalls(chunk map[string]any) []map[string]any {
	choices := choices(chunk)
	var toolCalls []any
	if len(choices) == 1 {
		toolCalls = list(deltaOf(asMap(choices[0]))["tool_calls"])
	}
	if len(toolCalls) == 0 {
		if len(choices) > 0 {
			return append(s.releaseHeldCalls(), chunk)
		}
		return []map[string]any{chunk}
	}
	parts := toolCallParts(toolCalls)
	held := s.heldCalls
	if len(held) == 0 && len(parts) == 1 {
		if parts[0].name != "" {
			index := parts[0].index
			s.liveCallIndex = &index
		}
		return []map[string]any{chunk}
	}
	var newParts []toolCallPart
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
	next := make(map[int64]heldCall, len(held))
	for index, call := range held {
		next[index] = heldCall{template: call.template, part: call.part.extended(parts)}
	}
	var live []toolCallPart
	for _, part := range newParts {
		isLive := liveIndex != nil && part.index == *liveIndex
		if part.name == "" || isLive {
			live = append(live, part)
		} else {
			next[part.index] = heldCall{template: chunk, part: part}
		}
	}
	s.heldCalls = next
	out := make([]map[string]any, 0, len(live))
	for position, part := range live {
		out = append(out, withToolCall(chunk, part, position == 0))
	}
	return out
}

// thinkingBlockFields are the keys a thinking block keeps through LiteLLM's TypedDict validation.
var thinkingBlockFields = map[string][]string{
	"thinking":          {"type", "thinking", "signature", "cache_control", "index"},
	"redacted_thinking": {"type", "data", "cache_control", "index"},
}

// withThinkingBlock is _with_thinking_block.
func withThinkingBlock(chunk map[string]any, block map[string]any, keepRole bool) map[string]any {
	piece := copyChunk(chunk)
	fields := map[string]any{"thinking_blocks": []any{block}}
	if keepRole {
		fields["role"] = deltaOf(firstChoice(piece))["role"]
	}
	if block["type"] == "thinking" && jsonvalue.Truthy(block["thinking"]) {
		fields["reasoning_content"] = block["thinking"]
	}
	setDelta(piece, fields)
	return piece
}

// splitThinkingBlocks is _split_thinking_blocks: one chunk per thinking block.
func splitThinkingBlocks(chunk map[string]any) []map[string]any {
	choices := choices(chunk)
	if len(choices) != 1 {
		return []map[string]any{chunk}
	}
	delta := deltaOf(asMap(choices[0]))
	blocks := list(delta["thinking_blocks"])
	if len(blocks) < 2 || jsonvalue.Truthy(delta["content"]) || jsonvalue.Truthy(delta["tool_calls"]) {
		return []map[string]any{chunk}
	}
	out := make([]map[string]any, 0, len(blocks))
	for position, raw := range blocks {
		block := asMap(raw)
		validated := map[string]any{}
		for _, k := range thinkingBlockFields[asString(block["type"])] {
			if v, ok := block[k]; ok {
				validated[k] = jsonvalue.Clone(v)
			}
		}
		out = append(out, withThinkingBlock(chunk, validated, position == 0))
	}
	return out
}

// withoutSiblingFinish is _without_sibling_finish: a finish_reason on a choice other than the first is dropped.
func withoutSiblingFinish(chunk map[string]any) map[string]any {
	choices := choices(chunk)
	if len(choices) != 1 {
		return chunk
	}
	choice := asMap(choices[0])
	if index, ok := jsonvalue.Float(choice["index"]); choice["index"] == nil || choice["index"] == false || (ok && index == 0) || choice["finish_reason"] == nil {
		return chunk
	}
	unfinished := copyChunk(chunk)
	delete(firstChoice(unfinished), "finish_reason")
	return unfinished
}

// carriesOnlyUnrenderableReasoningDetails is _carries_only_unrenderable_reasoning_details.
func carriesOnlyUnrenderableReasoningDetails(chunk map[string]any) bool {
	choices := choices(chunk)
	return len(choices) == 1 && chunk["usage"] == nil &&
		jsonvalue.Truthy(deltaOf(asMap(choices[0]))["reasoning_details"]) && isBlankDelta(chunk)
}

// expand is _CombinedChunkSplitter._expand.
func (s *StreamWrapper) expand(chunk map[string]any) []map[string]any {
	if carriesOnlyUnrenderableReasoningDetails(chunk) {
		return nil
	}
	var split []map[string]any
	for _, combined := range splitChunk(withoutSiblingFinish(chunk)) {
		split = append(split, splitByPayloadKind(combined)...)
	}
	var blocks []map[string]any
	for _, c := range split {
		blocks = append(blocks, splitThinkingBlocks(c)...)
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

// thinkingPiece is _ThinkingPiece.
type thinkingPiece struct {
	text      string
	signature string
	index     *int64
}

func thinkingPieceOf(chunk map[string]any) *thinkingPiece {
	choices := choices(chunk)
	if len(choices) != 1 || asMap(choices[0])["finish_reason"] != nil {
		return nil
	}
	delta := deltaOf(asMap(choices[0]))
	if jsonvalue.Truthy(delta["content"]) || jsonvalue.Truthy(delta["tool_calls"]) {
		return nil
	}
	blocks := list(delta["thinking_blocks"])
	if len(blocks) == 0 {
		if reasoning, _ := delta["reasoning_content"].(string); reasoning != "" {
			return &thinkingPiece{text: reasoning}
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
	return &thinkingPiece{text: text, signature: signature, index: intIndex(block["index"])}
}

func (p *thinkingPiece) block(text, signature string) map[string]any {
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
	piece := thinkingPieceOf(chunk)
	var released []map[string]any
	if piece == nil || !sameIndex(piece.index, s.thinkingIndex) {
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
	signatureChunk := withThinkingBlock(chunk, piece.block("", piece.signature), false)
	clearUsage(signatureChunk)
	s.heldSignature = signatureChunk
	return append(released, withThinkingBlock(chunk, piece.block(piece.text, ""), true))
}

// --- AnthropicStreamWrapper ---

// process is one pass of AnthropicStreamWrapper's loop (the async path) over a chunk from the splitter.
func (s *StreamWrapper) process(chunk map[string]any) {
	if len(choices(chunk)) == 0 {
		if s.holdingStop != nil && chunk["usage"] != nil {
			s.push(s.mergeUsage(chunk))
			s.queuedUsage = true
			s.holdingStop = nil
		}
		return
	}
	shouldStart := s.shouldStartNewContentBlock(chunk)
	opening := !s.sentContentBlockStart
	if opening && isBlankDelta(chunk) {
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
		if deltaHasContent(processed) {
			s.push(processed)
		}
		s.sentContentBlockFinish = false
		return
	}
	if processed["type"] == "content_block_delta" && !deltaHasContent(processed) {
		return
	}
	if processed["type"] == "message_delta" && !s.sentContentBlockFinish {
		s.push(map[string]any{"type": "content_block_stop", "index": s.blockIndex})
		s.sentContentBlockFinish = true
		if asMap(processed["delta"])["stop_reason"] != nil {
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
	merged := copy(s.holdingStop)
	if _, ok := merged["delta"]; !ok {
		merged["delta"] = map[string]any{}
	}
	merged["usage"] = usageDelta(asMap(chunk["usage"]))
	return merged
}

// withStopReasonFields is _with_stop_reason_fields.
func (s *StreamWrapper) withStopReasonFields(processed map[string]any) map[string]any {
	if processed["type"] != "message_delta" {
		return processed
	}
	delta := asMap(processed["delta"])
	switch {
	case s.pausedTurn:
		return with(processed, "delta", with(delta, "stop_reason", "pause_turn"))
	case delta["stop_reason"] == "refusal" && s.claudeRefusalStopDetails != nil:
		return with(processed, "delta", with(delta, "stop_details", s.claudeRefusalStopDetails))
	case s.refusalText == "" || delta["stop_reason"] == "max_tokens":
		return processed
	}
	refusal := with(with(delta, "stop_reason", "refusal"), "stop_details", refusalStopDetails(s.refusalText, true))
	return with(processed, "delta", refusal)
}

// deltaPayloadFields maps a content_block_delta type to its payload field.
var deltaPayloadFields = map[string]string{
	"text_delta":       "text",
	"input_json_delta": "partial_json",
	"thinking_delta":   "thinking",
	"signature_delta":  "signature",
}

// deltaHasContent is _delta_has_content.
func deltaHasContent(processed map[string]any) bool {
	if processed["type"] != "content_block_delta" {
		return false
	}
	delta, ok := processed["delta"].(map[string]any)
	if !ok {
		return false
	}
	field, known := deltaPayloadFields[asString(delta["type"])]
	return known && jsonvalue.Truthy(delta[field])
}

// recordStopFields is _record_anthropic_stop_fields.
func (s *StreamWrapper) recordStopFields(delta map[string]any) {
	if anthropicStopReason(delta) == "pause_turn" {
		s.pausedTurn = true
	}
	if details := anthropicRefusalStopDetails(delta); details != nil {
		s.claudeRefusalStopDetails = details
	}
}

// firstThinkingBlock is _first_thinking_block.
func firstThinkingBlock(chunk map[string]any) map[string]any {
	choice := firstChoice(chunk)
	if choice == nil {
		return nil
	}
	blocks := list(deltaOf(choice)["thinking_blocks"])
	if len(blocks) == 0 {
		return nil
	}
	block, _ := blocks[0].(map[string]any)
	return block
}

// shouldStartNewContentBlock is _should_start_new_content_block.
func (s *StreamWrapper) shouldStartNewContentBlock(chunk map[string]any) bool {
	choice := firstChoice(chunk)
	delta := deltaOf(choice)
	s.recordStopFields(delta)
	if choice["finish_reason"] != nil {
		return false
	}
	if refusal, ok := refusalReplyText(delta); ok {
		s.refusalText += refusal
	}
	blockType, start := streamContentBlockStart(choices(chunk))
	if blockType == "tool_use" {
		if name, _ := start["name"].(string); name != "" {
			if original, ok := s.mapping[name]; ok {
				start["name"] = original
			}
		}
	}
	thinkingBlock := firstThinkingBlock(chunk)
	var thinkingIndex *int64
	if thinkingBlock != nil {
		thinkingIndex = intIndex(thinkingBlock["index"])
	}
	previous := s.thinkingBlockIndex
	followsClosed := s.thinkingBlockClosed && blockType == "thinking"
	s.thinkingBlockClosed = thinkingIndex != nil && jsonvalue.Truthy(thinkingBlock["signature"])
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
	if blockType == "tool_use" && jsonvalue.Truthy(start["name"]) {
		s.blockStart = start
		return true
	}
	return false
}

// streamedToolCallSignature is _streamed_tool_call_signature.
func streamedToolCallSignature(rawID string, call map[string]any) string {
	if _, signature, found := strings.Cut(rawID, thoughtSignatureSeparator); found {
		return signature
	}
	return toolCallSignature(call)
}

// streamContentBlockStart is translate_streaming_openai_chunk_to_anthropic_content_block.
func streamContentBlockStart(choices []any) (string, map[string]any) {
	for _, raw := range choices {
		delta := deltaOf(asMap(raw))
		if calls := list(delta["tool_calls"]); len(calls) > 0 {
			call := asMap(calls[0])
			rawID, _ := call["id"].(string)
			if rawID == "" {
				rawID = ids.UUID()
			}
			name, _ := asMap(call["function"])["name"].(string)
			block := map[string]any{"type": "tool_use", "id": toolUseID(rawID), "name": name, "input": map[string]any{}}
			if signature := streamedToolCallSignature(rawID, call); signature != "" {
				block["provider_specific_fields"] = map[string]any{"signature": signature}
			}
			return "tool_use", block
		}
		if content, _ := delta["content"].(string); content != "" {
			return "text", map[string]any{"type": "text", "text": ""}
		}
		if _, ok := refusalReplyText(delta); ok {
			return "text", map[string]any{"type": "text", "text": ""}
		}
		if blocks := streamedThinkingBlocks(delta); len(blocks) > 0 {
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
		if jsonvalue.Truthy(delta["reasoning_content"]) {
			return "thinking", map[string]any{"type": "thinking", "thinking": "", "signature": ""}
		}
	}
	return "text", map[string]any{"type": "text", "text": ""}
}

// streamedThinkingBlocks is _streamed_thinking_blocks: the mapping entries of a delta's thinking_blocks.
func streamedThinkingBlocks(delta map[string]any) []map[string]any {
	var out []map[string]any
	for _, raw := range list(delta["thinking_blocks"]) {
		if block, ok := raw.(map[string]any); ok && len(block) > 0 {
			out = append(out, block)
		}
	}
	return out
}

// translateChunk is translate_streaming_openai_response_to_anthropic.
func (s *StreamWrapper) translateChunk(chunk map[string]any) map[string]any {
	choice := firstChoice(chunk)
	if finish := choice["finish_reason"]; finish != nil {
		usage := map[string]any{"input_tokens": 0, "output_tokens": 0}
		if u, ok := chunk["usage"].(map[string]any); ok {
			usage = usageDelta(u)
		}
		return map[string]any{
			"type":  "message_delta",
			"delta": map[string]any{"stop_reason": finishReasonToStopReason(finish)},
			"usage": usage,
		}
	}
	return map[string]any{"type": "content_block_delta", "index": s.blockIndex, "delta": streamDelta(choices(chunk))}
}

// streamDelta is _translate_streaming_openai_chunk_to_anthropic.
func streamDelta(choices []any) map[string]any {
	var text, reasoning, signature strings.Builder
	var partialJSON *string
	for _, raw := range choices {
		delta := deltaOf(asMap(raw))
		if content, _ := delta["content"].(string); content != "" {
			text.WriteString(content)
		}
		if calls := list(delta["tool_calls"]); len(calls) > 0 {
			partial := ""
			for _, call := range calls {
				if arguments, ok := asMap(asMap(call)["function"])["arguments"].(string); ok {
					partial += arguments
				}
			}
			partialJSON = &partial
		} else if blocks := streamedThinkingBlocks(delta); len(blocks) > 0 {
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
		if refusal, ok := refusalReplyText(deltaOf(asMap(raw))); ok {
			text.WriteString(refusal)
		}
	}
	return map[string]any{"type": "text_delta", "text": text.String()}
}
