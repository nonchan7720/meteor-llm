package responsesbridge

import (
	"bytes"
	"maps"
	"slices"
	"strings"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// The streaming direction, first hop: Anthropic Messages stream events into Chat Completions chunks
// (LiteLLM's ModelResponseIterator.chunk_parser in litellm/llms/anthropic/chat/handler.py).

// rbToolCallDelta is one streamed tool-call fragment (ChatCompletionToolCallChunk). A fragment with
// an id opens a call; the others carry argument text for the call at index.
type rbToolCallDelta struct {
	id        string
	hasID     bool
	name      string
	arguments string
	index     int
}

// rbChatChunk is one streamed chat chunk's first choice (ModelResponseStream).
type rbChatChunk struct {
	content          string
	toolCall         *rbToolCallDelta
	thinkingBlocks   []map[string]any
	reasoningContent *string
	// fields are the delta's provider_specific_fields; nil when there are none.
	fields       map[string]any
	refusal      string
	finishReason string
}

// carries is CustomStreamWrapper.is_chunk_non_empty: a chunk without any of these is dropped
// before the finish reason.
func (c *rbChatChunk) carries() bool {
	return c.content != "" || c.toolCall != nil || c.reasoningContent != nil || c.fields != nil ||
		len(c.thinkingBlocks) > 0 || c.refusal != ""
}

// rbStreamError is an exception the chunk parser raises (AnthropicError for an error event).
type rbStreamError struct {
	message string
}

func (e *rbStreamError) Error() string { return e.message }

// rbChunkParser is ModelResponseIterator: the state the Anthropic stream's chunks are parsed with.
type rbChunkParser struct {
	ctx rbResponseContext
	// event is the JSON text of the event being parsed, whose key order str(chunk) keeps.
	event []byte

	contentBlocks      []map[string]any
	toolIndex          int
	thinkingBlockIndex int
	currentBlockType   string
	cumulativeUsage    map[string]any
	usage              *rbChatUsage
	reasoningChunks    []string

	isResponseFormatTool        bool
	convertedResponseFormatTool bool
	responseFormatBuffer        strings.Builder
	responseFormatVerdict       string
	splitAnswerBlocks           []string
	withheldAnswerClose         string
	// streamedAnswerKeys is nil while no streamed answer can be joined (Python's None).
	streamedAnswerKeys     map[string]bool
	heldProse              string
	schemalessInputStarted bool

	webSearchResults      []any
	webSearchCallIDs      []string
	webSearchCalls        map[string]map[string]any
	serverToolInputs      map[string]any
	toolResults           []any
	currentServerToolID   string
	currentServerToolName string
	serverToolCalls       []map[string]any
}

func rbNewChunkParser(ctx rbResponseContext) *rbChunkParser {
	return &rbChunkParser{
		ctx:                   ctx,
		toolIndex:             -1,
		thinkingBlockIndex:    -1,
		cumulativeUsage:       map[string]any{},
		responseFormatVerdict: rbVerdictUndecided,
		webSearchCalls:        map[string]map[string]any{},
		serverToolInputs:      map[string]any{},
	}
}

// parse is chunk_parser.
func (p *rbChunkParser) parse(chunk map[string]any) (*rbChatChunk, error) {
	chunkType, _ := pyvalue.Text(chunk["type"])
	c := &rbChatChunk{}
	fields := map[string]any{}
	text := ""
	var tool *rbToolCallDelta
	switch chunkType {
	case "content_block_delta":
		text, tool = p.blockDelta(chunk, c, fields)
	case "content_block_start":
		text, tool = p.blockStart(chunk, c, fields)
	case "content_block_stop":
		text, tool = p.blockStop(fields)
	case "message_delta":
		text = p.messageDelta(chunk, c, fields)
	case "message_start":
		message, _ := pyvalue.Object(chunk["message"])
		if transformations, ok := message["input_transformations"]; ok && transformations != nil {
			fields["input_transformations"] = transformations
		}
		if usage, ok := pyvalue.Object(message["usage"]); ok {
			p.handleUsage(usage)
		}
	case "error":
		return nil, p.anthropicError(chunk)
	}
	c.content, c.toolCall = p.handleJSONModeChunk(text+p.settleHeldProse(tool), tool)
	if len(fields) > 0 {
		c.fields = fields
		c.refusal = rbRefusalOf(fields)
	}
	return c, nil
}

// anthropicError ends the stream on an Anthropic error event: LiteLLM raises it as an
// InternalServerError (status 500), with the event's message, or the event itself if it has none.
func (p *rbChunkParser) anthropicError(chunk map[string]any) error {
	errorObject, _ := pyvalue.Object(chunk["error"])
	message, _ := pyvalue.Text(errorObject["message"])
	if message == "" {
		message = string(bytes.TrimSpace(p.event))
	}
	return &rbStreamError{"Anthropic stream error: " + message}
}

// rbRefusalOf is refusal_params: the explanation of a refusal stop.
func rbRefusalOf(fields map[string]any) string {
	if fields["stop_reason"] != "refusal" {
		return ""
	}
	details, _ := pyvalue.Object(fields["stop_details"])
	explanation, _ := pyvalue.Text(details["explanation"])
	return explanation
}

func (p *rbChunkParser) handleUsage(usage map[string]any) {
	maps.Copy(p.cumulativeUsage, usage)
	var reasoning *string
	if len(p.reasoningChunks) > 0 {
		joined := strings.Join(p.reasoningChunks, "")
		reasoning = &joined
	}
	u := rbCalculateUsage(p.cumulativeUsage, reasoning, nil)
	p.usage = &u
}

// blockDelta is _content_block_delta_helper.
func (p *rbChunkParser) blockDelta(chunk map[string]any, c *rbChatChunk, fields map[string]any) (string, *rbToolCallDelta) {
	delta, _ := pyvalue.Object(chunk["delta"])
	if text, has := delta["text"]; has {
		t, _ := pyvalue.Text(text)
		return p.holdProse(t), nil
	}
	p.contentBlocks = append(p.contentBlocks, delta)
	var tool *rbToolCallDelta
	if partial, has := delta["partial_json"]; has {
		if p.currentBlockType == "tool_use" {
			arguments, _ := pyvalue.Text(partial)
			tool = &rbToolCallDelta{arguments: arguments, index: p.toolIndex}
		}
	} else if citation, has := delta["citation"]; has {
		fields["citation"] = citation
	} else if rbHasThinkingDelta(delta) {
		if thinking, _ := pyvalue.Text(delta["thinking"]); thinking != "" {
			p.reasoningChunks = append(p.reasoningChunks, thinking)
			c.reasoningContent = &thinking
			c.thinkingBlocks = []map[string]any{{"type": "thinking", "thinking": thinking, "index": p.thinkingBlockIndex}}
			fields["thinking_blocks"] = c.thinkingBlocks
		}
		if signature, _ := pyvalue.Text(delta["signature"]); signature != "" {
			c.thinkingBlocks = []map[string]any{{"type": "thinking", "thinking": "", "signature": signature, "index": p.thinkingBlockIndex}}
			fields["thinking_blocks"] = c.thinkingBlocks
			if c.reasoningContent == nil {
				empty := ""
				c.reasoningContent = &empty
			}
		}
	}
	return "", tool
}

// webSearchCallSnapshot is _web_search_call_snapshot: the calls so far, in the order they began.
func (p *rbChunkParser) webSearchCallSnapshot() []map[string]any {
	calls := make([]map[string]any, len(p.webSearchCallIDs))
	for i, id := range p.webSearchCallIDs {
		calls[i] = p.webSearchCalls[id]
	}
	return calls
}

func (p *rbChunkParser) setWebSearchCall(id string, call map[string]any) {
	if _, known := p.webSearchCalls[id]; !known {
		p.webSearchCallIDs = append(p.webSearchCallIDs, id)
	}
	p.webSearchCalls[id] = call
}

// rbPendingWebSearchCall is build_web_search_call(..., {"content": []}, status="in_progress").
func rbPendingWebSearchCall(id, toolName string, input any) map[string]any {
	call := rbWebSearchCall(id, toolName, input, map[string]any{"content": []any{}})
	call["status"] = "in_progress"
	return call
}

func (p *rbChunkParser) serverToolInput(id string) any {
	if input, ok := p.serverToolInputs[id]; ok {
		return input
	}
	return map[string]any{}
}

// blockStart is the content_block_start branch of chunk_parser.
func (p *rbChunkParser) blockStart(chunk map[string]any, c *rbChatChunk, fields map[string]any) (string, *rbToolCallDelta) {
	block, _ := pyvalue.Object(chunk["content_block"])
	blockType, _ := pyvalue.Text(block["type"])
	p.contentBlocks = nil
	p.currentBlockType = blockType
	if blockType == "thinking" || blockType == "redacted_thinking" {
		p.thinkingBlockIndex++
	}
	switch {
	case blockType == "text":
		text, _ := pyvalue.Text(block["text"])
		return p.releaseAnswerClose() + p.holdProse(text), nil
	case blockType == "tool_use" || blockType == "server_tool_use":
		name, _ := pyvalue.Text(block["name"])
		if original, ok := p.ctx.reverseToolNames[name]; ok {
			name = original
		}
		id, _ := pyvalue.Text(block["id"])
		if blockType == "tool_use" {
			p.toolIndex++
			return "", &rbToolCallDelta{id: id, hasID: true, name: name, index: p.toolIndex}
		}
		p.currentServerToolID, p.currentServerToolName = id, name
		input, has := block["input"]
		if !has {
			input = map[string]any{}
		}
		p.serverToolInputs[id] = input
		if name == "web_search" || name == "web_fetch" {
			p.setWebSearchCall(id, rbPendingWebSearchCall(id, name, input))
			fields["web_search_calls"] = p.webSearchCallSnapshot()
		}
	case blockType == "redacted_thinking":
		c.thinkingBlocks = []map[string]any{{"type": "redacted_thinking", "data": block["data"], "index": p.thinkingBlockIndex}}
		fields["thinking_blocks"] = c.thinkingBlocks
	case strings.HasSuffix(blockType, "_tool_result"):
		if blockType == "web_search_tool_result" || blockType == "web_fetch_tool_result" {
			p.webSearchResults = append(p.webSearchResults, block)
			p.completeWebSearchCall(block, strings.TrimSuffix(blockType, "_tool_result"))
			fields["web_search_results"] = slices.Clone(p.webSearchResults)
			fields["web_search_calls"] = p.webSearchCallSnapshot()
		} else {
			p.toolResults = append(p.toolResults, block)
			fields["tool_results"] = slices.Clone(p.toolResults)
		}
	}
	return "", nil
}

// completeWebSearchCall is _complete_web_search_call.
func (p *rbChunkParser) completeWebSearchCall(result map[string]any, toolName string) {
	id, ok := pyvalue.Text(result["tool_use_id"])
	if _, known := p.webSearchCalls[id]; !ok || !known {
		return
	}
	p.setWebSearchCall(id, rbWebSearchCall(id, toolName, p.serverToolInput(id), result))
}

// emptyToolCallArguments is check_empty_tool_call_args.
func (p *rbChunkParser) emptyToolCallArguments() bool {
	if len(p.contentBlocks) == 0 {
		return false
	}
	if t := p.contentBlocks[0]["type"]; t == "text_delta" || t == "thinking_delta" {
		return false
	}
	return p.joinedPartialJSON() == ""
}

func (p *rbChunkParser) joinedPartialJSON() string {
	var b strings.Builder
	for _, delta := range p.contentBlocks {
		if delta["type"] == "input_json_delta" {
			partial, _ := pyvalue.Text(delta["partial_json"])
			b.WriteString(partial)
		}
	}
	return b.String()
}

// blockStop is the content_block_stop branch of chunk_parser.
func (p *rbChunkParser) blockStop(fields map[string]any) (string, *rbToolCallDelta) {
	var tool *rbToolCallDelta
	if p.currentBlockType == "tool_use" && p.emptyToolCallArguments() {
		tool = &rbToolCallDelta{arguments: "{}", index: p.toolIndex}
	}
	if p.currentBlockType == "server_tool_use" && p.currentServerToolID != "" {
		id := p.currentServerToolID
		arguments := p.joinedPartialJSON()
		if arguments != "" {
			if input, err := rbDecodeJSON(arguments); err == nil {
				p.serverToolInputs[id] = input
			}
		}
		input := p.serverToolInput(id)
		if _, pending := p.webSearchCalls[id]; pending {
			p.setWebSearchCall(id, rbPendingWebSearchCall(id, p.currentServerToolName, input))
			fields["web_search_calls"] = p.webSearchCallSnapshot()
		}
		if arguments == "" {
			arguments = pyvalue.PyDumps(input)
		}
		p.serverToolCalls = append(p.serverToolCalls, map[string]any{
			"id": id, "type": "function", "index": int64(len(p.serverToolCalls)),
			"function": map[string]any{"name": p.currentServerToolName, "arguments": arguments},
		})
		fields["server_tool_calls"] = slices.Clone(p.serverToolCalls)
		p.currentServerToolID = ""
	}
	text := ""
	if p.isResponseFormatTool {
		text = p.flushResponseFormatBuffer()
	}
	p.isResponseFormatTool = false
	p.currentBlockType = ""
	return text, tool
}

// messageDelta is the message_delta branch of chunk_parser (_handle_message_delta).
func (p *rbChunkParser) messageDelta(chunk map[string]any, c *rbChatChunk, fields map[string]any) string {
	delta, _ := pyvalue.Object(chunk["delta"])
	stopReason, _ := pyvalue.Text(delta["stop_reason"])
	if stopReason == "" {
		stopReason = "stop"
	}
	finish, ok := rbFinishReasons[stopReason]
	if !ok {
		finish = "stop"
	}
	if finish == "tool_calls" && p.convertedResponseFormatTool && p.toolIndex < 0 {
		finish = "stop"
	}
	c.finishReason = finish
	if usage, ok := pyvalue.Object(chunk["usage"]); ok {
		p.handleUsage(usage)
	}
	if details, has := delta["stop_details"]; has && details != nil {
		fields["stop_reason"] = delta["stop_reason"]
		fields["stop_details"] = details
	} else if stopReason == "refusal" || stopReason == "pause_turn" {
		fields["stop_reason"] = stopReason
	}
	if container := delta["container"]; pyvalue.Truthy(container) {
		fields["container"] = container
	}
	return p.releaseAnswerClose() + p.drainSplitAnswerBlocks() + p.releaseHeldProse()
}

// cut is cut_stream_chunk: the text still held when the stream ends; nil when there is none.
func (p *rbChunkParser) cut() *rbChatChunk {
	unsent := ""
	if p.responseFormatBuffer.Len() > 0 {
		unsent = p.flushResponseFormatBuffer()
	}
	text := unsent + p.releaseAnswerClose() + p.drainSplitAnswerBlocks() + p.releaseHeldProse()
	if text == "" {
		return nil
	}
	return &rbChatChunk{content: text}
}

// rbHasThinkingDelta is `"thinking" in delta or "signature" in delta`.
func rbHasThinkingDelta(delta map[string]any) bool {
	_, thinking := delta["thinking"]
	_, signature := delta["signature"]
	return thinking || signature
}
