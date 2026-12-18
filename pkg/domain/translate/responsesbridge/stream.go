package responsesbridge

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate"
	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// The streaming direction, second hop: the chat chunks into Responses API events (LiteLLM's
// LiteLLMCompletionStreamingIterator in
// litellm/responses/litellm_completion_transformation/streaming_iterator.py), with the chunk
// filtering and finish handling of CustomStreamWrapper in between and the response.failed event
// LiteLLM's proxy writes when the stream raises (ResponsesStreamErrorState.format_failure).

// rbArgumentDeltaSize is the size, in characters, of the argument deltas a tool call streams in.
const rbArgumentDeltaSize = 10

// rbStreamEndedEarly is the error a stream that ends before its finish reason fails with.
const rbStreamEndedEarly = "Stream ended before a finish_reason was received"

// rbResponsesStream translates one Anthropic Messages stream into Responses API events.
type rbResponsesStream struct {
	req          map[string]any
	requestModel string
	servedModel  string
	parser       *rbChunkParser
	responseID   string
	createdAt    int64
	sequence     int

	// CustomStreamWrapper.
	receivedFinish string
	ended          bool

	// LiteLLMCompletionStreamingIterator.
	started              bool
	sentOutputItemAdded  bool
	sentMessageItemAdded bool
	sentContentPartAdded bool
	sentTextDone         bool
	sentContentPartDone  bool
	sentItemDone         bool
	sentRefusalEvents    bool
	messageItemID        string
	messageIndex         int
	reasoningIndex       int
	nextOutputIndex      int
	pendingResponse      []map[string]any
	pendingTool          []map[string]any
	heldToolCalls        []*rbToolCallDelta
	toolOutputIndexes    map[string]int
	toolArguments        map[string]string
	toolItemIDs          map[string]string
	toolCallIDByIndex    map[int]string
	ambiguousIndexes     map[int]bool
	finalToolEventsDone  bool
	reasoningItemID      string
	reasoningActive      bool
	reasoningDone        bool
	reasoningParts       []string
	webSearchCalls       map[string]map[string]any
	queuedWebSearchCalls map[string]bool
	arrivedWebSearchIDs  []string
	customToolNames      map[string]bool
	returnedToolNames    map[string]rbReturnedTool
	collected            []*rbChatChunk
}

// NewResponsesStream translates the Anthropic Messages event stream answering a Responses request (body is the
// client's Responses request; requestModel the model name the client asked for; upstreamModel the model the
// request was sent to) into the Responses API's events.
func NewResponsesStream(body map[string]any, requestModel, upstreamModel string) translate.Stream {
	req := pyvalue.CloneObject(body)
	s := &rbResponsesStream{
		req:                  req,
		requestModel:         requestModel,
		messageIndex:         -1,
		reasoningIndex:       -1,
		toolOutputIndexes:    map[string]int{},
		toolArguments:        map[string]string{},
		toolItemIDs:          map[string]string{},
		toolCallIDByIndex:    map[int]string{},
		ambiguousIndexes:     map[int]bool{},
		webSearchCalls:       map[string]map[string]any{},
		queuedWebSearchCalls: map[string]bool{},
		customToolNames:      rbCustomToolNamesOf(rbToolObjects(req["tools"])),
		returnedToolNames:    rbReturnedToolNames(req),
	}
	s.parser = rbNewChunkParser(s.responseContext(upstreamModel))
	s.responseID = "chatcmpl-" + rbNewUUID()
	return s
}

// responseContext is what the request built for the upstream model tells the parser (tool-name
// reverse mapping, JSON mode); empty when the request cannot be built.
func (s *rbResponsesStream) responseContext(model string) rbResponseContext {
	if built, err := rbBuildRequest(s.req, model, rbAnsweredRequest); err == nil {
		return built.rbResponseContext
	}
	return rbResponseContext{}
}

// rbDecodeStreamChunk is _loads_stream_chunk: nil for data that is not a JSON object (skipped),
// an error for data that is not JSON.
func rbDecodeStreamChunk(data []byte) (map[string]any, error) {
	if !bytes.HasPrefix(bytes.TrimLeftFunc(data, unicode.IsSpace), []byte("{")) {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var chunk map[string]any
	if err := dec.Decode(&chunk); err != nil {
		if strings.Contains(err.Error(), "exceeded max depth") {
			return nil, nil
		}
		return nil, fmt.Errorf("anthropic stream event is not valid JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("anthropic stream event is not valid JSON: extra data after the object")
	}
	return chunk, nil
}

// Event translates one Anthropic stream event.
func (s *rbResponsesStream) Event(name string, data []byte, emit translate.Emit) error {
	if s.ended {
		return nil
	}
	chunk, err := rbDecodeStreamChunk(data)
	if err != nil || chunk == nil {
		return err
	}
	if name != "" {
		chunk["type"] = name
	}
	if chunk["type"] == "message_start" {
		message, _ := pyvalue.Object(chunk["message"])
		if model, ok := pyvalue.Text(message["model"]); ok && model != "" {
			s.servedModel = model
			s.parser.ctx = s.responseContext(model)
		}
	}
	s.parser.event = data
	c, err := s.parser.parse(chunk)
	if err != nil {
		s.fail(emit, "server_error", err.Error())
		return nil
	}
	s.feed(c, emit)
	return nil
}

// Close ends the stream: the text the parser still holds, then the finish LiteLLM's stream wrapper
// sends at the end of the stream, or response.failed when no finish reason came.
func (s *rbResponsesStream) Close(emit translate.Emit) error {
	if s.ended {
		return nil
	}
	if cut := s.parser.cut(); cut != nil {
		s.feed(cut, emit)
	}
	if s.ended {
		return nil
	}
	if s.receivedFinish == "" {
		s.fail(emit, "server_error", rbStreamEndedEarly)
		return nil
	}
	s.process(&rbChatChunk{finishReason: s.receivedFinish}, emit)
	s.complete(emit)
	return nil
}

// feed is CustomStreamWrapper's filter: empty chunks are dropped; the finish reason is kept back
// and sent on the first empty chunk after it, which ends the stream.
func (s *rbResponsesStream) feed(c *rbChatChunk, emit translate.Emit) {
	if c.finishReason != "" {
		s.receivedFinish = c.finishReason
		c.finishReason = ""
	}
	if c.carries() {
		s.process(c, emit)
		return
	}
	if s.receivedFinish != "" {
		c.finishReason = s.receivedFinish
		s.process(c, emit)
		s.complete(emit)
	}
}

func (s *rbResponsesStream) send(emit translate.Emit, event map[string]any) {
	event["sequence_number"] = s.sequence
	s.sequence++
	data, err := translate.Marshal(event)
	if err != nil {
		// Every value comes from decoded JSON or from this package.
		panic(fmt.Sprintf("responsesbridge: encoding a stream event: %v", err))
	}
	emit(pyvalue.TextOr(event["type"], ""), data)
}

func (s *rbResponsesStream) flush(emit translate.Emit) {
	for len(s.pendingResponse) > 0 {
		s.send(emit, s.popResponseEvent())
	}
	for len(s.pendingTool) > 0 {
		s.send(emit, s.popToolEvent())
	}
}

func (s *rbResponsesStream) popResponseEvent() map[string]any {
	event := s.pendingResponse[0]
	s.pendingResponse = s.pendingResponse[1:]
	return event
}

func (s *rbResponsesStream) popToolEvent() map[string]any {
	event := s.pendingTool[0]
	s.pendingTool = s.pendingTool[1:]
	return event
}

// inProgressResponse is _default_response_created_event_data.
func (s *rbResponsesStream) inProgressResponse() map[string]any {
	reasoning := map[string]any{"effort": nil, "summary": nil}
	if requested, ok := rbEchoedParams(s.req)["reasoning"].(map[string]any); ok {
		maps.Copy(reasoning, requested)
	}
	response := map[string]any{
		"id": s.responseID, "object": "response", "created_at": s.createdAt, "status": "in_progress",
		"error": nil, "incomplete_details": nil, "instructions": s.req["instructions"], "max_output_tokens": nil,
		"model": s.requestModel, "output": []any{}, "parallel_tool_calls": true, "previous_response_id": nil,
		"reasoning": reasoning, "store": true, "tool_choice": rbResponsesToolChoice(s.req["tool_choice"]),
		"tools": []any{}, "top_p": json.Number("1.0"),
	}
	for _, key := range []string{"temperature", "text", "tools", "top_p", "truncation", "user", "metadata"} {
		if v, ok := s.req[key]; ok && v != nil {
			response[key] = v
		}
	}
	return response
}

// process is the iterator's handling of one chunk the stream wrapper let through.
func (s *rbResponsesStream) process(c *rbChatChunk, emit translate.Emit) {
	if !s.started {
		s.started = true
		s.createdAt = rbNow().Unix()
		s.send(emit, map[string]any{"type": "response.created", "response": s.inProgressResponse()})
		s.send(emit, map[string]any{"type": "response.in_progress", "response": s.inProgressResponse()})
	}
	if !s.sentOutputItemAdded && rbOpensReasoning(c) {
		s.reasoningOutputIndex()
	}
	if c.fields != nil {
		s.reserveWebSearchIndexes(c.fields)
	}
	if !s.sentOutputItemAdded && !rbOpensReasoning(c) {
		s.queueArrivedWebSearchCalls(c)
	}
	s.ensureOutputItem(c)
	s.collected = append(s.collected, c)
	s.queueReasoningDoneOnReasoningEnd(c)
	s.queueArrivedWebSearchCalls(c)
	s.queueChunkEvents(c)
	s.flush(emit)
}

// complete is common_done_event_logic: the closing events of every item, then the terminal
// response.completed or response.incomplete.
func (s *rbResponsesStream) complete(emit translate.Emit) {
	result := s.chatResult()
	for {
		if len(s.pendingResponse) > 0 {
			s.send(emit, s.popResponseEvent())
			continue
		}
		s.queueFinalToolCallDoneEvents(result)
		if len(s.pendingTool) > 0 {
			s.send(emit, s.popToolEvent())
			continue
		}
		if event := s.defaultDoneEvent(result); event != nil {
			s.send(emit, event)
			continue
		}
		break
	}
	model := s.requestModel
	if model == "" {
		model = s.servedModel
	}
	response := rbResponseBody(result, s.req, model)
	output, _ := response["output"].([]any)
	response["output"] = s.outputWithStreamedItemIDs(output)
	eventType := "response.completed"
	if response["status"] == "incomplete" {
		eventType = "response.incomplete"
	}
	s.send(emit, map[string]any{"type": eventType, "response": response})
	s.ended = true
}

// Fail ends the stream with response.failed: reading the upstream stream failed.
func (s *rbResponsesStream) Fail(emit translate.Emit, status int, message string) error {
	if !s.ended {
		s.fail(emit, FailureCode(status), message)
	}
	return nil
}

// fail is format_failure: response.failed for a stream that raised.
func (s *rbResponsesStream) fail(emit translate.Emit, code, message string) {
	createdAt := s.createdAt
	if !s.started {
		createdAt = rbNow().Unix()
	}
	response := map[string]any{
		"id": s.responseID, "object": "response", "created_at": createdAt, "status": "failed", "output": []any{},
		"error": map[string]any{"code": code, "message": message},
	}
	if s.started && s.requestModel != "" {
		response["model"] = s.requestModel
	}
	s.send(emit, map[string]any{"type": "response.failed", "response": response})
	s.ended = true
}

func (s *rbResponsesStream) allocateOutputIndex() int {
	index := s.nextOutputIndex
	s.nextOutputIndex++
	return index
}

func (s *rbResponsesStream) messageOutputIndex() int {
	if s.messageIndex < 0 {
		s.messageIndex = s.allocateOutputIndex()
	}
	return s.messageIndex
}

func (s *rbResponsesStream) reasoningOutputIndex() int {
	if s.reasoningIndex < 0 {
		s.reasoningIndex = s.allocateOutputIndex()
	}
	return s.reasoningIndex
}

func (s *rbResponsesStream) toolOutputIndex(callID string) int {
	if index, ok := s.toolOutputIndexes[callID]; ok {
		return index
	}
	index := s.allocateOutputIndex()
	s.toolOutputIndexes[callID] = index
	return index
}

// messageID is _message_item_id.
func (s *rbResponsesStream) messageID() string {
	if s.messageItemID == "" {
		s.messageItemID = "msg_" + rbNewUUID()
	}
	return s.messageItemID
}

func rbVisibleReasoning(c *rbChatChunk) bool {
	return c.reasoningContent != nil && *c.reasoningContent != ""
}

func rbHasSignedThinkingBlock(c *rbChatChunk) bool {
	for _, block := range c.thinkingBlocks {
		if pyvalue.Truthy(block["signature"]) || pyvalue.Truthy(block["data"]) {
			return true
		}
	}
	return false
}

// rbOpensReasoning is _delta_opens_reasoning.
func rbOpensReasoning(c *rbChatChunk) bool {
	return rbVisibleReasoning(c) || rbHasSignedThinkingBlock(c)
}

// rbCarriesServerCalls is anthropic_server_call_fields being non-empty.
func rbCarriesServerCalls(c *rbChatChunk) bool {
	serverCalls, _ := c.fields["server_tool_calls"].([]map[string]any)
	searches, _ := c.fields["web_search_calls"].([]map[string]any)
	return len(serverCalls) > 0 || len(searches) > 0
}

// rbCarriesOutput is _delta_carries_output.
func rbCarriesOutput(c *rbChatChunk) bool {
	return c.content != "" || rbVisibleReasoning(c) || c.toolCall != nil || c.refusal != "" ||
		rbCarriesServerCalls(c) || rbHasSignedThinkingBlock(c)
}

// ensureOutputItem is _ensure_output_item_for_chunk: the first item opens with the first output.
func (s *rbResponsesStream) ensureOutputItem(c *rbChatChunk) {
	if s.sentOutputItemAdded || (c.finishReason == "" && !rbCarriesOutput(c)) {
		return
	}
	s.sentOutputItemAdded = true
	switch {
	case rbOpensReasoning(c):
		s.reasoningActive = true
		if s.reasoningItemID == "" {
			s.reasoningItemID = rbReasoningItemPrefix + rbNewUUID()
		}
		s.pendingResponse = append(s.pendingResponse, map[string]any{
			"type": "response.output_item.added", "output_index": s.reasoningOutputIndex(),
			"item": map[string]any{"id": s.reasoningItemID, "type": "reasoning", "status": "in_progress", "summary": nil},
		})
	case c.toolCall != nil || rbCarriesServerCalls(c):
	case c.refusal != "" && c.content == "":
		s.queueMessageItemAdded()
	default:
		s.queueMessageItemAndPartAdded()
	}
}

// queueReasoningDoneOnReasoningEnd is _queue_reasoning_done_events_on_reasoning_end.
func (s *rbResponsesStream) queueReasoningDoneOnReasoningEnd(c *rbChatChunk) {
	if !s.reasoningActive || s.reasoningDone {
		return
	}
	if rbVisibleReasoning(c) {
		s.reasoningParts = append(s.reasoningParts, *c.reasoningContent)
		return
	}
	if len(c.thinkingBlocks) == 0 && (c.content != "" || c.toolCall != nil || c.finishReason != "") {
		s.queueReasoningDone()
	}
}

// queueReasoningDone is _queue_reasoning_done_events.
func (s *rbResponsesStream) queueReasoningDone() {
	if !s.reasoningActive || s.reasoningDone {
		return
	}
	text := strings.Join(s.reasoningParts, "")
	if s.reasoningItemID == "" {
		s.reasoningItemID = rbReasoningItemPrefix + rbNewUUID()
	}
	index := s.reasoningOutputIndex()
	s.pendingResponse = append(s.pendingResponse,
		map[string]any{"type": "response.reasoning_summary_text.done", "item_id": s.reasoningItemID,
			"output_index": index, "summary_index": 0, "text": text},
		map[string]any{"type": "response.reasoning_summary_part.done", "item_id": s.reasoningItemID,
			"output_index": index, "summary_index": 0, "part": map[string]any{"type": "summary_text", "text": text}},
		map[string]any{"type": "response.output_item.done", "output_index": index, "item": map[string]any{
			"id": s.reasoningItemID, "type": "reasoning",
			"summary": []any{map[string]any{"type": "summary_text", "text": text}},
		}},
	)
	s.reasoningDone = true
	s.reasoningActive = false
}

// reserveWebSearchIndexes is _reserve_web_search_indexes: a search gets its output index when it
// first appears; one that arrives finished is queued to stream.
func (s *rbResponsesStream) reserveWebSearchIndexes(fields map[string]any) {
	calls, _ := fields["web_search_calls"].([]map[string]any)
	for _, item := range calls {
		callID := strings.TrimPrefix(pyvalue.TextOr(item["id"], ""), "ws_")
		if callID == "" {
			continue
		}
		status, _ := pyvalue.Text(item["status"])
		index := s.toolOutputIndex(callID)
		if _, seen := s.webSearchCalls[callID]; !seen && status != "in_progress" {
			s.arrivedWebSearchIDs = append(s.arrivedWebSearchIDs, callID)
		}
		s.webSearchCalls[callID] = item
		if status == "in_progress" {
			s.pendingTool = slices.DeleteFunc(s.pendingTool, func(e map[string]any) bool { return e["output_index"] == index })
		}
	}
}

// queueArrivedWebSearchCalls is _queue_arrived_web_search_calls.
func (s *rbResponsesStream) queueArrivedWebSearchCalls(c *rbChatChunk) {
	if s.reasoningActive && !s.reasoningDone {
		return
	}
	arrived := s.arrivedWebSearchIDs
	s.arrivedWebSearchIDs = nil
	claimed := map[string]bool{}
	for _, id := range s.toolCallIDByIndex {
		claimed[id] = true
	}
	serverCalls, _ := c.fields["server_tool_calls"].([]map[string]any)
	for _, call := range serverCalls {
		claimed[pyvalue.TextOr(call["id"], "")] = true
	}
	if c.toolCall != nil {
		claimed[c.toolCall.id] = true
	}
	for _, callID := range arrived {
		if claimed[callID] || s.queuedWebSearchCalls[callID] {
			continue
		}
		s.pendingResponse = append(s.pendingResponse, s.webSearchEvents(callID, s.webSearchCalls[callID])...)
		s.queuedWebSearchCalls[callID] = true
	}
}

// webSearchEvents is _web_search_events.
func (s *rbResponsesStream) webSearchEvents(callID string, item map[string]any) []map[string]any {
	index := s.toolOutputIndex(callID)
	events := []map[string]any{{
		"type": "response.output_item.added", "output_index": index,
		"item": map[string]any{"id": item["id"], "type": item["type"], "status": "in_progress", "action": nil},
	}}
	progress := []string{"response.web_search_call.in_progress", "response.web_search_call.searching", "response.web_search_call.completed"}
	if item["status"] == "in_progress" {
		progress = progress[:1]
	}
	for _, eventType := range progress {
		events = append(events, map[string]any{"type": eventType, "output_index": index, "item_id": item["id"]})
	}
	return append(events, map[string]any{"type": "response.output_item.done", "output_index": index, "item": maps.Clone(item)})
}

// queueMessageItemAndPartAdded is _queue_message_item_added_events.
func (s *rbResponsesStream) queueMessageItemAndPartAdded() {
	if !s.sentMessageItemAdded {
		s.queueMessageItemAdded()
	}
	s.sentContentPartAdded = true
	s.pendingResponse = append(s.pendingResponse, map[string]any{
		"type": "response.content_part.added", "item_id": s.messageID(), "output_index": s.messageOutputIndex(),
		"content_index": 0, "part": rbOutputText(""),
	})
}

// queueMessageItemAdded is _queue_message_item_added_event.
func (s *rbResponsesStream) queueMessageItemAdded() {
	id := s.messageID()
	s.sentMessageItemAdded = true
	s.pendingResponse = append(s.pendingResponse, map[string]any{
		"type": "response.output_item.added", "output_index": s.messageOutputIndex(),
		"item": map[string]any{"id": id, "type": "message", "role": "assistant", "status": "in_progress", "content": []any{}},
	})
}

// queueChunkEvents is _queue_chunk_events with _transform_chat_completion_chunk_to_response_api_chunk:
// reasoning, else text, else tool-call deltas.
func (s *rbResponsesStream) queueChunkEvents(c *rbChatChunk) {
	itemID := s.messageID()
	switch {
	case rbVisibleReasoning(c):
		if s.reasoningItemID == "" {
			s.reasoningItemID = rbReasoningItemPrefix + rbNewUUID()
		}
		s.pendingResponse = append(s.pendingResponse, map[string]any{
			"type": "response.reasoning_summary_text.delta", "item_id": s.reasoningItemID,
			"output_index": s.reasoningOutputIndex(), "delta": *c.reasoningContent,
		})
		return
	case c.content != "":
		if !s.sentContentPartAdded {
			s.queueMessageItemAndPartAdded()
		}
		if c.toolCall != nil {
			s.heldToolCalls = append(s.heldToolCalls, c.toolCall)
		}
		s.pendingResponse = append(s.pendingResponse, map[string]any{
			"type": "response.output_text.delta", "item_id": itemID, "output_index": s.messageOutputIndex(),
			"content_index": 0, "delta": c.content,
		})
		return
	case c.toolCall != nil:
		calls := append(s.heldToolCalls, c.toolCall)
		s.heldToolCalls = nil
		s.queueToolCallDeltaEvents(calls)
	}
	if len(s.pendingTool) > 0 {
		s.pendingResponse = append(s.pendingResponse, s.popToolEvent())
	}
}

// toolCallID is _tool_call_id: a fragment without an id belongs to the call last opened at its
// index, unless two calls opened there.
func (s *rbResponsesStream) toolCallID(call *rbToolCallDelta) string {
	if call.id != "" {
		if existing, ok := s.toolCallIDByIndex[call.index]; ok && existing != call.id {
			s.ambiguousIndexes[call.index] = true
		}
		s.toolCallIDByIndex[call.index] = call.id
		return call.id
	}
	if s.ambiguousIndexes[call.index] {
		return ""
	}
	return s.toolCallIDByIndex[call.index]
}

// toolItem is _tool_call_item_kwargs: a function_call (with the client's name and namespace) or a
// custom_tool_call item.
func (s *rbResponsesStream) toolItem(callID, name, arguments, status string) map[string]any {
	if s.customToolNames[name] {
		input := ""
		if status == "completed" {
			input = rbUnwrapCustomToolArguments(arguments)
		}
		return map[string]any{"type": "custom_tool_call", "id": rbToolCallItemID("ctc", callID), "call_id": callID,
			"name": name, "status": status, "input": input}
	}
	item := map[string]any{"type": "function_call", "id": rbToolCallItemID("fc", callID), "call_id": callID,
		"name": name, "status": status, "arguments": arguments}
	if tool, ok := s.returnedToolNames[name]; ok {
		item["name"] = tool.name
		if tool.namespace != "" {
			item["namespace"] = tool.namespace
		}
	}
	return item
}

// queueArgumentDeltas splits arguments into deltas of rbArgumentDeltaSize characters.
func (s *rbResponsesStream) queueArgumentDeltas(callID string, index int, arguments string) {
	runes := []rune(arguments)
	for start := 0; start < len(runes); start += rbArgumentDeltaSize {
		end := min(start+rbArgumentDeltaSize, len(runes))
		s.pendingTool = append(s.pendingTool, map[string]any{
			"type": "response.function_call_arguments.delta", "item_id": s.toolItemIDOf(callID),
			"output_index": index, "delta": string(runes[start:end]),
		})
	}
}

func (s *rbResponsesStream) toolItemIDOf(callID string) string {
	if id, ok := s.toolItemIDs[callID]; ok {
		return id
	}
	return callID
}

// queueToolCallDeltaEvents is _queue_tool_call_delta_events.
func (s *rbResponsesStream) queueToolCallDeltaEvents(calls []*rbToolCallDelta) {
	for _, call := range calls {
		callID := s.toolCallID(call)
		if callID == "" {
			continue
		}
		if _, search := s.webSearchCalls[callID]; search {
			continue
		}
		index := s.toolOutputIndex(callID)
		if _, open := s.toolArguments[callID]; !open {
			s.toolArguments[callID] = ""
			item := s.toolItem(callID, call.name, "", "in_progress")
			s.toolItemIDs[callID] = pyvalue.TextOr(item["id"], "")
			s.pendingTool = append(s.pendingTool, map[string]any{"type": "response.output_item.added", "output_index": index, "item": item})
		}
		if call.arguments != "" {
			s.toolArguments[callID] += call.arguments
			s.queueArgumentDeltas(callID, index, call.arguments)
		}
	}
}

// queueFinalToolCallDoneEvents is _queue_final_tool_call_done_events: every tool call and web
// search of the finished message closes (or opens and closes) before the terminal event.
func (s *rbResponsesStream) queueFinalToolCallDoneEvents(result *rbChatResult) {
	if s.finalToolEventsDone {
		return
	}
	s.finalToolEventsDone = true
	serverIDs := map[string]bool{}
	for _, call := range result.serverToolCalls {
		serverIDs[pyvalue.TextOr(call["id"], "")] = true
	}
	for _, call := range slices.Concat(result.serverToolCalls, result.toolCalls) {
		callID := pyvalue.TextOr(call["id"], "")
		if callID == "" {
			continue
		}
		index := s.toolOutputIndex(callID)
		function, _ := pyvalue.Object(call["function"])
		name := pyvalue.TextOr(function["name"], "")
		arguments := rbSerializeToolArguments(function["arguments"])
		if search, ok := s.webSearchCalls[callID]; ok {
			if !s.queuedWebSearchCalls[callID] {
				s.pendingTool = append(s.pendingTool, s.webSearchEvents(callID, search)...)
				s.queuedWebSearchCalls[callID] = true
			}
			continue
		}
		if serverIDs[callID] {
			continue
		}
		if _, streamed := s.toolItemIDs[callID]; !streamed {
			s.toolArguments[callID] = ""
			item := s.toolItem(callID, name, "", "in_progress")
			s.toolItemIDs[callID] = pyvalue.TextOr(item["id"], "")
			s.pendingTool = append(s.pendingTool, map[string]any{"type": "response.output_item.added", "output_index": index, "item": item})
		}
		final := arguments
		if final == "" {
			final = s.toolArguments[callID]
		}
		if already := []rune(s.toolArguments[callID]); final != "" && len(already) < len([]rune(final)) {
			s.queueArgumentDeltas(callID, index, string([]rune(final)[len(already):]))
		}
		s.pendingTool = append(s.pendingTool, map[string]any{
			"type": "response.function_call_arguments.done", "item_id": s.toolItemIDOf(callID),
			"output_index": index, "arguments": final,
		})
		item := s.toolItem(callID, name, final, "completed")
		item["id"] = s.toolItemIDs[callID]
		s.pendingTool = append(s.pendingTool, map[string]any{"type": "response.output_item.done", "output_index": index, "item": item})
	}
}

// defaultDoneEvent is return_default_done_events: the message item's closing events, one at a
// time; nil once there are none left.
func (s *rbResponsesStream) defaultDoneEvent(result *rbChatResult) map[string]any {
	text := ""
	if result.content != nil {
		text = *result.content
	}
	refusal := result.refusal
	switch {
	case !s.sentMessageItemAdded:
		if text == "" && refusal == "" {
			s.sentTextDone, s.sentContentPartDone, s.sentItemDone = true, true, true
			return nil
		}
		if text != "" {
			s.queueMessageItemAndPartAdded()
		} else {
			s.queueMessageItemAdded()
		}
		return s.popResponseEvent()
	case !s.sentTextDone && s.sentContentPartAdded:
		s.sentTextDone = true
		return map[string]any{"type": "response.output_text.done", "item_id": s.messageID(),
			"output_index": s.messageOutputIndex(), "content_index": 0, "text": text}
	case !s.sentContentPartDone && s.sentContentPartAdded:
		s.sentContentPartDone = true
		return map[string]any{"type": "response.content_part.done", "item_id": s.messageID(),
			"output_index": s.messageOutputIndex(), "content_index": 0,
			"part": map[string]any{"type": "output_text", "text": text, "annotations": []any{}, "logprobs": nil}}
	case refusal != "" && !s.sentRefusalEvents:
		s.sentRefusalEvents = true
		s.queueRefusalEvents(refusal)
		return s.popResponseEvent()
	case !s.sentItemDone:
		s.sentTextDone, s.sentContentPartDone, s.sentItemDone = true, true, true
		content := []any{}
		if s.sentContentPartAdded {
			content = append(content, rbOutputText(text))
		}
		if refusal != "" {
			content = append(content, map[string]any{"type": "refusal", "refusal": refusal})
		}
		return map[string]any{"type": "response.output_item.done", "output_index": s.messageOutputIndex(),
			"item": map[string]any{"id": s.messageID(), "status": "completed", "type": "message", "role": "assistant", "content": content}}
	}
	return nil
}

// queueRefusalEvents is _queue_refusal_events: the refusal streams as its own content part.
func (s *rbResponsesStream) queueRefusalEvents(refusal string) {
	id, index := s.messageID(), s.messageOutputIndex()
	contentIndex := 0
	if s.sentContentPartAdded {
		contentIndex = 1
	}
	event := func(eventType string, key string, value any) map[string]any {
		return map[string]any{"type": eventType, "item_id": id, "output_index": index, "content_index": contentIndex, key: value}
	}
	s.pendingResponse = append(s.pendingResponse,
		event("response.content_part.added", "part", map[string]any{"type": "refusal", "refusal": ""}),
		event("response.refusal.delta", "delta", refusal),
		event("response.refusal.done", "refusal", refusal),
		event("response.content_part.done", "part", map[string]any{"type": "refusal", "refusal": refusal}),
	)
}

// rbCombinedToolCall is _ToolCallAccumulator.
type rbCombinedToolCall struct {
	id        string
	names     []string
	arguments strings.Builder
}

// chatResult is stream_chunk_builder: the chunks the iterator received as one chat message.
func (s *rbResponsesStream) chatResult() *rbChatResult {
	var content, reasoning, refusal strings.Builder
	hasReasoning := false
	fields := map[string]any{}
	finish := ""
	calls := map[int]*rbCombinedToolCall{}
	var thinking []any
	var thinkingParts []string
	signature := ""
	flushThinking := func() {
		if signature != "" {
			thinking = append(thinking, map[string]any{"type": "thinking", "thinking": strings.Join(thinkingParts, ""), "signature": signature})
		}
		thinkingParts, signature = nil, ""
	}
	for _, c := range s.collected {
		content.WriteString(c.content)
		if c.reasoningContent != nil {
			hasReasoning = true
			reasoning.WriteString(*c.reasoningContent)
		}
		refusal.WriteString(c.refusal)
		maps.Copy(fields, c.fields)
		if c.finishReason != "" {
			finish = c.finishReason
		}
		if tc := c.toolCall; tc != nil {
			call := calls[tc.index]
			if call == nil {
				call = &rbCombinedToolCall{}
				calls[tc.index] = call
			}
			if tc.name != "" && tc.id != "" && call.id != "" && call.id != tc.id {
				call.names = nil
			}
			if tc.name != "" {
				call.names = append(call.names, tc.name)
			}
			if tc.id != "" {
				call.id = tc.id
			}
			call.arguments.WriteString(tc.arguments)
		}
		for _, block := range c.thinkingBlocks {
			if block["type"] == "redacted_thinking" {
				flushThinking()
				if pyvalue.Truthy(block["data"]) {
					thinking = append(thinking, map[string]any{"type": "redacted_thinking", "data": block["data"]})
				}
				continue
			}
			if text, _ := pyvalue.Text(block["thinking"]); text != "" {
				thinkingParts = append(thinkingParts, text)
			}
			if sig, _ := pyvalue.Text(block["signature"]); sig != "" {
				signature = sig
				flushThinking()
			}
		}
	}
	flushThinking()

	text := content.String()
	result := &rbChatResult{
		id: s.responseID, content: &text, refusal: refusal.String(), thinkingBlocks: thinking,
		finishReason: finish, usage: s.parser.usage,
	}
	if hasReasoning {
		r := reasoning.String()
		result.reasoningContent = &r
	}
	for _, index := range slices.Sorted(maps.Keys(calls)) {
		call := calls[index]
		if call.id == "" || len(call.names) == 0 {
			continue
		}
		arguments := call.arguments.String()
		if arguments == "" {
			arguments = "{}"
		}
		result.toolCalls = append(result.toolCalls, map[string]any{
			"id": call.id, "type": "function",
			"function": map[string]any{"name": strings.Join(call.names, ""), "arguments": arguments},
		})
	}
	result.serverToolCalls, _ = fields["server_tool_calls"].([]map[string]any)
	result.webSearchCalls, _ = fields["web_search_calls"].([]map[string]any)
	result.stopReason, _ = pyvalue.Text(fields["stop_reason"])
	return result
}

// streamedOutputIndex is _streamed_output_index; ok is false for an item that never streamed.
func (s *rbResponsesStream) streamedOutputIndex(item map[string]any) (int, bool) {
	switch item["type"] {
	case "message":
		return s.messageIndex, s.messageIndex >= 0
	case "reasoning":
		return s.reasoningIndex, s.reasoningIndex >= 0
	}
	callID := pyvalue.TextOr(item["call_id"], "")
	if callID == "" {
		callID = strings.TrimPrefix(pyvalue.TextOr(item["id"], ""), "ws_")
	}
	index, ok := s.toolOutputIndexes[callID]
	return index, ok
}

// outputWithStreamedItemIDs is _output_with_streamed_item_ids: the completed output carries the
// ids the events announced, leaves out a message that never streamed and had no text, and lists
// the items in the order they streamed.
func (s *rbResponsesStream) outputWithStreamedItemIDs(output []any) []any {
	replaced := map[string]bool{}
	var items []map[string]any
	for _, o := range output {
		item, _ := pyvalue.Object(o)
		itemType, _ := pyvalue.Text(item["type"])
		streamedID := map[string]string{"message": s.messageItemID, "reasoning": s.reasoningItemID}[itemType]
		if streamedID != "" && !replaced[itemType] {
			replaced[itemType] = true
			item["id"] = streamedID
		}
		if itemType == "message" && s.messageIndex < 0 && !rbHasVisiblePart(item) {
			continue
		}
		items = append(items, item)
	}
	slices.SortStableFunc(items, func(a, b map[string]any) int {
		ai, aStreamed := s.streamedOutputIndex(a)
		bi, bStreamed := s.streamedOutputIndex(b)
		switch {
		case aStreamed != bStreamed && aStreamed:
			return -1
		case aStreamed != bStreamed:
			return 1
		case !aStreamed:
			return 0
		}
		return ai - bi
	})
	aligned := make([]any, len(items))
	for i, item := range items {
		aligned[i] = item
	}
	return aligned
}

// rbHasVisiblePart is whether any content part of a message has text or annotations.
func rbHasVisiblePart(item map[string]any) bool {
	parts, _ := pyvalue.Array(item["content"])
	for _, p := range parts {
		part, _ := pyvalue.Object(p)
		if pyvalue.Truthy(part["text"]) || pyvalue.Truthy(part["annotations"]) {
			return true
		}
	}
	return false
}
