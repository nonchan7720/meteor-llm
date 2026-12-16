package responsesbridge

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nonchan7720/meteor-llm/pkg/domain/translate/pyvalue"
)

// JSON mode while streaming (ModelResponseIterator._handle_json_mode_chunk and its helpers): the
// json_tool_call tool's input streams as message text. With a schema, the input is held until its
// first key shows whether it is the answer itself (streamed as it arrives, its closing brace held
// back so later blocks can join it) or an envelope (unwrapped when the block ends); prose written
// before the tool is held and dropped once the tool is called.

const (
	rbVerdictUndecided   = "undecided"
	rbVerdictPassThrough = "pass_through"
	rbVerdictHold        = "hold"
	// rbUndecidedPrefixLimit is _UNDECIDED_PREFIX_LIMIT.
	rbUndecidedPrefixLimit = 4096
)

var (
	rbFirstObjectKey     = regexp.MustCompile(`^\s*\{\s*"((?:[^"\\]|\\.)*)"\s*:`)
	rbObjectKeyPrefix    = regexp.MustCompile(`^\s*(?:\{\s*(?:"(?:[^"\\]|\\.)*\\?(?:"\s*)?)?)?$`)
	rbFirstNameValue     = regexp.MustCompile(`^\s*\{\s*"(?:name|tool_name)"\s*:\s*"((?:[^"\\]|\\.)*)"`)
	rbNameValuePrefix    = regexp.MustCompile(`^\s*\{\s*"(?:name|tool_name)"\s*:\s*(?:"(?:[^"\\]|\\.)*\\?)?$`)
	rbStringValueThenKey = regexp.MustCompile(`^"(?:[^"\\]|\\.)*"\s*,\s*"((?:[^"\\]|\\.)*)"\s*:`)
	rbLabelThenKey       = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"\s*,\s*"((?:[^"\\]|\\.)*)"\s*:\s*`)
	rbLeadingLabels      = regexp.MustCompile(`^(?:"(?:[^"\\]|\\.)*"\s*,\s*"(?:[^"\\]|\\.)*"\s*:\s*)*`)
	rbClosedString       = regexp.MustCompile(`^"((?:[^"\\]|\\.)*)"`)
)

// rbKeyAfterAStringVerdict is _key_after_a_string_verdict.
func rbKeyAfterAStringVerdict(valueStart string, schema *rbAnswerSchema) string {
	next := rbStringValueThenKey.FindStringSubmatch(valueStart)
	switch {
	case next == nil:
		return rbVerdictUndecided
	case schema.declared[next[1]]:
		return rbVerdictPassThrough
	}
	return rbVerdictHold
}

func rbIsALabel(text string, schema *rbAnswerSchema) bool {
	return schema.declared[text] || text == rbResponseFormatToolName
}

// rbLabelVerdict is _label_verdict.
func rbLabelVerdict(label, nextKey string, schema *rbAnswerSchema) string {
	switch {
	case rbIsALabel(label, schema):
		return rbVerdictHold
	case schema.declared[nextKey]:
		return rbVerdictPassThrough
	}
	return rbVerdictUndecided
}

// rbLeadingLabelsVerdict is _leading_labels_verdict.
func rbLeadingLabelsVerdict(valueStart string, schema *rbAnswerSchema) string {
	lastValueStart := valueStart[rbLeadingLabels.FindStringIndex(valueStart)[1]:]
	labelled := valueStart[:len(valueStart)-len(lastValueStart)]
	for _, pair := range rbLabelThenKey.FindAllStringSubmatch(labelled, -1) {
		if verdict := rbLabelVerdict(pair[1], pair[2], schema); verdict != rbVerdictUndecided {
			return verdict
		}
	}
	if last := rbClosedString.FindStringSubmatch(lastValueStart); last != nil && rbIsALabel(last[1], schema) {
		return rbVerdictHold
	}
	if lastValueStart == "" || strings.HasPrefix(lastValueStart, `"`) {
		return rbVerdictUndecided
	}
	return rbVerdictPassThrough
}

// rbFirstValueVerdict is _first_value_verdict.
func rbFirstValueVerdict(afterFirstKey string, schema *rbAnswerSchema) string {
	valueStart := strings.TrimLeftFunc(afterFirstKey, unicode.IsSpace)
	switch {
	case valueStart == "":
		return rbVerdictUndecided
	case strings.HasPrefix(valueStart, `"`):
		if len(schema.required) > 0 {
			return rbKeyAfterAStringVerdict(valueStart, schema)
		}
		return rbLeadingLabelsVerdict(valueStart, schema)
	case strings.HasPrefix(valueStart, "{") && !schema.acceptsLoneUndeclaredKey():
		return rbVerdictHold
	}
	return rbVerdictPassThrough
}

// rbPrefixVerdict is _prefix_verdict: whether the json tool input written so far is the answer
// itself (pass_through), an envelope around it (hold), or cannot tell yet.
func rbPrefixVerdict(buffered string, schema *rbAnswerSchema) string {
	firstKey := rbFirstObjectKey.FindStringSubmatchIndex(buffered)
	if firstKey == nil {
		if rbObjectKeyPrefix.MatchString(buffered) {
			return rbVerdictUndecided
		}
		return rbVerdictPassThrough
	}
	key := buffered[firstKey[2]:firstKey[3]]
	if key == "name" || key == "tool_name" {
		firstValue := rbFirstNameValue.FindStringSubmatch(buffered)
		if firstValue != nil && firstValue[1] == rbResponseFormatToolName {
			return rbVerdictHold
		}
		if firstValue == nil && rbNameValuePrefix.MatchString(buffered) {
			return rbVerdictUndecided
		}
	}
	if key == "values" && !schema.declared["values"] {
		return rbVerdictHold
	}
	if schema.declared[key] || len(schema.declared) == 0 {
		return rbVerdictPassThrough
	}
	return rbFirstValueVerdict(buffered[firstKey[1]:], schema)
}

// rbEnvelopeVerdict is _envelope_verdict.
func rbEnvelopeVerdict(buffered string, schema *rbAnswerSchema) string {
	verdict := rbPrefixVerdict(buffered, schema)
	if verdict == rbVerdictUndecided && utf8.RuneCountInString(buffered) > rbUndecidedPrefixLimit {
		return rbVerdictHold
	}
	return verdict
}

// rbUnwrappedValuesAnswer is _unwrapped_values_answer.
func rbUnwrappedValuesAnswer(arguments string) string {
	payload := rbAnswerObject(arguments)
	if payload == nil || payload["values"] == nil {
		return arguments
	}
	return pyvalue.PyDumps(payload["values"])
}

// rbHeldAnswer is _held_answer.
func rbHeldAnswer(held string, schema *rbAnswerSchema) string {
	payload := rbAnswerObject(held)
	if payload == nil {
		return held
	}
	contents, ok := rbEnvelopeContents(payload, schema, rbResponseFormatToolName)
	if !ok {
		return held
	}
	return rbAnswerJSON(contents)
}

// rbSplitAnswerText is _split_answer_text.
func rbSplitAnswerText(blocks []string, schema *rbAnswerSchema) string {
	if answer := rbSplitAnswer(blocks, schema); answer != nil {
		return rbAnswerJSON(answer)
	}
	var b strings.Builder
	for _, block := range blocks {
		b.WriteString(rbHeldAnswer(block, schema))
	}
	return b.String()
}

// rbPartialAnswer is partial_response_format_answer: an object whose keys the schema all declares.
func rbPartialAnswer(encoded string, schema *rbAnswerSchema) map[string]any {
	block := rbAnswerObject(encoded)
	if block == nil {
		return nil
	}
	for k := range block {
		if !schema.declared[k] {
			return nil
		}
	}
	return block
}

// rbNamesAProperty is names_a_response_format_property.
func rbNamesAProperty(encoded string, schema *rbAnswerSchema) bool {
	for _, v := range rbAnswerObject(encoded) {
		if s, ok := v.(string); ok && schema.declared[s] {
			return true
		}
	}
	return false
}

// handleJSONModeChunk is _handle_json_mode_chunk: the json tool's fragments become text.
func (p *rbChunkParser) handleJSONModeChunk(text string, tool *rbToolCallDelta) (string, *rbToolCallDelta) {
	if !p.ctx.jsonMode || tool == nil {
		return text, tool
	}
	if tool.hasID {
		p.isResponseFormatTool = tool.name == rbResponseFormatToolName
		if p.isResponseFormatTool {
			p.toolIndex--
		}
	}
	if !p.isResponseFormatTool {
		return text, tool
	}
	p.convertedResponseFormatTool = true
	if p.ctx.answerSchema != nil {
		return p.streamResponseFormatFragment(tool, p.ctx.answerSchema), nil
	}
	return p.streamSchemalessFragment(tool), nil
}

// streamSchemalessFragment is _stream_schemaless_fragment.
func (p *rbChunkParser) streamSchemalessFragment(tool *rbToolCallDelta) string {
	fragment := tool.arguments
	if tool.hasID {
		p.schemalessInputStarted = false
	}
	firstPiece := !p.schemalessInputStarted
	p.schemalessInputStarted = p.schemalessInputStarted || strings.TrimSpace(fragment) != ""
	if firstPiece {
		return rbUnwrappedValuesAnswer(fragment)
	}
	return fragment
}

// streamResponseFormatFragment is _stream_response_format_fragment.
func (p *rbChunkParser) streamResponseFormatFragment(tool *rbToolCallDelta, schema *rbAnswerSchema) string {
	if tool.hasID {
		p.responseFormatBuffer.Reset()
		p.responseFormatVerdict = rbVerdictUndecided
		if len(p.splitAnswerBlocks) > 0 || p.streamedAnswerKeys != nil {
			p.responseFormatVerdict = rbVerdictHold
		}
		return ""
	}
	fragment := tool.arguments
	p.responseFormatBuffer.WriteString(fragment)
	switch p.responseFormatVerdict {
	case rbVerdictPassThrough:
		return p.withholdAnswerClose(fragment)
	case rbVerdictHold:
		return ""
	}
	buffered := p.responseFormatBuffer.String()
	p.responseFormatVerdict = rbEnvelopeVerdict(buffered, schema)
	if p.responseFormatVerdict == rbVerdictPassThrough {
		return p.withholdAnswerClose(buffered)
	}
	return ""
}

// holdProse is _hold_prose.
func (p *rbChunkParser) holdProse(text string) string {
	if !p.ctx.jsonMode || p.ctx.answerSchema == nil {
		return text
	}
	p.heldProse += text
	return ""
}

// settleHeldProse is _settle_held_prose: prose held before a tool call goes out ahead of a client
// tool and is dropped before the json tool.
func (p *rbChunkParser) settleHeldProse(tool *rbToolCallDelta) string {
	if tool == nil || !tool.hasID || p.currentBlockType != "tool_use" {
		return ""
	}
	held := p.heldProse
	p.heldProse = ""
	if tool.name == rbResponseFormatToolName {
		return ""
	}
	return held
}

// releaseHeldProse is _release_held_prose.
func (p *rbChunkParser) releaseHeldProse() string {
	held := p.heldProse
	p.heldProse = ""
	if p.convertedResponseFormatTool {
		return ""
	}
	return held
}

// withholdAnswerClose is _withhold_answer_close: a streamed answer's closing brace is held back.
func (p *rbChunkParser) withholdAnswerClose(text string) string {
	pending := p.withheldAnswerClose + text
	body := strings.TrimRightFunc(pending, unicode.IsSpace)
	cut := len(pending)
	if strings.HasSuffix(body, "}") {
		cut = len(body) - 1
	}
	p.withheldAnswerClose = pending[cut:]
	return pending[:cut]
}

// releaseAnswerClose is _release_answer_close.
func (p *rbChunkParser) releaseAnswerClose() string {
	closing := p.withheldAnswerClose
	p.withheldAnswerClose = ""
	p.streamedAnswerKeys = nil
	return closing
}

// joinStreamedAnswer is _join_streamed_answer: the fields of a later block that only adds keys to
// the streamed answer; ok is false when it cannot join it.
func (p *rbChunkParser) joinStreamedAnswer(held string, schema *rbAnswerSchema) (string, bool) {
	streamed := p.streamedAnswerKeys
	fields := rbPartialAnswer(held, schema)
	if streamed == nil || fields == nil {
		return "", false
	}
	for k := range fields {
		if streamed[k] {
			return "", false
		}
	}
	joined := map[string]bool{}
	for k := range streamed {
		joined[k] = true
	}
	for k := range fields {
		joined[k] = true
	}
	p.streamedAnswerKeys = joined
	if len(fields) == 0 {
		return "", true
	}
	separator := ""
	if len(streamed) > 0 {
		separator = ", "
	}
	encoded := rbAnswerJSON(fields)
	return separator + encoded[1:len(encoded)-1], true
}

// flushResponseFormatBuffer is _flush_response_format_buffer: what the json tool's block leaves to
// send when it ends.
func (p *rbChunkParser) flushResponseFormatBuffer() string {
	schema := p.ctx.answerSchema
	if schema == nil {
		return ""
	}
	held := p.responseFormatBuffer.String()
	verdict := p.responseFormatVerdict
	p.responseFormatBuffer.Reset()
	p.responseFormatVerdict = rbVerdictUndecided
	if verdict == rbVerdictPassThrough {
		answer := rbPartialAnswer(held, schema)
		if answer == nil {
			return p.releaseAnswerClose()
		}
		keys := map[string]bool{}
		for k := range answer {
			keys[k] = true
		}
		p.streamedAnswerKeys = keys
		return ""
	}
	if joined, ok := p.joinStreamedAnswer(held, schema); ok {
		return joined
	}
	released := p.releaseAnswerClose()
	if len(p.splitAnswerBlocks) > 0 || rbNamesAProperty(held, schema) {
		p.splitAnswerBlocks = append(p.splitAnswerBlocks, held)
		return released
	}
	if held == "" {
		return released
	}
	return released + rbHeldAnswer(held, schema)
}

// drainSplitAnswerBlocks is _drain_split_answer_blocks.
func (p *rbChunkParser) drainSplitAnswerBlocks() string {
	blocks := p.splitAnswerBlocks
	p.splitAnswerBlocks = nil
	if p.ctx.answerSchema == nil || len(blocks) == 0 {
		return ""
	}
	return rbSplitAnswerText(blocks, p.ctx.answerSchema)
}
